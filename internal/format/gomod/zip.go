package gomod

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/lajstrom/lajstrom/internal/archive"
	"github.com/lajstrom/lajstrom/internal/format"
)

// The bounds of a module zip. The go command takes a zip of at most 500 MiB, with at most 500 MiB
// of files, and a go.mod and a LICENSE of at most 16 MiB each
// (https://go.dev/ref/mod#zip-path-size-constraints); the go.mod is kept in the index, so it is
// held to 1 MiB here. The entries, and the bytes of their names, bound what a read holds in memory
// (#243).
const (
	maxZip     = 500 << 20
	maxLicense = 16 << 20
	maxGoMod   = 1 << 20
	maxEntries = 1 << 18
	maxNames   = 64 << 20
	maxNameLen = 4 << 10
)

// limits are those of the walk of readZip: what it unpacks is the go.mod, whatever its ratio.
var limits = archive.Limits{MaxEntries: maxEntries, MaxHeader: maxNameLen + 1<<10, MaxUnpacked: maxGoMod + 1, MaxRatio: maxGoMod}

const goModFile = "go.mod"

// moduleZip is what readZip reads of a module zip.
type moduleZip struct {
	goMod []byte // the go.mod at its root, nil when it has none
	dir   string // the name of an entry for a directory, "" when it has none
}

// readZip checks the zip r of size bytes against the rules of the module zip of m
// (https://go.dev/ref/mod#zip-files): every entry is below <path>@<version>/, a regular file with
// a name that the go command extracts on every system, or a directory; no two names differ in case
// only, a go.mod is at the root only, and the files are at most maxZip bytes together. It reads
// the zip's directory and the go.mod, and no other file. Errors wrap format.ErrInvalid, but a
// failure to read r.
func readZip(ctx context.Context, r io.ReaderAt, size int64, m module.Version) (moduleZip, error) {
	if size > maxZip {
		return moduleZip{}, fmt.Errorf("%w: the zip of %s is %d bytes, at most %d", format.ErrInvalid, m, size, maxZip)
	}
	z := &zipCheck{prefix: m.Path + "@" + m.Version + "/", seen: map[string]seenName{}}
	err := archive.WalkZip(ctx, r, size, limits, z.entry)
	var limit *archive.LimitError
	switch {
	case errors.As(err, &limit), errors.Is(err, archive.ErrCorrupt), errors.Is(err, archive.ErrUnsupported):
		return moduleZip{}, fmt.Errorf("%w: the zip of %s: %w", format.ErrInvalid, m, err)
	case err != nil:
		return moduleZip{}, fmt.Errorf("the zip of %s: %w", m, err)
	case z.files == 0:
		return moduleZip{}, fmt.Errorf("%w: the zip of %s has no file below %s", format.ErrInvalid, m, z.prefix)
	}
	return z.moduleZip, nil
}

// zipCheck is the state of readZip.
type zipCheck struct {
	moduleZip
	prefix   string
	files    int
	unpacked int64
	names    int                 // the bytes of the names in seen
	seen     map[string]seenName // by folded name, the files and every directory above them
}

// seenName is a name of the zip as it was spelled, and whether it is a directory.
type seenName struct {
	name string
	dir  bool
}

// entry checks one entry of the zip.
func (z *zipCheck) entry(e archive.Entry, r io.Reader) error {
	name, ok := strings.CutPrefix(e.Path, z.prefix)
	if !ok {
		return fmt.Errorf("%w: the entry %q is not below %s", format.ErrInvalid, e.Path, z.prefix)
	}
	name, dir := strings.CutSuffix(name, "/")
	if dir || name == "" {
		z.dir = e.Path
	}
	if name == "" {
		return nil
	}
	if err := module.CheckFilePath(name); err != nil {
		return fmt.Errorf("%w: %w", format.ErrInvalid, err)
	}
	if err := z.unique(name, dir); err != nil || dir {
		return err
	}
	z.files++
	switch {
	case e.Type != archive.TypeFile:
		return fmt.Errorf("%w: %s is no regular file", format.ErrInvalid, name)
	case e.Size < 0 || e.Size > maxZip-z.unpacked:
		return fmt.Errorf("%w: the files are more than %d bytes", format.ErrInvalid, maxZip)
	case name == "LICENSE" && e.Size > maxLicense:
		return fmt.Errorf("%w: LICENSE is %d bytes, at most %d", format.ErrInvalid, e.Size, maxLicense)
	}
	z.unpacked += e.Size
	if !strings.EqualFold(path.Base(name), goModFile) {
		return nil
	}
	return z.readGoMod(name, e.Size, r)
}

// readGoMod keeps the go.mod of the zip, whose name is name, and refuses one that is not at the
// root.
func (z *zipCheck) readGoMod(name string, size int64, r io.Reader) error {
	if name != goModFile {
		return fmt.Errorf("%w: %s: a module has one go.mod, at its root; a directory with a go.mod of its own is another module, and is left out of the zip",
			format.ErrInvalid, name)
	}
	if size > maxGoMod {
		return fmt.Errorf("%w: go.mod is %d bytes, at most %d", format.ErrInvalid, size, maxGoMod)
	}
	b, err := io.ReadAll(r)
	z.goMod = append([]byte{}, b...) // an empty go.mod is one all the same
	return err
}

// unique records name and the directories above it, and refuses a name that is there already: the
// same file twice, a file that is a directory too, and two spellings that differ in case only,
// which a file system may take for one.
func (z *zipCheck) unique(name string, dir bool) error {
	for ; name != "."; name, dir = path.Dir(name), true {
		key := fold(name)
		was, ok := z.seen[key]
		switch {
		case !ok:
		case was.name != name:
			return fmt.Errorf("%w: %s and %s differ in case only", format.ErrInvalid, was.name, name)
		case !was.dir || !dir:
			return fmt.Errorf("%w: %s is in the zip twice", format.ErrInvalid, name)
		default:
			return nil // the directory, and those above it, are recorded
		}
		z.names += len(key)
		if len(z.seen) >= maxEntries || z.names > maxNames {
			return fmt.Errorf("%w: more names than a read holds, %d of %d bytes", format.ErrInvalid, maxEntries, maxNames)
		}
		z.seen[key] = seenName{name: name, dir: dir}
	}
	return nil
}

// fold returns s with each letter replaced by one that stands for every case of it, so that two
// names have one fold when strings.EqualFold holds of them.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, s)
}

// noGoMod is the go.mod that the go command gives a module whose zip has none: its module
// directive alone (https://go.dev/ref/mod#non-module-compat).
func noGoMod(path string) []byte { return []byte("module " + modfile.AutoQuote(path) + "\n") }

// checkGoMod refuses a go.mod that the go command cannot read as that of a dependency. The module
// it names may be another than the one it is published as: a fork that is used through a replace
// directive keeps the path of the original. Errors wrap format.ErrInvalid.
func checkGoMod(b []byte) error {
	if _, err := modfile.ParseLax(goModFile, b, nil); err != nil {
		return fmt.Errorf("%w: %w", format.ErrInvalid, err)
	}
	return nil
}
