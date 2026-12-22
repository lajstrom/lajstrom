package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/archive"
	"github.com/lajstrom/lajstrom/internal/provider/providertest"
)

// seekFiles are the files of a seek test layer: each past archive.CheckpointGap, so that each
// member or frame written per file starts a checkpoint.
func seekFiles() map[string][]byte {
	files := map[string][]byte{}
	for i, name := range []string{"a.txt", "b.bin", "c.txt"} {
		files[name] = bytes.Repeat([]byte(name+" line "+strconv.Itoa(i)+"\n"), archive.CheckpointGap/12+i)
	}
	return files
}

// seekLayer is a tar of seekFiles, compressed as kind: a gzip member or a zstd frame per file (and
// one for the end), as eStargz and zstd:chunked write them; a tar as it is.
func seekLayer(t *testing.T, kind archive.Kind) []byte {
	t.Helper()
	files := seekFiles()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	var cuts []int
	for _, name := range []string{"a.txt", "b.bin", "c.txt"} {
		must(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name])), Typeflag: tar.TypeReg}))
		_, err := tw.Write(files[name])
		must(t, err)
		must(t, tw.Flush())
		cuts = append(cuts, raw.Len())
	}
	must(t, tw.Close())
	if kind == archive.KindTar {
		return raw.Bytes()
	}
	var out bytes.Buffer
	prev := 0
	for _, c := range append(cuts, raw.Len()) {
		part := raw.Bytes()[prev:c]
		prev = c
		if kind == archive.KindTarGzip {
			w := gzip.NewWriter(&out)
			_, err := w.Write(part)
			must(t, err)
			must(t, w.Close())
			continue
		}
		enc, err := zstd.NewWriter(nil)
		must(t, err)
		out.Write(enc.EncodeAll(part, nil))
	}
	return out.Bytes()
}

// seekHandler is a handler over a fake registry holding layer, and the layer's descriptor.
func seekHandler(t *testing.T, layer []byte, mt string) (*handler, *browsed, ocispec.Descriptor, *providertest.Fake) {
	t.Helper()
	fake := &providertest.Fake{RegistryName: "local"}
	rr, err := fake.Repository(context.Background(), "raw/files/layer")
	must(t, err)
	d := ocispec.Descriptor{MediaType: mt, Digest: digest.FromBytes(layer), Size: int64(len(layer))}
	must(t, rr.Push(context.Background(), d, bytes.NewReader(layer)))
	return &handler{tocs: newTOCMemory(64 << 20), browse: archive.Limits{MaxRatio: 1 << 20}}, &browsed{prov: fake, name: "raw/files/layer"}, d, fake
}

// readAll gives what serveEntryAt sends of e.
func readAt(t *testing.T, h *handler, b *browsed, d ocispec.Descriptor, kind archive.Kind, e archive.Entry) ([]byte, error) {
	t.Helper()
	var got []byte
	err := h.serveEntryAt(context.Background(), b, d, kind, e, func(_ archive.Entry, r io.Reader) error {
		var err error
		got, err = io.ReadAll(r)
		return err
	})
	return got, err
}

// TestServeEntryAt: a file of a tar+gzip layer of a member per file, or a tar+zstd one of a frame
// per file, is read from the last checkpoint before it, which a pass kept; without one, from the
// start, and the read keeps those it met; a tar's is one range at its offset.
func TestServeEntryAt(t *testing.T) {
	files := seekFiles()
	for _, tc := range []struct {
		kind archive.Kind
		mt   string
	}{
		{archive.KindTarGzip, "application/vnd.oci.image.layer.v1.tar+gzip"},
		{archive.KindTarZstd, "application/vnd.oci.image.layer.v1.tar+zstd"},
		{archive.KindTar, "application/vnd.oci.image.layer.v1.tar"},
	} {
		layer := seekLayer(t, tc.kind)
		h, b, d, fake := seekHandler(t, layer, tc.mt)
		var entries []archive.Entry
		must(t, h.walkLayer(context.Background(), b, d, func(e archive.Entry, _ io.Reader) error { entries = append(entries, e); return nil }))
		cps := h.checkpointsOf(d)
		if tc.kind != archive.KindTar && len(cps) != 3 {
			t.Fatalf("%s: the pass kept %+v, want a checkpoint per member after the first", tc.kind, cps)
		}
		for _, e := range entries {
			before := len(fake.OpenBlobs())
			got, err := readAt(t, h, b, d, tc.kind, e)
			if err != nil || !bytes.Equal(got, files[e.Path]) {
				t.Errorf("%s %s: %d bytes, %v; want %d", tc.kind, e.Path, len(got), err, len(files[e.Path]))
			}
			reads := fake.OpenBlobs()[before:]
			want := "bytes=" + strconv.FormatInt(lastBefore(cps, e.Offset).In, 10) + "-"
			if tc.kind == archive.KindTar {
				want = "bytes=" + strconv.FormatInt(e.Offset, 10) + "-"
			}
			if len(reads) != 1 || !strings.HasPrefix(reads[0].Range, want) {
				t.Errorf("%s %s: read %+v, want one range from %s", tc.kind, e.Path, reads, want)
			}
		}
		if tc.kind == archive.KindTar {
			continue
		}
		fresh := &handler{tocs: newTOCMemory(64 << 20)}
		last := entries[len(entries)-1]
		if got, err := readAt(t, fresh, b, d, tc.kind, last); err != nil || !bytes.Equal(got, files[last.Path]) {
			t.Errorf("%s without checkpoints: %d bytes, %v", tc.kind, len(got), err)
		}
		if kept := fresh.checkpointsOf(d); len(kept) < 2 {
			t.Errorf("%s: a read from the start kept %+v", tc.kind, kept)
		}
	}
}

// TestServeEntryAtFails: an entry past the stream's end is 409; data shorter than its entry ends
// in io.ErrUnexpectedEOF.
func TestServeEntryAtFails(t *testing.T) {
	layer := seekLayer(t, archive.KindTarGzip)
	h, b, d, _ := seekHandler(t, layer, "application/vnd.oci.image.layer.v1.tar+gzip")
	var ce *clientError
	if _, err := readAt(t, h, b, d, archive.KindTarGzip, archive.Entry{Offset: 1 << 30, Size: 1}); !errors.As(err, &ce) {
		t.Errorf("past the end: %v, want a 409", err)
	}
	r := &exactReader{r: strings.NewReader("abc"), left: 5}
	if _, err := io.ReadAll(r); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("short data: %v", err)
	}
	if !seekable(archive.KindTarGzip, archive.Entry{}) || seekable(archive.KindTarGzip, archive.Entry{Sparse: true}) || seekable(archive.KindZip, archive.Entry{}) {
		t.Error("seekable")
	}
}

// TestCheckpointCodec: checkpoints read back as written; the last at or before an offset is found.
func TestCheckpointCodec(t *testing.T) {
	cps := []archive.Checkpoint{{In: 10, Out: 100}, {In: 30, Out: 400, Bits: 5, Window: []byte("the window")}, {In: 31, Out: 1 << 40}}
	got := decodeCheckpoints(encodeCheckpoints(cps))
	if len(got) != 3 || got[1].Bits != 5 || string(got[1].Window) != "the window" || got[2].Out != 1<<40 || got[2].Window != nil {
		t.Errorf("round trip: %+v", got)
	}
	if decodeCheckpoints([]byte{5, 1}) != nil || decodeCheckpoints(nil) != nil {
		t.Error("a broken encoding reads")
	}
	for off, want := range map[int64]int64{0: 0, 99: 0, 100: 100, 399: 100, 400: 400, 1 << 41: 1 << 40} {
		if got := lastBefore(cps, off); got.Out != want {
			t.Errorf("lastBefore(%d) = %+v, want the one at %d", off, got, want)
		}
	}
	h := &handler{tocs: newTOCMemory(1 << 20)}
	d := ocispec.Descriptor{Digest: digest.FromString("x")}
	h.keepCheckpoints(d, cps[1:])
	h.keepCheckpoints(d, cps[:2])
	if got := h.checkpointsOf(d); len(got) != 3 || got[0].Out != cps[0].Out || string(got[1].Window) != "the window" {
		t.Errorf("kept %+v, want the union in order", got)
	}
}

// TestGetLayerFileSeeks: …/file reads a tar layer's file through the seek path, a range of the
// blob, not a walk of the whole.
func TestGetLayerFileSeeks(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	base := versionPath + "/layers/" + f.sdistD.String() + "/file?variant=sdist&path=requests-2.0/.env"
	if rr := f.do(http.MethodGet, base, "", admin); rr.Code != http.StatusOK {
		t.Fatalf("the file: %d %s", rr.Code, rr.Body)
	}
	reads := f.fake.OpenBlobs()
	if last := reads[len(reads)-1]; last.Digest != f.sdistD || !strings.HasPrefix(last.Range, "bytes=0-") {
		t.Errorf("the file was read by %+v, want a range from the layer's only checkpoint", last)
	}
}

// TestServeEntryAtInsideMember: a file near the end of a layer of one gzip member, most images'
// layers, is read from a checkpoint inside the member, with its window, not from the start.
func TestServeEntryAtInsideMember(t *testing.T) {
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	files := map[string][]byte{}
	for i := range 12 {
		name := "f" + strconv.Itoa(i)
		files[name] = bytes.Repeat([]byte(name+": not much alike, line "+strconv.Itoa(i*i)+"\n"), 1<<20/30+i*1000)
		for j := range files[name] {
			files[name][j] ^= byte(j * i % 7)
		}
		must(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name])), Typeflag: tar.TypeReg}))
		_, err := tw.Write(files[name])
		must(t, err)
	}
	must(t, tw.Close())
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, err := zw.Write(raw.Bytes())
	must(t, err)
	must(t, zw.Close())
	h, b, d, fake := seekHandler(t, gz.Bytes(), "application/vnd.oci.image.layer.v1.tar+gzip")
	var entries []archive.Entry
	must(t, h.walkLayer(context.Background(), b, d, func(e archive.Entry, _ io.Reader) error { entries = append(entries, e); return nil }))
	cps := h.checkpointsOf(d)
	if len(cps) < 2 || cps[0].Window == nil {
		t.Fatalf("the pass kept %d checkpoints, want windows every 4 MiB of %d", len(cps), raw.Len())
	}
	last := entries[len(entries)-1]
	before := len(fake.OpenBlobs())
	got, err := readAt(t, h, b, d, archive.KindTarGzip, last)
	if err != nil || !bytes.Equal(got, files[last.Path]) {
		t.Fatalf("%s: %d bytes, %v", last.Path, len(got), err)
	}
	at := lastBefore(cps, last.Offset)
	if reads := fake.OpenBlobs()[before:]; at.In == 0 || len(reads) != 1 || !strings.HasPrefix(reads[0].Range, "bytes="+strconv.FormatInt(at.In, 10)+"-") {
		t.Errorf("read %+v, want one range from the checkpoint at %d", reads, at.In)
	}
}
