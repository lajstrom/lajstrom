package gomod

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/module"
	xzip "golang.org/x/mod/zip"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/testutil"
)

var lib = module.Version{Path: "example.com/lib", Version: "v1.0.0"}

// zipFile is an entry of zipWith: size is what the directory claims when it is not 0, of a file
// without data.
type zipFile struct {
	name string
	body string
	size uint64
	mode fs.FileMode
}

// zipWith is a zip of the files, their names as given.
func zipWith(t testing.TB, files ...zipFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		h := &zip.FileHeader{Name: f.name, Method: zip.Store, CompressedSize64: uint64(len(f.body)), UncompressedSize64: max(f.size, uint64(len(f.body))),
			CRC32: crc32.ChecksumIEEE([]byte(f.body))}
		if f.mode != 0 {
			h.SetMode(f.mode)
		}
		w, err := zw.CreateRaw(h)
		must(t, err)
		_, err = io.WriteString(w, f.body)
		must(t, err)
	}
	must(t, zw.Close())
	return buf.Bytes()
}

func read(ctx context.Context, b []byte) (moduleZip, error) {
	return readZip(ctx, bytes.NewReader(b), int64(len(b)), lib)
}

// goAccepts reports whether the go command takes the zip b as lib's, by the package it uses.
func goAccepts(t *testing.T, b []byte) bool {
	t.Helper()
	name := filepath.Join(t.TempDir(), "module.zip")
	must(t, os.WriteFile(name, b, 0o600))
	cf, err := xzip.CheckZip(lib, name)
	return err == nil && cf.Err() == nil
}

func TestReadZip(t *testing.T) {
	const pre = "example.com/lib@v1.0.0/"
	fixture, _ := testutil.GoModule(testutil.GoModuleOptions{Dirs: true})
	for _, c := range []struct {
		name  string
		zip   []byte
		goMod string // "-" for none
		dir   string
	}{
		{"the fixture", fixture, "module example.com/lib\n\ngo 1.22\n", pre},
		{"no go.mod", zipWith(t, zipFile{name: pre + "lib.go", body: "package lib\n"}), "-", ""},
		{"an empty go.mod", zipWith(t, zipFile{name: pre + "go.mod"}), "", ""},
		{"directories", zipWith(t, zipFile{name: pre}, zipFile{name: pre + "a/", mode: fs.ModeDir | 0o755}, zipFile{name: pre + "a/b/"},
			zipFile{name: pre + "a/b/x.go"}, zipFile{name: pre + "a/y.go"}), "-", pre + "a/b/"},
		{"the sizes at the bounds", zipWith(t, zipFile{name: pre + "LICENSE", size: maxLicense}, zipFile{name: pre + "a", size: maxZip - maxLicense}), "-", ""},
	} {
		got, err := read(t.Context(), c.zip)
		if err != nil || (got.goMod == nil) != (c.goMod == "-") || got.goMod != nil && string(got.goMod) != c.goMod || got.dir != c.dir {
			t.Errorf("%s: %+v, %v, want %q, %q", c.name, got, err, c.goMod, c.dir)
		}
		if !goAccepts(t, c.zip) {
			t.Errorf("%s: the go command refuses it", c.name)
		}
	}
}

// TestReadZipRefuses: what the go command refuses in a module zip is refused, as invalid, and
// with a reason.
func TestReadZipRefuses(t *testing.T) {
	const pre = "example.com/lib@v1.0.0/"
	ok := zipFile{name: pre + "lib.go", body: "package lib\n"}
	good := zipWith(t, ok)
	for _, c := range []struct {
		name string
		zip  []byte
		says string
		// ours is a rule that the go command does not have.
		ours bool
	}{
		{"no zip", []byte("not a zip, but long enough to be one"), "zip", false},
		{"cut short", good[:len(good)-30], "zip", false},
		{"no file", zipWith(t, zipFile{name: pre}), "has no file", true},
		{"another module", zipWith(t, ok, zipFile{name: "example.com/other@v1.0.0/x.go"}), "is not below", false},
		{"another version", zipWith(t, zipFile{name: "example.com/lib@v1.0.1/x.go"}), "is not below", false},
		{"no prefix", zipWith(t, zipFile{name: "go.mod"}), "is not below", false},
		{"a directory above", zipWith(t, zipFile{name: "example.com/"}, ok), "is not below", false},
		{"out of the directory", zipWith(t, zipFile{name: pre + "../evil.go"}), "evil.go", false},
		{"an absolute name", zipWith(t, zipFile{name: pre + "/etc/passwd"}), "passwd", false},
		{"a backslash", zipWith(t, zipFile{name: pre + `a\b.go`}), "b.go", false},
		{"a name of Windows", zipWith(t, zipFile{name: pre + "aux.go"}), "aux.go", false},
		{"two spellings", zipWith(t, ok, zipFile{name: pre + "Lib.go"}), "differ in case only", false},
		{"two spellings of a directory", zipWith(t, zipFile{name: pre + "a/x.go"}, zipFile{name: pre + "A/y.go"}), "differ in case only", false},
		{"two spellings that fold", zipWith(t, zipFile{name: pre + "k.go"}, zipFile{name: pre + "\u212a.go"}), "", false},
		{"one name twice", zipWith(t, ok, ok), "twice", false},
		{"a file and a directory", zipWith(t, zipFile{name: pre + "a"}, zipFile{name: pre + "a/x.go"}), "twice", false},
		{"a directory and a file", zipWith(t, zipFile{name: pre + "a/x.go"}, zipFile{name: pre + "a"}), "twice", false},
		{"a nested go.mod", zipWith(t, zipFile{name: pre + "sub/go.mod"}), "at its root", false},
		{"GO.MOD", zipWith(t, zipFile{name: pre + "GO.MOD"}), "at its root", false},
		{"a symlink", zipWith(t, zipFile{name: pre + "link", body: "lib.go", mode: fs.ModeSymlink | 0o777}), "no regular file", true},
		{"a go.mod over the bound", zipWith(t, zipFile{name: pre + "go.mod", body: strings.Repeat("/", maxGoMod+1)}), "go.mod is", true},
		{"a LICENSE over the bound", zipWith(t, zipFile{name: pre + "LICENSE", size: maxLicense + 1}), "LICENSE is", false},
		{"files over the bound", zipWith(t, zipFile{name: pre + "a", size: maxZip}, zipFile{name: pre + "b", size: 1}), "more than", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := read(t.Context(), c.zip); !errors.Is(err, format.ErrInvalid) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%v, want ErrInvalid with %q", err, c.says)
			}
			if goAccepts(t, c.zip) != c.ours {
				t.Errorf("the go command takes it: %v", !c.ours)
			}
		})
	}
	if _, err := readZip(t.Context(), bytes.NewReader(nil), maxZip+1, lib); !errors.Is(err, format.ErrInvalid) {
		t.Errorf("a zip over the bound: %v", err)
	}
}

// TestReadZipBounds: a directory of more names than a read holds is refused, whether they are
// entries, directories above an entry or long.
func TestReadZipBounds(t *testing.T) {
	const pre = "example.com/lib@v1.0.0/"
	many := make([]zipFile, 0, maxEntries+1)
	for i := range maxEntries + 1 {
		many = append(many, zipFile{name: fmt.Sprintf("%sf%d", pre, i)})
	}
	if _, err := read(t.Context(), zipWith(t, many...)); !errors.Is(err, format.ErrInvalid) {
		t.Errorf("%d entries: %v", len(many), err)
	}
	deep := make([]zipFile, 0, 1000)
	for i := range cap(deep) {
		deep = append(deep, zipFile{name: fmt.Sprintf("%sd%d%s", pre, i, strings.Repeat("/x", 400))})
	}
	if _, err := read(t.Context(), zipWith(t, deep...)); !errors.Is(err, format.ErrInvalid) || !strings.Contains(err.Error(), "more names") {
		t.Errorf("%d directories: %v", len(deep)*400, err)
	}
}

// TestReadZipFailure: a registry that fails is no invalid zip.
func TestReadZipFailure(t *testing.T) {
	broken := errors.New("the registry is away")
	if _, err := readZip(t.Context(), failingAt{broken}, 1000, lib); !errors.Is(err, broken) || errors.Is(err, format.ErrInvalid) {
		t.Errorf("%v, want the failure", err)
	}
}

type failingAt struct{ err error }

func (f failingAt) ReadAt([]byte, int64) (int, error) { return 0, f.err }

func TestModFile(t *testing.T) {
	odd := module.Version{Path: "example.com/a~b", Version: "v1.0.0"}
	for _, c := range []struct {
		m    module.Version
		in   []byte
		want string
	}{
		{lib, nil, "module example.com/lib\n"},
		{odd, nil, "module example.com/a~b\n"},
		{lib, []byte("module example.com/original\n"), "module example.com/original\n"},
		{lib, []byte{}, ""},
		{lib, []byte("module example.com/lib\n\ngo 9.99\n\nfuture directive\n"), "module example.com/lib\n\ngo 9.99\n\nfuture directive\n"},
	} {
		if got, err := modFile(c.in, c.m); err != nil || string(got) != c.want {
			t.Errorf("modFile(%q) = %q, %v, want %q", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"module \"", "module example.com/lib\nrequire (\n", "module \xff\xfe\n"} {
		if got, err := modFile([]byte(in), lib); !errors.Is(err, format.ErrInvalid) {
			t.Errorf("modFile(%q) = %q, %v, want ErrInvalid", in, got, err)
		}
	}
}

func FuzzReadZip(f *testing.F) {
	fixture, _ := testutil.GoModule(testutil.GoModuleOptions{Dirs: true})
	f.Add(fixture)
	f.Add(zipWith(f, zipFile{name: "example.com/lib@v1.0.0/a", size: 1 << 40}))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := read(t.Context(), b)
		if err != nil && !errors.Is(err, format.ErrInvalid) {
			t.Fatalf("%v is not ErrInvalid", err)
		}
		if len(got.goMod) > maxGoMod {
			t.Fatalf("a go.mod of %d bytes", len(got.goMod))
		}
	})
}
