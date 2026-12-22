package archive

import (
	"bytes"
	"compress/flate"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"
)

// deflateInputs are plain texts of many shapes: text, long repeats, random bytes (stored blocks),
// a mix, and the empty one.
func deflateInputs() map[string][]byte {
	random := make([]byte, 300<<10)
	_, _ = rand.Read(random)
	var mixed bytes.Buffer
	for i := range 400 {
		mixed.WriteString(strings.Repeat("line of a file in a layer ", i%7+1))
		mixed.Write(random[i*500 : i*500+i%300])
	}
	return map[string][]byte{
		"text":   bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog. "), 20000),
		"zeros":  make([]byte, 1<<20),
		"random": random,
		"mixed":  mixed.Bytes(),
		"empty":  nil,
		"one":    {'x'},
	}
}

func deflateOf(t testing.TB, plain []byte, level int) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := flate.NewWriter(&b, level)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

type blockStart struct {
	bit, out int64
	window   []byte
}

// TestInflate: the inflater gives what compress/flate gives, at every level (stored, Huffman only,
// fixed and dynamic blocks), and from each block's start, with its window, the rest of it.
func TestInflate(t *testing.T) {
	for name, plain := range deflateInputs() {
		for _, level := range []int{flate.NoCompression, flate.BestSpeed, flate.DefaultCompression, flate.BestCompression, flate.HuffmanOnly} {
			z := deflateOf(t, plain, level)
			var blocks []blockStart
			f, err := newInflater(bytes.NewReader(z), 0, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.onBlock = func(bit, out int64, w []byte) { blocks = append(blocks, blockStart{bit, out, bytes.Clone(w)}) }
			got, err := io.ReadAll(f)
			if err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("%s level %d: %d bytes, %v; want %d", name, level, len(got), err, len(plain))
			}
			for _, b := range blocks {
				g, err := newInflater(bytes.NewReader(z[b.bit/8:]), uint(b.bit%8), b.window, b.out) // #nosec G115 -- 0 to 7
				if err != nil {
					t.Fatal(err)
				}
				rest, err := io.ReadAll(g)
				if err != nil || !bytes.Equal(rest, plain[b.out:]) {
					t.Errorf("%s level %d from bit %d: %d bytes, %v; want %d", name, level, b.bit, len(rest), err, len(plain)-int(b.out))
				}
			}
			if len(plain) > 1<<19 && level != flate.NoCompression && len(blocks) == 0 {
				t.Errorf("%s level %d: no block after the first", name, level)
			}
		}
	}
}

// TestInflateCorrupt: what is not deflate, or ends inside a block, is ErrCorrupt.
func TestInflateCorrupt(t *testing.T) {
	z := deflateOf(t, deflateInputs()["mixed"], flate.DefaultCompression)
	for name, b := range map[string][]byte{
		"cut":      z[:len(z)/2],
		"reserved": {0x07},                  // final, type 3
		"stored":   {0x01, 1, 0, 1, 0, 'a'}, // a whole stored block, its length's complement wrong
		"distance": {0x03, 0x02, 0x00},      // fixed: length 3 at distance 1 before any output
		"empty":    {},
	} {
		f, err := newInflater(bytes.NewReader(b), 0, nil, 0)
		if err == nil {
			_, err = io.ReadAll(f)
		}
		if !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v, want ErrCorrupt", name, err)
		}
		if _, err := io.ReadAll(flate.NewReader(bytes.NewReader(b))); err == nil {
			t.Errorf("%s: compress/flate reads it", name)
		}
	}
	if _, err := newHuffman([]uint8{1, 1, 1}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("an over-subscribed code: %v", err)
	}
	if _, err := newHuffman([]uint8{2, 2, 2}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("an incomplete code: %v", err)
	}
	if _, err := newHuffman([]uint8{0, 1}); err != nil {
		t.Errorf("one code of one bit: %v", err)
	}
}

// FuzzInflate: the inflater agrees with compress/flate on any input: the same bytes, and an
// error where flate has one.
func FuzzInflate(f *testing.F) {
	for _, p := range deflateInputs() {
		f.Add(deflateOf(f, p[:min(len(p), 4096)], flate.DefaultCompression))
	}
	f.Add([]byte{0x01, 2, 0, 0xfd, 0xff, 'h', 'i'})
	f.Fuzz(func(t *testing.T, z []byte) {
		want, wantErr := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(z)), 4<<20))
		fl, err := newInflater(bytes.NewReader(z), 0, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, gotErr := io.ReadAll(io.LimitReader(fl, 4<<20))
		if (wantErr == nil) != (gotErr == nil) || (wantErr == nil && !bytes.Equal(got, want)) {
			t.Fatalf("flate: %d bytes, %v; inflater: %d bytes, %v", len(want), wantErr, len(got), gotErr)
		}
	})
}

// bitWriter writes a deflate stream by hand: bits lowest first, Huffman codes highest bit first.
type bitWriter struct {
	b []byte
	n uint
}

func (w *bitWriter) bits(v uint32, n uint) {
	for i := range n {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>i&1) << (w.n % 8)
		w.n++
	}
}

func (w *bitWriter) code(c uint32, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		w.bits(c>>uint(i)&1, 1) // #nosec G115 -- 0 to 14
	}
}

// dynamicBlock is a last dynamic block of nlit literal and length codes of lens (and one distance
// code, unused): its code lengths written with the code length code clCodes (symbol: code, length)
// whose lengths in codeOrder are clLens, then the symbols syms (code, length each).
func dynamicBlock(nlit int, lens map[int]uint8, clLens map[int]uint8, clCodes map[uint8][2]uint32, syms [][2]uint32) []byte {
	var w bitWriter
	w.bits(1, 1)                // BFINAL
	w.bits(2, 2)                // dynamic
	w.bits(uint32(nlit-257), 5) // #nosec G115 -- HLIT
	w.bits(0, 5)                // HDIST: one distance code
	w.bits(14, 4)               // HCLEN: 18 code length codes
	for i := range 18 {
		w.bits(uint32(clLens[i]), 3)
	}
	for sym := range nlit + 1 {
		c := clCodes[lens[sym]]
		w.code(c[0], uint(c[1]))
	}
	for _, s := range syms {
		w.code(s[0], uint(s[1]))
	}
	return w.b
}

// TestInflateDynamicHeader: a dynamic block without an end-of-block code, or of more than 286
// literal and length codes, is refused at its header, before any output, as compress/flate does.
func TestInflateDynamicHeader(t *testing.T) {
	for name, z := range map[string][]byte{
		// 'a' and 'b' in one bit each, no code 256; the code lengths 0 and 1 in one bit each.
		"no end of block": dynamicBlock(257, map[int]uint8{'a': 1, 'b': 1},
			map[int]uint8{3: 1, 17: 1}, map[uint8][2]uint32{0: {0, 1}, 1: {1, 1}}, [][2]uint32{{0, 1}, {1, 1}}),
		// 287 codes: 'a' in one bit, 'b' and 256 in two; the code lengths 0, 1 and 2 in 1, 2, 2.
		"287 codes": dynamicBlock(287, map[int]uint8{'a': 1, 'b': 2, 256: 2},
			map[int]uint8{3: 1, 15: 2, 17: 2}, map[uint8][2]uint32{0: {0, 1}, 1: {2, 2}, 2: {3, 2}}, [][2]uint32{{0, 1}, {2, 2}, {3, 2}}),
	} {
		f, err := newInflater(bytes.NewReader(z), 0, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(f)
		if !errors.Is(err, ErrCorrupt) || len(got) != 0 {
			t.Errorf("%s: %q, %v; want nothing and ErrCorrupt", name, got, err)
		}
		if _, err := io.ReadAll(flate.NewReader(bytes.NewReader(z))); err == nil {
			t.Errorf("%s: compress/flate reads it", name)
		}
	}
	// The same block of 286 codes reads "ab": the header is all that is wrong with the other.
	ok := dynamicBlock(286, map[int]uint8{'a': 1, 'b': 2, 256: 2},
		map[int]uint8{3: 1, 15: 2, 17: 2}, map[uint8][2]uint32{0: {0, 1}, 1: {2, 2}, 2: {3, 2}}, [][2]uint32{{0, 1}, {2, 2}, {3, 2}})
	f, _ := newInflater(bytes.NewReader(ok), 0, nil, 0)
	if got, err := io.ReadAll(f); err != nil || string(got) != "ab" {
		t.Errorf("286 codes: %q, %v; want ab", got, err)
	}
}
