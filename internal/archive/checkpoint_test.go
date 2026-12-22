package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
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
	if !slices.Equal(cps, want) {
		t.Fatalf("checkpoints %+v, want %+v", cps, want)
	}
	for i, c := range cps {
		// From a checkpoint: the rest of the stream, and the later checkpoints where they are in
		// the layer.
		rest, later := readFrom(t, layer[c.In:], kind, c)
		if !bytes.Equal(rest, whole[c.Out:]) || !slices.Equal(later, want[i+1:]) {
			t.Errorf("from %+v: %d bytes, met %+v; want %d and %+v", c, len(rest), later, len(whole)-int(c.Out), want[i+1:])
		}
	}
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
