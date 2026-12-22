// Package archive reads the entries of an archive layer as a stream, within limits (ADR 0039,
// #1446): what each layer of a version holds, as the layer holds it. It is pure: it reads what it
// is given and keeps nothing.
package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Kind is how a layer is read as an archive.
type Kind string

// The kinds of archive layers (api.md, Browse a version). KindNone is a layer served whole only.
const (
	KindNone    Kind = ""
	KindTar     Kind = "tar"
	KindTarGzip Kind = "tar+gzip"
	KindTarZstd Kind = "tar+zstd"
	// KindZip is read from its central directory, at offsets (WalkZip), not as a stream.
	KindZip Kind = "zip"
)

// KindOf says how a layer of mediaType is read, from its media type, else from its first bytes:
// the gzip and zstd magic numbers, a tar header's "ustar" at offset 257, a zip's first local
// header or its end record (an empty zip). The `+encrypted` of an encrypted layer's type is the
// cipher's, not the plaintext's, and is ignored.
func KindOf(mediaType string, head []byte) Kind {
	mt := strings.TrimSuffix(mediaType, "+encrypted")
	switch {
	case strings.HasSuffix(mt, "tar+gzip"), strings.HasSuffix(mt, ".tar.gzip"):
		return KindTarGzip
	case strings.HasSuffix(mt, "tar+zstd"):
		return KindTarZstd
	case strings.HasSuffix(mt, ".tar"), strings.HasSuffix(mt, "+tar"), mt == "application/x-tar":
		return KindTar
	case strings.HasSuffix(mt, "+zip"), strings.HasSuffix(mt, ".zip"), mt == "application/zip", mt == "application/java-archive":
		return KindZip
	}
	switch {
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		return KindTarGzip
	case bytes.HasPrefix(head, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return KindTarZstd
	case len(head) >= 262 && string(head[257:262]) == "ustar":
		return KindTar
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		return KindZip
	}
	return KindNone
}

// Type is an entry's type.
type Type string

// The types of entries; TypeOther is any tar type besides these.
const (
	TypeFile     Type = "file"
	TypeDir      Type = "dir"
	TypeSymlink  Type = "symlink"
	TypeHardlink Type = "hardlink"
	TypeChar     Type = "char"
	TypeBlock    Type = "block"
	TypeFifo     Type = "fifo"
	TypeOther    Type = "other"
)

// Whiteout says what an entry deletes in the layers below it, as the OCI image-spec defines it.
type Whiteout string

// The whiteouts: WhiteoutFile is `.wh.<name>`, which deletes <name>; WhiteoutOpaque is
// `.wh..wh..opq`, which hides everything the layers below have in its directory.
const (
	WhiteoutNone   Whiteout = ""
	WhiteoutFile   Whiteout = "file"
	WhiteoutOpaque Whiteout = "opaque"
)

// Entry is one entry of an archive, as the archive stores it.
type Entry struct {
	// Index counts the entries from 0, in the archive's order.
	Index int
	// Path is the name as stored: never cleaned, so `../`, a leading `/` and a second entry of
	// one name stay as they are.
	Path       string
	Type       Type
	Size       int64
	Mode       int64
	MTime      time.Time
	UID, GID   int
	LinkTarget string
	Whiteout   Whiteout
	// Offset is where the entry's data starts in the uncompressed stream; in a zip, which is not
	// compressed as a whole, where its local header is in the layer.
	Offset int64
	// Sparse marks a tar entry stored sparse (GNU): its bytes in the stream are not its data, which
	// only a walk gives.
	Sparse bool `json:",omitempty"`
}

// Limits bound one pass over a layer (configuration.md, browse). A field of 0 takes its default.
type Limits struct {
	// MaxUnpacked is the most the pass decompresses.
	MaxUnpacked int64
	// MaxRatio bounds the decompressed size to this multiple of the layer's size.
	MaxRatio int64
	// MaxEntries is the most entries the pass reads.
	MaxEntries int
	// MaxHeader is the largest headers of one entry, its PAX and GNU long-name records included.
	MaxHeader int64
}

// DefaultLimits are the defaults of configuration.md, browse.
func DefaultLimits() Limits {
	return Limits{MaxUnpacked: 32 << 30, MaxRatio: 200, MaxEntries: 1_000_000, MaxHeader: 1 << 20}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxUnpacked <= 0 {
		l.MaxUnpacked = d.MaxUnpacked
	}
	if l.MaxRatio <= 0 {
		l.MaxRatio = d.MaxRatio
	}
	if l.MaxEntries <= 0 {
		l.MaxEntries = d.MaxEntries
	}
	if l.MaxHeader <= 0 {
		l.MaxHeader = d.MaxHeader
	}
	return l
}

// LimitError says which limit a pass reached: the key of configuration.md's browse section.
type LimitError struct{ Limit string }

func (e *LimitError) Error() string { return "archive: the pass reached browse." + e.Limit }

// The errors of a walk besides a LimitError: ErrCorrupt for what is not an archive of its kind,
// ErrUnsupported for a kind the walk does not read, ErrStop for fn to end the walk early.
var (
	ErrCorrupt     = errors.New("archive: not a readable archive")
	ErrUnsupported = errors.New("archive: kind not read")
	ErrStop        = errors.New("archive: stop")
)

// counter counts the uncompressed bytes read through it and stops at the pass's bound.
type counter struct {
	ctx   context.Context
	r     io.Reader
	n     int64
	bound int64
	limit string
}

func (c *counter) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.bound {
		return n, &LimitError{Limit: c.limit}
	}
	return n, err
}

// Walk reads the layer r, `size` bytes as stored, as an archive of kind, and calls fn with each
// entry in order and a reader over its data, valid until fn returns. fn returning ErrStop ends
// the walk without an error; any other error of fn ends it with that error. A limit reached is a
// *LimitError, after fn has seen every entry before it.
func Walk(ctx context.Context, r io.Reader, kind Kind, size int64, lim Limits, fn func(Entry, io.Reader) error) error {
	return WalkCheckpoints(ctx, r, kind, size, lim, nil, fn)
}

// WalkCheckpoints is Walk, telling onCheckpoint, when not nil, the layer's checkpoints as the pass
// meets them (DecompressFrom).
func WalkCheckpoints(ctx context.Context, r io.Reader, kind Kind, size int64, lim Limits, onCheckpoint func(Checkpoint),
	fn func(Entry, io.Reader) error) error {
	lim = lim.withDefaults()
	decompress := Decompress
	if onCheckpoint != nil {
		decompress = func(r io.Reader, kind Kind) (io.Reader, func(), error) {
			return DecompressFrom(r, kind, Checkpoint{}, onCheckpoint)
		}
	}
	plain, done, err := decompress(r, kind)
	if err != nil {
		return err
	}
	defer done()
	c := &counter{ctx: ctx, r: plain, bound: lim.MaxUnpacked, limit: "maxUnpacked"}
	if kind != KindTar && size > 0 && size <= c.bound/lim.MaxRatio {
		c.bound, c.limit = size*lim.MaxRatio, "maxRatio"
	}
	tr := tar.NewReader(c)
	var end int64 // where the previous entry's data ends, padded to its 512-byte block
	for i := 0; ; i++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return nextErr(err)
		}
		if c.n-end > lim.MaxHeader {
			return &LimitError{Limit: "maxHeader"}
		}
		if i >= lim.MaxEntries {
			return &LimitError{Limit: "maxEntries"}
		}
		e := entryOf(h, i, c.n)
		end = c.n + (h.Size+511)&^511
		if err := fn(e, tr); err != nil {
			if errors.Is(err, ErrStop) {
				return nil
			}
			return err
		}
	}
}

// Decompress gives the uncompressed stream of a layer of kind, and what closes it: the layer as it
// is for KindTar, ErrUnsupported for KindNone and for KindZip, which is no stream (WalkZip).
func Decompress(r io.Reader, kind Kind) (io.Reader, func(), error) {
	switch kind {
	case KindTar:
		return r, func() {}, nil
	case KindTarGzip:
		z, err := gzip.NewReader(r)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
		return z, func() { _ = z.Close() }, nil
	case KindTarZstd:
		z, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
		return z, z.Close, nil
	case KindNone, KindZip:
	}
	return nil, nil, ErrUnsupported
}

// nextErr is the walk's error for an error of tar's Next other than io.EOF: a limit and a
// cancellation as they are, a header past Go's own bound as maxHeader, anything else corrupt.
func nextErr(err error) error {
	var le *LimitError
	switch {
	case errors.As(err, &le), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, tar.ErrFieldTooLong):
		return &LimitError{Limit: "maxHeader"}
	}
	return fmt.Errorf("%w: %w", ErrCorrupt, err)
}

func entryOf(h *tar.Header, i int, off int64) Entry {
	e := Entry{
		Index: i, Path: h.Name, Size: h.Size, Mode: h.Mode, MTime: h.ModTime,
		UID: h.Uid, GID: h.Gid, LinkTarget: h.Linkname, Offset: off,
	}
	switch h.Typeflag {
	case tar.TypeReg:
		e.Type = TypeFile
	case tar.TypeDir:
		e.Type = TypeDir
	case tar.TypeSymlink:
		e.Type = TypeSymlink
	case tar.TypeLink:
		e.Type = TypeHardlink
	case tar.TypeChar:
		e.Type = TypeChar
	case tar.TypeBlock:
		e.Type = TypeBlock
	case tar.TypeFifo:
		e.Type = TypeFifo
	default:
		e.Type = TypeOther
	}
	if h.Typeflag == tar.TypeGNUSparse {
		e.Sparse = true
	}
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			e.Sparse = true
		}
	}
	switch base := path.Base(strings.TrimSuffix(h.Name, "/")); {
	case base == ".wh..wh..opq":
		e.Whiteout = WhiteoutOpaque
	case strings.HasPrefix(base, ".wh."):
		e.Whiteout = WhiteoutFile
	}
	return e
}
