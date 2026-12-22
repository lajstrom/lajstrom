package archive

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
)

// Checkpoint is a place in a compressed layer where its decompression starts again without the
// bytes before it (ADR 0039, Speed): In is its offset in the layer, Out its offset in the
// uncompressed stream. A pass over a layer finds them where its format has them: the start of each
// gzip member (eStargz writes one per file and chunk) and of each zstd frame (zstd:chunked
// likewise). A file read starts at the last one before the file's data, not at the layer's start.
type Checkpoint struct {
	In  int64
	Out int64
}

// CheckpointGap is the least uncompressed bytes between two checkpoints a pass reports: a file
// read decompresses at most this much before its data, and a layer of small members keeps a few.
const CheckpointGap = 256 << 10

// DecompressFrom gives the uncompressed stream of a layer of kind from the checkpoint at, r
// reading the layer from at.In, and what closes it; at the zero Checkpoint, from the start.
// onCheckpoint, when not nil, is told each checkpoint the stream passes after at, CheckpointGap
// apart at least. A KindTar layer is its own stream: every offset is a checkpoint, and none is
// told.
func DecompressFrom(r io.Reader, kind Kind, at Checkpoint, onCheckpoint func(Checkpoint)) (io.Reader, func(), error) {
	switch kind {
	case KindTar:
		return r, func() {}, nil
	case KindTarGzip:
		g, err := newGzipMembers(r, at, onCheckpoint)
		if err != nil {
			return nil, nil, err
		}
		return g, func() { _ = g.z.Close() }, nil
	case KindTarZstd:
		z, err := newZstdFrames(r, at, onCheckpoint)
		if err != nil {
			return nil, nil, err
		}
		return z, z.dec.Close, nil
	case KindNone, KindZip:
	}
	return nil, nil, ErrUnsupported
}

// countingReader reads a buffered layer and counts what it gave; it is a ByteReader, so that
// gzip and flate read through it exactly to a member's end, and no further.
type countingReader struct {
	r *bufio.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *countingReader) ReadByte() (byte, error) {
	b, err := c.r.ReadByte()
	if err == nil {
		c.n++
	}
	return b, err
}

// gzipMembers reads the members of a gzip stream one after the other, as gzip.Reader does with
// Multistream, and tells where each one starts.
type gzipMembers struct {
	src       *countingReader
	z         *gzip.Reader
	base, out int64 // the checkpoint read from; the uncompressed bytes so far
	last      int64 // the Out of the last checkpoint told
	on        func(Checkpoint)
	err       error
}

func newGzipMembers(r io.Reader, at Checkpoint, on func(Checkpoint)) (*gzipMembers, error) {
	src := &countingReader{r: bufio.NewReaderSize(r, 64<<10)}
	z, err := gzip.NewReader(src)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	z.Multistream(false)
	return &gzipMembers{src: src, z: z, base: at.In, out: at.Out, last: at.Out, on: on}, nil
}

func (g *gzipMembers) Read(p []byte) (int, error) {
	for {
		if g.err != nil {
			return 0, g.err
		}
		n, err := g.z.Read(p)
		g.out += int64(n)
		if !errors.Is(err, io.EOF) {
			return n, err
		}
		start := g.src.n
		switch rerr := g.z.Reset(g.src); {
		case errors.Is(rerr, io.EOF):
			g.err = io.EOF
		case rerr != nil:
			g.err = fmt.Errorf("%w: %w", ErrCorrupt, rerr)
		default:
			g.z.Multistream(false)
			if g.on != nil && g.out-g.last >= CheckpointGap {
				g.on(Checkpoint{In: g.base + start, Out: g.out})
				g.last = g.out
			}
		}
		if n > 0 {
			return n, nil
		}
	}
}

// The magic numbers of a zstd frame and of a skippable frame (RFC 8878, 3.1.1 and 3.1.2).
const (
	zstdMagic         = 0xFD2FB528
	zstdSkippableMask = 0xFFFFFFF0
	zstdSkippable     = 0x184D2A50
)

// zstdFrames reads the frames of a zstd stream one after the other, each through a fresh start
// of the decoder, and tells where each one starts; a skippable frame (zstd:chunked's table of
// contents) is passed over.
type zstdFrames struct {
	src       *countingReader
	dec       *zstd.Decoder
	frame     *zstdFrame // the frame being read, nil between frames
	base, out int64
	last      int64
	on        func(Checkpoint)
	err       error
}

func newZstdFrames(r io.Reader, at Checkpoint, on func(Checkpoint)) (*zstdFrames, error) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	return &zstdFrames{src: &countingReader{r: bufio.NewReaderSize(r, 64<<10)}, dec: dec, base: at.In, out: at.Out, last: at.Out, on: on}, nil
}

func (z *zstdFrames) Read(p []byte) (int, error) {
	for {
		if z.err != nil {
			return 0, z.err
		}
		if z.frame == nil {
			if z.err = z.next(); z.err != nil {
				continue
			}
		}
		n, err := z.dec.Read(p)
		z.out += int64(n)
		switch {
		case errors.Is(err, io.EOF) && z.frame.err != nil:
			z.err = z.frame.err
		case errors.Is(err, io.EOF) && !z.frame.done():
			z.err = fmt.Errorf("%w: zstd: the decoder stopped inside a frame", ErrCorrupt)
		case errors.Is(err, io.EOF):
			z.frame = nil
		case err != nil:
			z.err = fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
		if n > 0 {
			return n, nil
		}
	}
}

// next starts the next frame: past the skippable ones, io.EOF at the stream's end.
func (z *zstdFrames) next() error {
	for {
		start := z.src.n
		var magic [4]byte
		if n, err := io.ReadFull(z.src, magic[:]); n == 0 && errors.Is(err, io.EOF) {
			return io.EOF
		} else if err != nil {
			return fmt.Errorf("%w: zstd: a frame's magic number: %w", ErrCorrupt, err)
		}
		m := binary.LittleEndian.Uint32(magic[:])
		if m&zstdSkippableMask == zstdSkippable {
			var size [4]byte
			if _, err := io.ReadFull(z.src, size[:]); err != nil {
				return fmt.Errorf("%w: zstd: a skippable frame's size: %w", ErrCorrupt, err)
			}
			if _, err := io.CopyN(io.Discard, z.src, int64(binary.LittleEndian.Uint32(size[:]))); err != nil {
				return fmt.Errorf("%w: zstd: a skippable frame: %w", ErrCorrupt, err)
			}
			continue
		}
		if m != zstdMagic {
			return fmt.Errorf("%w: zstd: %08x is no frame's magic number", ErrCorrupt, m)
		}
		if start > 0 && z.on != nil && z.out-z.last >= CheckpointGap {
			z.on(Checkpoint{In: z.base + start, Out: z.out})
			z.last = z.out
		}
		z.frame = &zstdFrame{src: z.src, pending: magic[:], state: frameHeader}
		if err := z.dec.Reset(z.frame); err != nil {
			return fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
		return nil
	}
}

// The parts of a zstd frame that zstdFrame passes through (RFC 8878, 3.1.1).
const (
	frameHeader = iota
	frameBlock
	frameChecksum
	frameDone
)

// zstdFrame reads exactly one zstd frame of src, its magic number read already: the header,
// each block by its header's size, the checksum when the header says there is one; then io.EOF.
// The decoder is given one frame at a time, so where it ends in the layer is known.
type zstdFrame struct {
	src      *countingReader
	pending  []byte // bytes parsed and not yet given
	remain   int64  // bytes of the current block's content still to pass
	state    int
	checksum bool
	last     bool
	err      error // what ended the frame short, which the decoder may take for its end
}

// done reports whether the frame was given to its last byte.
func (f *zstdFrame) done() bool { return f.state == frameDone && f.remain == 0 && len(f.pending) == 0 }

// frameErr is the error of a frame cut short or malformed: never one that reads as io.EOF.
func frameErr(what string, err error) error {
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("%w: zstd: %s: %w", ErrCorrupt, what, err)
}

func (f *zstdFrame) Read(p []byte) (int, error) {
	for {
		switch {
		case len(f.pending) > 0:
			n := copy(p, f.pending)
			f.pending = f.pending[n:]
			return n, nil
		case f.remain > 0:
			n, err := f.src.Read(p[:min(int64(len(p)), f.remain)])
			f.remain -= int64(n)
			if n > 0 {
				return n, nil
			}
			f.err = frameErr("a block", err)
			return 0, f.err
		}
		if err := f.advance(); err != nil {
			if !errors.Is(err, io.EOF) {
				f.err = err
			}
			return 0, err
		}
	}
}

// advance parses the next part of the frame into pending and remain; io.EOF after the last.
func (f *zstdFrame) advance() error {
	switch f.state {
	case frameHeader:
		fhd, err := f.src.ReadByte()
		if err != nil {
			return frameErr("a frame header", err)
		}
		single, did, fcs := fhd&0x20 != 0, fhd&3, fhd>>6
		f.checksum = fhd&4 != 0
		n := []int{0, 1, 2, 4}[did] + []int{0, 2, 4, 8}[fcs]
		if !single {
			n++ // the window descriptor
		}
		if single && fcs == 0 {
			n++ // a frame content size of one byte
		}
		hdr := make([]byte, 1+n)
		hdr[0] = fhd
		if _, err := io.ReadFull(f.src, hdr[1:]); err != nil {
			return frameErr("a frame header", err)
		}
		f.pending, f.state = hdr, frameBlock
	case frameBlock:
		var bh [3]byte
		if _, err := io.ReadFull(f.src, bh[:]); err != nil {
			return frameErr("a block header", err)
		}
		v := uint32(bh[0]) | uint32(bh[1])<<8 | uint32(bh[2])<<16
		f.last = v&1 != 0
		size := int64(v >> 3)
		switch (v >> 1) & 3 {
		case 1: // RLE: one byte, repeated
			size = 1
		case 3:
			return frameErr("a block", errors.New("a reserved block type"))
		}
		f.pending, f.remain = bh[:], size
		if f.last {
			f.state = frameChecksum
		}
	case frameChecksum:
		f.state = frameDone
		if f.checksum {
			f.remain = 4
		}
	default:
		return io.EOF
	}
	return nil
}
