package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/policy"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/provider/providertest"
)

// browseFixture is the API over a fresh index and a Fake registry "local" with pypi/libs
// requests 2.0 in two variants: the sdist, a tar+gzip layer with three files, and a wheel, a
// layer it does not read as an archive.
type browseFixture struct {
	*fixture
	fake      *providertest.Fake
	tarball   []byte // the sdist's tar, uncompressed
	sdist     []byte // its layer: the tar gzipped
	sdistD    digest.Digest
	wheelD    digest.Digest
	manifestD digest.Digest // the sdist variant's manifest
}

// tarOfFiles is a tar of the files named and given in pairs: name, data, name, data...
func tarOfFiles(t *testing.T, pairs ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for len(pairs) >= 2 {
		name, data := pairs[0], pairs[1]
		pairs = pairs[2:]
		must(t, w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}))
		_, err := io.WriteString(w, data)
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
	f.tarball = tarOfFiles(t, "requests-2.0/PKG-INFO", "Name: requests\n", "requests-2.0/.env", "TOKEN=secret\n",
		"requests-2.0/setup.py", "setup()\n")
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
	wheel := blob([]byte("PK\x03\x04 not really"), "application/vnd.lajstrom.pypi.wheel.v1+zip")
	wheel.Annotations = map[string]string{ocispec.AnnotationTitle: "requests-2.0-py3-none-any.whl"}
	f.sdistD, f.wheelD = sdist.Digest, wheel.Digest
	pkg := index.Package{RepoID: repo.ID, Name: "requests", NameOCI: "requests"}
	must(t, f.st.UpsertPackage(ctx, &pkg))
	for variant, layer := range map[string]ocispec.Descriptor{"sdist": sdist, "py3-none-any": wheel} {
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
	if l := got.(map[string]any)["layers"].([]any)[0].(map[string]any); l["archive"] != nil {
		t.Errorf("the wheel's layer: archive %v, want null", l["archive"])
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
// 404), and a version the policy denies is 403 on every browsing route.
func TestBrowseAccessAndPolicy(t *testing.T) {
	f := newBrowseFixture(t, Options{Auth: fakeAuth{grants: map[string]bool{"user:alice read pypi/libs": true}}})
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
	f.h = recordStatuses(New(Options{Repos: f.repos, Log: slog.New(slog.DiscardHandler), Providers: provider.Map{"local": f.fake}, Policy: d}))
	for _, route := range []string{"/layers?variant=sdist", "/layers/" + f.sdistD.String() + "?variant=sdist"} {
		rr := f.do(http.MethodGet, versionPath+route, "", admin)
		wantError(t, rr, http.StatusForbidden, codeForbidden)
		if !bytes.Contains(rr.Body.Bytes(), []byte("CVE-2026-1234")) {
			t.Errorf("%s: %s, want the rule's reason", route, rr.Body)
		}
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
	for title, want := range map[string]string{"dist/app.TGZ": "tar+gzip", "x.tar.zst": "tar+zstd", "x.tar": "tar", "x.zip": ""} {
		if got := kindOf(raw(title), nil); string(got) != want {
			t.Errorf("kindOf(raw %q) = %q, want %q", title, got, want)
		}
	}
}
