package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/provider/providertest"
)

// imageFixture is the API over a Fake registry with the oci repo oci/apps and the image web: the
// tag 1.4.0, two tar+gzip layers (the second deletes app/.env with a whiteout and replaces
// etc/app.conf); the tag multi, an index of linux/amd64 and linux/arm64/v8; the tag docker, the
// same image under Docker's media type.
type imageFixture struct {
	*fixture
	fake         *providertest.Fake
	layers       []ocispec.Descriptor
	image, index digest.Digest
}

func gzipTar(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, err := w.Write(tarOfEntries(t, entries))
	must(t, err)
	must(t, w.Close())
	return b.Bytes()
}

func newImageFixture(t *testing.T) *imageFixture {
	t.Helper()
	ctx := context.Background()
	f := &imageFixture{fake: &providertest.Fake{RegistryName: "local"}}
	f.fixture = newFixture(t, Options{Providers: provider.Map{"local": f.fake}})
	f.repos.Formats = oneOf("raw", "pypi", "oci")
	f.create(t, "oci", "apps")
	rr, err := f.fake.Repository(ctx, "oci/apps/web")
	must(t, err)
	push := func(mt string, b []byte) ocispec.Descriptor {
		d := ocispec.Descriptor{MediaType: mt, Digest: digest.FromBytes(b), Size: int64(len(b))}
		must(t, rr.Push(ctx, d, bytes.NewReader(b)))
		return d
	}
	for _, l := range [][]tarEntry{
		{{h: tarHeader("etc/app.conf"), data: "port=80\n"}, {h: tarHeader("app/.env"), data: "TOKEN=secret\n"}, {h: tarHeader("app/main"), data: "ELF"}},
		{{h: tarHeader("app/.wh..env")}, {h: tarHeader("etc/app.conf"), data: "port=8080\n"}, {h: tarHeader("app/main"), data: "ELF2"}},
	} {
		f.layers = append(f.layers, push(ocispec.MediaTypeImageLayerGzip, gzipTar(t, l)))
	}
	config := push(ocispec.MediaTypeImageConfig, []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`))
	manifest := func(mt string) ocispec.Descriptor {
		raw, err := json.Marshal(ocispec.Manifest{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: mt, Config: config, Layers: f.layers})
		must(t, err)
		return push(mt, raw)
	}
	img := manifest(ocispec.MediaTypeImageManifest)
	f.image = img.Digest
	must(t, rr.Tag(ctx, img, "1.4.0"))
	must(t, rr.Tag(ctx, manifest(mediaTypeDockerManifest), "docker"))
	amd, arm := img, img
	amd.Platform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	arm.Platform = &ocispec.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}
	raw, err := json.Marshal(ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{amd, arm}})
	must(t, err)
	ix := push(ocispec.MediaTypeImageIndex, raw)
	f.index = ix.Digest
	must(t, rr.Tag(ctx, ix, "multi"))
	return f
}

const imagePath = "/api/v1/repos/oci/apps/packages/web/versions/"

// TestBrowseImage: an image of an oci repo by tag or digest: its layers, the entries of a layer
// with its whiteout, and the file a later layer deletes, as the layer holds it; Docker's media
// type too; a tag the registry does not have is 404, a path that climbs 400.
func TestBrowseImage(t *testing.T) {
	f := newImageFixture(t)
	for _, ref := range []string{"1.4.0", f.image.String(), "docker"} {
		var l LayerList
		decodeJSON(t, f.do(http.MethodGet, imagePath+ref+"/layers", "", admin), http.StatusOK, &l)
		if len(l.Layers) != 2 || l.Layers[0].Archive == nil || *l.Layers[0].Archive != "tar+gzip" || l.Config == nil || l.Config.Archive != nil {
			t.Errorf("%s: layers %+v, config %+v", ref, l.Layers, l.Config)
		}
	}
	var e EntryList
	decodeJSON(t, f.do(http.MethodGet, imagePath+"1.4.0/layers/"+f.layers[1].Digest.String()+"/entries", "", admin), http.StatusOK, &e)
	if len(e.Entries) != 3 || e.Entries[0].Whiteout != "file" || e.Entries[0].Path != "app/.wh..env" {
		t.Errorf("the second layer's entries: %+v", e.Entries)
	}
	rr := f.do(http.MethodGet, imagePath+"1.4.0/layers/"+f.layers[0].Digest.String()+"/file?path=app/.env", "", admin)
	if rr.Code != http.StatusOK || rr.Body.String() != "TOKEN=secret\n" {
		t.Errorf("the deleted .env: %d %q", rr.Code, rr.Body)
	}
	wantError(t, f.do(http.MethodGet, imagePath+"9.9/layers", "", admin), http.StatusNotFound, codeNotFound)
	wantError(t, f.do(http.MethodGet, "/api/v1/repos/oci/apps/packages/web%2F..%2Fx/versions/1.4.0/layers", "", admin),
		http.StatusBadRequest, codeInvalid)
}

// TestBrowseImageIndex: an index without ?platform= lists its manifests with their platforms and
// is 400 on a layer, naming the platforms; os/arch picks the first manifest of that os and
// architecture, os/arch/variant exactly; a platform the index lacks is 404.
func TestBrowseImageIndex(t *testing.T) {
	f := newImageFixture(t)
	var l LayerList
	decodeJSON(t, f.do(http.MethodGet, imagePath+"multi/layers", "", admin), http.StatusOK, &l)
	if l.Digest != f.index.String() || len(l.Manifests) != 2 || l.Manifests[1].Platform != "linux/arm64/v8" || l.Layers != nil {
		t.Errorf("the index: %+v", l)
	}
	wantError(t, f.do(http.MethodGet, imagePath+"multi/layers/"+f.layers[0].Digest.String()+"/entries", "", admin),
		http.StatusBadRequest, codeInvalid, "linux/amd64, linux/arm64/v8")
	for _, p := range []string{"linux/amd64", "linux/arm64", "linux/arm64/v8"} {
		decodeJSON(t, f.do(http.MethodGet, imagePath+"multi/layers?platform="+p, "", admin), http.StatusOK, &l)
		if l.Digest != f.image.String() || len(l.Layers) != 2 || !strings.HasPrefix(l.Variant, "linux/") {
			t.Errorf("platform %s: %+v", p, l)
		}
	}
	wantError(t, f.do(http.MethodGet, imagePath+"multi/layers?platform=windows/amd64", "", admin), http.StatusNotFound, codeNotFound)
}

// TestBrowseTree: the merged view of the image: each path it shows with the layer it comes from,
// a page at a time, by ?prefix=; a file as the image shows it, from the layer that holds it; a
// deleted one 404.
func TestBrowseTree(t *testing.T) {
	f := newImageFixture(t)
	var tree TreeList
	decodeJSON(t, f.do(http.MethodGet, imagePath+"1.4.0/tree", "", admin), http.StatusOK, &tree)
	got := []string{}
	for _, e := range tree.Entries {
		got = append(got, e.Name+"@"+strconv.Itoa(e.Layer))
	}
	if strings.Join(got, " ") != "app/main@1 etc/app.conf@1" || tree.Truncated != "" {
		t.Errorf("tree: %v, truncated %q", got, tree.Truncated)
	}
	var p1, p2 TreeList
	decodeJSON(t, f.do(http.MethodGet, imagePath+"1.4.0/tree?limit=1", "", admin), http.StatusOK, &p1)
	decodeJSON(t, f.do(http.MethodGet, imagePath+"1.4.0/tree?limit=1&cursor="+p1.Next, "", admin), http.StatusOK, &p2)
	if len(p1.Entries) != 1 || p1.Next == "" || len(p2.Entries) != 1 || p2.Entries[0].Name != "etc/app.conf" || p2.Next != "" {
		t.Errorf("pages of 1: %+v, %+v", p1, p2)
	}
	decodeJSON(t, f.do(http.MethodGet, imagePath+"1.4.0/tree?prefix=etc/", "", admin), http.StatusOK, &tree)
	if len(tree.Entries) != 1 || tree.Entries[0].Name != "etc/app.conf" {
		t.Errorf("prefix etc/: %+v", tree.Entries)
	}

	rr := f.do(http.MethodGet, imagePath+"1.4.0/tree/file?path=/etc/app.conf", "", admin)
	if rr.Code != http.StatusOK || rr.Body.String() != "port=8080\n" || rr.Header().Get("Lajstrom-Layer") != f.layers[1].Digest.String() {
		t.Errorf("etc/app.conf as the image shows it: %d %q from %s", rr.Code, rr.Body, rr.Header().Get("Lajstrom-Layer"))
	}
	wantError(t, f.do(http.MethodGet, imagePath+"1.4.0/tree/file?path=app/.env", "", admin), http.StatusNotFound, codeNotFound, "hidden")
	wantError(t, f.do(http.MethodGet, imagePath+"1.4.0/tree/file", "", admin), http.StatusBadRequest, codeInvalid)
}

// TestBrowseHidden: what the image's layers hold that its merged view hides, each with the layer
// that hides it, how, and its entry in its layer; a page at a time; per platform of an index.
func TestBrowseHidden(t *testing.T) {
	f := newImageFixture(t)
	var h HiddenList
	decodeJSON(t, f.do(http.MethodGet, imagePath+"1.4.0/hidden", "", admin), http.StatusOK, &h)
	wantJSON(t, "hidden", h, `{"hidden": [
		{"path": "app/.env", "layer": 0, "hiddenBy": 1, "how": "whiteout", "entry": 1, "type": "file", "size": 13},
		{"path": "app/main", "layer": 0, "hiddenBy": 1, "how": "replaced", "entry": 2, "type": "file", "size": 3},
		{"path": "etc/app.conf", "layer": 0, "hiddenBy": 1, "how": "replaced", "entry": 0, "type": "file", "size": 8}]}`)
	var paged []string
	next := ""
	for i := 0; i < 5; i++ {
		var p HiddenList
		decodeJSON(t, f.do(http.MethodGet, imagePath+"1.4.0/hidden?limit=1"+next, "", admin), http.StatusOK, &p)
		for _, x := range p.Hidden {
			paged = append(paged, x.Path)
		}
		if p.Next == "" {
			break
		}
		next = "&cursor=" + p.Next
	}
	if strings.Join(paged, " ") != "app/.env app/main etc/app.conf" {
		t.Errorf("hidden in pages of 1: %v", paged)
	}
	wantError(t, f.do(http.MethodGet, imagePath+"multi/hidden", "", admin), http.StatusBadRequest, codeInvalid, "linux/amd64")
	decodeJSON(t, f.do(http.MethodGet, imagePath+"multi/hidden?platform=linux/amd64", "", admin), http.StatusOK, &h)
	if len(h.Hidden) != 3 {
		t.Errorf("hidden of linux/amd64: %+v", h.Hidden)
	}
}
