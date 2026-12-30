package gomod

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/mod/module"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
)

// metadata is the metadata layer of a version: the text of its .mod, from which the index answers
// without a request to the registry. The go command reads the .mod of far more versions than it
// downloads.
type metadata struct {
	GoMod string `json:"goMod"`
}

// Inspect implements format.Streamer (ADR 0014). The directory of a zip is at its end, so Build
// reads the file back from the registry (format.ErrReadBack); the inspector refuses a body that
// does not begin as a zip, before it is stored.
func (Plugin) Inspect(index.Repo, format.StreamUpload) (format.Inspection, error) {
	return format.Inspection{Inspector: &zipStart{}}, nil
}

// zipSignature begins a zip with a file in it.
var zipSignature = []byte("PK\x03\x04")

// zipStart is the inspector of a module zip: it holds the first four bytes.
type zipStart struct{ head []byte }

// Write implements format.Inspector.
func (z *zipStart) Write(p []byte) (int, error) {
	if n := len(zipSignature) - len(z.head); n > 0 {
		z.head = append(z.head, p[:min(n, len(p))]...)
		if !bytes.HasPrefix(zipSignature, z.head) {
			return 0, errNoZip
		}
	}
	return len(p), nil
}

// Close implements format.Inspector.
func (z *zipStart) Close() error {
	if len(z.head) < len(zipSignature) {
		return errNoZip
	}
	return nil
}

var errNoZip = fmt.Errorf("%w: the body is not a zip with a file in it", format.ErrInvalid)

// Build makes the manifest of one published module zip, which streamed into the registry
// (Inspect): the module path is in.Params[ParamName], the version in.Params[ParamVersion]. The
// first call asks for the file back (format.ErrReadBack), the second reads it with readZip. The
// manifest has the file layer titled <version>.zip and the metadata layer with the go.mod: the
// zip's, else noGoMod's, which of a zip that a proxy fetched must be the upstream's .mod
// (in.Params[paramUpstreamMod]). The tag is profile.Tag(version, ""); created is now, in whole seconds.
// Errors wrap format.ErrInvalid, but format.ErrReadBack and a failure to read the file.
func (Plugin) Build(ctx context.Context, repo index.Repo, in format.Upload) (*format.Built, error) {
	if len(in.Files) != 1 {
		return nil, fmt.Errorf("%w: a go publish is one zip, got %d files", format.ErrInvalid, len(in.Files))
	}
	m := module.Version{Path: in.Params[ParamName], Version: in.Params[ParamVersion]}
	if err := CheckVersion(m.Path, m.Version); err != nil {
		return nil, err
	}
	f := in.Files[0]
	sum := digest.NewDigestFromEncoded(digest.SHA256, f.Checksums["sha256"])
	if _, ok := f.Inspector.(*zipStart); !ok || sum.Validate() != nil || f.Size < 0 {
		return nil, fmt.Errorf("go: the zip of %s did not stream through the inspector of the plugin: %w", m, format.ErrUnsupported)
	}
	if f.Open == nil {
		return nil, fmt.Errorf("go: the directory of the zip of %s is at its end: %w", m, format.ErrReadBack)
	}
	goMod, err := goModOf(ctx, f, m, in.Origin == nil)
	if err != nil {
		return nil, err
	}
	if err := checkUpstreamMod(m, goMod, in.Params[paramUpstreamMod]); err != nil {
		return nil, err
	}
	md, err := json.Marshal(metadata{GoMod: string(goMod)})
	if err != nil {
		return nil, fmt.Errorf("go: the metadata of %s: %w", m, err)
	}
	layer := profile.Layer{MediaType: profile.MediaTypeGoModule, Digest: sum, Size: f.Size, Title: zipName(m.Version)}
	man, err := profile.Build(profile.Annotations{
		Format: Name, Repo: repo.Name, Name: m.Path, Version: m.Version,
		Created: time.Now().UTC().Truncate(time.Second), UploadedBy: in.Params[ParamUploadedBy],
	}, []profile.Layer{layer}, &profile.Layer{Digest: digest.FromBytes(md), Size: int64(len(md))})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", format.ErrInvalid, err)
	}
	return &format.Built{
		Manifest: man,
		Blobs:    []format.BlobSource{bytesBlob(profile.EmptyConfig, ocispec.DescriptorEmptyJSON.Data), bytesBlob(man.Layers[1], md)},
		Entry: format.Entry{Name: m.Path, Version: m.Version, Metadata: md,
			Files: []format.FileEntry{{Name: layer.Title, MediaType: layer.MediaType, Digest: sum, Size: f.Size}}},
		Tag:      profile.Tag(m.Version, ""),
		RepoPath: profile.RepositoryPath("", Name, repo.Name, packagePath(m.Path)),
	}, nil
}

// goModOf reads the zip f of the module m back and returns its .mod. With publish set, the zip is
// one that a client makes now, and one with entries for directories is refused: they count in the
// hash that go.sum has of the zip, so that it is another than that of the module's files, and go
// mod verify fails.
func goModOf(ctx context.Context, f format.UploadedFile, m module.Version, publish bool) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("go: read the zip of %s back: %w", m, err)
	}
	defer func() { _ = rc.Close() }()
	at, ok := rc.(io.ReaderAt)
	if !ok {
		return nil, fmt.Errorf("go: the zip of %s, read back, has no ReadAt", m)
	}
	z, err := readZip(ctx, at, f.Size, m)
	if err != nil {
		return nil, err
	}
	if publish && z.dir != "" {
		return nil, fmt.Errorf("%w: the zip of %s has an entry for the directory %s, and go mod verify fails on such a zip; "+
			"zip -d <the zip> '*/' takes those entries out", format.ErrInvalid, m, z.dir)
	}
	return modFile(z.goMod, m)
}

// modFile returns the .mod of a published module from inZip, the go.mod of its zip, nil for none.
func modFile(inZip []byte, m module.Version) ([]byte, error) {
	if inZip == nil {
		return noGoMod(m.Path), nil
	}
	if !utf8.Valid(inZip) {
		return nil, fmt.Errorf("%w: the go.mod of %s is not UTF-8", format.ErrInvalid, m)
	}
	return inZip, checkGoMod(inZip)
}

// Validate checks a go manifest beyond the profile (docs/spec/manifest-profile.md, go): the name
// is a module path and the version a canonical version of it; no variant and no lajstrom.go.*
// annotation; one file layer of sha256, titled <version>.zip, that readZip takes; and a metadata
// layer whose goMod is the zip's. It reads the directory of the zip and its go.mod. Errors wrap
// format.ErrInvalid, but a failure to read a blob.
func (Plugin) Validate(ctx context.Context, _ index.Repo, man ocispec.Manifest, fetch format.BlobFetcher) (*format.Entry, error) {
	parsed, err := profile.Validate(man)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", format.ErrInvalid, err)
	}
	if len(parsed.Files) != 1 || parsed.Metadata == nil {
		return nil, fmt.Errorf("%w: a go manifest has one file layer, the zip, and a metadata layer", format.ErrInvalid)
	}
	a, f := parsed.Annotations, parsed.Files[0]
	m := module.Version{Path: a.Name, Version: a.Version}
	switch err := CheckVersion(m.Path, m.Version); {
	case err != nil:
		return nil, err
	case a.Variant != "":
		return nil, fmt.Errorf("%w: %s is %q; a Go module has no variant", format.ErrInvalid, profile.AnnotationVariant, a.Variant)
	case f.Digest.Algorithm() != digest.SHA256:
		return nil, fmt.Errorf("%w: the digest %s of the zip is not sha256", format.ErrInvalid, f.Digest)
	case f.Title != zipName(m.Version):
		return nil, fmt.Errorf("%w: the zip of %s is titled %q, want %q", format.ErrInvalid, m, f.Title, zipName(m.Version))
	}
	md, err := readMetadata(ctx, *parsed.Metadata, fetch)
	if err != nil {
		return nil, fmt.Errorf("the metadata of %s: %w", m, err)
	}
	want, err := fetchedGoMod(ctx, f, m, fetch)
	if err != nil {
		return nil, err
	}
	if md.doc.GoMod != string(want) {
		return nil, fmt.Errorf("%w: the goMod of the metadata layer of %s is not the go.mod of its zip", format.ErrInvalid, m)
	}
	return &format.Entry{Name: m.Path, Version: m.Version, Attrs: a.Attrs, Metadata: md.raw,
		Files: []format.FileEntry{{Name: f.Title, MediaType: f.MediaType, Digest: f.Digest, Size: f.Size, Attrs: f.Annotations}}}, nil
}

// fetchedGoMod returns the .mod of the zip f of the module m, read through fetch.
func fetchedGoMod(ctx context.Context, f profile.Layer, m module.Version, fetch format.BlobFetcher) ([]byte, error) {
	rc, err := fetchBlob(ctx, f, fetch)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	at, ok := rc.(io.ReaderAt)
	if !ok {
		return nil, fmt.Errorf("go: the blob %s of the zip of %s has no ReadAt", f.Digest, m)
	}
	z, err := readZip(ctx, at, f.Size, m)
	if err != nil {
		return nil, err
	}
	return modFile(z.goMod, m)
}

// readMeta is a metadata layer: its bytes and what they say.
type readMeta struct {
	raw json.RawMessage
	doc metadata
}

// readMetadata reads the metadata layer l through fetch. A layer larger than the JSON of a go.mod
// of maxGoMod bytes can be is refused before it is read.
func readMetadata(ctx context.Context, l profile.Layer, fetch format.BlobFetcher) (readMeta, error) {
	const largest = 6*maxGoMod + 64 // \u00XX is the longest form of a byte in a JSON string
	var out readMeta
	if l.Size > largest {
		return out, fmt.Errorf("%w: %d bytes, at most %d", format.ErrInvalid, l.Size, largest)
	}
	rc, err := fetchBlob(ctx, l, fetch)
	if err != nil {
		return out, err
	}
	defer func() { _ = rc.Close() }()
	if out.raw, err = io.ReadAll(io.LimitReader(rc, largest)); err != nil {
		return out, fmt.Errorf("read the blob %s: %w", l.Digest, err)
	}
	if err := json.Unmarshal(out.raw, &out.doc); err != nil {
		return out, fmt.Errorf("%w: not JSON: %w", format.ErrInvalid, err)
	}
	return out, nil
}

// fetchBlob opens the blob of the layer l.
func fetchBlob(ctx context.Context, l profile.Layer, fetch format.BlobFetcher) (io.ReadCloser, error) {
	if fetch == nil {
		return nil, errors.New("go: no blob fetcher")
	}
	rc, err := fetch(ctx, l.Digest)
	if err != nil {
		return nil, fmt.Errorf("go: fetch the blob %s: %w", l.Digest, err)
	}
	return rc, nil
}

// bytesBlob is a blob source over bytes held in memory.
func bytesBlob(desc ocispec.Descriptor, b []byte) format.BlobSource {
	return format.BlobSource{Descriptor: desc, Open: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(b)), nil
	}}
}
