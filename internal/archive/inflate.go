package archive

import (
	"errors"
	"fmt"
	"io"
)

// inflater decompresses a deflate stream (RFC 1951) and knows where each block starts, to the
// bit, with the 32 KiB of output before it that the block may refer to: a checkpoint inside a gzip
// member, from which another inflater starts again (ADR 0039, Speed). compress/flate tells
// neither, which is why Lajstrom has its own. It reads src through the bit buffer only, so that
// where the stream ends in src is known.
type inflater struct {
	src  io.ByteReader
	pos  int64  // the bytes of src read into bits
	bits uint64 // bits read and not used, the next one lowest
	nb   uint   // how many

	out        []byte // the window (32 KiB before wpos) and the output not yet read
	rpos, wpos int
	total      int64 // the bytes output before out[wpos], since the stream's start

	final   bool // the block being read is the last
	state   int
	stored  int // bytes of a stored block still to copy
	lit     *huffman
	dist    *huffman
	pending int // bytes of a match still to copy
	from    int // its distance

	// onBlock, when not nil, is told the start of each block after the first: the bit's offset
	// in src (pos*8 - nb) and the output before it.
	onBlock func(bit, out int64, window []byte)
	err     error
}

// The states of an inflater: before a block's header, inside a stored block, inside a Huffman
// block, after the last block.
const (
	inflHeader = iota
	inflStored
	inflHuffman
	inflDone
)

const (
	windowSize = 1 << 15
	maxMatch   = 258
	outSize    = windowSize + 1<<17 + 2*maxMatch // a window and 128 KiB of output before it slides
)

// errInflate is a stream that is not deflate.
var errInflate = fmt.Errorf("%w: deflate", ErrCorrupt)

// newInflater reads the deflate stream of src from its start, or, with a window, from inside: the
// first skip bits of src are not its, and window is the output before (at most 32 KiB, the last).
func newInflater(src io.ByteReader, skip uint, window []byte, total int64) (*inflater, error) {
	f := &inflater{src: src, out: make([]byte, outSize)}
	n := copy(f.out, window[max(0, len(window)-windowSize):])
	f.rpos, f.wpos, f.total = n, n, total-int64(n)
	if skip > 0 {
		if err := f.need(skip); err != nil {
			return nil, err
		}
		f.drop(skip)
	}
	return f, nil
}

// fill reads bytes into bits until it holds n bits or src ends; need is fill that must reach n.
func (f *inflater) fill(n uint) {
	for f.nb < n {
		c, err := f.src.ReadByte()
		if err != nil {
			return
		}
		f.bits |= uint64(c) << f.nb
		f.nb += 8
		f.pos++
	}
}

func (f *inflater) need(n uint) error {
	f.fill(n)
	if f.nb < n {
		return fmt.Errorf("%w: the stream ends inside a block", errInflate)
	}
	return nil
}

func (f *inflater) drop(n uint) {
	f.bits >>= n
	f.nb -= n
}

func (f *inflater) take(n uint) (int, error) {
	if err := f.need(n); err != nil {
		return 0, err
	}
	v := int(f.bits & (1<<n - 1)) // #nosec G115 -- at most 32 bits
	f.drop(n)
	return v, nil
}

// Read gives the stream's output; io.EOF after its last block.
func (f *inflater) Read(p []byte) (int, error) {
	for f.rpos == f.wpos {
		if f.err != nil {
			return 0, f.err
		}
		if f.wpos >= outSize-2*maxMatch { // all read and out near full: keep the window, make room
			n := copy(f.out, f.out[f.wpos-windowSize:f.wpos])
			f.total += int64(f.wpos - n)
			f.rpos, f.wpos = n, n
		}
		f.err = f.step()
	}
	n := copy(p, f.out[f.rpos:f.wpos])
	f.rpos += n
	return n, nil
}

// step decodes one part: a block's header, what fits of a stored block, the symbols that fit of a
// Huffman block; io.EOF after the last block.
func (f *inflater) step() error {
	switch f.state {
	case inflHeader:
		return f.header()
	case inflStored:
		return f.copyStored()
	case inflHuffman:
		_, err := f.huffmanSymbols()
		return err
	}
	return io.EOF
}

// header reads a block's header, telling onBlock where it starts when it is not the first.
func (f *inflater) header() error {
	if f.final {
		f.state = inflDone
		return nil
	}
	if f.onBlock != nil && (f.total+int64(f.wpos)) > 0 {
		lo := max(0, f.wpos-windowSize)
		f.onBlock(f.pos*8-int64(f.nb), f.total+int64(f.wpos), f.out[lo:f.wpos]) // #nosec G115 -- nb is at most 64
	}
	h, err := f.take(3)
	if err != nil {
		return err
	}
	f.final = h&1 != 0
	switch h >> 1 {
	case 0:
		f.drop(f.nb % 8)
		v, err := f.take(32)
		if err != nil {
			return err
		}
		n := v & 0xffff
		if n != ^v>>16&0xffff {
			return fmt.Errorf("%w: a stored block's length and its complement differ", errInflate)
		}
		f.stored, f.state = n, inflStored
	case 1:
		f.lit, f.dist, f.state = fixedLit, fixedDist, inflHuffman
	case 2:
		if err := f.dynamic(); err != nil {
			return err
		}
		f.state = inflHuffman
	default:
		return fmt.Errorf("%w: a reserved block type", errInflate)
	}
	return nil
}

// copyStored copies what it can of a stored block.
func (f *inflater) copyStored() error {
	for f.stored > 0 && f.wpos < outSize-maxMatch {
		var c byte
		if f.nb >= 8 {
			c = byte(f.bits) // #nosec G115 -- the low byte
			f.drop(8)
		} else {
			b, err := f.src.ReadByte()
			if err != nil {
				return fmt.Errorf("%w: the stream ends inside a stored block", errInflate)
			}
			c = b
			f.pos++
		}
		f.out[f.wpos] = c
		f.wpos++
		f.stored--
	}
	if f.stored == 0 {
		f.state = inflHeader
	}
	return nil
}

// The lengths and distances of RFC 1951 3.2.5: the base of each code and its extra bits.
var (
	lenBase   = [29]uint16{3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 17, 19, 23, 27, 31, 35, 43, 51, 59, 67, 83, 99, 115, 131, 163, 195, 227, 258}
	lenExtra  = [29]uint8{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 0}
	distBase  = [30]uint16{1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193, 257, 385, 513, 769, 1025, 1537, 2049, 3073, 4097, 6145, 8193, 12289, 16385, 24577}
	distExtra = [30]uint8{0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13}
)

// huffmanSymbols decodes a Huffman block's symbols until out is near full (false) or the block
// ends (true).
func (f *inflater) huffmanSymbols() (bool, error) {
	for f.wpos < outSize-maxMatch {
		if f.pending > 0 {
			if f.from > f.wpos {
				return false, fmt.Errorf("%w: a distance past the start of the output", errInflate)
			}
			for ; f.pending > 0; f.pending-- {
				f.out[f.wpos] = f.out[f.wpos-f.from]
				f.wpos++
			}
			continue
		}
		sym, err := f.lit.decode(f)
		if err != nil {
			return false, err
		}
		switch {
		case sym < 256:
			f.out[f.wpos] = byte(sym) // #nosec G115 -- a literal, below 256
			f.wpos++
			continue
		case sym == 256:
			f.state = inflHeader
			return true, nil
		case sym > 285:
			return false, fmt.Errorf("%w: length code %d", errInflate, sym)
		}
		extra, err := f.take(uint(lenExtra[sym-257]))
		if err != nil {
			return false, err
		}
		length := int(lenBase[sym-257]) + extra
		ds, err := f.dist.decode(f)
		if err != nil {
			return false, err
		}
		if ds > 29 {
			return false, fmt.Errorf("%w: distance code %d", errInflate, ds)
		}
		dextra, err := f.take(uint(distExtra[ds]))
		if err != nil {
			return false, err
		}
		f.pending, f.from = length, int(distBase[ds])+dextra
	}
	return false, nil
}

// codeOrder is the order of the code length codes' lengths in a dynamic block's header.
var codeOrder = [19]uint8{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15}

// dynamic reads a dynamic block's code lengths and builds its two codes.
func (f *inflater) dynamic() error {
	v, err := f.take(14)
	if err != nil {
		return err
	}
	nlit, ndist, nclen := v&31+257, v>>5&31+1, v>>10+4
	if nlit > 286 || ndist > 30 {
		return fmt.Errorf("%w: %d literal and %d distance codes", errInflate, nlit, ndist)
	}
	var clens [19]uint8
	for i := range nclen {
		l, err := f.take(3)
		if err != nil {
			return err
		}
		clens[codeOrder[i]] = uint8(l) // #nosec G115 -- 3 bits
	}
	cl, err := newHuffman(clens[:])
	if err != nil {
		return err
	}
	lens, err := f.codeLengths(cl, nlit+ndist)
	if err != nil {
		return err
	}
	if lens[256] == 0 {
		return fmt.Errorf("%w: no end-of-block code", errInflate)
	}
	if f.lit, err = newHuffman(lens[:nlit]); err != nil {
		return err
	}
	f.dist, err = newHuffman(lens[nlit:])
	return err
}

// codeLengths reads n code lengths with the code length code cl, its repeats expanded.
func (f *inflater) codeLengths(cl *huffman, n int) ([]uint8, error) {
	lens := make([]uint8, n)
	for i := 0; i < n; {
		sym, err := cl.decode(f)
		if err != nil {
			return nil, err
		}
		if sym < 16 {
			lens[i] = uint8(sym) // #nosec G115 -- below 16
			i++
			continue
		}
		rep, val, err := f.repeat(sym, lens[:i])
		if err != nil {
			return nil, err
		}
		if i+rep > n {
			return nil, fmt.Errorf("%w: code lengths past their count", errInflate)
		}
		for ; rep > 0; rep-- {
			lens[i] = val
			i++
		}
	}
	return lens, nil
}

// repeat reads a repeat code's count: 16 repeats the last length 3 to 6 times, 17 and 18 a zero 3
// to 10 and 11 to 138 times.
func (f *inflater) repeat(sym int, before []uint8) (int, uint8, error) {
	switch sym {
	case 16:
		if len(before) == 0 {
			return 0, 0, fmt.Errorf("%w: a repeat with no length before it", errInflate)
		}
		r, err := f.take(2)
		return 3 + r, before[len(before)-1], err
	case 17:
		r, err := f.take(3)
		return 3 + r, 0, err
	}
	r, err := f.take(7)
	return 11 + r, 0, err
}

// huffman decodes a canonical Huffman code (RFC 1951 3.2.2) through a table of the next 10 bits,
// and a second table per prefix for the longer codes. An entry is the symbol and its code's length
// (sym<<4 | len), or, for a prefix of longer codes, a link: linked | offset<<4 | extra bits.
type huffman struct {
	table [1 << primaryBits]uint32
	sub   []uint32
}

const (
	primaryBits = 10
	linked      = 1 << 31
)

var errCode = errors.New("an invalid Huffman code")

func reverse(code uint32, n uint8) uint32 {
	var r uint32
	for range n {
		r = r<<1 | code&1
		code >>= 1
	}
	return r
}

// newHuffman builds the code of lengths, one per symbol (0: unused). The code must be complete,
// or one code of one bit, or none.
func newHuffman(lengths []uint8) (*huffman, error) {
	var count [16]int
	maxLen := uint8(0)
	for _, l := range lengths {
		count[l]++
		maxLen = max(maxLen, l)
	}
	count[0] = 0
	left := 1
	for l := 1; l < 16; l++ {
		left = left<<1 - count[l]
		if left < 0 {
			return nil, fmt.Errorf("%w: %w (over-subscribed)", errInflate, errCode)
		}
	}
	if left > 0 && (maxLen != 1 || count[1] != 1) && maxLen != 0 {
		return nil, fmt.Errorf("%w: %w (incomplete)", errInflate, errCode)
	}
	var next [16]uint32
	code := uint32(0)
	for l := 1; l < 16; l++ {
		code = (code + uint32(count[l-1])) << 1 // #nosec G115 -- at most 288
		next[l] = code
	}
	h := &huffman{}
	// The prefixes of the codes longer than primaryBits, and the extra bits each needs.
	extra := map[uint32]uint8{}
	var longs []longCode
	for sym, l := range lengths {
		if l == 0 {
			continue
		}
		rev := reverse(next[l], l)
		next[l]++
		if l <= primaryBits {
			for i := rev; i < 1<<primaryBits; i += 1 << l {
				h.table[i] = uint32(sym)<<4 | uint32(l)
			}
			continue
		}
		p := rev & (1<<primaryBits - 1)
		extra[p] = max(extra[p], l-primaryBits)
		longs = append(longs, longCode{rev, l, sym})
	}
	h.link(extra, longs)
	return h, nil
}

// longCode is a code longer than primaryBits: its bits reversed, its length, its symbol.
type longCode struct {
	rev uint32
	l   uint8
	sym int
}

// link makes the second tables of the prefixes of the long codes, extra bits past primaryBits each,
// and fills them.
func (h *huffman) link(extra map[uint32]uint8, longs []longCode) {
	offset := map[uint32]int{}
	for p := range uint32(1 << primaryBits) {
		if e, ok := extra[p]; ok {
			offset[p] = len(h.sub)
			h.table[p] = linked | uint32(len(h.sub))<<4 | uint32(e) // #nosec G115 -- at most 1024 tables of 32
			h.sub = append(h.sub, make([]uint32, 1<<e)...)
		}
	}
	for _, c := range longs {
		p := c.rev & (1<<primaryBits - 1)
		for i := c.rev >> primaryBits; i < 1<<extra[p]; i += 1 << (c.l - primaryBits) {
			h.sub[offset[p]+int(i)] = uint32(c.sym)<<4 | uint32(c.l) // #nosec G115 -- a symbol below 288
		}
	}
}

// decode reads one symbol of h from f.
func (h *huffman) decode(f *inflater) (int, error) {
	f.fill(15)
	e := h.table[f.bits&(1<<primaryBits-1)]
	if e&linked != 0 {
		e = h.sub[int(e>>4&0x7ffffff)+int(f.bits>>primaryBits&(1<<(e&15)-1))] // #nosec G115 -- an offset and 5 bits
	}
	n := uint(e & 15)
	switch {
	case n == 0:
		return 0, fmt.Errorf("%w: %w", errInflate, errCode)
	case n > f.nb:
		return 0, fmt.Errorf("%w: the stream ends inside a code", errInflate)
	}
	f.drop(n)
	return int(e >> 4 & 0x7ffffff), nil
}

// The codes of a fixed Huffman block (RFC 1951 3.2.6).
var fixedLit, fixedDist = func() (*huffman, *huffman) {
	var l [288]uint8
	for i := range l {
		switch {
		case i < 144:
			l[i] = 8
		case i < 256:
			l[i] = 9
		case i < 280:
			l[i] = 7
		default:
			l[i] = 8
		}
	}
	var d [30]uint8
	for i := range d {
		d[i] = 5
	}
	lit, err := newHuffman(l[:])
	if err != nil {
		panic(err)
	}
	// Thirty five-bit codes of 32: incomplete, which the fixed code is allowed to be.
	dist := &huffman{}
	for sym := range 30 {
		rev := reverse(uint32(sym), 5)
		for i := rev; i < 1<<primaryBits; i += 1 << 5 {
			dist.table[i] = uint32(sym)<<4 | 5
		}
	}
	return lit, dist
}()
