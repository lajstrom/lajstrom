package api

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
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
	Config       LayerEntry   `json:"config"`
	Layers       []LayerEntry `json:"layers"`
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
}

// browseVersion returns the variant of the request's version (read on the repo, checked first;
// one variant, or the one ?variant= names), decided by the policy (checkBrowse), and its
// manifest read from the registry as GET …/manifest reads it.
func (h *handler) browseVersion(r *http.Request) (*browsed, error) {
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
	if err := h.checkBrowse(r, policy.Subject{Repo: *repo, Name: pkg.Name, Version: v.Version, Variant: v.Variant, Digest: v.Digest,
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
	b := &browsed{repo: repo, pkg: pkg, v: v, prov: prov, name: name}
	if err := json.Unmarshal(e.Manifest, &b.m); err != nil {
		return nil, fmt.Errorf("api: the manifest %s: %w", v.Digest, err)
	}
	if b.m.MediaType != "" && b.m.MediaType != ocispec.MediaTypeImageManifest {
		return nil, &clientError{msg: fmt.Sprintf("the manifest %s is %s: browsing reads image manifests", v.Digest, b.m.MediaType),
			err: format.ErrUnsupported}
	}
	return b, nil
}

// checkBrowse decides s with the server's policy (docs/spec/policy.md §6.7): a decision other
// than allow is the *policy.DeniedError, answered 403 after its audit row policy.refuse with the
// surface browse.
func (h *handler) checkBrowse(r *http.Request, s policy.Subject) error {
	ctx := r.Context()
	err := h.policy.Check(ctx, s)
	var denied *policy.DeniedError
	if errors.As(err, &denied) {
		h.policy.Refuse(ctx, policy.SurfaceBrowse, denied, auth.PrincipalFrom(ctx))
	}
	return err
}

// listLayers answers GET …/versions/{version}/layers: read, the policy, then the manifest's
// config and layers.
func (h *handler) listLayers(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(r)
	if err != nil {
		return 0, nil, err
	}
	out := LayerList{Variant: b.v.Variant, Digest: b.v.Digest.String(), MediaType: b.m.MediaType, ArtifactType: b.m.ArtifactType,
		Config: layerEntry(-1, b.m.Config), Layers: make([]LayerEntry, len(b.m.Layers))}
	if out.MediaType == "" {
		out.MediaType = ocispec.MediaTypeImageManifest
	}
	out.Config.Archive = nil
	for i, l := range b.m.Layers {
		out.Layers[i] = layerEntry(i, l)
	}
	return http.StatusOK, out, nil
}

func layerEntry(i int, d ocispec.Descriptor) LayerEntry {
	e := LayerEntry{Index: i, Digest: d.Digest.String(), MediaType: d.MediaType, Size: d.Size, Title: d.Annotations[ocispec.AnnotationTitle]}
	if k := kindOf(d, nil); k != archive.KindNone && !encrypted(d) {
		s := string(k)
		e.Archive = &s
	}
	return e
}

// kindOf is how the layer d is read as an archive: by its media type, then by the extension of
// its title (a raw file `x.tar.gz`), then by its first bytes when the caller has them.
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
	return archive.KindOf(d.MediaType, head)
}

// encrypted reports whether d is an encrypted layer (docs/spec/manifest-profile.md §11): its
// public options are in its annotations. Browsing reads plaintext only; an encrypted repo's layers
// come with a later step of #1446.
func encrypted(d ocispec.Descriptor) bool {
	_, ok := d.Annotations[profile.AnnotationEncPubOpts]
	return ok
}

// layerOf returns the descriptor of the config or the layer of the manifest whose digest is the
// request's {digest}; one the manifest does not name is 404.
func (b *browsed) layerOf(r *http.Request) (ocispec.Descriptor, error) {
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
// served (format.ServeBlob, a 307 where blobRedirect allows it), or with ?decompress=true the tar
// inside a tar+gzip or tar+zstd layer, streamed through Lajstrom.
func (h *handler) getLayer(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(r)
	if err != nil {
		return 0, nil, err
	}
	d, err := b.layerOf(r)
	if err != nil {
		return 0, nil, err
	}
	if encrypted(d) {
		return 0, nil, &clientError{msg: fmt.Sprintf("the layer %s is encrypted: browsing an encrypted repo is not served yet", d.Digest),
			err: format.ErrUnsupported}
	}
	name := path.Base(d.Annotations[ocispec.AnnotationTitle])
	if r.URL.Query().Get("decompress") != "true" {
		opts := format.ServeBlobOptions{ContentType: "application/octet-stream", Redirect: format.BlobRedirect(*b.repo),
			Filename: safeFilename(name, d.Digest), Fail: func(w http.ResponseWriter, err error) { h.fail(w, r, err) }}
		if err := format.ServeBlob(w, r, b.prov, b.name, d.Digest, opts); err != nil {
			h.log.Warn("api: a layer's stream broke", "digest", d.Digest, "error", err)
		}
		return 0, nil, nil
	}
	k := kindOf(d, nil)
	if k == archive.KindNone || k == archive.KindTar {
		return 0, nil, &clientError{msg: fmt.Sprintf("decompress: the layer %s is not a compressed tar", d.Digest), err: index.ErrConflict}
	}
	blob, err := b.prov.OpenBlob(r.Context(), b.name, d.Digest, "", false)
	if err != nil {
		return 0, nil, fmt.Errorf("api: the layer %s: %w", d.Digest, err)
	}
	defer func() { _ = blob.Body.Close() }()
	plain, done, err := archive.Decompress(blob.Body, k)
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
	if encrypted(d) {
		return &clientError{msg: fmt.Sprintf("the layer %s is encrypted: browsing an encrypted repo is not served yet", d.Digest),
			err: format.ErrUnsupported}
	}
	blob, err := b.prov.OpenBlob(ctx, b.name, d.Digest, "", false)
	if err != nil {
		return fmt.Errorf("api: the layer %s: %w", d.Digest, err)
	}
	defer func() { _ = blob.Body.Close() }()
	br := bufio.NewReaderSize(blob.Body, 64<<10)
	head, _ := br.Peek(512) // fewer bytes at the end of a short layer
	k := kindOf(d, head)
	if k == archive.KindNone {
		return &clientError{msg: fmt.Sprintf("the layer %s (%s) is not an archive Lajstrom reads", d.Digest, d.MediaType), err: index.ErrConflict}
	}
	err = archive.Walk(ctx, br, k, d.Size, h.browse, fn)
	if errors.Is(err, archive.ErrCorrupt) {
		return &clientError{msg: fmt.Sprintf("the layer %s is not a readable %s: %v", d.Digest, k, err), err: index.ErrConflict}
	}
	return err
}

// listEntries answers GET …/layers/{digest}/entries: a page of the layer's entries, read in one
// pass from the start; a pass that reaches a browse limit answers what it read, truncated.
func (h *handler) listEntries(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(r)
	if err != nil {
		return 0, nil, err
	}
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
	out := EntryList{Entries: []LayerFile{}}
	err = h.walkLayer(r.Context(), b, d, func(e archive.Entry, _ io.Reader) error {
		switch {
		case e.Index < start:
			return nil
		case len(out.Entries) == limit:
			out.Next = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(e.Index)))
			return archive.ErrStop
		}
		out.Entries = append(out.Entries, layerFile(e))
		return nil
	})
	var le *archive.LimitError
	if errors.As(err, &le) {
		out.Truncated, out.Next, err = le.Limit, "", nil
	}
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, out, nil
}

// getLayerFile answers GET …/layers/{digest}/file?path=|entry=: one entry's bytes as the layer
// holds it. ?path= names the last entry of that path, as extracting the layer leaves it; ?entry=
// one by its index. A hardlink serves its target, the last file of its path before it; a
// symlink, a directory or a device is 409; a pass that reaches a browse limit first is 422.
func (h *handler) getLayerFile(w http.ResponseWriter, r *http.Request) (int, any, error) {
	b, err := h.browseVersion(r)
	if err != nil {
		return 0, nil, err
	}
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
	var found *archive.Entry
	err := h.walkLayer(r.Context(), b, d, func(e archive.Entry, _ io.Reader) error {
		if (!byPath && e.Index == want) || (byPath && e.Path == paths[0]) {
			found = &e
			if !byPath {
				return archive.ErrStop
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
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
	var to *archive.Entry
	name := archive.NameOf(link.LinkTarget)
	err := h.walkLayer(r.Context(), b, d, func(e archive.Entry, _ io.Reader) error {
		if e.Index >= link.Index {
			return archive.ErrStop
		}
		if e.Type == archive.TypeFile && archive.NameOf(e.Path) == name {
			to = &e
		}
		return nil
	})
	if err != nil {
		return archive.Entry{}, err
	}
	if to == nil {
		return archive.Entry{}, &clientError{msg: fmt.Sprintf("the entry %d of the layer %s is a hardlink to %q, which no file before it is",
			link.Index, d.Digest, link.LinkTarget), err: index.ErrConflict}
	}
	return *to, nil
}

// serveEntry streams the bytes of the entry e, asked for as the entry asked (a hardlink's own
// index), as an attachment.
func (h *handler) serveEntry(w http.ResponseWriter, r *http.Request, b *browsed, d ocispec.Descriptor, e archive.Entry, asked int) error {
	return h.walkLayer(r.Context(), b, d, func(x archive.Entry, data io.Reader) error {
		if x.Index != e.Index {
			return nil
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
