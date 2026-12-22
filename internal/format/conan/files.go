package conan

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/blobcrypt"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/provider"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func (h *handlers) provider(repo index.Repo) (provider.Provider, error) {
	if h.deps.Providers != nil {
		if p, ok := h.deps.Providers.Provider(repo.Registry); ok {
			return p, nil
		}
	}
	return nil, fmt.Errorf("conan: registry %q unavailable", repo.Registry)
}
func ociName(repo index.Repo, pkg index.Package, v index.Version) string {
	base := strings.Trim(repo.Prefix, "/")
	if base == "" {
		base = Name + "/" + repo.Name
	}
	return base + "/" + index.ManifestPath(pkg, v)
}
func (h *handlers) download(w http.ResponseWriter, req *http.Request, repo index.Repo, pkg index.Package, v index.Version, filename string) {
	files, err := h.deps.Index.ListFiles(req.Context(), v.ID)
	if err != nil {
		h.fail(w, req, err)
		return
	}
	for _, f := range files {
		if f.Name != filename {
			continue
		}
		p, err := h.provider(repo)
		if err != nil {
			h.fail(w, req, err)
			return
		}
		key, err := format.Decryption(req.Context(), h.deps, repo, index.ManifestPath(pkg, v), f)
		if err != nil {
			h.fail(w, req, err)
			return
		}
		// The policy decides the download of a version's file first (docs/spec/policy.md §6.2).
		err = format.ServeBlob(w, req, p, ociName(repo, pkg, v), f.Digest, format.ServeBlobOptions{
			Subject:     format.VersionSubject(repo, pkg, v),
			Decrypt:     key,
			ContentType: "application/octet-stream", LastModified: v.CreatedAt, ManifestDigest: v.Digest,
			Redirect: format.BlobRedirect(repo), Fail: func(w http.ResponseWriter, err error) { h.fail(w, req, err) },
		})
		if err != nil {
			h.deps.Log.WarnContext(req.Context(), "conan download interrupted", "error", err)
		}
		return
	}
	h.fail(w, req, index.ErrNotFound)
}

// Package searches include the build settings Conan uses to select a compatible binary.
func (h *handlers) searchPackages(w http.ResponseWriter, req *http.Request, repo index.Repo, pkg index.Package, ref reference, vs []index.Version) {
	if ref.Revision == "" {
		for i := len(vs) - 1; i >= 0; i-- {
			if !strings.Contains(vs[i].Variant, "/") {
				ref.Revision = vs[i].Variant
				break
			}
		}
	}
	out := map[string]any{}
	for _, v := range vs {
		r, err := parseReference(pkg.Name, v.Version, v.Variant)
		if err != nil || r.Package == "" || r.Revision != ref.Revision {
			continue
		}
		if strings.EqualFold(req.URL.Query().Get("list_only"), "true") {
			out[r.Package] = map[string]any{}
			continue
		}
		info, err := h.packageInfo(req, repo, pkg, v)
		if err != nil {
			h.fail(w, req, err)
			return
		}
		out[r.Package] = info
	}
	jsonResponse(w, out)
}

func (h *handlers) packageInfo(req *http.Request, repo index.Repo, pkg index.Package, v index.Version) (map[string]any, error) {
	files, err := h.deps.Index.ListFiles(req.Context(), v.ID)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.Name != "conaninfo.txt" {
			continue
		}
		if f.Size > 1<<20 {
			return nil, fmt.Errorf("%w: conaninfo.txt exceeds 1 MiB", format.ErrInvalid)
		}
		p, err := h.provider(repo)
		if err != nil {
			return nil, err
		}
		rr, err := p.Repository(req.Context(), ociName(repo, pkg, v))
		if err != nil {
			return nil, err
		}
		rc, err := rr.Fetch(req.Context(), ocispec.Descriptor{MediaType: f.MediaType, Digest: f.Digest, Size: f.Size})
		if err != nil {
			return nil, err
		}
		key, err := format.Decryption(req.Context(), h.deps, repo, index.ManifestPath(pkg, v), f)
		if err != nil {
			_ = rc.Close()
			return nil, err
		}
		var reader io.Reader = rc
		if key != nil {
			reader, err = blobcrypt.Open(rc, key.Private, key.HMAC)
			if err != nil {
				_ = rc.Close()
				return nil, err
			}
		}
		b, err := io.ReadAll(io.LimitReader(reader, (1<<20)+1))
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		if len(b) > 1<<20 {
			return nil, format.ErrInvalid
		}
		return parseInfo(string(b)), nil
	}
	return nil, index.ErrNotFound
}
func parseInfo(text string) map[string]any {
	settings, options := map[string]string{}, map[string]string{}
	requires := []string{}
	section := ""
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			continue
		}
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		switch section {
		case "settings":
			if ok {
				settings[key] = value
			}
		case "options":
			if ok {
				options[key] = value
			}
		case "requires":
			requires = append(requires, line)
		}
	}
	return map[string]any{"settings": settings, "options": options, "requires": requires}
}

func (h *handlers) remove(w http.ResponseWriter, req *http.Request, repo index.Repo, r reference, suffix string) {
	if suffix != "" && suffix != "packages" {
		h.fail(w, req, index.ErrNotFound)
		return
	}
	pkg, vs, err := h.versions(req, repo, r)
	if err != nil {
		h.fail(w, req, err)
		return
	}
	if h.deps.Ingest == nil {
		h.fail(w, req, fmt.Errorf("conan: publisher unavailable"))
		return
	}
	deleted := false
	for _, v := range vs {
		if suffix == "packages" && !strings.Contains(v.Variant, "/") {
			continue
		}
		_, err := h.deps.Ingest.Delete(req.Context(), repo, format.Deletion{Path: index.ManifestPath(*pkg, v), Reference: v.Digest.String()}, auth.PrincipalFrom(req.Context()))
		if err != nil {
			h.fail(w, req, err)
			return
		}
		deleted = true
	}
	if !deleted {
		h.fail(w, req, index.ErrNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}
