package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/archive"
	"github.com/lajstrom/lajstrom/internal/index"
)

// blobAt is a layer read at offsets, for a zip (archive.WalkZip): each read is one ranged GET of
// the blob. A registry that answers a range with the whole blob (200, as one whose vendor fails
// ranges is asked) is read past the bytes before the range: slower, the same bytes.
type blobAt struct {
	ctx context.Context
	b   *browsed
	d   ocispec.Descriptor
}

// Range opens the n bytes of the layer at off as one stream.
func (a *blobAt) Range(off, n int64) (io.ReadCloser, error) {
	if n <= 0 {
		return io.NopCloser(eofReader{}), nil
	}
	blob, err := a.b.prov.OpenBlob(a.ctx, a.b.name, a.d.Digest, fmt.Sprintf("bytes=%d-%d", off, off+n-1), false)
	if err != nil {
		return nil, fmt.Errorf("api: the layer %s: %w", a.d.Digest, err)
	}
	switch blob.Status {
	case http.StatusPartialContent:
	case http.StatusOK:
		if _, err := io.CopyN(io.Discard, blob.Body, off); err != nil {
			_ = blob.Body.Close()
			return nil, fmt.Errorf("api: the layer %s before %d: %w", a.d.Digest, off, err)
		}
	default:
		if blob.Body != nil {
			_ = blob.Body.Close()
		}
		return io.NopCloser(eofReader{}), nil // 416: nothing there, which the reader sees as short
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(blob.Body, n), blob.Body}, nil
}

// ReadAt reads len(p) bytes of the layer at off, through Range.
func (a *blobAt) ReadAt(p []byte, off int64) (int, error) {
	rc, err := a.Range(off, int64(len(p)))
	if err != nil {
		return 0, err
	}
	defer func() { _ = rc.Close() }()
	n, err := io.ReadFull(rc, p)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = io.EOF
	}
	return n, err
}

type eofReader struct{}

func (eofReader) Read([]byte) (int, error) { return 0, io.EOF }

// walkZip reads the zip layer d of b by its central directory, with ranged reads of the blob:
// a listing reads its end and its directory only.
func (h *handler) walkZip(ctx context.Context, b *browsed, d ocispec.Descriptor, fn func(archive.Entry, io.Reader) error) error {
	return zipErr(d, archive.WalkZip(ctx, &blobAt{ctx: ctx, b: b, d: d}, d.Size, h.browse, fn))
}

// zipErr is the answer to an error of a pass over a zip layer: not a readable zip, or an entry
// whose data Lajstrom does not read (its compression, an encrypted entry), is 409.
func zipErr(d ocispec.Descriptor, err error) error {
	switch {
	case errors.Is(err, archive.ErrCorrupt):
		return &clientError{msg: fmt.Sprintf("the layer %s is not a readable zip: %v", d.Digest, err), err: index.ErrConflict}
	case errors.Is(err, archive.ErrUnsupported):
		return &clientError{msg: fmt.Sprintf("the layer %s: %v, which Lajstrom does not read", d.Digest, err), err: index.ErrConflict}
	}
	return err
}
