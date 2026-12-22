package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"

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
