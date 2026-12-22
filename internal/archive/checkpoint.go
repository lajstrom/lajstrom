package archive

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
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
	// Bits and Window are a checkpoint inside a gzip member, at a deflate block's start: the bits
	// of the byte at In that are the block before's, and the 32 KiB of output before Out that the
	// block may refer to. A member's start has neither.
	Bits   uint8
	Window []byte
}

// CheckpointGap is the least uncompressed bytes between two checkpoints a pass reports: a file
// read decompresses at most this much before its data, and a layer of small members keeps a few.
// WindowGap is the least before a checkpoint with a window, which weighs 32 KiB: 0.8% of the
// layer's uncompressed size at most.
const (
	CheckpointGap = 256 << 10
	WindowGap     = 4 << 20
)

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
		return g, func() {}, nil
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
// Multistream, and tells where each one starts. Deep, it reads each member with its own inflater,
// and tells too where a deflate block starts inside one, with its window: a pass that keeps
// checkpoints, and a read from a checkpoint inside a member, are deep.
type gzipMembers struct {
	src       *countingReader
	deep      bool
	z         *gzip.Reader // not deep: the reader of every member
	cur       io.Reader    // the member being read; nil between members
	fl        *inflater    // deep: its inflater
	flStart   int64        // where in src the inflater started
	check     bool         // deep: the member was read from its start, its trailer is checked
	crc       hash.Hash32
	size      uint32
	base, out int64 // the checkpoint read from; the uncompressed bytes so far
	last      int64 // the Out of the last checkpoint told
	on        func(Checkpoint)
	err       error
}

func newGzipMembers(r io.Reader, at Checkpoint, on func(Checkpoint)) (*gzipMembers, error) {
	g := &gzipMembers{src: &countingReader{r: bufio.NewReaderSize(r, 64<<10)}, deep: on != nil || at.Window != nil,
		base: at.In, out: at.Out, last: at.Out, on: on, crc: crc32.NewIEEE()}
	if at.Window != nil { // inside a member: its inflater from the checkpoint's bit, unchecked
		fl, err := newInflater(g.src, uint(at.Bits), at.Window, at.Out)
		if err != nil {
			return nil, err
		}
		g.startInflater(fl, 0)
		return g, nil
	}
	if err := g.next(); err != nil {
		if errors.Is(err, io.EOF) {
			err = fmt.Errorf("%w: gzip: an empty stream", ErrCorrupt)
		}
		return nil, err
	}
	return g, nil
}

// startInflater makes fl, which started at src's offset start, the member being read.
func (g *gzipMembers) startInflater(fl *inflater, start int64) {
	g.fl, g.flStart, g.cur, g.check = fl, start, fl, false
	if g.on != nil {
		fl.onBlock = func(bit, out int64, window []byte) {
			if out-g.last < WindowGap {
				return
			}
			abs := g.base*8 + start*8 + bit
			g.on(Checkpoint{In: abs / 8, Bits: uint8(abs % 8), Out: out, Window: bytes.Clone(window)}) // #nosec G115 -- 0 to 7
			g.last = out
		}
	}
}

// next starts the next member, telling its start; io.EOF at the stream's end.
func (g *gzipMembers) next() error {
	start := g.src.n
	if err := g.startMember(); err != nil {
		return err
	}
	if g.on != nil && g.out-g.last >= CheckpointGap {
		g.on(Checkpoint{In: g.base + start, Out: g.out})
		g.last = g.out
	}
	return nil
}

// startMember reads the next member's header and starts its reader.
func (g *gzipMembers) startMember() error {
	if !g.deep {
		var err error
		if g.z == nil {
			g.z, err = gzip.NewReader(g.src)
		} else {
			err = g.z.Reset(g.src)
		}
		switch {
		case errors.Is(err, io.EOF):
			return io.EOF
		case err != nil:
			return fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
		g.z.Multistream(false)
		g.cur = g.z
		return nil
	}
	if err := gzipHeader(g.src); err != nil {
		return err
	}
	fl, err := newInflater(g.src, 0, nil, g.out)
	if err != nil {
		return err
	}
	g.startInflater(fl, g.src.n)
	g.check, g.size = true, 0
	g.crc.Reset()
	return nil
}

// endMember reads a deep member's trailer, after its last block: its CRC-32 and size, checked
// when the member was read from its start.
func (g *gzipMembers) endMember() error {
	fl := g.fl
	fl.drop(fl.nb % 8)
	crc, err := fl.take(32)
	if err != nil {
		return fmt.Errorf("%w: gzip: the member's trailer: %w", ErrCorrupt, err)
	}
	size, err := fl.take(32)
	if err != nil {
		return fmt.Errorf("%w: gzip: the member's trailer: %w", ErrCorrupt, err)
	}
	// #nosec G115 -- crc and size are 32 bits taken
	if g.check && (uint32(crc) != g.crc.Sum32() || uint32(size) != g.size) {
		return fmt.Errorf("%w: gzip: a member's CRC-32 or size does not match its data", ErrCorrupt)
	}
	return nil
}

func (g *gzipMembers) Read(p []byte) (int, error) {
	for {
		if g.err != nil {
			return 0, g.err
		}
		if g.cur == nil {
			g.err = g.next()
			continue
		}
		n, err := g.cur.Read(p)
		g.out += int64(n)
		if g.deep && g.check {
			_, _ = g.crc.Write(p[:n])
			g.size += uint32(n) // #nosec G115 -- ISIZE is the size modulo 2^32
		}
		switch {
		case errors.Is(err, io.EOF):
			if g.deep {
				g.err = g.endMember()
			}
			g.cur = nil
		case err != nil:
			g.err = err
		}
		if n > 0 {
			return n, nil
		}
	}
}

// gzipHeader reads a gzip member's header (RFC 1952 2.3), its CRC checked when it has one; io.EOF
// where none starts.
func gzipHeader(src *countingReader) error {
	sum := crc32.NewIEEE()
	read := func(n int64, what string) error {
		if _, err := io.CopyN(sum, src, n); err != nil {
			return fmt.Errorf("%w: gzip: a member's %s: %w", ErrCorrupt, what, io.ErrUnexpectedEOF)
		}
		return nil
	}
	var h [10]byte
	if n, err := io.ReadFull(src, h[:]); n == 0 && errors.Is(err, io.EOF) {
		return io.EOF
	} else if err != nil {
		return fmt.Errorf("%w: gzip: a member's header: %w", ErrCorrupt, io.ErrUnexpectedEOF)
	}
	_, _ = sum.Write(h[:])
	// The reserved flags are not refused: gzip.Reader reads them, and so the walks did.
	if h[0] != 0x1f || h[1] != 0x8b || h[2] != 8 {
		return fmt.Errorf("%w: gzip: %w", ErrCorrupt, gzip.ErrHeader)
	}
	flg := h[3]
	if err := gzipOptional(src, flg, sum, read); err != nil {
		return err
	}
	if flg&2 != 0 { // FHCRC: the low 16 bits of the header's CRC-32
		var c [2]byte
		if _, err := io.ReadFull(src, c[:]); err != nil {
			return fmt.Errorf("%w: gzip: a member's header CRC: %w", ErrCorrupt, io.ErrUnexpectedEOF)
		}
		if binary.LittleEndian.Uint16(c[:]) != uint16(sum.Sum32()) { // #nosec G115 -- its low 16 bits
			return fmt.Errorf("%w: gzip: %w", ErrCorrupt, gzip.ErrHeader)
		}
	}
	return nil
}

// gzipOptional reads a header's optional fields its flags name, but its CRC: the extra field, the
// name and the comment, each into sum.
func gzipOptional(src *countingReader, flg byte, sum hash.Hash32, read func(int64, string) error) error {
	if flg&4 != 0 { // FEXTRA
		var xlen [2]byte
		if _, err := io.ReadFull(src, xlen[:]); err != nil {
			return fmt.Errorf("%w: gzip: a member's extra field: %w", ErrCorrupt, io.ErrUnexpectedEOF)
		}
		_, _ = sum.Write(xlen[:])
		if err := read(int64(binary.LittleEndian.Uint16(xlen[:])), "extra field"); err != nil {
			return err
		}
	}
	for _, bit := range []byte{8, 16} { // FNAME, FCOMMENT: zero-terminated
		for flg&bit != 0 {
			c, err := src.ReadByte()
			if err != nil {
				return fmt.Errorf("%w: gzip: a member's name or comment: %w", ErrCorrupt, io.ErrUnexpectedEOF)
			}
			_, _ = sum.Write([]byte{c})
			if c == 0 {
				break
			}
		}
	}
	return nil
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
