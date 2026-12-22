package api

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/archive"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/policy"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/provider/providertest"
)

// browseFixture is the API over a fresh index and a Fake registry "local" with pypi/libs
// requests 2.0 in three variants: the sdist, a tar+gzip layer with three files; a wheel, a zip
// layer; and a second wheel whose layer's type does not say zip (py2-none-any), told by its first
// bytes. The empty config is pushed too: a blob Lajstrom does not read as an archive.
type browseFixture struct {
	*fixture
	fake      *providertest.Fake
	tarball   []byte // the sdist's tar, uncompressed
	sdist     []byte // its layer: the tar gzipped
	sdistD    digest.Digest
	wheelD    digest.Digest
	wheel2D   digest.Digest
	manifestD digest.Digest // the sdist variant's manifest
}

// tarEntry is an entry of a test tar: its header, and its data for a file.
type tarEntry struct {
	h    tar.Header
	data string
}

// sdistEntries are the sdist's: a directory, files, a symlink, a hardlink, a second PKG-INFO that
// extraction leaves, and a path that climbs.
var sdistEntries = []tarEntry{
	{h: tar.Header{Name: "requests-2.0/", Typeflag: tar.TypeDir, Mode: 0o755}},
	{h: tar.Header{Name: "requests-2.0/PKG-INFO"}, data: "Name: requests\n"},
	{h: tar.Header{Name: "requests-2.0/.env"}, data: "TOKEN=secret\n"},
	{h: tar.Header{Name: "requests-2.0/setup.py"}, data: "setup()\n"},
	{h: tar.Header{Name: "requests-2.0/link", Typeflag: tar.TypeSymlink, Linkname: "setup.py"}},
	{h: tar.Header{Name: "requests-2.0/hard", Typeflag: tar.TypeLink, Linkname: "requests-2.0/setup.py"}},
	{h: tar.Header{Name: "requests-2.0/PKG-INFO"}, data: "Name: requests\nVersion: 2.0\n"},
	{h: tar.Header{Name: "../escape"}, data: "x"},
}

// wheelEntries are the wheel's: a directory, files deflated and stored, and one compressed with
// LZMA (14), which Lajstrom lists and does not read.
var wheelEntries = []struct {
	name   string
	method uint16
	data   string
}{
	{"requests/", zip.Store, ""},
	{"requests/__init__.py", zip.Deflate, "__version__ = '2.0'\n"},
	{"requests-2.0.dist-info/METADATA", zip.Store, "Name: requests\nVersion: 2.0\n"},
	{"requests/table.lzma", 14, "not lzma"},
}

func zipOfEntries(t *testing.T, entries []struct {
	name   string
	method uint16
	data   string
}) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: e.method}
		var dst io.Writer
		var err error
		if e.method == 14 {
			h.CRC32, h.CompressedSize64, h.UncompressedSize64 = crc32.ChecksumIEEE([]byte(e.data)), uint64(len(e.data)), uint64(len(e.data))
			dst, err = w.CreateRaw(h)
		} else {
			dst, err = w.CreateHeader(h)
		}
		must(t, err)
		_, err = io.WriteString(dst, e.data)
		must(t, err)
	}
	must(t, w.Close())
	return b.Bytes()
}

// tarHeader is the header of a file entry named name, the rest filled by tarOfEntries.
func tarHeader(name string) tar.Header { return tar.Header{Name: name} }

func tarOfEntries(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := e.h
		if h.Typeflag == 0 {
			h.Typeflag, h.Mode, h.Size = tar.TypeReg, 0o644, int64(len(e.data))
		}
		must(t, w.WriteHeader(&h))
		_, err := io.WriteString(w, e.data)
		must(t, err)
	}
	must(t, w.Close())
	return b.Bytes()
}

func newBrowseFixture(t *testing.T, o Options) *browseFixture {
	t.Helper()
	ctx := context.Background()
	f := &browseFixture{fake: &providertest.Fake{RegistryName: "local"}}
	o.Providers = provider.Map{"local": f.fake}
	f.fixture = newFixture(t, o)
	repo := f.create(t, "pypi", "libs")
	rr, err := f.fake.Repository(ctx, "pypi/libs/requests")
	must(t, err)
	f.tarball = tarOfEntries(t, sdistEntries)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, err = zw.Write(f.tarball)
	must(t, err)
	must(t, zw.Close())
	f.sdist = gz.Bytes()
	blob := func(b []byte, mt string) ocispec.Descriptor {
		d := ocispec.Descriptor{MediaType: mt, Digest: digest.FromBytes(b), Size: int64(len(b))}
		must(t, rr.Push(ctx, d, bytes.NewReader(b)))
		return d
	}
	sdist := blob(f.sdist, "application/vnd.lajstrom.pypi.sdist.v1.tar+gzip")
	sdist.Annotations = map[string]string{ocispec.AnnotationTitle: "requests-2.0.tar.gz"}
	wheel := blob(zipOfEntries(t, wheelEntries), "application/vnd.lajstrom.pypi.wheel.v1+zip")
	wheel.Annotations = map[string]string{ocispec.AnnotationTitle: "requests-2.0-py3-none-any.whl"}
	wheel2 := blob(zipOfEntries(t, wheelEntries[:2]), "application/vnd.lajstrom.raw.file.v1")
	blob([]byte("{}"), ocispec.MediaTypeEmptyJSON)
	f.sdistD, f.wheelD, f.wheel2D = sdist.Digest, wheel.Digest, wheel2.Digest
	pkg := index.Package{RepoID: repo.ID, Name: "requests", NameOCI: "requests"}
	must(t, f.st.UpsertPackage(ctx, &pkg))
	for variant, layer := range map[string]ocispec.Descriptor{"sdist": sdist, "py3-none-any": wheel, "py2-none-any": wheel2} {
		m := ocispec.Manifest{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageManifest,
			ArtifactType: "application/vnd.lajstrom.pypi.v1", Config: ocispec.DescriptorEmptyJSON, Layers: []ocispec.Descriptor{layer},
			Annotations: map[string]string{"lajstrom.version": "2.0", "lajstrom.variant": variant}}
		raw, err := json.Marshal(m)
		must(t, err)
		desc := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(raw), Size: int64(len(raw))}
		must(t, rr.Push(ctx, desc, bytes.NewReader(raw)))
		if variant == "sdist" {
			f.manifestD = desc.Digest
		}
		must(t, f.st.UpsertVersion(ctx, &index.Version{PackageID: pkg.ID, Version: "2.0", Variant: variant, Tag: "2.0__" + variant,
			Digest: desc.Digest, ArtifactType: "application/vnd.lajstrom.pypi.v1", CreatedAt: testNow}))
	}
	return f
}

const versionPath = "/api/v1/repos/pypi/libs/packages/requests/versions/2.0"

// TestListLayers: the config and the layers of the variant's manifest, with the kind each is read
// as; a version of several variants needs ?variant=.
func TestListLayers(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	rr := f.do(http.MethodGet, versionPath+"/layers?variant=sdist", "", admin)
	var got any
	decodeJSON(t, rr, http.StatusOK, &got)
	wantJSON(t, "layers", got, `{"variant": "sdist", "digest": "`+f.manifestD.String()+`", "mediaType": "`+ocispec.MediaTypeImageManifest+
		`", "artifactType": "application/vnd.lajstrom.pypi.v1",
		"config": {"index": -1, "digest": "`+ocispec.DescriptorEmptyJSON.Digest.String()+`", "mediaType": "application/vnd.oci.empty.v1+json", "size": 2, "archive": null},
		"layers": [{"index": 0, "digest": "`+f.sdistD.String()+`", "mediaType": "application/vnd.lajstrom.pypi.sdist.v1.tar+gzip",
			"size": `+strconv.Itoa(len(f.sdist))+`, "title": "requests-2.0.tar.gz", "archive": "tar+gzip"}]}`)
	rr = f.do(http.MethodGet, versionPath+"/layers?variant=py3-none-any", "", admin)
	decodeJSON(t, rr, http.StatusOK, &got)
	if l := got.(map[string]any)["layers"].([]any)[0].(map[string]any); l["archive"] != "zip" {
		t.Errorf("the wheel's layer: archive %v, want zip", l["archive"])
	}
	wantError(t, f.do(http.MethodGet, versionPath+"/layers", "", admin), http.StatusBadRequest, codeInvalid)
	wantError(t, f.do(http.MethodGet, versionPath+"/layers?variant=none", "", admin), http.StatusNotFound, codeNotFound)
	wantError(t, f.do(http.MethodGet, "/api/v1/repos/pypi/libs/packages/requests/versions/9.9/layers", "", admin), http.StatusNotFound, codeNotFound)
}

// TestGetLayer: the layer as it is stored, as an attachment; decompressed, the tar inside it; a
// digest the manifest does not name is 404, a layer that is no compressed tar 409.
func TestGetLayer(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	base := versionPath + "/layers/" + f.sdistD.String() + "?variant=sdist"
	rr := f.do(http.MethodGet, base, "", admin)
	if rr.Code != http.StatusOK || !bytes.Equal(rr.Body.Bytes(), f.sdist) {
		t.Fatalf("the layer: %d, %d bytes; want 200 and the %d bytes pushed", rr.Code, rr.Body.Len(), len(f.sdist))
	}
	if cd := rr.Header().Get("Content-Disposition"); cd != `attachment; filename=requests-2.0.tar.gz` {
		t.Errorf("Content-Disposition %q", cd)
	}
	rr = f.do(http.MethodGet, base+"&decompress=true", "", admin)
	if rr.Code != http.StatusOK || !bytes.Equal(rr.Body.Bytes(), f.tarball) || rr.Header().Get("Content-Type") != "application/x-tar" {
		t.Fatalf("decompressed: %d, %s, %d bytes; want 200, application/x-tar and the tar", rr.Code, rr.Header().Get("Content-Type"), rr.Body.Len())
	}
	if cd, l := rr.Header().Get("Content-Disposition"), rr.Header().Get("Lajstrom-Layer"); cd != `attachment; filename=requests-2.0.tar` || l != f.sdistD.String() {
		t.Errorf("decompressed: Content-Disposition %q, Lajstrom-Layer %q", cd, l)
	}
	wantError(t, f.do(http.MethodGet, versionPath+"/layers/"+f.wheelD.String()+"?variant=py3-none-any&decompress=true", "", admin),
		http.StatusConflict, codeConflict)
	wantError(t, f.do(http.MethodGet, versionPath+"/layers/"+f.wheelD.String()+"?variant=sdist", "", admin), http.StatusNotFound, codeNotFound)
	wantError(t, f.do(http.MethodGet, versionPath+"/layers/sha256:nothex?variant=sdist", "", admin), http.StatusBadRequest, codeInvalid)
}

// TestBrowseAccessAndPolicy: read on the repo comes first (a repo the caller may not read is
// 404, and the registry is not asked); a version the policy denies is 403 with the reason on
// every browsing route for a reader, and answered to a caller with manage, with Lajstrom-Verdict
// and the audit row browse.override.
func TestBrowseAccessAndPolicy(t *testing.T) {
	grants := fakeAuth{grants: map[string]bool{"user:alice read pypi/libs": true, "user:admin read */*": true, "user:admin manage */*": true}}
	f := newBrowseFixture(t, Options{Auth: grants})
	wantStatus(t, f.do(http.MethodGet, versionPath+"/layers?variant=sdist", "", alice), http.StatusOK)
	f.fake.FailRequests = provider.ErrUnavailable // a denial asks the registry nothing
	wantError(t, f.do(http.MethodGet, versionPath+"/layers?variant=sdist", "", bob), http.StatusNotFound, codeNotFound)
	wantError(t, f.do(http.MethodGet, versionPath+"/layers/"+f.sdistD.String()+"?variant=sdist", "", bob), http.StatusNotFound, codeNotFound)
	f.fake.FailRequests = nil
	ctx := context.Background()
	rule := index.PolicyRule{RepoMask: "pypi/libs", Name: "requests", Version: "==2.0", Variant: "*", Effect: "deny",
		Reason: "CVE-2026-1234", CreatedBy: "user:u"}
	must(t, f.st.CreatePolicyRule(ctx, &rule))
	d := policy.New(policy.Options{Index: f.st, Log: slog.New(slog.DiscardHandler)})
	f.h = recordStatuses(New(Options{Repos: f.repos, Auth: grants, Log: slog.New(slog.DiscardHandler),
		Providers: provider.Map{"local": f.fake}, Policy: d}))
	routes := []string{"/layers?variant=sdist", "/layers/" + f.sdistD.String() + "?variant=sdist",
		"/layers/" + f.sdistD.String() + "/file?variant=sdist&path=requests-2.0/.env"}
	for _, route := range routes {
		wantError(t, f.do(http.MethodGet, versionPath+route, "", alice), http.StatusForbidden, codeForbidden, "CVE-2026-1234")
	}
	for _, route := range routes {
		rr := f.do(http.MethodGet, versionPath+route, "", admin)
		if rr.Code != http.StatusOK || rr.Header().Get("Lajstrom-Verdict") != `deny; reason="CVE-2026-1234"` {
			t.Errorf("%s as admin: %d, Lajstrom-Verdict %q; want 200 and the verdict", route, rr.Code, rr.Header().Get("Lajstrom-Verdict"))
		}
	}
	rows, err := f.st.ListAudit(ctx, index.AuditFilter{})
	must(t, err)
	overrides := 0
	for _, ev := range rows {
		if ev.Action == policy.ActionBrowseOverride {
			overrides++
			if ev.Principal != "user:admin" || ev.Repo != "pypi/libs" || !bytes.Contains(ev.Details, []byte(`"reason":"CVE-2026-1234"`)) {
				t.Errorf("browse.override row: %+v %s", ev, ev.Details)
			}
		}
	}
	if overrides != len(routes) {
		t.Errorf("%d browse.override rows, want %d", overrides, len(routes))
	}
}

// TestBrowsePasses: more passes over layers than browse.passes, or a second one of a principal, is
// 429 with Retry-After; a pass given back frees its place.
func TestBrowsePasses(t *testing.T) {
	one := &passLimit{max: 1, by: map[string]bool{}}
	f := newBrowseFixture(t, Options{passes: one})
	entries := versionPath + "/layers/" + f.sdistD.String() + "/entries?variant=sdist"
	done, ok := one.acquire("user:someone")
	if !ok {
		t.Fatal("the first pass was refused")
	}
	rr := f.do(http.MethodGet, entries, "", admin)
	wantError(t, rr, http.StatusTooManyRequests, codeUnavailable, "browse.passes")
	if rr.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	done()
	wantStatus(t, f.do(http.MethodGet, entries, "", admin), http.StatusOK)
	two := &passLimit{max: 2, by: map[string]bool{}}
	if _, ok := two.acquire("user:a"); !ok {
		t.Fatal("a's first pass refused")
	}
	if _, ok := two.acquire("user:a"); ok {
		t.Error("a second pass of one principal was given")
	}
	if _, ok := two.acquire("user:b"); !ok {
		t.Error("b's pass refused while one place is free")
	}
}

// TestBrowseNames: a file name for Content-Disposition keeps only the base's safe characters; a
// decompressed layer is named as the tar; a raw file's kind comes from its title's extension.
func TestBrowseNames(t *testing.T) {
	d := digest.FromString("x")
	for in, want := range map[string]string{
		"app.tar.gz": "app.tar.gz", "a/b\\c\x00d\x7fe.txt": "abcde.txt", "\n": d.Encoded(), "..": d.Encoded(), "": d.Encoded(),
	} {
		if got := safeFilename(in, d); got != want {
			t.Errorf("safeFilename(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"a.tar.gz": "a.tar", "a.tgz": "a.tar", "a.tar.zst": "a.tar", "a.tzst": "a.tar", "a.bin": "a.bin"} {
		if got := tarName(in); got != want {
			t.Errorf("tarName(%q) = %q, want %q", in, got, want)
		}
	}
	raw := func(title string) ocispec.Descriptor {
		return ocispec.Descriptor{MediaType: "application/vnd.lajstrom.raw.file.v1", Annotations: map[string]string{ocispec.AnnotationTitle: title}}
	}
	for title, want := range map[string]string{"dist/app.TGZ": "tar+gzip", "x.tar.zst": "tar+zstd", "x.tar": "tar", "x.zip": "zip",
		"lib/guava-33.jar": "zip", "app.WAR": "zip", "x.nupkg": "zip", "x.whl": "zip", "x.vsix": "zip", "x.rpm": "", "x.jar.sha1": ""} {
		if got := kindOf(raw(title), nil); string(got) != want {
			t.Errorf("kindOf(raw %q) = %q, want %q", title, got, want)
		}
	}
}

// TestListEntries: the layer's entries as the archive stores them, in its order.
func TestListEntries(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	base := versionPath + "/layers/" + f.sdistD.String() + "/entries?variant=sdist"
	var all EntryList
	decodeJSON(t, f.do(http.MethodGet, base, "", admin), http.StatusOK, &all)
	if len(all.Entries) != len(sdistEntries) || all.Next != "" || all.Truncated != "" {
		t.Fatalf("all: %d entries, next %q, truncated %q; want %d and neither", len(all.Entries), all.Next, all.Truncated, len(sdistEntries))
	}
	for i, e := range all.Entries {
		w := sdistEntries[i]
		if e.Index != i || e.Path != w.h.Name || e.LinkTarget != w.h.Linkname || e.Size != int64(len(w.data)) {
			t.Errorf("entry %d: %+v, want %s", i, e, w.h.Name)
		}
	}
	if all.Entries[0].Type != "dir" || all.Entries[4].Type != "symlink" || all.Entries[5].Type != "hardlink" || all.Entries[7].Path != "../escape" {
		t.Errorf("types: %+v", all.Entries)
	}
}

// TestListEntriesPages: pages of 3 follow next to the end; a cursor that is no next is 400; a
// layer that is no archive 409; a pass that reaches a limit answers what it read, truncated.
func TestListEntriesPages(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	base := versionPath + "/layers/" + f.sdistD.String() + "/entries?variant=sdist"
	var got []LayerFile
	next := ""
	for pages := 0; pages < 5; pages++ {
		var p EntryList
		decodeJSON(t, f.do(http.MethodGet, base+"&limit=3"+next, "", admin), http.StatusOK, &p)
		got = append(got, p.Entries...)
		if p.Next == "" {
			break
		}
		next = "&cursor=" + p.Next
	}
	if len(got) != len(sdistEntries) || got[3].Index != 3 || got[7].Index != 7 {
		t.Errorf("pages of 3: %d entries, want %d in order", len(got), len(sdistEntries))
	}
	wantError(t, f.do(http.MethodGet, base+"&cursor=bm9wZQ", "", admin), http.StatusBadRequest, codeInvalid)
	wantError(t, f.do(http.MethodGet, versionPath+"/layers/"+ocispec.DescriptorEmptyJSON.Digest.String()+"/entries?variant=sdist", "", admin),
		http.StatusConflict, codeConflict, "not an archive")

	g := newBrowseFixture(t, Options{BrowseLimits: archive.Limits{MaxEntries: 4}})
	var cut EntryList
	decodeJSON(t, g.do(http.MethodGet, base, "", admin), http.StatusOK, &cut)
	if len(cut.Entries) != 4 || cut.Truncated != "maxEntries" || cut.Next != "" {
		t.Errorf("limited: %d entries, truncated %q, next %q; want 4, maxEntries, none", len(cut.Entries), cut.Truncated, cut.Next)
	}
}

// TestGetLayerFile: an entry's bytes by path (the last of that path) or by index, as an attachment
// with the layer and the entry named; a hardlink serves its target; a symlink and a directory are
// 409; a path the layer does not have 404; a limit reached before the entry 422.
func TestGetLayerFile(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	base := versionPath + "/layers/" + f.sdistD.String() + "/file?variant=sdist&"
	for _, tc := range []struct{ query, body, entry, name string }{
		{"path=requests-2.0/.env", "TOKEN=secret\n", "2", ".env"},
		{"path=requests-2.0/PKG-INFO", "Name: requests\nVersion: 2.0\n", "6", "PKG-INFO"},
		{"entry=1", "Name: requests\n", "1", "PKG-INFO"},
		{"path=requests-2.0/hard", "setup()\n", "5", "setup.py"},
		{"path=../escape", "x", "7", "escape"},
	} {
		rr := f.do(http.MethodGet, base+tc.query, "", admin)
		if rr.Code != http.StatusOK || rr.Body.String() != tc.body {
			t.Errorf("%s: %d %q, want 200 %q", tc.query, rr.Code, rr.Body, tc.body)
			continue
		}
		hdr := rr.Header()
		if hdr.Get("Lajstrom-Entry") != tc.entry || hdr.Get("Lajstrom-Layer") != f.sdistD.String() ||
			hdr.Get("Content-Type") != "application/octet-stream" || hdr.Get("Content-Disposition") != "attachment; filename="+tc.name ||
			hdr.Get("Content-Length") != strconv.Itoa(len(tc.body)) {
			t.Errorf("%s: headers %v", tc.query, hdr)
		}
	}
	wantError(t, f.do(http.MethodGet, base+"path=requests-2.0/link", "", admin), http.StatusConflict, codeConflict, `symlink to "setup.py"`)
	wantError(t, f.do(http.MethodGet, base+"entry=0", "", admin), http.StatusConflict, codeConflict, "is a dir")
	wantError(t, f.do(http.MethodGet, base+"path=nothing", "", admin), http.StatusNotFound, codeNotFound)
	wantError(t, f.do(http.MethodGet, base+"entry=99", "", admin), http.StatusNotFound, codeNotFound)
	wantError(t, f.do(http.MethodGet, base+"path=a&entry=1", "", admin), http.StatusBadRequest, codeInvalid)
	wantError(t, f.do(http.MethodGet, strings.TrimSuffix(base, "&"), "", admin), http.StatusBadRequest, codeInvalid)
	wantError(t, f.do(http.MethodGet, base+"entry=x", "", admin), http.StatusBadRequest, codeInvalid)

	g := newBrowseFixture(t, Options{BrowseLimits: archive.Limits{MaxEntries: 2}})
	wantError(t, g.do(http.MethodGet, base+"entry=5", "", admin), http.StatusUnprocessableEntity, codeInvalid, "browse.maxEntries")
}

// TestLayerTOC: the first listing of a layer stores its table of contents in layer_tocs; the next
// ones read that row, not the layer (a row with an entry the layer lacks shows it), and a row that
// does not decode is built again from the layer.
func TestLayerTOC(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	ctx := context.Background()
	base := versionPath + "/layers/" + f.sdistD.String() + "/entries?variant=sdist"
	if _, err := f.st.GetLayerTOC(ctx, f.sdistD); !errors.Is(err, index.ErrNotFound) {
		t.Fatalf("a table of contents before any listing: %v", err)
	}
	wantStatus(t, f.do(http.MethodGet, base, "", admin), http.StatusOK)
	row, err := f.st.GetLayerTOC(ctx, f.sdistD)
	must(t, err)
	if row.Kind != "tar+gzip" || row.Entries != len(sdistEntries) || row.Truncated != "" {
		t.Errorf("the row: %+v", row)
	}
	toc, err := encodeTOC([]archive.Entry{{Index: 0, Path: "from-the-toc", Type: archive.TypeFile}})
	must(t, err)
	must(t, f.st.PutLayerTOC(ctx, &index.LayerTOC{Digest: f.sdistD, Kind: "tar+gzip", Entries: 1, TOC: toc}))
	var l EntryList
	decodeJSON(t, f.do(http.MethodGet, base, "", admin), http.StatusOK, &l)
	if len(l.Entries) != 1 || l.Entries[0].Path != "from-the-toc" {
		t.Errorf("entries with a stored table of contents: %+v, want the row's", l.Entries)
	}
	must(t, f.st.PutLayerTOC(ctx, &index.LayerTOC{Digest: f.sdistD, Kind: "tar+gzip", Entries: 1, TOC: []byte("not zstd")}))
	decodeJSON(t, f.do(http.MethodGet, base, "", admin), http.StatusOK, &l)
	if len(l.Entries) != len(sdistEntries) {
		t.Errorf("entries after a row that does not decode: %d, want the layer's %d", len(l.Entries), len(sdistEntries))
	}
	if row, err = f.st.GetLayerTOC(ctx, f.sdistD); err != nil || row.Entries != len(sdistEntries) {
		t.Errorf("the row built again: %+v, %v", row, err)
	}
	// A read of a row unused for over an hour moves its used_at; one used just now does not write.
	stale := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	must(t, f.st.TouchLayerTOC(ctx, f.sdistD, stale))
	wantStatus(t, f.do(http.MethodGet, base, "", admin), http.StatusOK)
	if row, err = f.st.GetLayerTOC(ctx, f.sdistD); err != nil || !row.UsedAt.After(stale.Add(time.Hour)) {
		t.Errorf("used_at after a read: %v, want now, not %v", row.UsedAt, stale)
	}
}

func TestTOCRoundTrip(t *testing.T) {
	in := []archive.Entry{{Index: 0, Path: "../x", Type: archive.TypeSymlink, LinkTarget: "/etc", Offset: 512, Whiteout: archive.WhiteoutNone},
		{Index: 1, Path: "a/.wh..wh..opq", Type: archive.TypeFile, Whiteout: archive.WhiteoutOpaque, Size: 0, Offset: 1536}}
	b, err := encodeTOC(in)
	must(t, err)
	out, err := decodeTOC(b)
	must(t, err)
	if len(out) != 2 || out[0] != in[0] || out[1] != in[1] {
		t.Errorf("decodeTOC(encodeTOC(x)) = %+v, want %+v", out, in)
	}
}

// TestZipLayer (#1446): a zip layer lists by its central directory, read with ranges of the blob
// and never whole, the data of no entry read.
func TestZipLayer(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	base := versionPath + "/layers/" + f.wheelD.String()
	before := len(f.fake.OpenBlobs())
	var all EntryList
	decodeJSON(t, f.do(http.MethodGet, base+"/entries?variant=py3-none-any", "", admin), http.StatusOK, &all)
	if len(all.Entries) != len(wheelEntries) || all.Truncated != "" {
		t.Fatalf("entries: %+v", all)
	}
	for i, e := range all.Entries {
		w := wheelEntries[i]
		typ := "file"
		if strings.HasSuffix(w.name, "/") {
			typ = "dir"
		}
		if e.Index != i || e.Path != w.name || e.Type != typ || e.Size != int64(len(w.data)) {
			t.Errorf("entry %d: %+v, want %s", i, e, w.name)
		}
	}
	reads := f.fake.OpenBlobs()[before:]
	if len(reads) != 2 || reads[0].Range == "" || reads[1].Range == "" {
		t.Errorf("the listing read the blob %d times, want 2 ranges (its end, its directory): %+v", len(reads), reads)
	}
}

// TestZipLayerFiles: an entry's bytes are served decompressed; one compressed with a method
// Lajstrom does not read is 409 before any byte; a zip told by its first bytes lists and serves
// the same; a zip is not decompressed whole.
func TestZipLayerFiles(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	base := versionPath + "/layers/" + f.wheelD.String()
	for _, tc := range []struct{ query, body, entry, name string }{
		{"path=requests/__init__.py", "__version__ = '2.0'\n", "1", "__init__.py"},
		{"entry=2", "Name: requests\nVersion: 2.0\n", "2", "METADATA"},
	} {
		rr := f.do(http.MethodGet, base+"/file?variant=py3-none-any&"+tc.query, "", admin)
		if rr.Code != http.StatusOK || rr.Body.String() != tc.body {
			t.Errorf("%s: %d %q, want 200 %q", tc.query, rr.Code, rr.Body, tc.body)
			continue
		}
		if hdr := rr.Header(); hdr.Get("Lajstrom-Entry") != tc.entry || hdr.Get("Content-Disposition") != "attachment; filename="+tc.name ||
			hdr.Get("Content-Length") != strconv.Itoa(len(tc.body)) {
			t.Errorf("%s: headers %v", tc.query, hdr)
		}
	}
	wantError(t, f.do(http.MethodGet, base+"/file?variant=py3-none-any&path=requests/table.lzma", "", admin),
		http.StatusConflict, codeConflict, "compression method 14")
	wantError(t, f.do(http.MethodGet, base+"/file?variant=py3-none-any&entry=0", "", admin), http.StatusConflict, codeConflict, "is a dir")
	wantError(t, f.do(http.MethodGet, base+"?variant=py3-none-any&decompress=true", "", admin), http.StatusConflict, codeConflict,
		"not a compressed tar")

	var told EntryList
	decodeJSON(t, f.do(http.MethodGet, versionPath+"/layers/"+f.wheel2D.String()+"/entries?variant=py2-none-any", "", admin), http.StatusOK, &told)
	if len(told.Entries) != 2 || told.Entries[1].Path != "requests/__init__.py" {
		t.Errorf("a zip by its first bytes: %+v", told)
	}
	rr := f.do(http.MethodGet, versionPath+"/layers/"+f.wheel2D.String()+"/file?variant=py2-none-any&entry=1", "", admin)
	if rr.Code != http.StatusOK || rr.Body.String() != "__version__ = '2.0'\n" {
		t.Errorf("a file of a zip by its first bytes: %d %q", rr.Code, rr.Body)
	}
}

// wholeBlobs is a registry that answers a range with the whole blob, 200, as one whose vendor
// fails ranges is asked.
type wholeBlobs struct{ *providertest.Fake }

func (w wholeBlobs) OpenBlob(ctx context.Context, name string, d digest.Digest, _ string, redirect bool) (provider.Blob, error) {
	return w.Fake.OpenBlob(ctx, name, d, "", redirect)
}

// TestZipLayerWholeBlobs: on a registry that answers ranges whole, a zip layer lists and serves
// the same bytes, each read skipping what is before its range.
func TestZipLayerWholeBlobs(t *testing.T) {
	f := newBrowseFixture(t, Options{})
	b := &browsed{prov: wholeBlobs{f.fake}, name: "pypi/libs/requests"}
	z := zipOfEntries(t, wheelEntries)
	d := ocispec.Descriptor{Digest: f.wheelD, Size: int64(len(z))}
	at := &blobAt{open: func(off, n int64) (io.ReadCloser, error) {
		return (&handler{}).openLayer(context.Background(), b, d, nil, off, n)
	}}
	p := make([]byte, 10)
	if n, err := at.ReadAt(p, 5); n != 10 || err != nil || !bytes.Equal(p, z[5:15]) {
		t.Fatalf("ReadAt(10 at 5): %d %q %v, want %q", n, p, err, z[5:15])
	}
	if n, err := at.ReadAt(p, int64(len(z))-4); n != 4 || !errors.Is(err, io.EOF) || !bytes.Equal(p[:4], z[len(z)-4:]) {
		t.Fatalf("ReadAt past the end: %d %v", n, err)
	}
	var got []string
	err := archive.WalkZip(context.Background(), at, int64(len(z)), archive.Limits{}, func(e archive.Entry, data io.Reader) error {
		bs, err := io.ReadAll(data)
		if e.Path == "requests/table.lzma" {
			return nil
		}
		got = append(got, e.Path+"="+string(bs))
		return err
	})
	if want := "requests/= requests/__init__.py=__version__ = '2.0'\n requests-2.0.dist-info/METADATA=Name: requests\nVersion: 2.0\n"; err != nil ||
		strings.Join(got, " ") != want {
		t.Errorf("walk: %q, %v; want %q", strings.Join(got, " "), err, want)
	}
}
