package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"slices"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// chunks are uncompressed parts of a test stream: text, zeros (RLE blocks), random bytes (raw
// blocks), each past CheckpointGap so that each member or frame starts a checkpoint.
func chunks() [][]byte {
	random := make([]byte, CheckpointGap+100)
	_, _ = rand.Read(random)
	return [][]byte{
		bytes.Repeat([]byte("the first member, text that compresses. "), CheckpointGap/40+50),
		make([]byte, CheckpointGap+7),
		random,
		[]byte("a last short one"),
	}
}

// gzipMembersOf writes each chunk as its own gzip member, as eStargz does each file: the stream,
// and where each member starts.
func gzipMembersOf(t *testing.T, parts [][]byte) ([]byte, []int64) {
	t.Helper()
	var b bytes.Buffer
	var starts []int64
	for _, p := range parts {
		starts = append(starts, int64(b.Len()))
		w := gzip.NewWriter(&b)
		if _, err := w.Write(p); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes(), starts
}

// zstdFramesOf writes each chunk as its own zstd frame, a skippable frame before the second, the
// third through a streaming writer (no content size, a window descriptor), the others with
// EncodeAll (content size, single segment), the last without a checksum.
func zstdFramesOf(t *testing.T, parts [][]byte) ([]byte, []int64) {
	t.Helper()
	var b bytes.Buffer
	var starts []int64
	for i, p := range parts {
		if i == 1 {
			skip := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, zstdSkippable+3), 5)
			b.Write(append(skip, "a toc"...))
		}
		starts = append(starts, int64(b.Len()))
		opts := []zstd.EOption{zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(i != len(parts)-1)}
		if i == 2 {
			w, err := zstd.NewWriter(&b, opts...)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(p); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			continue
		}
		enc, err := zstd.NewWriter(nil, opts...)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(enc.EncodeAll(p, nil))
	}
	return b.Bytes(), starts
}

// TestCheckpoints: a stream of gzip members or zstd frames tells a checkpoint at each one's start
// past the first, In where it starts in the layer and Out where its data starts; read from any of
// them, it gives the rest of the stream.
func TestCheckpoints(t *testing.T) {
	for _, tc := range []struct {
		kind Kind
		make func(*testing.T, [][]byte) ([]byte, []int64)
	}{{KindTarGzip, gzipMembersOf}, {KindTarZstd, zstdFramesOf}} {
		t.Run(string(tc.kind), func(t *testing.T) { checkCheckpoints(t, tc.kind, tc.make) })
	}
}

// checkCheckpoints is TestCheckpoints for one kind.
func checkCheckpoints(t *testing.T, kind Kind, build func(*testing.T, [][]byte) ([]byte, []int64)) {
	t.Helper()
	parts := chunks()
	whole := bytes.Join(parts, nil)
	layer, starts := build(t, parts)
	got, cps := readFrom(t, layer, kind, Checkpoint{})
	if !bytes.Equal(got, whole) {
		t.Fatalf("%d bytes, want %d", len(got), len(whole))
	}
	// Every member past the first starts one, CheckpointGap after the last told at least.
	var want []Checkpoint
	out, last := int64(0), int64(0)
	for i, p := range parts {
		if i > 0 && out-last >= CheckpointGap {
			want = append(want, Checkpoint{In: starts[i], Out: out})
			last = out
		}
		out += int64(len(p))
	}
	if !sameCheckpoints(cps, want) {
		t.Fatalf("checkpoints %+v, want %+v", cps, want)
	}
	for i, c := range cps {
		// From a checkpoint: the rest of the stream, and the later checkpoints where they are in
		// the layer.
		rest, later := readFrom(t, layer[c.In:], kind, c)
		if !bytes.Equal(rest, whole[c.Out:]) || !sameCheckpoints(later, want[i+1:]) {
			t.Errorf("from %+v: %d bytes, met %+v; want %d and %+v", c, len(rest), later, len(whole)-int(c.Out), want[i+1:])
		}
	}
}

// sameCheckpoints compares checkpoints by place: In, Bits, Out, and the window's length.
func sameCheckpoints(a, b []Checkpoint) bool {
	return slices.EqualFunc(a, b, func(x, y Checkpoint) bool {
		return x.In == y.In && x.Bits == y.Bits && x.Out == y.Out && len(x.Window) == len(y.Window)
	})
}

// readFrom decompresses layer, which starts at the checkpoint at, whole: what it gives, and the
// checkpoints it tells.
func readFrom(t *testing.T, layer []byte, kind Kind, at Checkpoint) ([]byte, []Checkpoint) {
	t.Helper()
	var cps []Checkpoint
	plain, done, err := DecompressFrom(bytes.NewReader(layer), kind, at, func(c Checkpoint) { cps = append(cps, c) })
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	got, err := io.ReadAll(plain)
	if err != nil {
		t.Fatalf("from %+v: %v", at, err)
	}
	return got, cps
}

// TestCheckpointsOdd: a zstd frame of a one-byte content size; a tar from an offset; no zip.
func TestCheckpointsOdd(t *testing.T) {
	// A frame by hand with a one-byte content size (single segment, size flag 0) and a raw block.
	hand := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x20, 5, 1 | 0<<1 | 5<<3, 0, 0, 'h', 'e', 'l', 'l', 'o'}
	plain, done, err := DecompressFrom(bytes.NewReader(hand), KindTarZstd, Checkpoint{}, func(Checkpoint) {})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(plain); err != nil || string(got) != "hello" {
		t.Errorf("a frame with a one-byte size: %q, %v", got, err)
	}
	done()

	tarStream := []byte("a tar is its own stream")
	plain, _, err = DecompressFrom(bytes.NewReader(tarStream[2:]), KindTar, Checkpoint{In: 2, Out: 2}, nil)
	if got, _ := io.ReadAll(plain); err != nil || !bytes.Equal(got, tarStream[2:]) {
		t.Errorf("tar from 2: %q, %v", got, err)
	}
	if _, _, err := DecompressFrom(nil, KindZip, Checkpoint{}, nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("zip: %v, want ErrUnsupported", err)
	}
}

// TestCheckpointsCorrupt: a stream cut short, an unknown magic number, a reserved block type and
// a member that is not gzip are ErrCorrupt or the decoder's error, never a whole stream.
func TestCheckpointsCorrupt(t *testing.T) {
	parts := chunks()
	gz, _ := gzipMembersOf(t, parts)
	zs, starts := zstdFramesOf(t, parts)
	// A frame by hand: single segment, a content size of 5 in one byte, a last block of type 3.
	reserved := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x20, 5, 1 | 3<<1 | 5<<3, 0, 0, 'h', 'e', 'l', 'l', 'o'}
	for name, tc := range map[string]struct {
		kind  Kind
		layer []byte
	}{
		"gzip cut":         {KindTarGzip, gz[:len(gz)-20]},
		"gzip then junk":   {KindTarGzip, append(bytes.Clone(gz), "junk after the members"...)},
		"zstd cut":         {KindTarZstd, zs[:len(zs)-20]},
		"zstd bad magic":   {KindTarZstd, append(bytes.Clone(zs), 1, 2, 3, 4)},
		"zstd reserved":    {KindTarZstd, reserved},
		"zstd cut skip":    {KindTarZstd, zs[:starts[1]-2]},
		"zstd empty frame": {KindTarZstd, []byte{0x28, 0xb5, 0x2f, 0xfd}},
	} {
		plain, done, err := DecompressFrom(bytes.NewReader(tc.layer), tc.kind, Checkpoint{}, nil)
		if err == nil {
			_, err = io.ReadAll(plain)
			done()
		}
		if err == nil {
			t.Errorf("%s: read whole", name)
		}
	}
}

// TestWalkCheckpoints: a walk over a tar+gzip layer of a member per file, as eStargz writes one,
// lists what Walk lists and tells the members' starts; Entry.Sparse marks a sparse entry.
func TestWalkCheckpoints(t *testing.T) {
	var tarball bytes.Buffer
	tw := tar.NewWriter(&tarball)
	big := bytes.Repeat([]byte("x"), CheckpointGap)
	var cuts []int
	for _, name := range []string{"a", "b", "c"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(big)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(big); err != nil {
			t.Fatal(err)
		}
		if err := tw.Flush(); err != nil {
			t.Fatal(err)
		}
		cuts = append(cuts, tarball.Len())
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := tarball.Bytes()
	var parts [][]byte
	prev := 0
	for _, c := range append(cuts, len(raw)) {
		parts = append(parts, raw[prev:c])
		prev = c
	}
	layer, _ := gzipMembersOf(t, parts)
	var names []string
	var cps []Checkpoint
	err := WalkCheckpoints(context.Background(), bytes.NewReader(layer), KindTarGzip, int64(len(layer)), Limits{MaxRatio: 1 << 20},
		func(c Checkpoint) { cps = append(cps, c) },
		func(e Entry, _ io.Reader) error { names = append(names, e.Path); return nil })
	// Each file's member and the end's: all a gap apart.
	if err != nil || len(names) != 3 || len(cps) != 3 || cps[0].Out != int64(cuts[0]) || cps[2].Out != int64(cuts[2]) {
		t.Errorf("walk: %v, %v, checkpoints %+v (cuts %v)", names, err, cps, cuts)
	}
	if !entryOf(&tar.Header{Typeflag: tar.TypeGNUSparse}, 0, 0).Sparse ||
		!entryOf(&tar.Header{Typeflag: tar.TypeReg, PAXRecords: map[string]string{"GNU.sparse.major": "1"}}, 0, 0).Sparse ||
		entryOf(&tar.Header{Typeflag: tar.TypeReg, PAXRecords: map[string]string{"path": "x"}}, 0, 0).Sparse {
		t.Error("Sparse marks the wrong entries")
	}
}

// FuzzZstdFrames: no input makes the frame reader panic; a valid stream reads whole.
func FuzzZstdFrames(f *testing.F) {
	enc, _ := zstd.NewWriter(nil)
	f.Add(append(enc.EncodeAll([]byte("one frame"), nil), enc.EncodeAll(bytes.Repeat([]byte{0}, 1000), nil)...))
	f.Add([]byte{0x50, 0x2a, 0x4d, 0x18, 2, 0, 0, 0, 1, 2})
	f.Fuzz(func(_ *testing.T, b []byte) {
		plain, done, err := DecompressFrom(bytes.NewReader(b), KindTarZstd, Checkpoint{}, func(Checkpoint) {})
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(plain, 1<<20))
			done()
		}
	})
}

// bigPlain is a plain text of n bytes of many shapes, for the checkpoints inside a gzip member.
func bigPlain(n int) []byte {
	var b bytes.Buffer
	in := deflateInputs()
	for i := 0; b.Len() < n; i++ {
		b.Write(in["mixed"])
		b.Write(in["text"][:i%7*1000])
		b.Write(in["random"][:i%5*4000])
	}
	return b.Bytes()[:n]
}

// TestGzipBlockCheckpoints: a gzip stream of one member, or of large members, tells a checkpoint
// with a window at a deflate block's start WindowGap apart, and one at each member's start; read
// from any, it gives the rest of the stream, its next members included.
func TestGzipBlockCheckpoints(t *testing.T) {
	plain := bigPlain(20 << 20)
	one, _ := gzipMembersOf(t, [][]byte{plain})
	many, starts := gzipMembersOf(t, [][]byte{plain[:9<<20], plain[9<<20 : 18<<20], plain[18<<20:]})
	for name, layer := range map[string][]byte{"one member": one, "three members": many} {
		got, cps := readFrom(t, layer, KindTarGzip, Checkpoint{})
		if !bytes.Equal(got, plain) {
			t.Fatalf("%s: %d bytes, want %d", name, len(got), len(plain))
		}
		windows := 0
		for i, c := range cps {
			if i > 0 && c.Out-cps[i-1].Out < CheckpointGap {
				t.Errorf("%s: checkpoints %+v and %+v too close", name, cps[i-1], c)
			}
			if c.Window != nil {
				windows++
				if len(c.Window) != 1<<15 || !bytes.Equal(c.Window, plain[c.Out-1<<15:c.Out]) {
					t.Errorf("%s: the window of %d is not the 32 KiB before it", name, c.Out)
				}
			}
			rest, _ := readFrom(t, layer[c.In:], KindTarGzip, c)
			if !bytes.Equal(rest, plain[c.Out:]) {
				t.Errorf("%s from %d/%d: %d bytes, want %d", name, c.In, c.Bits, len(rest), len(plain)-int(c.Out))
			}
		}
		if windows < 3 {
			t.Errorf("%s: %d checkpoints with a window, want one per WindowGap", name, windows)
		}
		if name == "three members" && !slices.ContainsFunc(cps, func(c Checkpoint) bool { return c.Window == nil && c.In == starts[1] }) {
			t.Errorf("%s: no checkpoint at the second member's start %d: %+v", name, starts[1], cps)
		}
	}
}

// TestGzipDeepChecks: read deep from its start, a member whose trailer does not match its data is
// ErrCorrupt, as gzip.Reader says; every optional field of a header reads, its CRC checked.
func TestGzipDeepChecks(t *testing.T) {
	layer, _ := gzipMembersOf(t, [][]byte{[]byte("some data")})
	bad := bytes.Clone(layer)
	bad[len(bad)-5] ^= 1 // the CRC-32
	if _, err := readDeep(bad); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a wrong CRC: %v", err)
	}
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Header = gzip.Header{Name: "file.tar", Comment: "a comment", Extra: []byte("xx")}
	_, _ = w.Write([]byte("named"))
	_ = w.Close()
	if got, err := readDeep(b.Bytes()); err != nil || string(got) != "named" {
		t.Errorf("a header with extra, name and comment: %q, %v", got, err)
	}
	// FHCRC, which gzip.Writer does not write: the header by hand.
	hdr := []byte{0x1f, 0x8b, 8, 2, 0, 0, 0, 0, 0, 255}
	crc := crc32.ChecksumIEEE(hdr)
	body := deflateOf(t, []byte("hcrc"), 6)
	trailer := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE([]byte("hcrc"))), 4)
	low := uint16(crc) // #nosec G115 -- the low 16 bits are the header CRC
	good := slices.Concat(hdr, binary.LittleEndian.AppendUint16(nil, low), body, trailer)
	if got, err := readDeep(good); err != nil || string(got) != "hcrc" {
		t.Errorf("a header CRC: %q, %v", got, err)
	}
	wrong := slices.Concat(hdr, binary.LittleEndian.AppendUint16(nil, low+1), body, trailer)
	if _, err := readDeep(wrong); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a wrong header CRC: %v", err)
	}
	for name, l := range map[string][]byte{"empty": nil, "header only": {0x1f, 0x8b, 8, 0x20, 0, 0, 0, 0, 0, 0}, "short": {0x1f, 0x8b, 8}} {
		if _, err := readDeep(l); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// readDeep reads a gzip stream deep, from its start.
func readDeep(layer []byte) ([]byte, error) {
	plain, done, err := DecompressFrom(bytes.NewReader(layer), KindTarGzip, Checkpoint{}, func(Checkpoint) {})
	if err != nil {
		return nil, err
	}
	defer done()
	return io.ReadAll(plain)
}

// FuzzGzipDeep: read deep, any gzip stream gives what gzip.Reader gives, and an error where it has
// one.
func FuzzGzipDeep(f *testing.F) {
	var b bytes.Buffer
	for _, p := range []string{"one", "two members", ""} {
		w := gzip.NewWriter(&b)
		_, _ = w.Write([]byte(p))
		_ = w.Close()
		f.Add(bytes.Clone(b.Bytes()))
	}
	f.Fuzz(func(t *testing.T, layer []byte) {
		var want []byte
		z, wantErr := gzip.NewReader(bytes.NewReader(layer))
		if wantErr == nil {
			want, wantErr = io.ReadAll(io.LimitReader(z, 4<<20))
		}
		got, gotErr := readDeep(layer)
		if len(got) > 4<<20 {
			got = got[:4<<20]
		}
		if (wantErr == nil) != (gotErr == nil) || (wantErr == nil && !bytes.Equal(got, want)) {
			t.Fatalf("gzip: %d bytes, %v; deep: %d bytes, %v", len(want), wantErr, len(got), gotErr)
		}
	})
}
