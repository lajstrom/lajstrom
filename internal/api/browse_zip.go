package api

import (
	"context"
	"errors"
	"fmt"
	"io"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/archive"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
)

// blobAt is a layer read at offsets, for a zip (archive.WalkZip): each read is one ranged GET of
// the blob, decrypted in an encrypted repo (openLayer).
type blobAt struct {
	open func(off, n int64) (io.ReadCloser, error)
}

// Range opens the n bytes of the layer at off as one stream.
func (a *blobAt) Range(off, n int64) (io.ReadCloser, error) { return a.open(off, n) }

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

// walkZip reads the zip layer d of b by its central directory, with ranged reads of the blob
// decrypted with key when it is not nil: a listing reads its end and its directory only.
func (h *handler) walkZip(ctx context.Context, b *browsed, d ocispec.Descriptor, key *format.BlobKey, fn func(archive.Entry, io.Reader) error) error {
	at := &blobAt{open: func(off, n int64) (io.ReadCloser, error) { return h.openLayer(ctx, b, d, key, off, n) }}
	return zipErr(d, archive.WalkZip(ctx, at, d.Size, h.browse, fn))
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
