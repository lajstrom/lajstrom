package api

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/archive"
	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
	"github.com/lajstrom/lajstrom/internal/policy"
	"github.com/lajstrom/lajstrom/internal/provider"
)

// LayerList is the answer of GET …/packages/{name}/versions/{version}/layers (docs/api.md, Browse
// a version; #1446, ADR 0039): the config and the layers of the variant's manifest.
type LayerList struct {
	Variant      string       `json:"variant"`
	Digest       string       `json:"digest"`
	MediaType    string       `json:"mediaType"`
	ArtifactType string       `json:"artifactType,omitempty"`
	Config       *LayerEntry  `json:"config,omitempty"`
	Layers       []LayerEntry `json:"layers,omitempty"`
	// Manifests are an image index's, asked for without ?platform=.
	Manifests []PlatformEntry `json:"manifests,omitempty"`
}

// PlatformEntry is a manifest of an image index, with the ?platform= that picks it.
type PlatformEntry struct {
	Digest    string `json:"digest"`
	MediaType string `json:"mediaType"`
	Size      int64  `json:"size"`
	Platform  string `json:"platform,omitempty"`
}

// LayerEntry is the config or a layer of a manifest. Index is the layer's place in the manifest,
// -1 for the config; Archive the kind Lajstrom reads it as, null for a blob served whole only.
type LayerEntry struct {
	Index     int     `json:"index"`
	Digest    string  `json:"digest"`
	MediaType string  `json:"mediaType"`
	Size      int64   `json:"size"`
	Title     string  `json:"title,omitempty"`
	Archive   *string `json:"archive"`
}

// browsed is the variant of a version a browsing route reads: its manifest, and where the
// registry holds its blobs.
type browsed struct {
	repo *index.Repo
	pkg  *index.Package
	v    index.Version
	prov provider.Provider
	name string // the OCI repository, as the provider names it
	m    ocispec.Manifest
	// index is an image index asked for without ?platform= (an oci repo): GET …/layers answers its
	// manifests, every other route 400.
	index *ocispec.Index
	// rr is the OCI repository; top and topRaw the manifest or index the request resolved to,
	// with its bytes as the registry holds them (GET …/archive).
	rr     provider.Repository
	top    ocispec.Descriptor
	topRaw []byte
}

// needManifest is 400 naming the platforms when b is an index without ?platform=.
func (b *browsed) needManifest() error {
	if b.index == nil {
		return nil
	}
	return invalid("platform: %s is an image index; name one of %s", b.v.Digest, strings.Join(platformsOf(*b.index), ", "))
}

// browseVersion returns the variant of the request's version (read on the repo, checked first;
// one variant, or the one ?variant= names), decided by the policy (checkBrowse), and its
// manifest read from the registry as GET …/manifest reads it.
func (h *handler) browseVersion(w http.ResponseWriter, r *http.Request) (*browsed, error) {
	if r.PathValue("format") == "oci" {
		return h.browseImage(w, r)
	}
	repo, pkg, rows, err := h.registryVariants(r, "browse a version of")
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		names := make([]string, len(rows))
		for i, v := range rows {
			names[i] = fmt.Sprintf("%q", v.Variant)
		}
		return nil, invalid("variant: the version has %d variants (%s); name one", len(rows), strings.Join(names, ", "))
	}
	v := rows[0]
	ctx := r.Context()
	if err := h.checkBrowse(w, r, policy.Subject{Repo: *repo, Name: pkg.Name, Version: v.Version, Variant: v.Variant, Digest: v.Digest,
		Published: v.CreatedAt}); err != nil {
		return nil, err
	}
	prov, name, err := h.registryOf(repo, pkg, v)
	if err != nil {
		return nil, err
	}
	rr, err := prov.Repository(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("api: repository %s: %w", name, err)
	}
	e, err := h.manifestOf(ctx, rr, repo, pkg, v)
	if err != nil {
		return nil, err
	}
	b := &browsed{repo: repo, pkg: pkg, v: v, prov: prov, name: name, rr: rr,
		top: ocispec.Descriptor{MediaType: e.MediaType, Digest: v.Digest, Size: e.Size}, topRaw: e.Manifest}
	if err := json.Unmarshal(e.Manifest, &b.m); err != nil {
		return nil, fmt.Errorf("api: the manifest %s: %w", v.Digest, err)
	}
	if !imageManifest(b.m.MediaType) {
		return nil, &clientError{msg: fmt.Sprintf("the manifest %s is %s: browsing reads image manifests", v.Digest, b.m.MediaType),
			err: format.ErrUnsupported}
	}
	return b, nil
}

// The media types of a Docker image manifest and manifest list, which an oci repo holds besides
// the OCI ones.
const (
	mediaTypeDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	mediaTypeDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
)

func imageManifest(mt string) bool {
	return mt == "" || mt == ocispec.MediaTypeImageManifest || mt == mediaTypeDockerManifest
}

func imageIndex(mt string) bool {
	return mt == ocispec.MediaTypeImageIndex || mt == mediaTypeDockerList
}

// browseImage is browseVersion in an oci repo (docs/api.md, Browse a version): {name} is the
// repository path below the repo, {version} a tag or a digest, resolved through the registry, and
// an image index takes ?platform=<os>/<arch>[/<variant>]. The policy decides on the path, the tag
// ("" for a digest) and the digest the reference resolved to, as a pull of /v2 does. An index
// without ?platform= is answered by GET …/layers with its manifests, and is 400 elsewhere.
func (h *handler) browseImage(w http.ResponseWriter, r *http.Request) (*browsed, error) {
	b, rr, err := h.imageRepository(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	path, ref := b.pkg.Name, r.PathValue("version")
	what := fmt.Sprintf("%s:%s in %s/%s", path, ref, b.repo.Format, b.repo.Name)
	desc, err := rr.Resolve(ctx, ref)
	if errors.Is(err, provider.ErrNotFound) {
		return nil, &clientError{msg: "the registry does not have " + what, err: err}
	} else if err != nil {
		return nil, fmt.Errorf("api: %s: %w", what, err)
	}
	tag := ref
	if _, err := digest.Parse(ref); err == nil {
		tag = ""
	}
	if err := h.checkBrowse(w, r, policy.Subject{Repo: *b.repo, Name: path, Version: tag, Digest: desc.Digest}); err != nil {
		return nil, err
	}
	raw, err := h.fetchManifest(ctx, rr, desc, what)
	if err != nil {
		return nil, err
	}
	b.v = index.Version{Version: ref, Digest: desc.Digest}
	b.rr, b.top, b.topRaw = rr, desc, raw
	if imageIndex(desc.MediaType) {
		if desc, raw, err = h.pickPlatform(r, rr, b, raw, what); err != nil || b.index != nil {
			return b, err
		}
		b.top, b.topRaw = desc, raw
	}
	if !imageManifest(desc.MediaType) {
		return nil, &clientError{msg: fmt.Sprintf("%s is %s: browsing reads image manifests", what, desc.MediaType), err: format.ErrUnsupported}
	}
	if err := json.Unmarshal(raw, &b.m); err != nil {
		return nil, fmt.Errorf("api: the manifest %s: %w", desc.Digest, err)
	}
	return b, nil
}

// imageRepository returns the browsing of an image of the request's oci repo, its repo and path
// set, and the OCI repository that holds it: read on the repo checked first, a group refused, a
// path with an empty, `.` or `..` component 400.
func (h *handler) imageRepository(r *http.Request) (*browsed, provider.Repository, error) {
	f, name := r.PathValue("format"), r.PathValue("repo")
	if err := h.allow(r, auth.ActionRead, f, name); err != nil {
		return nil, nil, err
	}
	if h.providers == nil {
		return nil, nil, &clientError{msg: "reading the registry is not enabled in this server", err: format.ErrUnsupported}
	}
	ctx := r.Context()
	repo, err := h.repos.Index.GetRepo(ctx, f, name)
	if err != nil {
		return nil, nil, repoError("browse an image of", f, name, err)
	}
	if repo.Kind == index.KindGroup {
		return nil, nil, &clientError{msg: fmt.Sprintf("%s/%s is a group: browse the image in its member", f, name), err: format.ErrUnsupported}
	}
	path := r.PathValue("name")
	for _, c := range strings.Split(path, "/") {
		if c == "" || c == "." || c == ".." {
			return nil, nil, invalid("name: %q is not a repository path", path)
		}
	}
	prov, ok := h.providers.Provider(repo.Registry)
	if !ok || prov == nil {
		return nil, nil, fmt.Errorf("api: repo %s/%s: registry %q is not configured", repo.Format, repo.Name, repo.Registry)
	}
	base := strings.Trim(repo.Prefix, "/")
	if base == "" {
		base = repo.Format + "/" + repo.Name
	}
	oname := base + "/" + path
	rr, err := prov.Repository(ctx, oname)
	if err != nil {
		return nil, nil, fmt.Errorf("api: repository %s: %w", oname, err)
	}
	return &browsed{repo: repo, pkg: &index.Package{Name: path}, prov: prov, name: oname}, rr, nil
}

// pickPlatform picks the manifest of the index raw that ?platform= names, and reads it; without
// ?platform= it keeps the index in b.index (GET …/layers answers its manifests).
func (h *handler) pickPlatform(r *http.Request, rr provider.Repository, b *browsed, raw []byte, what string) (ocispec.Descriptor, []byte, error) {
	var ix ocispec.Index
	if err := json.Unmarshal(raw, &ix); err != nil {
		return ocispec.Descriptor{}, nil, fmt.Errorf("api: the index %s: %w", b.v.Digest, err)
	}
	want := r.URL.Query().Get("platform")
	if want == "" {
		b.index = &ix
		return ocispec.Descriptor{}, nil, nil
	}
	m, ok := platformManifest(ix, want)
	if !ok {
		return ocispec.Descriptor{}, nil, &clientError{msg: fmt.Sprintf("the index %s has no manifest for %s (it has %s)", b.v.Digest, want,
			strings.Join(platformsOf(ix), ", ")), err: index.ErrNotFound}
	}
	raw, err := h.fetchManifest(r.Context(), rr, m, what+" for "+want)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	b.v.Variant, b.v.Digest = want, m.Digest
	return m, raw, nil
}

// fetchManifest reads the manifest desc from rr, at most h.maxManifest bytes, and checks its digest.
func (h *handler) fetchManifest(ctx context.Context, rr provider.Repository, desc ocispec.Descriptor, what string) ([]byte, error) {
	if desc.Size > h.maxManifest {
		return nil, fmt.Errorf("api: %s is %d bytes, more than %d", what, desc.Size, h.maxManifest)
	}
	rc, err := rr.Fetch(ctx, desc)
	if errors.Is(err, provider.ErrNotFound) {
		return nil, &clientError{msg: "the registry does not have " + what, err: err}
	} else if err != nil {
		return nil, fmt.Errorf("api: %s: %w", what, err)
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(io.LimitReader(rc, h.maxManifest+1))
	if err != nil {
		return nil, fmt.Errorf("api: %s: %w", what, err)
	}
	if digest.FromBytes(raw) != desc.Digest {
		return nil, fmt.Errorf("api: %s: the registry's bytes do not have the digest %s", what, desc.Digest)
	}
	return raw, nil
}

// platformOf is a manifest's platform as ?platform= names it: os/arch, then /variant when it has one.
func platformOf(p *ocispec.Platform) string {
	if p == nil {
		return ""
	}
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

func platformsOf(ix ocispec.Index) []string {
	out := make([]string, 0, len(ix.Manifests))
	for _, m := range ix.Manifests {
		if p := platformOf(m.Platform); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// platformManifest is the manifest of the index for want, os/arch[/variant]: os/arch alone takes
// the first manifest of that os and architecture, whatever its variant.
func platformManifest(ix ocispec.Index, want string) (ocispec.Descriptor, bool) {
	for _, m := range ix.Manifests {
		p := platformOf(m.Platform)
		if p == want || (m.Platform != nil && strings.Count(want, "/") == 1 && m.Platform.OS+"/"+m.Platform.Architecture == want) {
			return m, true
		}
	}
	return ocispec.Descriptor{}, false
}

// checkBrowse decides s with the server's policy (docs/spec/policy.md §6.7): a decision other
// than allow is the *policy.DeniedError, answered 403 after its audit row policy.refuse with the
// surface browse; but a caller with manage on the repo is answered, with Lajstrom-Verdict and the
// audit row browse.override, since triage reads inside what it quarantines.
func (h *handler) checkBrowse(w http.ResponseWriter, r *http.Request, s policy.Subject) error {
	ctx := r.Context()
	err := h.policy.Check(ctx, s)
	var denied *policy.DeniedError
	if !errors.As(err, &denied) {
		return err
	}
	if h.allow(r, auth.ActionManage, s.Repo.Format, s.Repo.Name) == nil {
		w.Header().Set("Lajstrom-Verdict", verdictHeader(denied.Verdict))
		h.policy.Overridden(ctx, denied, auth.PrincipalFrom(ctx), map[string]any{"route": r.Pattern,
			"layer": r.PathValue("digest"), "path": r.URL.Query().Get("path"), "entry": r.URL.Query().Get("entry")})
		return nil
	}
	h.policy.Refuse(ctx, policy.SurfaceBrowse, denied, auth.PrincipalFrom(ctx))
	return err
}

// verdictHeader is Lajstrom-Verdict of a verdict: its effect, its reason quoted (control
// characters dropped), and the end of a quarantine.
func verdictHeader(v policy.Verdict) string {
	reason := strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f {
			return -1
		}
		return c
	}, v.Reason)
	out := v.Effect + "; reason=" + strconv.Quote(reason)
	if v.Effect == policy.EffectQuarantine && !v.Lifts.IsZero() {
		out += "; until=" + v.Lifts.UTC().Format(time.RFC3339)
	}
	return out
}

// passLimit bounds the passes over layers (browse.passes): so many at once on the replica, one per
// principal. A request that would pass the bound is 429 with Retry-After.
type passLimit struct {
	mu  sync.Mutex
	max int
	n   int
	by  map[string]bool
}

// acquire takes a pass for principal, and what gives it back; false when none is free.
func (l *passLimit) acquire(principal string) (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n >= l.max || l.by[principal] {
		return nil, false
	}
	l.n++
	l.by[principal] = true
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.n--
		delete(l.by, principal)
	}, true
}

// pass takes a pass for the request's principal (passLimit); when none is free it answers 429
// UNAVAILABLE with Retry-After and returns false.
func (h *handler) pass(w http.ResponseWriter, r *http.Request) (func(), bool) {
	done, ok := h.passes.acquire(auth.PrincipalFrom(r.Context()).String())
	if ok {
		return done, true
	}
	w.Header().Set("Retry-After", "5")
	h.writeJSON(w, r, http.StatusTooManyRequests, envelope{Error: envelopeError{Code: codeUnavailable,
		Message: "more passes over layers than browse.passes allows at once: try again later"}})
	return nil, false
}

// listLayers answers GET …/versions/{version}/layers: read, the policy, then the manifest's
// config and layers.
func (h *handler) listLayers(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(w, r)
	if err != nil {
		return 0, nil, err
	}
	if b.index != nil {
		out := LayerList{Variant: b.v.Variant, Digest: b.v.Digest.String(), MediaType: b.index.MediaType, Manifests: []PlatformEntry{}}
		if out.MediaType == "" {
			out.MediaType = ocispec.MediaTypeImageIndex
		}
		for _, m := range b.index.Manifests {
			out.Manifests = append(out.Manifests, PlatformEntry{Digest: m.Digest.String(), MediaType: m.MediaType, Size: m.Size,
				Platform: platformOf(m.Platform)})
		}
		return http.StatusOK, out, nil
	}
	cfg := layerEntry(-1, b.m.Config, false)
	cfg.Archive = nil
	out := LayerList{Variant: b.v.Variant, Digest: b.v.Digest.String(), MediaType: b.m.MediaType, ArtifactType: b.m.ArtifactType,
		Config: &cfg, Layers: make([]LayerEntry, len(b.m.Layers))}
	if out.MediaType == "" {
		out.MediaType = ocispec.MediaTypeImageManifest
	}
	for i, l := range b.m.Layers {
		out.Layers[i] = layerEntry(i, l, h.encryption != nil && b.pkg != nil)
	}
	return http.StatusOK, out, nil
}

// layerEntry is the layer d at index i; an encrypted one has its kind when keys reads it.
func layerEntry(i int, d ocispec.Descriptor, keys bool) LayerEntry {
	e := LayerEntry{Index: i, Digest: d.Digest.String(), MediaType: d.MediaType, Size: d.Size, Title: d.Annotations[ocispec.AnnotationTitle]}
	if k := kindOf(d, nil); k != archive.KindNone && (keys || !encrypted(d)) {
		s := string(k)
		e.Archive = &s
	}
	return e
}

// kindOf is how the layer d is read as an archive: by its media type, then by the extension of
// its title (a raw file `x.tar.gz`, a maven artifact `x.jar`), then by its first bytes when the
// caller has them.
func kindOf(d ocispec.Descriptor, head []byte) archive.Kind {
	if k := archive.KindOf(d.MediaType, nil); k != archive.KindNone {
		return k
	}
	t := strings.ToLower(d.Annotations[ocispec.AnnotationTitle])
	switch {
	case strings.HasSuffix(t, ".tar.gz"), strings.HasSuffix(t, ".tgz"):
		return archive.KindTarGzip
	case strings.HasSuffix(t, ".tar.zst"), strings.HasSuffix(t, ".tzst"):
		return archive.KindTarZstd
	case strings.HasSuffix(t, ".tar"):
		return archive.KindTar
	}
	for _, ext := range zipExtensions {
		if strings.HasSuffix(t, ext) {
			return archive.KindZip
		}
	}
	return archive.KindOf(d.MediaType, head)
}

// zipExtensions are the extensions of a title that say a layer is a zip: a jar and its kin, a
// wheel, a NuGet package, a VS Code extension.
var zipExtensions = []string{".zip", ".jar", ".war", ".ear", ".aar", ".whl", ".nupkg", ".snupkg", ".vsix"}

// encrypted reports whether d is an encrypted layer (docs/spec/manifest-profile.md §11): its
// public options are in its annotations. Browsing reads it decrypted (layerKey).
func encrypted(d ocispec.Descriptor) bool {
	_, ok := d.Annotations[profile.AnnotationEncPubOpts]
	return ok
}

// layerOf returns the descriptor of the config or the layer of the manifest whose digest is the
// request's {digest}; one the manifest does not name is 404.
func (b *browsed) layerOf(r *http.Request) (ocispec.Descriptor, error) {
	if err := b.needManifest(); err != nil {
		return ocispec.Descriptor{}, err
	}
	d, err := digest.Parse(r.PathValue("digest"))
	if err != nil {
		return ocispec.Descriptor{}, invalid("digest: %v", err)
	}
	if b.m.Config.Digest == d {
		return b.m.Config, nil
	}
	for _, l := range b.m.Layers {
		if l.Digest == d {
			return l, nil
		}
	}
	return ocispec.Descriptor{}, &clientError{msg: fmt.Sprintf("the manifest %s has no layer %s", b.v.Digest, d), err: index.ErrNotFound}
}

// getLayer answers GET …/versions/{version}/layers/{digest}: the layer as a file of the version is
// served (format.ServeBlob, a 307 where blobRedirect allows it, decrypted in an encrypted repo), or
// with ?decompress=true the tar inside a tar+gzip or tar+zstd layer, streamed through Lajstrom.
func (h *handler) getLayer(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(w, r)
	if err != nil {
		return 0, nil, err
	}
	d, err := b.layerOf(r)
	if err != nil {
		return 0, nil, err
	}
	key, err := h.layerKey(r.Context(), b, d)
	if err != nil {
		return 0, nil, err
	}
	name := path.Base(d.Annotations[ocispec.AnnotationTitle])
	if r.URL.Query().Get("decompress") != "true" {
		opts := format.ServeBlobOptions{ContentType: "application/octet-stream", Redirect: format.BlobRedirect(*b.repo),
			Filename: safeFilename(name, d.Digest), Decrypt: key, Fail: func(w http.ResponseWriter, err error) { h.fail(w, r, err) }}
		if err := format.ServeBlob(w, r, b.prov, b.name, d.Digest, opts); err != nil {
			h.log.Warn("api: a layer's stream broke", "digest", d.Digest, "error", err)
		}
		return 0, nil, nil
	}
	done, ok := h.pass(w, r)
	if !ok {
		return 0, nil, nil
	}
	defer done()
	k := kindOf(d, nil)
	if k == archive.KindNone || k == archive.KindTar || k == archive.KindZip {
		return 0, nil, &clientError{msg: fmt.Sprintf("decompress: the layer %s is not a compressed tar", d.Digest), err: index.ErrConflict}
	}
	rc, err := h.openLayer(r.Context(), b, d, key, 0, -1)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = rc.Close() }()
	plain, done, err := archive.Decompress(rc, k)
	if err != nil {
		return 0, nil, &clientError{msg: fmt.Sprintf("the layer %s is not %s: %v", d.Digest, k, err), err: index.ErrConflict}
	}
	defer done()
	hdr := w.Header()
	hdr.Set("Content-Type", "application/x-tar")
	hdr.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeFilename(tarName(name), d.Digest)}))
	hdr.Set("Lajstrom-Layer", d.Digest.String())
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, plain); err != nil && r.Context().Err() == nil {
		// The status is out: the client gets a short body, which a tar reader notices.
		h.log.Warn("api: a layer's decompressed stream broke", "digest", d.Digest, "error", err)
	}
	return 0, nil, nil
}

// tarName is the name of a layer decompressed: its title without the compression's extension.
func tarName(name string) string {
	for _, ext := range []string{".gz", ".zst"} {
		if strings.HasSuffix(name, ext) {
			return strings.TrimSuffix(name, ext)
		}
	}
	if strings.HasSuffix(name, ".tgz") || strings.HasSuffix(name, ".tzst") {
		return name[:strings.LastIndex(name, ".")] + ".tar"
	}
	return name
}

// safeFilename is name for Content-Disposition: its base, without `/`, `\` and control
// characters (ADR 0039); the digest's hex when nothing is left.
func safeFilename(name string, d digest.Digest) string {
	clean := strings.Map(func(c rune) rune {
		if c == '/' || c == '\\' || c < 0x20 || c == 0x7f {
			return -1
		}
		return c
	}, name)
	if clean == "" || clean == "." || clean == ".." {
		return d.Encoded()
	}
	return clean
}

// EntryList is the answer of GET …/layers/{digest}/entries: a page of the layer's entries in the
// archive's order. Truncated names the browse limit the pass reached; the list then has no next.
type EntryList struct {
	Entries   []LayerFile `json:"entries"`
	Next      string      `json:"next,omitempty"`
	Truncated string      `json:"truncated,omitempty"`
}

// LayerFile is one entry of an archive layer, as the archive stores it (archive.Entry).
type LayerFile struct {
	Index      int       `json:"index"`
	Path       string    `json:"path"`
	Type       string    `json:"type"`
	Size       int64     `json:"size"`
	Mode       int64     `json:"mode"`
	MTime      time.Time `json:"mtime"`
	UID        int       `json:"uid"`
	GID        int       `json:"gid"`
	LinkTarget string    `json:"linkTarget,omitempty"`
	Whiteout   string    `json:"whiteout,omitempty"`
}

func layerFile(e archive.Entry) LayerFile {
	return LayerFile{Index: e.Index, Path: e.Path, Type: string(e.Type), Size: e.Size, Mode: e.Mode, MTime: e.MTime.UTC(), UID: e.UID,
		GID: e.GID, LinkTarget: e.LinkTarget, Whiteout: string(e.Whiteout)}
}

// walkLayer reads the layer d of b as an archive from its start (one pass, archive.Walk within
// h.browse), calling fn with each entry. A layer Lajstrom does not read as an archive, or that is
// not one of its kind, is 409; an encrypted one 501.
func (h *handler) walkLayer(ctx context.Context, b *browsed, d ocispec.Descriptor, fn func(archive.Entry, io.Reader) error) error {
	return h.walkLayerKind(ctx, b, d, nil, fn)
}

// walkLayerKind is walkLayer, telling kind (when not nil) the kind the layer is read as. An
// encrypted repo's layer is read decrypted (layerKey); one read to its end is authenticated.
func (h *handler) walkLayerKind(ctx context.Context, b *browsed, d ocispec.Descriptor, kind func(archive.Kind),
	fn func(archive.Entry, io.Reader) error) error {
	key, err := h.layerKey(ctx, b, d)
	if err != nil {
		return err
	}
	if kindOf(d, nil) == archive.KindZip {
		if kind != nil {
			kind(archive.KindZip)
		}
		return h.walkZip(ctx, b, d, key, fn)
	}
	rc, err := h.openLayer(ctx, b, d, key, 0, -1)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	br := bufio.NewReaderSize(rc, 64<<10)
	head, _ := br.Peek(512) // fewer bytes at the end of a short layer
	k := kindOf(d, head)
	if k == archive.KindZip { // a zip its first bytes tell: read at offsets, not as this stream
		_ = rc.Close()
		if kind != nil {
			kind(k)
		}
		return h.walkZip(ctx, b, d, key, fn)
	}
	if k == archive.KindNone {
		return &clientError{msg: fmt.Sprintf("the layer %s (%s) is not an archive Lajstrom reads", d.Digest, d.MediaType), err: index.ErrConflict}
	}
	if kind != nil {
		kind(k)
	}
	return h.walkTar(ctx, d, br, k, key, fn)
}

// walkTar walks the tar layer d of kind from br, keeping the checkpoints it meets; one of an
// encrypted repo (key not nil) read to its end is authenticated.
func (h *handler) walkTar(ctx context.Context, d ocispec.Descriptor, br *bufio.Reader, k archive.Kind, key *format.BlobKey,
	fn func(archive.Entry, io.Reader) error) error {
	stopped := false
	var met []archive.Checkpoint
	var onCheckpoint func(archive.Checkpoint)
	if k == archive.KindTarGzip || k == archive.KindTarZstd {
		onCheckpoint = func(c archive.Checkpoint) { met = append(met, c) }
	}
	err := archive.WalkCheckpoints(ctx, br, k, d.Size, h.browse, onCheckpoint, func(e archive.Entry, r io.Reader) error {
		err := fn(e, r)
		stopped = errors.Is(err, archive.ErrStop)
		return err
	})
	h.keepCheckpoints(d, met)
	if err == nil && key != nil && !stopped {
		// The archive's end is not the layer's: what is after it is read, so that the layer's
		// HMAC and digest are checked.
		if _, err = io.Copy(io.Discard, br); err != nil {
			return fmt.Errorf("api: the encrypted layer %s: %w", d.Digest, err)
		}
	}
	if errors.Is(err, archive.ErrCorrupt) {
		return &clientError{msg: fmt.Sprintf("the layer %s is not a readable %s: %v", d.Digest, k, err), err: index.ErrConflict}
	}
	return err
}

// listEntries answers GET …/layers/{digest}/entries: a page of the layer's entries, read in one
// pass from the start; a pass that reaches a browse limit answers what it read, truncated.
func (h *handler) listEntries(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(w, r)
	if err != nil {
		return 0, nil, err
	}
	done, ok := h.pass(w, r)
	if !ok {
		return 0, nil, nil
	}
	defer done()
	d, err := b.layerOf(r)
	if err != nil {
		return 0, nil, err
	}
	limit, after, err := page(r)
	if err != nil {
		return 0, nil, err
	}
	start := 0
	if after != "" {
		if start, err = strconv.Atoi(after); err != nil || start < 0 {
			return 0, nil, invalid("cursor: %q is not the next of a page of this list", r.URL.Query().Get("cursor"))
		}
	}
	entries, truncated, err := h.tocOf(r.Context(), b, d)
	if err != nil {
		return 0, nil, err
	}
	out := EntryList{Entries: []LayerFile{}, Truncated: truncated}
	for _, e := range entries[min(start, len(entries)):] {
		if len(out.Entries) == limit {
			out.Next = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(e.Index)))
			break
		}
		out.Entries = append(out.Entries, layerFile(e))
	}
	return http.StatusOK, out, nil
}

// getLayerFile answers GET …/layers/{digest}/file?path=|entry=: one entry's bytes as the layer
// holds it. ?path= names the last entry of that path, as extracting the layer leaves it; ?entry=
// one by its index. A hardlink serves its target, the last file of its path before it; a
// symlink, a directory or a device is 409; a pass that reaches a browse limit first is 422.
func (h *handler) getLayerFile(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(w, r)
	if err != nil {
		return 0, nil, err
	}
	done, ok := h.pass(w, r)
	if !ok {
		return 0, nil, nil
	}
	defer done()
	d, err := b.layerOf(r)
	if err != nil {
		return 0, nil, err
	}
	q := r.URL.Query()
	paths, byPath := q["path"]
	indexes, byIndex := q["entry"]
	if byPath == byIndex {
		return 0, nil, invalid("path: give ?path= or ?entry=, one of them")
	}
	want := -1
	if byIndex {
		if want, err = strconv.Atoi(indexes[0]); err != nil || want < 0 {
			return 0, nil, invalid("entry: %q is not an entry's index", indexes[0])
		}
	}
	found, err := h.findEntry(r, b, d, byPath, paths, want)
	if err != nil || found == nil {
		return h.browseFailed(w, r, d, err)
	}
	target := *found
	if target.Type == archive.TypeHardlink {
		to, err := h.hardlinkTarget(r, b, d, target)
		if err != nil {
			return h.browseFailed(w, r, d, err)
		}
		target = to
	}
	if target.Type != archive.TypeFile {
		msg := fmt.Sprintf("the entry %d of the layer %s is a %s", target.Index, d.Digest, target.Type)
		if target.LinkTarget != "" {
			msg += fmt.Sprintf(" to %q", target.LinkTarget)
		}
		return 0, nil, &clientError{msg: msg, err: index.ErrConflict}
	}
	if err := h.serveEntry(w, r, b, d, target, found.Index); err != nil {
		return h.browseFailed(w, r, d, err)
	}
	return 0, nil, nil
}

// findEntry is the entry a file request names: by path the last of that path, by index that one;
// 404 when the layer has none.
func (h *handler) findEntry(r *http.Request, b *browsed, d ocispec.Descriptor, byPath bool, paths []string, want int) (*archive.Entry, error) {
	entries, truncated, err := h.tocOf(r.Context(), b, d)
	if err != nil {
		return nil, err
	}
	var found *archive.Entry
	for i := range entries {
		if (!byPath && entries[i].Index == want) || (byPath && entries[i].Path == paths[0]) {
			found = &entries[i]
		}
	}
	if found == nil && truncated != "" {
		return nil, &archive.LimitError{Limit: truncated}
	}
	if found == nil {
		what := "the entry " + strconv.Itoa(want)
		if byPath {
			what = fmt.Sprintf("an entry %q", paths[0])
		}
		return nil, &clientError{msg: fmt.Sprintf("the layer %s has no %s", d.Digest, what), err: index.ErrNotFound}
	}
	return found, nil
}

// hardlinkTarget is the file a hardlink of the layer names: the last file of that path before it;
// 409 when there is none.
func (h *handler) hardlinkTarget(r *http.Request, b *browsed, d ocispec.Descriptor, link archive.Entry) (archive.Entry, error) {
	entries, _, err := h.tocOf(r.Context(), b, d)
	if err != nil {
		return archive.Entry{}, err
	}
	var to *archive.Entry
	name := archive.NameOf(link.LinkTarget)
	for i := range entries[:min(link.Index, len(entries))] {
		if e := &entries[i]; e.Type == archive.TypeFile && archive.NameOf(e.Path) == name {
			to = e
		}
	}
	if to == nil {
		return archive.Entry{}, &clientError{msg: fmt.Sprintf("the entry %d of the layer %s is a hardlink to %q, which no file before it is",
			link.Index, d.Digest, link.LinkTarget), err: index.ErrConflict}
	}
	return *to, nil
}

// serveEntry streams the bytes of the entry e, asked for as the entry asked (a hardlink's own
// index), as an attachment. Its first bytes are read before the status: data that cannot be read
// from the start (a zip entry's compression Lajstrom does not read) is an error, not a 200 cut
// short.
func (h *handler) serveEntry(w http.ResponseWriter, r *http.Request, b *browsed, d ocispec.Descriptor, e archive.Entry, asked int) error {
	send := func(x archive.Entry, raw io.Reader) error {
		data := bufio.NewReaderSize(raw, 32<<10)
		if _, err := data.Peek(1); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		hdr := w.Header()
		hdr.Set("Content-Type", "application/octet-stream")
		hdr.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeFilename(path.Base(x.Path), d.Digest)}))
		hdr.Set("Content-Length", strconv.FormatInt(x.Size, 10))
		hdr.Set("ETag", `"`+d.Digest.String()+"/"+strconv.Itoa(x.Index)+`"`)
		hdr.Set("Lajstrom-Layer", d.Digest.String())
		hdr.Set("Lajstrom-Entry", strconv.Itoa(asked))
		w.WriteHeader(http.StatusOK)
		if _, err := io.Copy(w, data); err != nil && r.Context().Err() == nil {
			h.log.Warn("api: an entry's stream broke", "digest", d.Digest, "entry", x.Index, "error", err)
		}
		return nil
	}
	if k := kindOf(d, nil); seekable(k, e) {
		return h.serveEntryAt(r.Context(), b, d, k, e, send)
	}
	return h.walkLayer(r.Context(), b, d, func(x archive.Entry, raw io.Reader) error {
		if x.Index != e.Index {
			return nil
		}
		if err := send(x, raw); err != nil {
			return err
		}
		return archive.ErrStop
	})
}

// browseFailed answers an error of a pass that looked for an entry: a browse limit is 422
// INVALID naming it, any other error as the API answers it.
func (h *handler) browseFailed(w http.ResponseWriter, r *http.Request, d ocispec.Descriptor, err error) (int, any, error) {
	if err == nil {
		return 0, nil, nil
	}
	var le *archive.LimitError
	if errors.As(err, &le) {
		h.writeJSON(w, r, http.StatusUnprocessableEntity, envelope{Error: envelopeError{Code: codeInvalid,
			Message: fmt.Sprintf("the layer %s reached browse.%s before the entry", d.Digest, le.Limit)}})
		return 0, nil, nil
	}
	return 0, nil, err
}

// TreeList is the answer of GET …/versions/{version}/tree: a page of the merged view, each path
// the image shows with the layer it comes from, by name. Truncated names the browse limit a pass
// over a layer reached: the view is then of what was read.
type TreeList struct {
	Entries   []TreeEntry `json:"entries"`
	Next      string      `json:"next,omitempty"`
	Truncated string      `json:"truncated,omitempty"`
}

// TreeEntry is a path of the merged view: its name as the image shows it, the layer it comes from,
// and its entry there.
type TreeEntry struct {
	Name  string `json:"name"`
	Layer int    `json:"layer"`
	LayerFile
}

// HiddenList is the answer of GET …/versions/{version}/hidden: a page of what the layers hold
// that the merged view does not show, by name and layer.
type HiddenList struct {
	Hidden    []HiddenEntry `json:"hidden"`
	Next      string        `json:"next,omitempty"`
	Truncated string        `json:"truncated,omitempty"`
}

// HiddenEntry is a path of a layer that the merged view hides: the layer that hides it and how
// (whiteout, opaque, replaced), and its entry in its layer (?entry= of …/layers/{digest}/file).
type HiddenEntry struct {
	Path     string `json:"path"`
	Layer    int    `json:"layer"`
	HiddenBy int    `json:"hiddenBy"`
	How      string `json:"how"`
	Entry    int    `json:"entry"`
	Type     string `json:"type"`
	Size     int64  `json:"size"`
}

// merged reads every layer of b once, in order, and merges them (archive.Merge). A layer Lajstrom
// does not read as an archive is 409; one whose pass reaches a browse limit is merged as far as
// it was read, and truncated names the first such limit. Layers indexed in the background start
// together, and the view is 202 until the last is done.
func (h *handler) merged(ctx context.Context, b *browsed) (tree []archive.Merged, hidden []archive.Hidden, truncated string, err error) {
	layers := make([][]archive.Entry, len(b.m.Layers))
	var building *buildingError
	for i, d := range b.m.Layers {
		entries, cut, err := h.tocOf(ctx, b, d)
		var be *buildingError
		if errors.As(err, &be) {
			if building == nil || be.retryAfter > building.retryAfter {
				building = be
			}
			continue
		}
		if err != nil {
			return nil, nil, "", err
		}
		layers[i] = entries
		if truncated == "" {
			truncated = cut
		}
	}
	if building != nil {
		return nil, nil, "", building
	}
	tree, hidden = archive.Merge(layers)
	return tree, hidden, truncated, nil
}

// listTree answers GET …/tree[?prefix=]: a page of the merged view, the names that start with
// ?prefix=, after the cursor's name.
func (h *handler) listTree(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(w, r)
	if err != nil {
		return 0, nil, err
	}
	done, ok := h.pass(w, r)
	if !ok {
		return 0, nil, nil
	}
	defer done()
	if err := b.needManifest(); err != nil {
		return 0, nil, err
	}
	limit, after, err := page(r)
	if err != nil {
		return 0, nil, err
	}
	tree, _, truncated, err := h.merged(r.Context(), b)
	if err != nil {
		return 0, nil, err
	}
	prefix := r.URL.Query().Get("prefix")
	out := TreeList{Entries: []TreeEntry{}, Truncated: truncated}
	for _, m := range tree {
		if m.Name <= after || !strings.HasPrefix(m.Name, prefix) {
			continue
		}
		if len(out.Entries) == limit {
			out.Next = base64.RawURLEncoding.EncodeToString([]byte(out.Entries[limit-1].Name))
			break
		}
		out.Entries = append(out.Entries, TreeEntry{Name: m.Name, Layer: m.Layer, LayerFile: layerFile(m.Entry)})
	}
	return http.StatusOK, out, nil
}

// listHidden answers GET …/hidden: a page of what the merged view hides, by name and layer.
func (h *handler) listHidden(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(w, r)
	if err != nil {
		return 0, nil, err
	}
	done, ok := h.pass(w, r)
	if !ok {
		return 0, nil, nil
	}
	defer done()
	if err := b.needManifest(); err != nil {
		return 0, nil, err
	}
	limit, after, err := page(r)
	if err != nil {
		return 0, nil, err
	}
	_, hidden, truncated, err := h.merged(r.Context(), b)
	if err != nil {
		return 0, nil, err
	}
	out := HiddenList{Hidden: []HiddenEntry{}, Truncated: truncated}
	for _, x := range hidden {
		key := x.Name + "\x00" + strconv.Itoa(x.Layer)
		if after != "" && (key == after || hiddenKeyLess(key, after)) {
			continue
		}
		if len(out.Hidden) == limit {
			last := out.Hidden[limit-1]
			out.Next = base64.RawURLEncoding.EncodeToString([]byte(last.Path + "\x00" + strconv.Itoa(last.Layer)))
			break
		}
		out.Hidden = append(out.Hidden, HiddenEntry{Path: x.Name, Layer: x.Layer, HiddenBy: x.HiddenBy, How: string(x.How),
			Entry: x.Entry.Index, Type: string(x.Entry.Type), Size: x.Entry.Size})
	}
	return http.StatusOK, out, nil
}

// hiddenKeyLess orders the cursors of the hidden list as archive.Merge orders it: by name, then
// by layer as a number.
func hiddenKeyLess(a, b string) bool {
	an, al, _ := strings.Cut(a, "\x00")
	bn, bl, _ := strings.Cut(b, "\x00")
	if an != bn {
		return an < bn
	}
	ai, _ := strconv.Atoi(al)
	bi, _ := strconv.Atoi(bl)
	return ai < bi
}

// getTreeFile answers GET …/tree/file?path=: the bytes of a path as the image shows it, from the
// layer that holds it there (Lajstrom-Layer); a hardlink serves its target in the merged view. A
// path the view does not show is 404 (…/hidden lists what the layers hide).
func (h *handler) getTreeFile(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(w, r)
	if err != nil {
		return 0, nil, err
	}
	done, ok := h.pass(w, r)
	if !ok {
		return 0, nil, nil
	}
	defer done()
	if err := b.needManifest(); err != nil {
		return 0, nil, err
	}
	p, ok := r.URL.Query()["path"]
	if !ok || p[0] == "" {
		return 0, nil, invalid("path: the path to read, as the image shows it")
	}
	tree, _, _, err := h.merged(r.Context(), b)
	if err != nil {
		return 0, nil, err
	}
	at := func(name string) (archive.Merged, bool) {
		i := sort.Search(len(tree), func(i int) bool { return tree[i].Name >= name })
		if i == len(tree) || tree[i].Name != name {
			return archive.Merged{}, false
		}
		return tree[i], true
	}
	m, ok := at(archive.NameOf(p[0]))
	if !ok {
		return 0, nil, &clientError{msg: fmt.Sprintf("the image %s does not show %q: …/hidden lists what its layers hide", b.v.Digest, p[0]),
			err: index.ErrNotFound}
	}
	asked := m.Entry.Index
	if m.Entry.Type == archive.TypeHardlink {
		to, ok := at(archive.NameOf(m.Entry.LinkTarget))
		if !ok {
			return 0, nil, &clientError{msg: fmt.Sprintf("%q is a hardlink to %q, which the image does not show", p[0], m.Entry.LinkTarget),
				err: index.ErrConflict}
		}
		m = to
	}
	if m.Entry.Type != archive.TypeFile {
		msg := fmt.Sprintf("%q is a %s in the image", p[0], m.Entry.Type)
		if m.Entry.LinkTarget != "" {
			msg += fmt.Sprintf(" to %q", m.Entry.LinkTarget)
		}
		return 0, nil, &clientError{msg: msg, err: index.ErrConflict}
	}
	d := b.m.Layers[m.Layer]
	if err := h.serveEntry(w, r, b, d, m.Entry, asked); err != nil {
		return h.browseFailed(w, r, d, err)
	}
	return 0, nil, nil
}

// encodeTOC writes the table of contents of a layer for layer_tocs: one JSON line per entry
// (archive.Entry, its offsets included), zstd-compressed.
func encodeTOC(entries []archive.Entry) ([]byte, error) {
	var b bytes.Buffer
	z, err := zstd.NewWriter(&b, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return nil, err
	}
	enc := json.NewEncoder(z)
	for _, e := range entries {
		if err := enc.Encode(e); err != nil {
			_ = z.Close()
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// decodeTOC reads a table of contents encodeTOC wrote.
func decodeTOC(b []byte) ([]archive.Entry, error) {
	z, err := zstd.NewReader(bytes.NewReader(b), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	var out []archive.Entry
	dec := json.NewDecoder(z)
	for {
		var e archive.Entry
		if err := dec.Decode(&e); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
}

// tocTouch is how stale used_at may grow before a read of a table of contents moves it: a write
// per layer per hour at most, not per request.
const tocTouch = time.Hour

// tocOf is the table of contents of the layer d of b: its row of layer_tocs, else built with one
// pass over the layer and stored (index-schema.md, layer_tocs). truncated is the browse limit the
// pass that built it reached. A row that does not decode is built again; a store that fails to
// keep it is logged, and the entries are answered all the same.
func (h *handler) tocOf(ctx context.Context, b *browsed, d ocispec.Descriptor) (entries []archive.Entry, truncated string, err error) {
	if encrypted(d) {
		return h.tocInMemory(ctx, b, d)
	}
	st := h.repos.Index
	t, err := st.GetLayerTOC(ctx, d.Digest)
	switch {
	case err == nil:
		if entries, err := decodeTOC(t.TOC); err == nil {
			if now := time.Now(); now.Sub(t.UsedAt) > tocTouch {
				if err := st.TouchLayerTOC(ctx, d.Digest, now); err != nil {
					h.log.Warn("api: a layer's table of contents not touched", "digest", d.Digest, "error", err)
				}
			}
			return entries, t.Truncated, nil
		}
		h.log.Warn("api: a layer's table of contents does not decode; building it again", "digest", d.Digest)
	case !errors.Is(err, index.ErrNotFound):
		return nil, "", err
	}
	if d.Size > h.syncSize {
		return nil, "", h.builds.start(d.Digest.String(), d.Size, func(ctx context.Context) error {
			_, _, err := h.buildTOC(ctx, b, d)
			return err
		})
	}
	return h.buildTOC(ctx, b, d)
}

// buildTOC reads the table of contents of the layer d of b in one pass and stores it in
// layer_tocs; a store that fails is logged, and the entries are answered all the same.
func (h *handler) buildTOC(ctx context.Context, b *browsed, d ocispec.Descriptor) (entries []archive.Entry, truncated string, err error) {
	st := h.repos.Index
	entries, kind, truncated, err := h.walkTOC(ctx, b, d)
	if err != nil {
		return nil, "", err
	}
	enc, err := encodeTOC(entries)
	if err == nil {
		err = st.PutLayerTOC(ctx, &index.LayerTOC{Digest: d.Digest, Kind: string(kind), Entries: len(entries), Truncated: truncated, TOC: enc})
	}
	if err != nil {
		h.log.Warn("api: a layer's table of contents not stored", "digest", d.Digest, "error", err)
	}
	return entries, truncated, nil
}

// tocInMemory is tocOf for a layer of an encrypted repo: its table of contents is kept in the
// replica's memory (browse.memory), never in layer_tocs, and built again after a restart or when
// the memory let it go.
func (h *handler) tocInMemory(ctx context.Context, b *browsed, d ocispec.Descriptor) (entries []archive.Entry, truncated string, err error) {
	key := tocKey(b.repo.ID, d)
	if toc, cut, ok := h.tocs.get(key); ok {
		if entries, err := decodeTOC(toc); err == nil {
			return entries, cut, nil
		}
	}
	build := func(ctx context.Context) ([]archive.Entry, string, error) {
		entries, _, truncated, err := h.walkTOC(ctx, b, d)
		if err != nil {
			return nil, "", err
		}
		if enc, err := encodeTOC(entries); err == nil {
			h.tocs.put(key, enc, truncated)
		}
		return entries, truncated, nil
	}
	if d.Size > h.syncSize {
		return nil, "", h.builds.start("memory/"+key, d.Size, func(ctx context.Context) error {
			_, _, err := build(ctx)
			return err
		})
	}
	return build(ctx)
}

// walkTOC reads the entries of the layer d of b in one pass: what it read, the kind it read the
// layer as, and the browse limit the pass reached.
func (h *handler) walkTOC(ctx context.Context, b *browsed, d ocispec.Descriptor) (entries []archive.Entry, kind archive.Kind, truncated string, err error) {
	err = h.walkLayerKind(ctx, b, d, func(k archive.Kind) { kind = k }, func(e archive.Entry, _ io.Reader) error {
		entries = append(entries, e)
		return nil
	})
	var le *archive.LimitError
	if errors.As(err, &le) {
		truncated, err = le.Limit, nil
	}
	return entries, kind, truncated, err
}

// getArchive answers GET …/versions/{version}/archive: the version whole as an OCI image layout in
// a tar (oci-layout, index.json, blobs/sha256/…), the blobs as the registry holds them, streamed:
// the variant's manifest, or in an oci repo the image index with every manifest of it (one with
// ?platform=), with their configs and layers. index.json names the top manifest with the version
// as org.opencontainers.image.ref.name. In an encrypted repo the manifest is the client's and its
// layers are decrypted (clientManifest), each checked to its end: the layout is what a client
// pulled.
func (h *handler) getArchive(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(w, r)
	if err != nil {
		return 0, nil, err
	}
	ctx := r.Context()
	blobs, manifests, err := h.archiveBlobs(ctx, b)
	if err != nil {
		return 0, nil, err
	}
	done, ok := h.pass(w, r)
	if !ok {
		return 0, nil, nil
	}
	defer done()
	top := manifests[0].desc
	top.Annotations = map[string]string{ocispec.AnnotationRefName: b.v.Version}
	layoutIndex, err := json.Marshal(ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{top}})
	if err != nil {
		return 0, nil, err
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/x-tar")
	hdr.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeFilename(
		strings.ReplaceAll(b.pkg.Name, "/", "_")+"-"+strings.ReplaceAll(b.v.Version, ":", "_")+".oci.tar", b.v.Digest)}))
	w.WriteHeader(http.StatusOK)
	tw := tar.NewWriter(w)
	put := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	err = put("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	if err == nil {
		err = put("index.json", layoutIndex)
	}
	for _, d := range manifests {
		if err == nil {
			err = put("blobs/"+d.desc.Digest.Algorithm().String()+"/"+d.desc.Digest.Encoded(), d.raw)
		}
	}
	for _, d := range blobs {
		if err == nil {
			err = h.archiveBlob(ctx, tw, b, d)
		}
	}
	if err == nil {
		err = tw.Close()
	}
	if err != nil && ctx.Err() == nil {
		// The status is out: the tar ends short, which a reader of it sees.
		h.log.Warn("api: an archive's stream broke", "digest", b.v.Digest, "error", err)
	}
	return 0, nil, nil
}

// rawManifest is a manifest of an archive with its bytes.
type rawManifest struct {
	desc ocispec.Descriptor
	raw  []byte
}

// archived is a blob of an archive: desc as the archive names it, stored the digest the registry
// holds it under, and key what decrypts it, in an encrypted repo.
type archived struct {
	desc   ocispec.Descriptor
	stored digest.Digest
	key    *format.BlobKey
}

// archiveBlobs lists what an archive of b holds: the manifests (the top one first, and an
// index's), and the configs and layers they name, each once, in order. An encrypted repo's
// manifest is the client's (clientManifest), its layers decrypted under their plaintext digests;
// an encrypted layer under an image index is 501.
func (h *handler) archiveBlobs(ctx context.Context, b *browsed) ([]archived, []rawManifest, error) {
	manifests := []rawManifest{{desc: b.top, raw: b.topRaw}}
	images := []ocispec.Manifest{b.m}
	var plain map[digest.Digest]archived
	if b.index == nil && slices.ContainsFunc(b.m.Layers, encrypted) {
		top, layers, err := h.clientManifest(ctx, b)
		if err != nil {
			return nil, nil, err
		}
		manifests[0], plain = top, layers
	}
	if b.index != nil {
		more, ims, err := h.indexManifests(ctx, b)
		if err != nil {
			return nil, nil, err
		}
		manifests, images = append(manifests, more...), ims
	}
	seen := map[digest.Digest]bool{}
	for _, m := range manifests {
		seen[m.desc.Digest] = true
	}
	var blobs []archived
	for _, im := range images {
		for _, d := range append([]ocispec.Descriptor{im.Config}, im.Layers...) {
			a, ok := plain[d.Digest]
			switch {
			case ok:
			case encrypted(d):
				return nil, nil, &clientError{msg: fmt.Sprintf("the layer %s is encrypted: an archive of an image index of an encrypted repo is not served",
					d.Digest), err: format.ErrUnsupported}
			default:
				a = archived{desc: d, stored: d.Digest}
			}
			if !seen[a.desc.Digest] && d.Digest != "" {
				seen[a.desc.Digest] = true
				blobs = append(blobs, a)
			}
		}
	}
	return blobs, manifests, nil
}

// indexManifests fetches the manifests of b's image index, each once: their bytes, and the image
// manifests among them, decoded.
func (h *handler) indexManifests(ctx context.Context, b *browsed) (manifests []rawManifest, images []ocispec.Manifest, err error) {
	fetched := map[digest.Digest]bool{}
	for _, m := range b.index.Manifests {
		if fetched[m.Digest] {
			continue
		}
		fetched[m.Digest] = true
		raw, err := h.fetchManifest(ctx, b.rr, m, fmt.Sprintf("the manifest %s of the index %s", m.Digest, b.top.Digest))
		if err != nil {
			return nil, nil, err
		}
		manifests = append(manifests, rawManifest{desc: m, raw: raw})
		if imageManifest(m.MediaType) {
			var im ocispec.Manifest
			if err := json.Unmarshal(raw, &im); err != nil {
				return nil, nil, fmt.Errorf("api: the manifest %s: %w", m.Digest, err)
			}
			images = append(images, im)
		}
	}
	return manifests, images, nil
}

// clientManifest is the manifest of an encrypted repo's version as the client pushed it
// (profile.DecryptManifest, as /v2 answers it): its encrypted layers' plaintext digests from their
// keys, its subject's from blob_map; checked against the manifest's row of blob_map when it has
// one. layers are its encrypted layers by their stored digest, named by their plaintext.
func (h *handler) clientManifest(ctx context.Context, b *browsed) (rawManifest, map[digest.Digest]archived, error) {
	layers := map[digest.Digest]archived{}
	for _, d := range b.m.Layers {
		if !encrypted(d) {
			continue
		}
		key, err := h.layerKey(ctx, b, d)
		if err != nil {
			return rawManifest{}, nil, err
		}
		layers[d.Digest] = archived{desc: ocispec.Descriptor{MediaType: strings.TrimSuffix(d.MediaType, profile.EncryptedSuffix),
			Digest: key.Private.Digest, Size: d.Size}, stored: d.Digest, key: key}
	}
	st := h.repos.Index
	var subjectPlain digest.Digest
	if _, subject, err := profile.EncryptedLayers(b.topRaw); err == nil && subject != "" {
		if row, err := st.GetBlobMap(ctx, b.repo.ID, b.pkg.NameOCI, subject); err == nil && row.Kind == index.BlobMapManifest {
			subjectPlain = row.Plain
		}
	}
	raw, err := profile.DecryptManifest(b.topRaw, func(d digest.Digest) (digest.Digest, bool) {
		a, ok := layers[d]
		return a.desc.Digest, ok
	}, subjectPlain)
	if err != nil {
		return rawManifest{}, nil, fmt.Errorf("api: the client's form of the manifest %s: %w", b.top.Digest, err)
	}
	desc := ocispec.Descriptor{MediaType: b.top.MediaType, Digest: digest.FromBytes(raw), Size: int64(len(raw))}
	row, err := st.GetBlobMap(ctx, b.repo.ID, b.pkg.NameOCI, b.top.Digest)
	switch {
	case err == nil && row.Kind == index.BlobMapManifest && row.Plain != desc.Digest:
		return rawManifest{}, nil, fmt.Errorf("api: the client's form of the manifest %s is %s, its row of blob_map says %s", b.top.Digest, desc.Digest, row.Plain)
	case err != nil && !errors.Is(err, index.ErrNotFound):
		return rawManifest{}, nil, err
	}
	return rawManifest{desc: desc, raw: raw}, layers, nil
}

// archiveBlob writes the blob a into the archive: as the registry holds it, or decrypted with its
// key, read to its end so that its HMAC and digest are checked; the empty JSON of an OCI 1.1
// config, which a registry need not hold, from its descriptor.
func (h *handler) archiveBlob(ctx context.Context, tw *tar.Writer, b *browsed, a archived) error {
	d := a.desc
	name := "blobs/" + d.Digest.Algorithm().String() + "/" + d.Digest.Encoded()
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: d.Size, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	rc, err := h.openLayer(ctx, b, ocispec.Descriptor{Digest: a.stored, Size: d.Size}, a.key, 0, -1)
	if errors.Is(err, provider.ErrNotFound) && d.Digest == ocispec.DescriptorEmptyJSON.Digest {
		_, err = tw.Write(ocispec.DescriptorEmptyJSON.Data)
		return err
	}
	if err != nil {
		return fmt.Errorf("the blob %s: %w", d.Digest, err)
	}
	defer func() { _ = rc.Close() }()
	n, err := io.Copy(tw, io.LimitReader(rc, d.Size))
	if err == nil && n != d.Size {
		err = fmt.Errorf("the blob %s: %d bytes, the manifest says %d", d.Digest, n, d.Size)
	}
	return err
}
