package archive

import (
	"bufio"
	"compress/bzip2"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"math"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// A zip layer (a wheel, a jar, a zip sdist) is read from its central directory, at its end (ADR
// 0039, #1446): WalkZip needs the layer at offsets, not as a stream. A listing reads the end
// record and the directory only; an entry's data is read, through one range of the layer, when fn
// reads it. Entries come in the directory's order, which is what unzip lists.

// The records of APPNOTE.TXT that WalkZip reads: the end of central directory record (4.3.16),
// the zip64 end record and its locator (4.3.14, 4.3.15), a central directory header (4.3.12), a
// local file header (4.3.7).
const (
	zipEndSig    = 0x06054b50
	zipEndLen    = 22
	zipMaxTail   = zipEndLen + 0xffff // the end record and the longest comment
	zip64LocSig  = 0x07064b50
	zip64LocLen  = 20
	zip64EndSig  = 0x06064b50
	zip64EndLen  = 56
	zipDirSig    = 0x02014b50
	zipDirLen    = 46
	zipLocalSig  = 0x04034b50
	zipLocalLen  = 30
	zip64ExtraID = 0x0001
	zipTimeID    = 0x5455 // extended timestamp: the modification time in Unix seconds
	zipUnixID    = 0x7875 // Info-ZIP Unix: the owner's uid and gid
	// maxZipLink bounds the target of a symlink entry, its data, which a listing reads.
	maxZipLink = 4 << 10
)

// The compression methods WalkZip reads (APPNOTE.TXT 4.4.5); another, or an encrypted entry,
// lists all the same, and reading its data is ErrUnsupported.
const (
	zipStored  = 0
	zipDeflate = 8
	zipBzip2   = 12
	zipZstd    = 93
)

// Ranger is a layer that also reads a range of itself as one stream, as a ranged GET of a blob
// does. WalkZip reads the directory and each entry's data through Range when r is one, else
// through a section of r.
type Ranger interface {
	Range(off, n int64) (io.ReadCloser, error)
}

func rangeOf(r io.ReaderAt, off, n int64) (io.ReadCloser, error) {
	if rg, ok := r.(Ranger); ok {
		return rg.Range(off, n)
	}
	return io.NopCloser(io.NewSectionReader(r, off, n)), nil
}

func corrupt(format string, a ...any) error {
	return fmt.Errorf("%w: zip: %s", ErrCorrupt, fmt.Sprintf(format, a...))
}

// readAt reads len(b) bytes of r at off; a short read is a corrupt zip.
func readAt(r io.ReaderAt, b []byte, off int64) error {
	n, err := r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return corrupt("%d bytes at %d past its end", len(b), off)
	}
	return err
}

// zipEnd is where the central directory is: its offset and size in the layer, and base, the
// length of a prefix before the zip (a self-extracting one), which the offsets the zip records
// leave out.
type zipEnd struct {
	dirOff, dirSize, base int64
}

// findZipEnd reads the end record in the last zipMaxTail bytes of the layer, and the zip64 end
// record when a locator before it points to one.
func findZipEnd(r io.ReaderAt, size int64) (zipEnd, error) {
	n := min(size, zipMaxTail)
	if n < zipEndLen {
		return zipEnd{}, corrupt("%d bytes is too short", size)
	}
	tail := make([]byte, n)
	if err := readAt(r, tail, size-n); err != nil {
		return zipEnd{}, err
	}
	i := len(tail) - zipEndLen
	for ; i >= 0; i-- {
		if binary.LittleEndian.Uint32(tail[i:]) == zipEndSig && i+zipEndLen+int(binary.LittleEndian.Uint16(tail[i+20:])) <= len(tail) {
			break
		}
	}
	if i < 0 {
		return zipEnd{}, corrupt("no end of central directory record")
	}
	rec := tail[i:]
	if binary.LittleEndian.Uint16(rec[4:]) != 0 || binary.LittleEndian.Uint16(rec[6:]) != 0 {
		return zipEnd{}, fmt.Errorf("%w: zip: a zip split across disks", ErrUnsupported)
	}
	at := size - n + int64(i) // where the directory ends, before the end records
	dirSize := int64(binary.LittleEndian.Uint32(rec[12:]))
	dirOff := int64(binary.LittleEndian.Uint32(rec[16:]))
	// A zip64 locator before the end record names the zip64 end record, whose values hold: a
	// writer may add them when only an entry needs 64 bits, and the directory ends before them.
	if at >= zip64LocLen {
		loc := make([]byte, zip64LocLen)
		if i >= zip64LocLen { // in the tail already read, as it is but in a zip of a long comment
			copy(loc, tail[i-zip64LocLen:i])
		} else if err := readAt(r, loc, at-zip64LocLen); err != nil {
			return zipEnd{}, err
		}
		if binary.LittleEndian.Uint32(loc) == zip64LocSig {
			var err error
			if at, dirSize, dirOff, err = zip64End(r, loc, at, size); err != nil {
				return zipEnd{}, err
			}
		}
	}
	// The directory ends where the end records start; a zip after a prefix says where it is from
	// its own start, and the prefix is added.
	base := at - dirSize - dirOff
	if base < 0 {
		return zipEnd{}, corrupt("the central directory (%d bytes at %d) overlaps the end record at %d", dirSize, dirOff, at)
	}
	return zipEnd{dirOff: base + dirOff, dirSize: dirSize, base: base}, nil
}

// zip64End reads the zip64 end record the locator loc names, which must be before the locator
// at at-zip64LocLen: where it is, and the directory's size and offset.
func zip64End(r io.ReaderAt, loc []byte, at, size int64) (end, dirSize, dirOff int64, err error) {
	off := le64(loc[8:])
	if off < 0 || off > at-zip64LocLen {
		return 0, 0, 0, corrupt("the zip64 end record at %d is past the locator", off)
	}
	var z [zip64EndLen]byte
	if err := readAt(r, z[:], off); err != nil {
		return 0, 0, 0, err
	}
	if binary.LittleEndian.Uint32(z[:]) != zip64EndSig {
		return 0, 0, 0, corrupt("no zip64 end record at %d", off)
	}
	s, o := le64(z[40:]), le64(z[48:])
	if s < 0 || o < 0 || s > size || o > size {
		return 0, 0, 0, corrupt("the central directory (%d bytes at %d) is past the end", s, o)
	}
	return off, s, o, nil
}

// le64 reads a little-endian uint64 as an int64: -1 past math.MaxInt64, a size or an offset no
// layer has.
func le64(b []byte) int64 {
	v := binary.LittleEndian.Uint64(b)
	if v > math.MaxInt64 {
		return -1
	}
	return int64(v) // #nosec G115 -- at most math.MaxInt64, checked above
}

// zipMember is an entry of the central directory, as WalkZip needs it to read the entry's data.
type zipMember struct {
	flags, method uint16
	crc           uint32
	csize, usize  int64
	off           int64 // the local header's, in the layer
}

// zipHeader reads one central directory header from dir into fixed and a buffer of its name,
// extra field and comment; past maxHeader bytes it is the limit maxHeader.
func zipHeader(dir io.Reader, fixed *[zipDirLen]byte, maxHeader int64) ([]byte, error) {
	if _, err := io.ReadFull(dir, fixed[:]); err != nil {
		return nil, corrupt("the central directory ends inside a header: %v", err)
	}
	if binary.LittleEndian.Uint32(fixed[:]) != zipDirSig {
		return nil, corrupt("no central directory header where one should be")
	}
	n := int64(binary.LittleEndian.Uint16(fixed[28:])) + int64(binary.LittleEndian.Uint16(fixed[30:])) + int64(binary.LittleEndian.Uint16(fixed[32:]))
	if zipDirLen+n > maxHeader {
		return nil, &LimitError{Limit: "maxHeader"}
	}
	vary := make([]byte, n)
	if _, err := io.ReadFull(dir, vary); err != nil {
		return nil, corrupt("the central directory ends inside a header: %v", err)
	}
	return vary, nil
}

// zipEntryOf makes the entry i and its member of a central directory header, base being where
// the zip starts in the layer.
func zipEntryOf(fixed *[zipDirLen]byte, vary []byte, i int, base int64) (Entry, zipMember, error) {
	le := binary.LittleEndian
	nameLen, extraLen := int(le.Uint16(fixed[28:])), int(le.Uint16(fixed[30:]))
	name, extra := string(vary[:nameLen]), vary[nameLen:nameLen+extraLen]
	m := zipMember{flags: le.Uint16(fixed[8:]), method: le.Uint16(fixed[10:]), crc: le.Uint32(fixed[16:]),
		csize: int64(le.Uint32(fixed[20:])), usize: int64(le.Uint32(fixed[24:])), off: int64(le.Uint32(fixed[42:]))}
	e := Entry{Index: i, Path: name, Size: m.usize, MTime: dosTime(le.Uint16(fixed[14:]), le.Uint16(fixed[12:]))}
	for len(extra) >= 4 {
		id, n := le.Uint16(extra), int(le.Uint16(extra[2:]))
		if 4+n > len(extra) {
			break
		}
		field := extra[4 : 4+n]
		extra = extra[4+n:]
		switch id {
		case zip64ExtraID:
			// The 64-bit values of the fields that are all ones, in this order.
			for _, v := range []*int64{&m.usize, &m.csize, &m.off} {
				if *v == 0xffffffff && len(field) >= 8 {
					*v, field = le64(field), field[8:]
				}
			}
			e.Size = m.usize
		case zipTimeID:
			if len(field) >= 5 && field[0]&1 != 0 {
				t := int64(le.Uint32(field[1:]))
				if t >= 1<<31 { // signed: a time before 1970
					t -= 1 << 32
				}
				e.MTime = time.Unix(t, 0).UTC()
			}
		case zipUnixID:
			e.UID, e.GID = unixIDs(field)
		}
	}
	if m.usize < 0 || m.csize < 0 || m.off < 0 {
		return Entry{}, zipMember{}, corrupt("the entry %q has a size or an offset out of range", name)
	}
	m.off += base
	e.Offset = m.off
	e.Type, e.Mode = zipMode(fixed[5], le.Uint32(fixed[38:]), name)
	return e, m, nil
}

// zipMode is an entry's type and permission bits, of the host that made it and its external
// attributes: Unix's mode in the high 16 bits (Unix, macOS), else the MS-DOS attributes.
func zipMode(host byte, attrs uint32, name string) (Type, int64) {
	dir := strings.HasSuffix(name, "/")
	if host == 3 || host == 19 {
		mode := attrs >> 16
		t := TypeFile
		switch mode & 0o170000 {
		case 0o040000:
			t = TypeDir
		case 0o120000:
			t = TypeSymlink
		case 0o020000:
			t = TypeChar
		case 0o060000:
			t = TypeBlock
		case 0o010000:
			t = TypeFifo
		case 0o140000:
			t = TypeOther
		}
		if dir {
			t = TypeDir
		}
		if perm := int64(mode & 0o7777); perm != 0 {
			return t, perm
		}
		if t == TypeDir {
			return t, 0o755
		}
		return t, 0o644
	}
	switch {
	case dir || attrs&0x10 != 0:
		return TypeDir, 0o755
	case attrs&0x01 != 0:
		return TypeFile, 0o444
	}
	return TypeFile, 0o644
}

// dosTime is an MS-DOS date and time, which carry no zone: read as UTC.
func dosTime(date, t uint16) time.Time {
	if date == 0 {
		return time.Time{}
	}
	return time.Date(int(date>>9)+1980, time.Month(date>>5&0xf), int(date&0x1f), int(t>>11), int(t>>5&0x3f), int(t&0x1f)*2, 0, time.UTC)
}

// unixIDs reads the uid and the gid of an Info-ZIP Unix field: a version, then each ID's size
// and its bytes, little-endian.
func unixIDs(f []byte) (uid, gid int) {
	read := func(f []byte) (int, []byte, bool) {
		if len(f) < 1 || int(f[0]) > 8 || len(f) < 1+int(f[0]) {
			return 0, nil, false
		}
		var v uint64
		for i := int(f[0]); i >= 1; i-- {
			v = v<<8 | uint64(f[i])
		}
		return int(v & 0x7fffffff), f[1+int(f[0]):], true
	}
	if len(f) < 1 || f[0] != 1 {
		return 0, 0
	}
	uid, rest, ok := read(f[1:])
	if !ok {
		return 0, 0
	}
	if gid, _, ok = read(rest); !ok {
		return uid, 0
	}
	return uid, gid
}

// zipBudget counts the bytes read out of the entries of one pass, against the pass's bound.
type zipBudget struct {
	ctx   context.Context
	n     int64
	bound int64
	limit string
}

// WalkZip reads the zip layer r of size bytes and calls fn with each entry of its central
// directory in order, and a reader over its data, decompressed and checked against its CRC-32,
// valid until fn returns. The data is read only when fn reads it, through one range of the layer.
// fn returning ErrStop ends the walk without an error; any other error of fn ends it with that
// error. Past lim.MaxEntries entries the walk is a *LimitError, after fn has seen the ones before;
// the data fn reads counts against maxUnpacked and maxRatio as a tar layer's does. An entry
// whose method WalkZip does not read, or that is encrypted, lists all the same: reading its data
// is ErrUnsupported.
func WalkZip(ctx context.Context, r io.ReaderAt, size int64, lim Limits, fn func(Entry, io.Reader) error) error {
	lim = lim.withDefaults()
	end, err := findZipEnd(r, size)
	if err != nil {
		return err
	}
	rc, err := rangeOf(r, end.dirOff, end.dirSize)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	dir := bufio.NewReaderSize(io.LimitReader(rc, end.dirSize), 256<<10)
	budget := &zipBudget{ctx: ctx, bound: lim.MaxUnpacked, limit: "maxUnpacked"}
	if size > 0 && size <= budget.bound/lim.MaxRatio {
		budget.bound, budget.limit = size*lim.MaxRatio, "maxRatio"
	}
	var fixed [zipDirLen]byte
	for i, read := 0, int64(0); read < end.dirSize; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i >= lim.MaxEntries {
			return &LimitError{Limit: "maxEntries"}
		}
		vary, err := zipHeader(dir, &fixed, lim.MaxHeader)
		if err != nil {
			return err
		}
		read += zipDirLen + int64(len(vary))
		e, m, err := zipEntryOf(&fixed, vary, i, end.base)
		if err != nil {
			return err
		}
		data := &zipData{r: r, size: size, m: m, budget: budget}
		if e.Type == TypeSymlink {
			e.LinkTarget, err = zipLink(data, m)
			if err != nil {
				return err
			}
			data = &zipData{r: r, size: size, m: m, budget: budget}
		}
		err = fn(e, data)
		data.close()
		if errors.Is(err, ErrStop) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// zipLink is the target of a symlink entry: its data, at most maxZipLink bytes. One whose data
// WalkZip cannot read has none.
func zipLink(d *zipData, m zipMember) (string, error) {
	defer d.close()
	if m.usize > maxZipLink {
		return "", nil
	}
	b, err := io.ReadAll(d)
	if errors.Is(err, ErrUnsupported) {
		return "", nil
	}
	return string(b), err
}

// zipData is the data of an entry, opened on its first read: its local header, then one range
// of the layer, decompressed, counted and checked.
type zipData struct {
	r      io.ReaderAt
	size   int64
	m      zipMember
	budget *zipBudget
	rc     io.ReadCloser
	dec    io.Reader
	done   func()
	crc    hash.Hash32
	n      int64
	err    error
}

func (d *zipData) open() error {
	m := d.m
	switch {
	case m.flags&1 != 0:
		return fmt.Errorf("%w: zip: the entry is encrypted", ErrUnsupported)
	case m.method != zipStored && m.method != zipDeflate && m.method != zipBzip2 && m.method != zipZstd:
		return fmt.Errorf("%w: zip: compression method %d", ErrUnsupported, m.method)
	}
	var lh [zipLocalLen]byte
	if err := readAt(d.r, lh[:], m.off); err != nil {
		return err
	}
	if binary.LittleEndian.Uint32(lh[:]) != zipLocalSig {
		return corrupt("no local file header at %d", m.off)
	}
	start := m.off + zipLocalLen + int64(binary.LittleEndian.Uint16(lh[26:])) + int64(binary.LittleEndian.Uint16(lh[28:]))
	if start > d.size || m.csize > d.size-start {
		return corrupt("an entry's data (%d bytes at %d) is past the end", m.csize, start)
	}
	rc, err := rangeOf(d.r, start, m.csize)
	if err != nil {
		return err
	}
	d.rc = rc
	if d.dec, d.done, err = zipDecoder(m.method, io.LimitReader(rc, m.csize)); err != nil {
		return err
	}
	d.crc = crc32.NewIEEE()
	return nil
}

// zipDecoder decompresses the data of an entry of method, and closes what it holds.
func zipDecoder(method uint16, raw io.Reader) (io.Reader, func(), error) {
	switch method {
	case zipStored:
		return raw, func() {}, nil
	case zipDeflate:
		f := flate.NewReader(raw)
		return f, func() { _ = f.Close() }, nil
	case zipBzip2:
		return bzip2.NewReader(raw), func() {}, nil
	case zipZstd:
		z, err := zstd.NewReader(raw, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, nil, corrupt("%v", err)
		}
		return z, z.Close, nil
	}
	return nil, nil, fmt.Errorf("%w: zip: compression method %d", ErrUnsupported, method)
}

func (d *zipData) Read(p []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	if err := d.budget.ctx.Err(); err != nil {
		return 0, err
	}
	if d.dec == nil {
		if d.err = d.open(); d.err != nil {
			return 0, d.err
		}
	}
	// One byte more than the entry's size is asked for, so that data past it is seen.
	if rest := d.m.usize - d.n; int64(len(p)) > rest {
		p = p[:rest+1]
	}
	n, err := d.dec.Read(p)
	d.n += int64(n)
	d.budget.n += int64(n)
	_, _ = d.crc.Write(p[:n])
	switch {
	case d.n > d.m.usize:
		d.err = corrupt("an entry holds more than its size of %d bytes", d.m.usize)
		return n - 1, d.err
	case d.budget.n > d.budget.bound:
		d.err = &LimitError{Limit: d.budget.limit}
		return n, d.err
	case errors.Is(err, io.EOF):
		if d.n != d.m.usize {
			d.err = corrupt("an entry ends after %d of its %d bytes", d.n, d.m.usize)
		} else if d.crc.Sum32() != d.m.crc {
			d.err = corrupt("an entry's CRC-32 is %08x, not %08x", d.crc.Sum32(), d.m.crc)
		} else {
			d.err = io.EOF
		}
		return n, d.err
	case err != nil:
		d.err = corrupt("an entry's data: %v", err)
		return n, d.err
	}
	return n, nil
}

func (d *zipData) close() {
	if d.done != nil {
		d.done()
	}
	if d.rc != nil {
		_ = d.rc.Close()
	}
	d.dec, d.rc, d.done = nil, nil, nil
	if d.err == nil {
		d.err = errors.New("archive: an entry read after its walk step")
	}
}
