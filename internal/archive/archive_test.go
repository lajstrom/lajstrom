package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/klauspost/compress/zstd"
)

// hdr is a tar entry of a test archive, its data with it.
type hdr struct {
	h    tar.Header
	data string
}

func tarOf(t *testing.T, entries []hdr) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := e.h
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.data))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gzipOf(t *testing.T, b []byte) []byte {
	t.Helper()
	var o bytes.Buffer
	w := gzip.NewWriter(&o)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return o.Bytes()
}

func zstdOf(t *testing.T, b []byte) []byte {
	t.Helper()
	w, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	return w.EncodeAll(b, nil)
}

// seen is what a walk gave fn: each entry and the data fn read.
type seen struct {
	Entry
	Data string
}

func walk(t *testing.T, b []byte, kind Kind, lim Limits) ([]seen, error) {
	t.Helper()
	var out []seen
	err := Walk(context.Background(), bytes.NewReader(b), kind, int64(len(b)), lim, func(e Entry, r io.Reader) error {
		d, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		out = append(out, seen{e, string(d)})
		return nil
	})
	return out, err
}

func TestKindOf(t *testing.T) {
	tarHead := make([]byte, 512)
	copy(tarHead[257:], "ustar")
	for _, tc := range []struct {
		mt   string
		head []byte
		want Kind
	}{
		{"application/vnd.oci.image.layer.v1.tar+gzip", nil, KindTarGzip},
		{"application/vnd.oci.image.layer.v1.tar+gzip+encrypted", nil, KindTarGzip},
		{"application/vnd.oci.image.layer.nondistributable.v1.tar+gzip", nil, KindTarGzip},
		{"application/vnd.docker.image.rootfs.diff.tar.gzip", nil, KindTarGzip},
		{"application/vnd.oci.image.layer.v1.tar+zstd", nil, KindTarZstd},
		{"application/vnd.oci.image.layer.v1.tar", nil, KindTar},
		{"application/vnd.lajstrom.npm.tarball.v1.tar+gzip", nil, KindTarGzip},
		{"application/vnd.lajstrom.raw.file.v1", []byte{0x1f, 0x8b, 8}, KindTarGzip},
		{"application/octet-stream", []byte{0x28, 0xb5, 0x2f, 0xfd, 0}, KindTarZstd},
		{"application/octet-stream", tarHead, KindTar},
		{"application/vnd.lajstrom.deb.package.v1", []byte("!<arch>\n"), KindNone},
		{"application/vnd.lajstrom.pypi.wheel.v1+zip", []byte("PK\x03\x04"), KindZip},
		{"application/vnd.lajstrom.pypi.sdist.v1+zip", nil, KindZip},
		{"application/zip", nil, KindZip},
		{"application/java-archive", nil, KindZip},
		{"application/epub+zip", nil, KindZip},
		{"application/vnd.lajstrom.maven.artifact.v1", []byte("PK\x03\x04\x14\x00"), KindZip},
		{"application/vnd.lajstrom.raw.file.v1", []byte("PK\x05\x06"), KindZip},
		{"application/vnd.lajstrom.rpm.package.v1", []byte{0xed, 0xab, 0xee, 0xdb}, KindNone},
	} {
		if got := KindOf(tc.mt, tc.head); got != tc.want {
			t.Errorf("KindOf(%q, %q) = %q, want %q", tc.mt, tc.head, got, tc.want)
		}
	}
}

// TestWalkEntries: every entry as the archive stores it, in its order, in each kind: paths never
// cleaned, a name twice, whiteouts, links, and the offset of each entry's data in the
// uncompressed stream.
func TestWalkEntries(t *testing.T) {
	entries := []hdr{
		{h: tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{h: tar.Header{Name: "etc/app.conf", Uid: 1000, Gid: 1000}, data: "port=80\n"},
		{h: tar.Header{Name: "../escape"}, data: "x"},
		{h: tar.Header{Name: "/abs/path"}, data: "y"},
		{h: tar.Header{Name: "etc/app.conf"}, data: "port=8080\n"},
		{h: tar.Header{Name: "app/.wh..env"}},
		{h: tar.Header{Name: "cache/.wh..wh..opq"}},
		{h: tar.Header{Name: "bin/sh", Typeflag: tar.TypeSymlink, Linkname: "/bin/busybox"}},
		{h: tar.Header{Name: "bin/ash", Typeflag: tar.TypeLink, Linkname: "bin/sh"}},
		{h: tar.Header{Name: "dev/null", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}},
		{h: tar.Header{Name: strings.Repeat("long/", 40) + "name"}, data: "pax"},
	}
	plain := tarOf(t, entries)
	for _, tc := range []struct {
		kind Kind
		b    []byte
	}{
		{KindTar, plain}, {KindTarGzip, gzipOf(t, plain)}, {KindTarZstd, zstdOf(t, plain)},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			got, err := walk(t, tc.b, tc.kind, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(entries) {
				t.Fatalf("%d entries, want %d", len(got), len(entries))
			}
			want := []struct {
				path, link string
				typ        Type
				wh         Whiteout
			}{
				{"etc/", "", TypeDir, ""}, {"etc/app.conf", "", TypeFile, ""}, {"../escape", "", TypeFile, ""},
				{"/abs/path", "", TypeFile, ""}, {"etc/app.conf", "", TypeFile, ""},
				{"app/.wh..env", "", TypeFile, WhiteoutFile}, {"cache/.wh..wh..opq", "", TypeFile, WhiteoutOpaque},
				{"bin/sh", "/bin/busybox", TypeSymlink, ""}, {"bin/ash", "bin/sh", TypeHardlink, ""},
				{"dev/null", "", TypeChar, ""}, {strings.Repeat("long/", 40) + "name", "", TypeFile, ""},
			}
			for i, g := range got {
				w := want[i]
				if g.Index != i || g.Path != w.path || g.LinkTarget != w.link || g.Type != w.typ || g.Whiteout != w.wh {
					t.Errorf("entry %d: %+v, want index %d %+v", i, g.Entry, i, w)
				}
				if g.Data != entries[i].data {
					t.Errorf("entry %d: data %q, want %q", i, g.Data, entries[i].data)
				}
				// The offset points at the entry's data in the uncompressed stream.
				if d := plain[g.Offset : g.Offset+g.Size]; string(d) != entries[i].data {
					t.Errorf("entry %d: at offset %d the stream has %q, want %q", i, g.Offset, d, entries[i].data)
				}
			}
			if got[1].UID != 1000 || got[1].Mode != 0o644 {
				t.Errorf("etc/app.conf: uid %d mode %o", got[1].UID, got[1].Mode)
			}
		})
	}
}

// TestWalkLimits: each limit ends the pass with the key it reached, after the entries before it.
func TestWalkLimits(t *testing.T) {
	zeros := strings.Repeat("\x00", 1<<20)
	three := tarOf(t, []hdr{{h: tar.Header{Name: "a"}, data: "1"}, {h: tar.Header{Name: "b"}, data: "2"}, {h: tar.Header{Name: "c"}, data: "3"}})
	big := tarOf(t, []hdr{{h: tar.Header{Name: "small"}, data: "s"}, {h: tar.Header{Name: "zeros"}, data: zeros}})
	long := tarOf(t, []hdr{{h: tar.Header{Name: "ok"}, data: "1"}, {h: tar.Header{Name: strings.Repeat("n", 8<<10)}, data: "2"}})
	for _, tc := range []struct {
		name   string
		b      []byte
		kind   Kind
		lim    Limits
		limit  string
		before int
	}{
		{"entries", three, KindTar, Limits{MaxEntries: 2}, "maxEntries", 2},
		{"unpacked", big, KindTar, Limits{MaxUnpacked: 64 << 10}, "maxUnpacked", 1},
		{"zero is the default", three, KindTar, Limits{}, "", 3},
		{"ratio", gzipOf(t, big), KindTarGzip, Limits{MaxUnpacked: 1 << 30, MaxRatio: 50}, "maxRatio", 1},
		{"unpacked under the ratio", gzipOf(t, big), KindTarGzip, Limits{MaxUnpacked: 64 << 10, MaxRatio: 1 << 20}, "maxUnpacked", 1},
		{"header", long, KindTar, Limits{MaxHeader: 4 << 10}, "maxHeader", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := walk(t, tc.b, tc.kind, tc.lim)
			var le *LimitError
			switch {
			case tc.limit == "" && err != nil:
				t.Fatalf("err %v, want none", err)
			case tc.limit != "" && (!errors.As(err, &le) || le.Limit != tc.limit):
				t.Fatalf("err %v, want the limit %s", err, tc.limit)
			}
			if len(got) != tc.before {
				t.Errorf("%d entries before the limit, want %d", len(got), tc.before)
			}
		})
	}
	// Within every limit, the same archives read whole.
	for _, b := range [][]byte{three, big, long} {
		if _, err := walk(t, b, KindTar, DefaultLimits()); err != nil {
			t.Errorf("default limits: %v", err)
		}
	}
}

func TestWalkStopsAndFails(t *testing.T) {
	b := tarOf(t, []hdr{{h: tar.Header{Name: "a"}, data: "1"}, {h: tar.Header{Name: "b"}, data: "2"}})
	n := 0
	err := Walk(context.Background(), bytes.NewReader(b), KindTar, int64(len(b)), DefaultLimits(), func(Entry, io.Reader) error {
		n++
		return ErrStop
	})
	if err != nil || n != 1 {
		t.Errorf("ErrStop: err %v after %d entries, want nil after 1", err, n)
	}
	mine := errors.New("mine")
	if err := Walk(context.Background(), bytes.NewReader(b), KindTar, int64(len(b)), DefaultLimits(), func(Entry, io.Reader) error { return mine }); !errors.Is(err, mine) {
		t.Errorf("fn's error: %v", err)
	}
	for _, tc := range []struct {
		name string
		b    []byte
		kind Kind
		want error
	}{
		{"not gzip", b, KindTarGzip, ErrCorrupt},
		{"not tar", gzipOf(t, []byte(strings.Repeat("x", 1024))), KindTarGzip, ErrCorrupt},
		{"cut in a header", b[:1024+100], KindTar, ErrCorrupt},
		{"no kind", b, KindNone, ErrUnsupported},
	} {
		if _, err := walk(t, tc.b, tc.kind, DefaultLimits()); !errors.Is(err, tc.want) {
			t.Errorf("%s: err %v, want %v", tc.name, err, tc.want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Walk(ctx, bytes.NewReader(b), KindTar, int64(len(b)), DefaultLimits(), func(Entry, io.Reader) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

func TestDefaultLimits(t *testing.T) {
	want := Limits{MaxUnpacked: 32 << 30, MaxRatio: 200, MaxEntries: 1_000_000, MaxHeader: 1 << 20}
	if d := cmp.Diff(want, DefaultLimits()); d != "" {
		t.Error(d)
	}
}
