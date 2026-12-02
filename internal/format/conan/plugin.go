package conan

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// Name is the repository format and URL prefix.
const Name = "conan"
const fileType = "application/vnd.lajstrom.conan.file.v1"

// Plugin serves Conan 2 hosted repositories.
type Plugin struct{}

func init() { format.Register(Plugin{}) }

// Name returns the repository format.
func (Plugin) Name() string { return Name }

// ArtifactType returns the Conan OCI artifact type.
func (Plugin) ArtifactType() string { return profile.ArtifactType(Name) }

// EscapeName maps the Conan namespace to an OCI package path.
func (Plugin) EscapeName(name string) (string, error) { return packagePath(name) }

// RenderIndex leaves revision documents to the protocol routes.
func (Plugin) RenderIndex(context.Context, index.Repo, format.IndexScope, index.Reader) ([]format.Document, error) {
	return nil, fmt.Errorf("%w: Conan documents are served by their revision routes", format.ErrUnsupported)
}

// Build commits the files collected by a publication session. Session versions include the
// revision coordinates so concurrent binary and recipe uploads never share a session.
func (Plugin) Build(ctx context.Context, repo index.Repo, up format.Upload) (*format.Built, error) {
	v, variant, _ := strings.Cut(up.Params["version"], "#")
	r, err := parseReference(up.Params["name"], v, variant)
	if err != nil {
		return nil, err
	}
	files := slices.Clone(up.Files)
	slices.SortFunc(files, func(a, b format.UploadedFile) int { return strings.Compare(a.Name, b.Name) })
	layers := make([]profile.Layer, 0, len(files))
	blobs := []format.BlobSource{{Descriptor: profile.EmptyConfig, Open: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(ocispec.DescriptorEmptyJSON.Data)), nil
	}}}
	for _, f := range files {
		if !validFile(f.Name, r.Package != "") {
			return nil, fmt.Errorf("%w: unsupported Conan file %q", format.ErrInvalid, f.Name)
		}
		d := digest.NewDigestFromEncoded(digest.SHA256, f.Checksums["sha256"])
		if f.Size < 0 || d.Validate() != nil {
			return nil, fmt.Errorf("%w: Conan files must have session checksums", format.ErrInvalid)
		}
		layers = append(layers, profile.Layer{Title: f.Name, MediaType: fileType, Digest: d, Size: f.Size})
	}
	m, err := profile.Build(profile.Annotations{Format: Name, Repo: repo.Name, Name: r.name(), Version: r.Version,
		Variant: r.variant(), Created: time.Now().UTC().Truncate(time.Second), UploadedBy: up.Params["uploaded-by"]}, layers, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", format.ErrInvalid, err)
	}
	fetch := func(_ context.Context, d digest.Digest) (io.ReadCloser, error) {
		for _, f := range files {
			if f.Checksums["sha256"] == d.Encoded() && f.Open != nil {
				return f.Open()
			}
		}
		return nil, fmt.Errorf("%w: Conan file cannot be read back", format.ErrInvalid)
	}
	e, err := (Plugin{}).Validate(ctx, repo, m, fetch)
	if err != nil {
		return nil, err
	}
	p, err := packagePath(r.name())
	if err != nil {
		return nil, err
	}
	return &format.Built{Manifest: m, Blobs: blobs, Entry: *e, Tag: profile.Tag(r.Version, r.variant()), RepoPath: profile.RepositoryPath("", Name, repo.Name, p)}, nil
}

// Validate reconstructs all index coordinates from the manifest, including both revisions.
func (Plugin) Validate(ctx context.Context, _ index.Repo, m ocispec.Manifest, fetch format.BlobFetcher) (*format.Entry, error) {
	p, err := profile.Validate(m)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", format.ErrInvalid, err)
	}
	a := p.Annotations
	r, err := parseReference(a.Name, a.Version, a.Variant)
	if err != nil {
		return nil, err
	}
	if a.Format != Name || p.Metadata != nil || len(a.Attrs) != 0 {
		return nil, fmt.Errorf("%w: invalid Conan manifest annotations or metadata", format.ErrInvalid)
	}
	e := &format.Entry{Name: a.Name, Version: a.Version, Variant: a.Variant}
	seen := map[string]bool{}
	for _, f := range p.Files {
		if seen[f.Title] || !validFile(f.Title, r.Package != "") || f.MediaType != fileType || f.Digest.Algorithm() != digest.SHA256 {
			return nil, fmt.Errorf("%w: invalid Conan file layer %q", format.ErrInvalid, f.Title)
		}
		seen[f.Title] = true
		e.Files = append(e.Files, format.FileEntry{Name: f.Title, MediaType: f.MediaType, Digest: f.Digest, Size: f.Size})
	}
	if err := checkFiles(seen, r.Package != ""); err != nil {
		return nil, err
	}
	if err := validateContents(ctx, r, p.Files, fetch); err != nil {
		return nil, err
	}
	return e, nil
}

func checkFiles(seen map[string]bool, binary bool) error {
	invalid := fmt.Errorf("%w: incomplete or ambiguous Conan revision", format.ErrInvalid)
	if !seen["conanmanifest.txt"] {
		return invalid
	}
	if binary {
		if !seen["conaninfo.txt"] || (!seen["conan_package.tgz"] && !seen["conan_package.tar.zst"]) {
			return invalid
		}
	} else if !seen["conanfile.py"] {
		return invalid
	}
	for _, archive := range []string{"conan_package", "conan_export", "conan_sources"} {
		if seen[archive+".tgz"] && seen[archive+".tar.zst"] {
			return invalid
		}
	}
	return nil
}
