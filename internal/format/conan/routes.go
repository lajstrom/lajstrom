package conan

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
)

type handlers struct{ deps format.Deps }

// Routes mounts the hosted Conan revision protocol.
func (Plugin) Routes(router format.Router, deps format.Deps) {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	h := &handlers{deps: deps}
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		router.HandleFunc(method+" /{repo}/{path...}", h.serve)
	}
}
func (h *handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	if format.WriteError(w, err) >= 500 {
		h.deps.Log.ErrorContext(r.Context(), "conan request failed", "error", err)
	}
}
func jsonResponse(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func (h *handlers) serve(w http.ResponseWriter, req *http.Request) {
	repo, ok := format.RepoFrom(req.Context())
	if !ok {
		h.fail(w, req, errors.New("conan route has no repo"))
		return
	}
	action := auth.ActionRead
	if req.Method == http.MethodPut {
		action = auth.ActionWrite
	}
	if req.Method == http.MethodDelete {
		action = auth.ActionDelete
	}
	if err := format.Authorize(req.Context(), h.deps, action, repo); err != nil {
		h.fail(w, req, err)
		return
	}
	if repo.Kind != "hosted" && repo.Kind != "" {
		h.fail(w, req, format.ErrUnsupported)
		return
	}
	p := req.PathValue("path")
	if (req.Method == http.MethodGet || req.Method == http.MethodHead) && h.common(w, req, repo, p) {
		return
	}
	r, suffix, err := routeReference(p)
	if err != nil {
		h.fail(w, req, err)
		return
	}
	if req.Method == http.MethodPut {
		h.put(w, req, repo, r, suffix)
		return
	}
	if req.Method == http.MethodDelete {
		h.remove(w, req, repo, r, suffix)
		return
	}
	h.read(w, req, repo, r, suffix)
}

func routeReference(p string) (reference, string, error) {
	x := strings.Split(p, "/")
	if len(x) < 6 || x[0] != "v2" || x[1] != "conans" {
		return reference{}, "", index.ErrNotFound
	}
	r := reference{Name: x[2], Version: x[3], User: x[4], Channel: x[5]}
	for _, s := range x[2:6] {
		if !component.MatchString(s) {
			return r, "", format.ErrInvalid
		}
	}
	x = x[6:]
	if len(x) >= 2 && x[0] == "revisions" {
		r.Revision, x = x[1], x[2:]
		if !revision.MatchString(r.Revision) {
			return r, "", format.ErrInvalid
		}
		if len(x) >= 2 && x[0] == "packages" {
			r.Package, x = x[1], x[2:]
			if !packageID.MatchString(r.Package) {
				return r, "", format.ErrInvalid
			}
			if len(x) >= 2 && x[0] == "revisions" {
				r.PackageRevision, x = x[1], x[2:]
				if !revision.MatchString(r.PackageRevision) {
					return r, "", format.ErrInvalid
				}
			}
		}
	}
	return r, strings.Join(x, "/"), nil
}

func (h *handlers) upload(w http.ResponseWriter, req *http.Request, repo index.Repo, r reference, filename string) {
	if h.deps.Sessions == nil {
		h.fail(w, req, errors.New("conan has no publication sessions"))
		return
	}
	if filename == "conanfile.py" || filename == "conaninfo.txt" || filename == "conanmanifest.txt" {
		if req.ContentLength > maxControlFile {
			h.fail(w, req, &http.MaxBytesError{Limit: maxControlFile})
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, maxControlFile)
	}
	body, err := format.LimitBody(w, req, repo)
	if err != nil {
		h.fail(w, req, err)
		return
	}
	s, err := h.deps.Sessions.Open(req.Context(), repo, r.name(), r.sessionVersion(), auth.PrincipalFrom(req.Context()))
	if err != nil {
		h.fail(w, req, err)
		return
	}
	_, err = h.deps.Sessions.Add(req.Context(), s.ID, filename, body, req.ContentLength)
	if err == nil && filename == "conanmanifest.txt" {
		_, err = h.deps.Sessions.Commit(req.Context(), s.ID, nil)
	}
	if err != nil {
		h.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (h *handlers) versions(req *http.Request, repo index.Repo, r reference) (*index.Package, []index.Version, error) {
	p, err := packagePath(r.name())
	if err != nil {
		return nil, nil, err
	}
	pkg, err := index.PackageAt(req.Context(), h.deps.Index, repo.ID, p)
	if err != nil {
		return nil, nil, err
	}
	vs, err := h.deps.Index.ListVersions(req.Context(), pkg.ID)
	if err != nil {
		return nil, nil, err
	}
	vs = slices.DeleteFunc(vs, func(v index.Version) bool {
		ref, err := parseReference(pkg.Name, v.Version, v.Variant)
		return err != nil || ref.Version != r.Version || (r.Revision != "" && ref.Revision != r.Revision) ||
			(r.Package != "" && ref.Package != r.Package) || (r.PackageRevision != "" && ref.PackageRevision != r.PackageRevision)
	})
	return pkg, vs, nil
}

type revisionEntry struct {
	Revision string `json:"revision"`
	Time     string `json:"time"`
}

func revEntry(v index.Version, binary bool) revisionEntry {
	s := strings.Split(v.Variant, "/")
	if binary {
		return revisionEntry{s[2], v.CreatedAt.UTC().Format(time.RFC3339)}
	}
	return revisionEntry{s[0], v.CreatedAt.UTC().Format(time.RFC3339)}
}

func (h *handlers) read(w http.ResponseWriter, req *http.Request, repo index.Repo, r reference, suffix string) {
	pkg, vs, err := h.versions(req, repo, r)
	if err != nil {
		h.fail(w, req, err)
		return
	}
	if suffix == "search" && r.Package == "" {
		h.searchPackages(w, req, repo, *pkg, r, vs)
		return
	}
	vs = slices.DeleteFunc(vs, func(v index.Version) bool { return strings.Contains(v.Variant, "/") != (r.Package != "") })
	if len(vs) == 0 {
		h.fail(w, req, index.ErrNotFound)
		return
	}
	// The store orders ascending by creation and ID; Conan expects newest first.
	slices.Reverse(vs)
	switch suffix {
	case "revisions", "latest":
		if suffix == "latest" {
			jsonResponse(w, revEntry(vs[0], r.Package != ""))
			return
		}
		entries := make([]revisionEntry, len(vs))
		for i, v := range vs {
			entries[i] = revEntry(v, r.Package != "")
		}
		jsonResponse(w, map[string]any{"revisions": entries})
		return
	case "files":
		if r.check() != nil {
			h.fail(w, req, index.ErrNotFound)
			return
		}
		files, err := h.deps.Index.ListFiles(req.Context(), vs[0].ID)
		if err != nil {
			h.fail(w, req, err)
			return
		}
		out := map[string]any{}
		for _, f := range files {
			out[f.Name] = map[string]any{}
		}
		jsonResponse(w, map[string]any{"files": out})
		return
	}
	file, ok := strings.CutPrefix(suffix, "files/")
	if !ok || r.check() != nil || !validFile(file, r.Package != "") {
		h.fail(w, req, index.ErrNotFound)
		return
	}
	h.download(w, req, repo, *pkg, vs[0], file)
}

func (h *handlers) search(w http.ResponseWriter, req *http.Request, repo index.Repo) {
	pkgs, err := h.deps.Index.ListPackages(req.Context(), repo.ID, "")
	if err != nil {
		h.fail(w, req, err)
		return
	}
	pattern := req.URL.Query().Get("q")
	if pattern == "" {
		pattern = "*"
	}
	ignorecase := !strings.EqualFold(req.URL.Query().Get("ignorecase"), "false")
	results := []string{}
	seen := map[string]bool{}
	for _, pkg := range pkgs {
		vs, err := h.deps.Index.ListVersions(req.Context(), pkg.ID)
		if err != nil {
			h.fail(w, req, err)
			return
		}
		for _, v := range vs {
			r, err := parseReference(pkg.Name, v.Version, v.Variant)
			if err != nil || r.Package != "" {
				continue
			}
			display := r.display()
			// filepath-style glob matching must allow '*' across Conan's '/' separators.
			candidate, glob := strings.ReplaceAll(display, "/", "\x01"), strings.ReplaceAll(pattern, "/", "\x01")
			if ignorecase {
				candidate, glob = strings.ToLower(candidate), strings.ToLower(glob)
			}
			matched, err := path.Match(glob, candidate)
			if err != nil {
				h.fail(w, req, format.ErrInvalid)
				return
			}
			if matched && !seen[display] {
				seen[display] = true
				results = append(results, display)
			}
		}
	}
	slices.Sort(results)
	jsonResponse(w, map[string]any{"results": results})
}

func (h *handlers) common(w http.ResponseWriter, req *http.Request, repo index.Repo, p string) bool {
	switch p {
	case "v1/ping", "v2/ping":
		w.Header().Set("X-Conan-Server-Capabilities", "revisions")
		w.WriteHeader(http.StatusOK)
		return true
	case "v2/users/authenticate":
		_, secret, basic := req.BasicAuth()
		// The server middleware has checked the credentials. Return the existing token,
		// retaining its scope, expiry and revocation semantics for subsequent Bearer use.
		if !basic || auth.PrincipalFrom(req.Context()).Kind == auth.KindAnonymous ||
			(!strings.HasPrefix(secret, auth.PATPrefix) && !strings.HasPrefix(secret, auth.DeployPrefix)) {
			h.fail(w, req, fmt.Errorf("%w: use a personal access or deploy token as the Conan password", format.ErrUnauthenticated))
			return true
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(secret)) //nolint:gosec // Authenticated token returned as text/plain, never HTML.
		return true
	case "v2/users/check_credentials":
		if auth.PrincipalFrom(req.Context()).Kind == auth.KindAnonymous {
			h.fail(w, req, format.ErrUnauthenticated)
			return true
		}
		w.WriteHeader(http.StatusOK)
		return true
	case "v2/conans/search":
		h.search(w, req, repo)
		return true
	}
	return false
}

func (h *handlers) put(w http.ResponseWriter, req *http.Request, repo index.Repo, r reference, suffix string) {
	file, ok := strings.CutPrefix(suffix, "files/")
	if !ok || r.check() != nil || !validFile(file, r.Package != "") {
		h.fail(w, req, format.ErrInvalid)
		return
	}
	h.upload(w, req, repo, r, file)
}
