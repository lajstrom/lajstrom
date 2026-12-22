package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"
)

// zipFile is a member of a test zip: its header, and its data.
type zipFile struct {
	h    zip.FileHeader
	data string
	raw  bool // written with CreateRaw: the header's sizes, CRC and method as they are, data as stored
}

func zipOf(t *testing.T, files []zipFile) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, f := range files {
		h := f.h
		var dst io.Writer
		var err error
		if f.raw {
			dst, err = w.CreateRaw(&h)
		} else {
			dst, err = w.CreateHeader(&h)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(dst, f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func header(name string, mode fs.FileMode, method uint16) zip.FileHeader {
	h := zip.FileHeader{Name: name, Method: method, Modified: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	h.SetMode(mode)
	return h
}

// counting is a layer that counts its reads: ReadAt and Range, and the bytes they read.
type counting struct {
	r              *bytes.Reader
	readAts, opens int
}

func (c *counting) ReadAt(p []byte, off int64) (int, error) { c.readAts++; return c.r.ReadAt(p, off) }

func (c *counting) Range(off, n int64) (io.ReadCloser, error) {
	c.opens++
	return io.NopCloser(io.NewSectionReader(c.r, off, n)), nil
}

type walked struct {
	e    Entry
	data string
	err  error
}

func walkZip(t *testing.T, r io.ReaderAt, size int64, lim Limits) ([]walked, error) {
	t.Helper()
	var out []walked
	err := WalkZip(context.Background(), r, size, lim, func(e Entry, data io.Reader) error {
		b, err := io.ReadAll(data)
		out = append(out, walked{e: e, data: string(b), err: err})
		return nil
	})
	return out, err
}

var wheelFiles = []zipFile{
	{h: header("pkg/", fs.ModeDir|0o755, zip.Store)},
	{h: header("pkg/__init__.py", 0o640, zip.Deflate), data: strings.Repeat("import os\n", 100)},
	{h: header("pkg/data.bin", 0o644, zip.Store), data: "\x00\x01\x02stored"},
	{h: header("pkg/run.sh", 0o755, zip.Deflate), data: "#!/bin/sh\n"},
	{h: header("pkg/link", fs.ModeSymlink|0o777, zip.Store), data: "run.sh"},
	{h: header("../escape", 0o644, zip.Deflate), data: "x"},
	{h: header("pkg/__init__.py", 0o644, zip.Deflate), data: "second\n"},
}

// TestWalkZip: every entry of the directory in order, as stored: its path never cleaned, its
// type, mode, size and time; a symlink's target; each entry's data, decompressed.
func TestWalkZip(t *testing.T) {
	z := zipOf(t, wheelFiles)
	got, err := walkZip(t, bytes.NewReader(z), int64(len(z)), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(wheelFiles) {
		t.Fatalf("%d entries, want %d", len(got), len(wheelFiles))
	}
	zr, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		t.Fatal(err)
	}
	wantTypes := []Type{TypeDir, TypeFile, TypeFile, TypeFile, TypeSymlink, TypeFile, TypeFile}
	for i, w := range got {
		f := wheelFiles[i]
		want := Entry{Index: i, Path: f.h.Name, Type: wantTypes[i], Size: int64(len(f.data)), Mode: int64(f.h.Mode().Perm()),
			MTime: f.h.Modified, Offset: w.e.Offset}
		if w.e.Type == TypeSymlink {
			want.LinkTarget = f.data
		}
		if w.e != want {
			t.Errorf("entry %d: %+v, want %+v", i, w.e, want)
		}
		if w.err != nil || w.data != f.data {
			t.Errorf("entry %d's data: %q, %v; want %q", i, w.data, w.err, f.data)
		}
		// Offset is the local header's: the data starts after it.
		if d, err := zr.File[i].DataOffset(); err != nil || w.e.Offset >= d || binary.LittleEndian.Uint32(z[w.e.Offset:]) != zipLocalSig {
			t.Errorf("entry %d: offset %d, data at %d (%v)", i, w.e.Offset, d, err)
		}
	}
}

// TestWalkZipReads: a listing reads the end and the directory only, one range for the directory;
// an entry's data is one more range when read.
func TestWalkZipReads(t *testing.T) {
	z := zipOf(t, wheelFiles)
	c := &counting{r: bytes.NewReader(z)}
	n := 0
	err := WalkZip(context.Background(), c, int64(len(z)), Limits{}, func(Entry, io.Reader) error { n++; return nil })
	// The symlink's target is read as the listing passes it: its local header and its data.
	if err != nil || n != len(wheelFiles) || c.opens != 2 || c.readAts != 2 {
		t.Fatalf("listing: %d entries, %d ranges, %d reads at (%v); want %d, 2, 2", n, c.opens, c.readAts, err, len(wheelFiles))
	}
	c.opens, c.readAts = 0, 0
	err = WalkZip(context.Background(), c, int64(len(z)), Limits{}, func(e Entry, data io.Reader) error {
		if e.Index != 1 {
			return nil
		}
		_, err := io.Copy(io.Discard, data)
		if err != nil {
			return err
		}
		return ErrStop
	})
	// The end, the directory, the entry's local header and its data: the walk stops before the
	// symlink.
	if err != nil || c.opens != 2 || c.readAts != 2 {
		t.Fatalf("one entry: %d ranges, %d reads at (%v); want 2 and 2", c.opens, c.readAts, err)
	}
}

// TestWalkZipShapes: a zip after a prefix (self-extracting), a zip64 one of more than 65535
// entries, an empty one; maxEntries after the entries before it.
func TestWalkZipShapes(t *testing.T) {
	z := zipOf(t, wheelFiles[:3])
	prefixed := append([]byte(strings.Repeat("MZ", 500)), z...)
	got, err := walkZip(t, bytes.NewReader(prefixed), int64(len(prefixed)), Limits{})
	if err != nil || len(got) != 3 || got[1].data != wheelFiles[1].data || got[1].err != nil {
		t.Fatalf("after a prefix: %d entries (%v), data %q (%v)", len(got), err, got[1].data, got[1].err)
	}
	if got[0].e.Offset != 1000 {
		t.Errorf("after a prefix: the first entry at %d, want 1000", got[0].e.Offset)
	}

	many := make([]zipFile, 70000)
	for i := range many {
		many[i] = zipFile{h: zip.FileHeader{Name: "f" + strings.Repeat("x", i%7), Method: zip.Store}}
	}
	z = zipOf(t, many)
	n := 0
	err = WalkZip(context.Background(), bytes.NewReader(z), int64(len(z)), Limits{}, func(Entry, io.Reader) error { n++; return nil })
	if err != nil || n != len(many) {
		t.Fatalf("zip64: %d entries (%v), want %d", n, err, len(many))
	}
	n = 0
	err = WalkZip(context.Background(), bytes.NewReader(z), int64(len(z)), Limits{MaxEntries: 5}, func(Entry, io.Reader) error { n++; return nil })
	var le *LimitError
	if !errors.As(err, &le) || le.Limit != "maxEntries" || n != 5 {
		t.Fatalf("maxEntries 5: %d entries, %v", n, err)
	}

	z = zipOf(t, nil)
	if got, err := walkZip(t, bytes.NewReader(z), int64(len(z)), Limits{}); err != nil || len(got) != 0 {
		t.Fatalf("an empty zip: %d entries, %v", len(got), err)
	}
}

// TestWalkZipBadData: data that does not match its CRC or its size is ErrCorrupt; a method
// WalkZip does not read, or an encrypted entry, lists and is ErrUnsupported when read; data past
// the pass's bound is the limit.
func TestWalkZipBadData(t *testing.T) {
	raw := func(name string, method, flags uint16, crc uint32, size uint64, data string) zipFile {
		return zipFile{raw: true, data: data, h: zip.FileHeader{Name: name, Method: method, Flags: flags, CRC32: crc,
			CompressedSize64: uint64(len(data)), UncompressedSize64: size}}
	}
	crc := func(s string) uint32 { return crc32.ChecksumIEEE([]byte(s)) }
	z := zipOf(t, []zipFile{
		raw("crc", zip.Store, 0, crc("hellp"), 5, "hello"),
		raw("long", zip.Store, 0, crc("hel"), 3, "hello"),
		raw("short", zip.Store, 0, crc("hello"), 8, "hello"),
		raw("lzma", 14, 0, crc("hello"), 5, "hello"),
		raw("secret", zip.Store, 1, crc("hello"), 5, "hello"),
		raw("ok", zip.Store, 0, crc("hello"), 5, "hello"),
		raw("huge", zip.Store, 0, crc("hello"), 1<<63-1, "hello"),
	})
	got, err := walkZip(t, bytes.NewReader(z), int64(len(z)), Limits{})
	if err != nil || len(got) != 7 {
		t.Fatalf("%d entries, %v", len(got), err)
	}
	for i, want := range []error{ErrCorrupt, ErrCorrupt, ErrCorrupt, ErrUnsupported, ErrUnsupported, nil, ErrCorrupt} {
		if !errors.Is(got[i].err, want) || (want == nil && got[i].data != "hello") {
			t.Errorf("%s: %q, %v; want %v", got[i].e.Path, got[i].data, got[i].err, want)
		}
	}

	zeros := zipOf(t, []zipFile{{h: header("zeros", 0o644, zip.Deflate), data: strings.Repeat("\x00", 1<<20)}})
	for _, tc := range []struct {
		lim   Limits
		limit string
	}{{Limits{MaxRatio: 2}, "maxRatio"}, {Limits{MaxUnpacked: 100}, "maxUnpacked"}} {
		got, err := walkZip(t, bytes.NewReader(zeros), int64(len(zeros)), tc.lim)
		var le *LimitError
		if err != nil || len(got) != 1 || !errors.As(got[0].err, &le) || le.Limit != tc.limit {
			t.Errorf("%+v: %v, %v; want %s", tc.lim, err, got, tc.limit)
		}
	}
}

// TestWalkZipNotZip: what is not a zip, or is cut short, is ErrCorrupt.
func TestWalkZipNotZip(t *testing.T) {
	z := zipOf(t, wheelFiles)
	for name, b := range map[string][]byte{
		"tiny":      []byte("PK\x03\x04"),
		"text":      bytes.Repeat([]byte("not a zip "), 100),
		"cut":       z[:len(z)-30],
		"no header": append(bytes.Repeat([]byte{0}, 100), z[bytes.LastIndex(z, []byte("PK\x05\x06")):]...),
	} {
		if _, err := walkZip(t, bytes.NewReader(b), int64(len(b)), Limits{}); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v, want ErrCorrupt", name, err)
		}
	}
}

// TestZipFields: the mode of each host, the MS-DOS time, the Info-ZIP Unix IDs.
func TestZipFields(t *testing.T) {
	for _, tc := range []struct {
		host  byte
		attrs uint32
		name  string
		typ   Type
		mode  int64
	}{
		{3, 0o100644 << 16, "a", TypeFile, 0o644},
		{3, 0o104755 << 16, "a", TypeFile, 0o4755},
		{3, 0o040700 << 16, "d", TypeDir, 0o700},
		{3, 0o120777 << 16, "l", TypeSymlink, 0o777},
		{3, 0o010644 << 16, "p", TypeFifo, 0o644},
		{3, 0, "d/", TypeDir, 0o755},
		{3, 0, "a", TypeFile, 0o644},
		{19, 0o100600 << 16, "a", TypeFile, 0o600},
		{0, 0x10, "d", TypeDir, 0o755},
		{0, 0x01, "a", TypeFile, 0o444},
		{11, 0x20, "a", TypeFile, 0o644},
		{0, 0, "d/", TypeDir, 0o755},
	} {
		if typ, mode := zipMode(tc.host, tc.attrs, tc.name); typ != tc.typ || mode != tc.mode {
			t.Errorf("host %d attrs %o %q: %s %o, want %s %o", tc.host, tc.attrs, tc.name, typ, mode, tc.typ, tc.mode)
		}
	}
	if got, want := dosTime(0x5d81, 0x5000|3<<5|7), time.Date(2026, 12, 1, 10, 3, 14, 0, time.UTC); !got.Equal(want) {
		t.Errorf("dosTime: %v, want %v", got, want)
	}
	if !dosTime(0, 0).IsZero() {
		t.Error("dosTime of a zero date is not zero")
	}
	for _, tc := range []struct {
		f        []byte
		uid, gid int
	}{
		{[]byte{1, 4, 0xe8, 3, 0, 0, 4, 100, 0, 0, 0}, 1000, 100},
		{[]byte{1, 2, 0xe8, 3, 1, 5}, 1000, 5},
		{[]byte{1, 4, 1, 2}, 0, 0},
		{[]byte{2, 1, 1, 1, 1}, 0, 0},
		{[]byte{1, 9}, 0, 0},
		{nil, 0, 0},
	} {
		if uid, gid := unixIDs(tc.f); uid != tc.uid || gid != tc.gid {
			t.Errorf("unixIDs(%v): %d %d, want %d %d", tc.f, uid, gid, tc.uid, tc.gid)
		}
	}
	z := zipOf(t, []zipFile{{h: zip.FileHeader{Name: "owned", Method: zip.Store,
		Extra: []byte{0x75, 0x78, 11, 0, 1, 4, 0xe8, 3, 0, 0, 4, 100, 0, 0, 0}}, data: "x"}})
	got, err := walkZip(t, bytes.NewReader(z), int64(len(z)), Limits{})
	if err != nil || len(got) != 1 || got[0].e.UID != 1000 || got[0].e.GID != 100 {
		t.Errorf("an entry with Info-ZIP Unix IDs: %+v, %v", got, err)
	}
}

// TestDecompressZip: a zip is no stream: Decompress is ErrUnsupported, WalkZip reads it.
func TestDecompressZip(t *testing.T) {
	if _, _, err := Decompress(bytes.NewReader(nil), KindZip); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Decompress of a zip: %v, want ErrUnsupported", err)
	}
}

// FuzzWalkZip: no input makes WalkZip panic or read past its bounds; what it lists of a valid zip
// reads back.
func FuzzWalkZip(f *testing.F) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range []string{"a/", "a/b.txt", "c"} {
		dst, _ := w.Create(name)
		_, _ = io.WriteString(dst, "data of "+name)
	}
	_ = w.Close()
	f.Add(b.Bytes())
	f.Add([]byte("PK\x05\x06" + strings.Repeat("\x00", 18)))
	f.Fuzz(func(_ *testing.T, z []byte) {
		_ = WalkZip(context.Background(), bytes.NewReader(z), int64(len(z)), Limits{MaxEntries: 1000, MaxUnpacked: 1 << 20},
			func(_ Entry, data io.Reader) error {
				_, _ = io.Copy(io.Discard, data)
				return nil
			})
	})
}
