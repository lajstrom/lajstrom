package gomod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"golang.org/x/mod/module"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/server"
)

// Routes mounts the routes of the go frontend below /go/ (docs/spec/http-routing.md §3, go), the
// GOPROXY protocol with /go/<repo> as its base URL, and a publish. $module is a module path and
// $version a version, each capital written as ! and its lowercase letter:
//
//	GET /{repo}/$module/@v/list            the versions of a module
//	GET /{repo}/$module/@v/$version.info   the version and its time
//	GET /{repo}/$module/@v/$version.mod    its go.mod
//	GET /{repo}/$module/@v/$version.zip    its zip, through format.ServeBlob
//	GET /{repo}/$module/@latest            the .info of the latest version
//	PUT /{repo}/$module/@v/$version.zip    one zip, published through deps.Ingest
//
// A GET, and so a HEAD, needs read on the repo, the PUT write.
func (Plugin) Routes(r format.Router, deps format.Deps) {
	if deps.Log == nil {
		deps.Log = slog.Default().With("format", Name)
	}
	h := &handlers{deps: deps}
	r.HandleFunc("GET /{repo}/{path...}", h.get)
	r.HandleFunc("PUT /{repo}/{path...}", h.publish)
}

// handlers are the go routes over one format.Deps.
type handlers struct{ deps format.Deps }

// request is what a path below /go/<repo>/ asks for: the document kind of a module, or with
// kindZip and the version its zip.
type request struct {
	module string
	kind   string
}

// zipVersion returns the version whose zip the request asks for; ok is false for a document.
func (q request) zipVersion() (version string, ok bool) { return strings.CutPrefix(q.kind, kindZip) }

// parsePath reads a path below /go/<repo>/ as Routes lists them. The version of a .mod and of a
// .zip is a canonical version of the module; that of a .info may be any revision, a branch or a
// commit, which the go command asks a proxy to resolve. Any other path is index.ErrNotFound.
func parsePath(path string) (request, error) {
	notFound := fmt.Errorf("%w: %s", index.ErrNotFound, path)
	enc, rest, ok := strings.Cut(path, "/@")
	if !ok {
		return request{}, notFound
	}
	mod, err := module.UnescapePath(enc)
	if err != nil {
		return request{}, fmt.Errorf("%w: %w", notFound, err)
	}
	switch rest {
	case "latest":
		return request{module: mod, kind: kindLatest}, nil
	case "v/list":
		return request{module: mod, kind: kindList}, nil
	}
	file, ok := strings.CutPrefix(rest, "v/")
	dot := strings.LastIndexByte(file, '.')
	if !ok || dot < 0 {
		return request{}, notFound
	}
	version, err := module.UnescapeVersion(file[:dot])
	if err != nil {
		return request{}, fmt.Errorf("%w: %w", notFound, err)
	}
	kind := file[dot+1:] + ":"
	switch kind {
	case kindInfo:
		return request{module: mod, kind: kind + version}, nil
	case kindMod, kindZip:
		if err := CheckVersion(mod, version); err != nil {
			return request{}, fmt.Errorf("%w: %s", index.ErrNotFound, err.Error())
		}
		return request{module: mod, kind: kind + version}, nil
	}
	return request{}, notFound
}

// fail answers err with format.WriteError, whose text the go command prints, and logs it when the
// status is a 5xx, whose cause the client does not see.
func (h *handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	if status := format.WriteError(w, err); status >= http.StatusInternalServerError {
		h.deps.Log.Log(r.Context(), server.FailLevel(r), "go: request failed", "method", r.Method, "path", r.URL.EscapedPath(),
			"status", status, "error", err.Error())
	}
}

// get serves a document of a module or a zip.
func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	repo, ok := format.RepoFrom(r.Context())
	if !ok {
		h.fail(w, r, errors.New("go: the route has no repo"))
		return
	}
	if err := format.Authorize(r.Context(), h.deps, auth.ActionRead, repo); err != nil {
		h.fail(w, r, err)
		return
	}
	if q, ok := parseSumDB(r.PathValue("path")); ok {
		h.sumDB(w, r, repo, q)
		return
	}
	q, err := parsePath(r.PathValue("path"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if version, ok := q.zipVersion(); ok {
		h.zip(w, r, repo, q.module, version)
		return
	}
	c, err := h.document(r.Context(), repo, q)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	format.ServeDocument(w, r, c, contentType(q.kind))
}

// document returns the document of a request. A hosted repo's list and @latest come from
// index_cache, rendered on a miss, its .info and .mod from the version's row (HostedDocument); a
// proxy repo's and a group's come from the core (format.Proxy).
func (h *handlers) document(ctx context.Context, repo index.Repo, q request) (*index.Cache, error) {
	if proxied(repo) {
		core, err := h.proxyCore(repo)
		if err != nil {
			return nil, err
		}
		c, err := core.Document(ctx, repo, q.module, q.kind)
		return c, asked(q.module, q.kind, err)
	}
	if c, ok, err := (Plugin{}).HostedDocument(ctx, repo, q.module, q.kind, h.deps.Index); ok || err != nil {
		return c, err
	}
	return format.CachedDocument(ctx, h.deps.Index, Plugin{}, repo, format.IndexScope(q.module), q.kind)
}

// asked returns err, a 404 of the core with the path of what was asked for: the go command prints
// the text, and the core's names the module, which may well be there, and not the version.
func asked(mod, kind string, err error) error {
	if errors.Is(err, index.ErrNotFound) {
		return fmt.Errorf("go: %s: %w", documentPath(mod, kind), err)
	}
	return err
}

// proxied reports whether the documents and the zips of repo come from the core of proxy and
// group repos: a proxy repo's and a group's.
func proxied(repo index.Repo) bool {
	return repo.Kind == index.KindProxy || repo.Kind == index.KindGroup
}

// proxyCore returns the core of proxy and group repos, or an error wrapping
// format.ErrUnsupported when the server has none.
func (h *handlers) proxyCore(repo index.Repo) (format.Proxy, error) {
	if h.deps.Proxy == nil {
		return nil, fmt.Errorf("%w: go/%s is a %s repo, and this server serves none", format.ErrUnsupported, repo.Name, repo.Kind)
	}
	return h.deps.Proxy, nil
}

// zip serves the zip of a version through format.ServeBlob: one request to the backend at most, a
// 307 to the backend's storage when the provider gives a URL and the repo's policy.blobRedirect
// allows it, else streamed. The ETag is the blob digest, Last-Modified the version's created,
// Docker-Content-Digest its manifest digest. A stream that breaks after the headers is logged.
func (h *handlers) zip(w http.ResponseWriter, r *http.Request, repo index.Repo, mod, version string) {
	ctx := r.Context()
	m, repo, err := h.file(ctx, repo, mod, version)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	prov, err := registryOf(h.deps, repo)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	pkgPath := index.ManifestPath(m.Package, m.Version)
	key, err := format.Decryption(ctx, h.deps, repo, pkgPath, m.File)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	err = format.ServeBlob(w, r, prov, ociName(repo, pkgPath), m.File.Digest, format.ServeBlobOptions{
		ContentType: contentTypeZip, LastModified: m.Version.CreatedAt, ManifestDigest: m.Version.Digest,
		Subject: format.VersionSubject(repo, m.Package, m.Version), Decrypt: key, Redirect: format.BlobRedirect(repo),
		Fail: func(w http.ResponseWriter, err error) { h.fail(w, r, err) },
	})
	if err != nil {
		h.deps.Log.WarnContext(ctx, "go: the zip stream failed after the response started", "repo", repo.Format+"/"+repo.Name,
			"module", mod, "version", version, "digest", m.File.Digest.String(), "error", err.Error())
	}
}

// file returns the zip of the version of the module mod, and the repo that holds it: a hosted
// repo's from its index, index.ErrNotFound when it does not hold the version; a proxy repo's held,
// or fetched from the upstream by the core, and a group's from the member that has it.
func (h *handlers) file(ctx context.Context, repo index.Repo, mod, version string) (*index.FileMatch, index.Repo, error) {
	if !proxied(repo) {
		m, err := h.hostedFile(ctx, repo, mod, version)
		return m, repo, err
	}
	core, err := h.proxyCore(repo)
	if err != nil {
		return nil, repo, err
	}
	m, err := core.File(ctx, repo, documentPath(mod, kindZip+version))
	if err != nil || m.Package.RepoID == repo.ID {
		return m, repo, asked(mod, kindZip+version, err)
	}
	member, err := h.deps.Index.GetRepoByID(ctx, m.Package.RepoID)
	if err != nil {
		return nil, repo, fmt.Errorf("go: the member of go/%s that holds %s@%s: %w", repo.Name, mod, version, err)
	}
	return m, *member, nil
}

// hostedFile returns the zip of a version that a hosted repo holds.
func (h *handlers) hostedFile(ctx context.Context, repo index.Repo, mod, version string) (*index.FileMatch, error) {
	pkg, v, err := versionOf(ctx, h.deps.Index, repo, mod, version)
	if err != nil {
		return nil, err
	}
	files, err := h.deps.Index.ListFiles(ctx, v.ID)
	switch {
	case err != nil:
		return nil, fmt.Errorf("go: the files of %s@%s: %w", mod, version, err)
	case len(files) != 1:
		return nil, fmt.Errorf("go: %s@%s has %d files in the index, want 1", mod, version, len(files))
	}
	return &index.FileMatch{File: files[0], Version: *v, Package: *pkg}, nil
}

// publishResponse is the body of a successful publish.
type publishResponse struct {
	Module  string `json:"module"`
	Version string `json:"version"`
	Digest  string `json:"digest"` // the manifest digest
	Tag     string `json:"tag"`
}

// publish publishes the request body, one module zip, as the version of the path: PUT
// /go/<repo>/$module/@v/$version.zip, which needs write. The GOPROXY protocol has no publish; the
// path is the one the zip is then read from. The path is checked first (400), before the body is
// read. The body, bounded by the repo policy's maxFileSize (format.LimitBody, 413 above it),
// streams into the registry through deps.Ingest.UploadStream (ADR 0014). A proxy repo takes none,
// 405; a group's is its hosted member's, with read on the group and write on the member, 405
// without one (format.WriteTarget, docs/spec/proxy-and-group.md §8.4).
//
// The answer is 201 with Location, the path of the zip, Docker-Content-Digest, the manifest
// digest, and a JSON body. The same bytes again are the idempotent repeat of ingest, 201 with the
// digest of the manifest stored first; other bytes under a version that exists are its 409.
func (h *handlers) publish(w http.ResponseWriter, r *http.Request) {
	target, ok := format.RepoFrom(r.Context())
	if !ok {
		h.fail(w, r, errors.New("go: the route has no repo"))
		return
	}
	ctx, repo, err := format.WriteTarget(r.Context(), h.deps, target)
	if err == nil {
		err = format.Authorize(ctx, h.deps, auth.ActionWrite, repo)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	path := r.PathValue("path")
	q, err := parsePath(path)
	version, ok := q.zipVersion()
	if err != nil || !ok {
		h.fail(w, r, fmt.Errorf("%w: a publish is a PUT of <module>/@v/<version>.zip, not %s", format.ErrInvalid, reason(path, err)))
		return
	}
	if h.deps.Ingest == nil {
		h.fail(w, r, errors.New("go: no publisher in format.Deps"))
		return
	}
	body, err := format.LimitBody(w, r, repo)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	principal := auth.PrincipalFrom(ctx)
	pub, err := h.deps.Ingest.UploadStream(ctx, repo, format.StreamUpload{
		Name:   q.module,
		File:   format.UploadedFile{Name: zipName(version), Size: r.ContentLength, ContentType: r.Header.Get("Content-Type")},
		Body:   body,
		Params: map[string]string{ParamName: q.module, ParamVersion: version, ParamUploadedBy: principal.String()},
	}, principal)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	hdr := w.Header()
	hdr.Set("Location", "/"+Name+"/"+target.Name+"/"+documentPath(q.module, q.kind))
	hdr.Set("Docker-Content-Digest", pub.Digest.String())
	hdr.Set("Content-Type", contentTypeJSON)
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(publishResponse{Module: q.module, Version: version, Digest: pub.Digest.String(), Tag: pub.Tag})
}

// reason is the path a publish refuses, or what parsePath says is wrong with it, without its
// sentinel: the client sent a bad path, and nothing is missing.
func reason(path string, err error) string {
	if err == nil {
		return path
	}
	return strings.TrimPrefix(err.Error(), index.ErrNotFound.Error()+": ")
}

// registryOf returns the provider of the repo's registry.
func registryOf(deps format.Deps, repo index.Repo) (provider.Provider, error) {
	if deps.Providers != nil {
		if p, ok := deps.Providers.Provider(repo.Registry); ok && p != nil {
			return p, nil
		}
	}
	return nil, fmt.Errorf("go: repo go/%s: registry %q is not configured", repo.Name, repo.Registry)
}

// ociName is the OCI repository of a package as the provider names it: repo.Prefix, or
// <format>/<repo> when it is empty, and the package path (docs/spec/manifest-profile.md §4.1), as
// ingest computes it.
func ociName(repo index.Repo, pkgPath string) string {
	base := strings.Trim(repo.Prefix, "/")
	if base == "" {
		base = repo.Format + "/" + repo.Name
	}
	return base + "/" + pkgPath
}
