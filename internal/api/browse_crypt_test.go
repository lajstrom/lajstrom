package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/blobcrypt"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/provider/providertest"
)

// keyring is an Encryption that opens the wrapped options it was given, by fingerprint.
type keyring map[string]blobcrypt.Private

func (k keyring) Wrap(context.Context, index.Repo, blobcrypt.Private) (string, string, error) {
	return "", "", errors.New("keyring: no wrap in a test")
}

func (k keyring) Unwrap(_ context.Context, _ index.Repo, fingerprint, _ string) (blobcrypt.Private, error) {
	p, ok := k[fingerprint]
	if !ok {
		return blobcrypt.Private{}, errors.New("keyring: no key " + fingerprint)
	}
	return p, nil
}

func (k keyring) Seal(string, []byte) ([]byte, error) { return nil, errors.New("keyring: no seal") }
func (k keyring) Open(string, []byte) ([]byte, error) { return nil, errors.New("keyring: no open") }

// cryptFixture is the API over pypi/vault, an encrypted repo whose secrets 1.0 has three
// encrypted layers: the sdist of browseFixture (tar+gzip), its wheel (zip), and a plain tar
// (x.tar), with their rows of blob_map.
type cryptFixture struct {
	*fixture
	fake         *providertest.Fake
	sdist, wheel []byte // the plaintexts
	tarball      []byte
	sdistD, tarD digest.Digest
	wheelD       digest.Digest
	sdistPlain   digest.Digest
	keys         keyring
	client       []byte   // the manifest as the client pushed it
	plain        [][]byte // the layers' plaintexts, in order
}

const vaultPath = "/api/v1/repos/pypi/vault/packages/secrets/versions/1.0"

// newCryptFixture makes the fixture, the API with the keys or as a server without the master key,
// and the plain tar's ciphertext changed when tamper.
func newCryptFixture(t *testing.T, withKeys, tamper bool, opts ...func(*Options)) *cryptFixture {
	t.Helper()
	ctx := context.Background()
	f := &cryptFixture{fake: &providertest.Fake{RegistryName: "local"}, keys: keyring{}}
	o := Options{Providers: provider.Map{"local": f.fake}}
	if withKeys {
		o.Encryption = f.keys
	}
	for _, opt := range opts {
		opt(&o)
	}
	f.fixture = newFixture(t, o)
	repo := f.create(t, "pypi", "vault")
	rr, err := f.fake.Repository(ctx, "pypi/vault/secrets")
	must(t, err)
	f.tarball = tarOfEntries(t, sdistEntries)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, err = zw.Write(f.tarball)
	must(t, err)
	must(t, zw.Close())
	f.sdist, f.wheel = gz.Bytes(), zipOfEntries(t, wheelEntries)
	// The manifest is stored as ingest stores it: the client's, its layers changed in place by
	// profile.EncryptManifest, with a row of blob_map for each layer and one for the manifest.
	var rows []index.BlobMap
	stored := map[digest.Digest]profile.EncryptedLayer{}
	seal := func(plain []byte, mt, title, fp string, tamper bool) (ocispec.Descriptor, digest.Digest) {
		opts := blobcrypt.NewPrivate()
		opts.Digest = digest.FromBytes(plain)
		ct, mac, err := blobcrypt.Seal(opts, plain)
		must(t, err)
		if tamper {
			ct[len(ct)-1] ^= 1 // after the tar's end: the tar reads, the layer's HMAC does not match
		}
		d := ocispec.Descriptor{MediaType: "application/octet-stream", Digest: digest.FromBytes(ct), Size: int64(len(ct))}
		must(t, rr.Push(ctx, d, bytes.NewReader(ct)))
		f.keys[fp] = opts
		rows = append(rows, index.BlobMap{RepoID: repo.ID, Path: "secrets", Kind: index.BlobMapBlob, Plain: opts.Digest, Stored: d.Digest,
			Size: d.Size, KeyFingerprint: fp, Wrapped: "jwe of " + fp, PubOpts: blobcrypt.EncodePublic(mac)})
		stored[opts.Digest] = profile.EncryptedLayer{Stored: d.Digest, JWE: "jwe of " + fp, PubOpts: blobcrypt.EncodePublic(mac)}
		f.plain = append(f.plain, plain)
		return ocispec.Descriptor{MediaType: mt, Digest: opts.Digest, Size: int64(len(plain)),
			Annotations: map[string]string{ocispec.AnnotationTitle: title}}, d.Digest
	}
	sdist, sdistD := seal(f.sdist, "application/vnd.lajstrom.pypi.sdist.v1.tar+gzip", "secrets-1.0.tar.gz", "k1", false)
	wheel, wheelD := seal(f.wheel, "application/vnd.lajstrom.pypi.wheel.v1+zip", "secrets-1.0-py3-none-any.whl", "k2", false)
	plainTar, tarD := seal(append(bytes.Clone(f.tarball), make([]byte, 4096)...), "application/vnd.lajstrom.raw.file.v1", "x.tar", "k3", tamper)
	f.sdistD, f.wheelD, f.tarD, f.sdistPlain = sdistD, wheelD, tarD, sdist.Digest
	pkg := index.Package{RepoID: repo.ID, Name: "secrets", NameOCI: "secrets"}
	must(t, f.st.UpsertPackage(ctx, &pkg))
	m := ocispec.Manifest{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageManifest,
		ArtifactType: "application/vnd.lajstrom.pypi.v1", Config: ocispec.DescriptorEmptyJSON, Layers: []ocispec.Descriptor{sdist, wheel, plainTar},
		Annotations: map[string]string{"lajstrom.version": "1.0"}}
	client, err := json.Marshal(m)
	must(t, err)
	raw, err := profile.EncryptManifest(client, stored, "")
	must(t, err)
	f.client = client
	desc := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(raw), Size: int64(len(raw))}
	must(t, rr.Push(ctx, desc, bytes.NewReader(raw)))
	rows = append(rows, index.BlobMap{RepoID: repo.ID, Path: "secrets", Kind: index.BlobMapManifest, Plain: digest.FromBytes(client),
		Stored: desc.Digest, Size: desc.Size})
	must(t, f.st.PutBlobMap(ctx, rows))
	must(t, f.st.UpsertVersion(ctx, &index.Version{PackageID: pkg.ID, Version: "1.0", Tag: "1.0", Digest: desc.Digest,
		ArtifactType: "application/vnd.lajstrom.pypi.v1", CreatedAt: testNow}))
	return f
}

// TestBrowseEncrypted: an encrypted repo's layers are listed and served decrypted, a tar+gzip one
// by its stream and a zip one by ranges at any offset; the layer whole is the plaintext, and
// decompressed its tar; no table of contents goes into layer_tocs, and the second listing comes
// from the replica's memory, not the registry.
func TestBrowseEncrypted(t *testing.T) {
	f := newCryptFixture(t, true, false)
	var layers LayerList
	decodeJSON(t, f.do(http.MethodGet, vaultPath+"/layers", "", admin), http.StatusOK, &layers)
	if kinds := []string{*layers.Layers[0].Archive, *layers.Layers[1].Archive, *layers.Layers[2].Archive}; kinds[0] != "tar+gzip" || kinds[1] != "zip" || kinds[2] != "tar" {
		t.Errorf("kinds %v", kinds)
	}
	sdist := vaultPath + "/layers/" + f.sdistD.String()
	var all EntryList
	decodeJSON(t, f.do(http.MethodGet, sdist+"/entries", "", admin), http.StatusOK, &all)
	if len(all.Entries) != len(sdistEntries) || all.Entries[2].Path != "requests-2.0/.env" {
		t.Fatalf("the sdist's entries: %+v", all)
	}
	for _, digest := range []digest.Digest{f.sdistD, f.sdistPlain} {
		if _, err := f.st.GetLayerTOC(context.Background(), digest); !errors.Is(err, index.ErrNotFound) {
			t.Errorf("layer_tocs has a row of the encrypted layer %s: %v", digest, err)
		}
	}
	reads := len(f.fake.OpenBlobs())
	decodeJSON(t, f.do(http.MethodGet, sdist+"/entries", "", admin), http.StatusOK, &all)
	if n := len(f.fake.OpenBlobs()); n != reads || len(all.Entries) != len(sdistEntries) {
		t.Errorf("the second listing read the registry %d times, want none", n-reads)
	}
	for _, tc := range []struct{ url, body string }{
		{sdist + "/file?path=requests-2.0/.env", "TOKEN=secret\n"},
		{sdist + "/file?path=requests-2.0/hard", "setup()\n"},
		{vaultPath + "/layers/" + f.wheelD.String() + "/file?path=requests-2.0.dist-info/METADATA", "Name: requests\nVersion: 2.0\n"},
		{vaultPath + "/layers/" + f.tarD.String() + "/file?entry=1", "Name: requests\n"},
		{sdist + "?decompress=true", string(f.tarball)},
		{sdist, string(f.sdist)},
	} {
		if rr := f.do(http.MethodGet, tc.url, "", admin); rr.Code != http.StatusOK || rr.Body.String() != tc.body {
			t.Errorf("%s: %d, %d bytes; want 200 and %d", tc.url, rr.Code, rr.Body.Len(), len(tc.body))
		}
	}
	var wheel EntryList
	decodeJSON(t, f.do(http.MethodGet, vaultPath+"/layers/"+f.wheelD.String()+"/entries", "", admin), http.StatusOK, &wheel)
	if len(wheel.Entries) != len(wheelEntries) {
		t.Errorf("the wheel's entries: %+v", wheel)
	}
}

// TestBrowseEncryptedWholeBlobs: on a registry that answers a range whole, a range of an encrypted
// layer is decrypted from the blob's start and read past the bytes before it.
func TestBrowseEncryptedWholeBlobs(t *testing.T) {
	f := newCryptFixture(t, true, false)
	b := &browsed{prov: wholeBlobs{f.fake}, name: "pypi/vault/secrets"}
	d := ocispec.Descriptor{Digest: f.wheelD, Size: int64(len(f.wheel))}
	rc, err := (&handler{}).openLayer(context.Background(), b, d, &format.BlobKey{Private: f.keys["k2"]}, 100, 50)
	must(t, err)
	got, err := io.ReadAll(rc)
	if _ = rc.Close(); err != nil || !bytes.Equal(got, f.wheel[100:150]) {
		t.Errorf("a range of an encrypted layer, answered whole: %q, %v; want %q", got, err, f.wheel[100:150])
	}
}

// TestBrowseEncryptedRefused: without the master key an encrypted layer is 501 and listed without
// a kind; a layer whose ciphertext was changed lists no entries: its HMAC is checked at its end.
func TestBrowseEncryptedRefused(t *testing.T) {
	no := newCryptFixture(t, false, false)
	for _, route := range []string{"/entries", "/file?entry=1", "", "?decompress=true"} {
		rr := no.do(http.MethodGet, vaultPath+"/layers/"+no.sdistD.String()+route, "", admin)
		if rr.Code != http.StatusNotImplemented || !bytes.Contains(rr.Body.Bytes(), []byte("no master key")) {
			t.Errorf("%s without keys: %d %s, want 501 naming the master key", route, rr.Code, rr.Body)
		}
	}
	var layers LayerList
	decodeJSON(t, no.do(http.MethodGet, vaultPath+"/layers", "", admin), http.StatusOK, &layers)
	if layers.Layers[0].Archive != nil {
		t.Errorf("without keys, an encrypted layer's kind: %v", *layers.Layers[0].Archive)
	}

	bad := newCryptFixture(t, true, true)
	if rr := bad.do(http.MethodGet, vaultPath+"/layers/"+bad.tarD.String()+"/entries", "", admin); rr.Code != http.StatusInternalServerError {
		t.Errorf("a changed ciphertext: %d %s, want 500", rr.Code, rr.Body)
	}
}

// TestTOCMemory: the least recently used table goes first; one larger than the memory is not kept.
func TestTOCMemory(t *testing.T) {
	m := newTOCMemory(25)
	m.put("a", make([]byte, 10), "")
	m.put("b", make([]byte, 10), "maxEntries")
	if _, cut, ok := m.get("b"); !ok || cut != "maxEntries" {
		t.Fatal("b is not kept")
	}
	m.get("a")
	m.put("c", make([]byte, 10), "") // b is the least recently used
	if _, _, ok := m.get("b"); ok {
		t.Error("b is kept past the memory")
	}
	for _, k := range []string{"a", "c"} {
		if _, _, ok := m.get(k); !ok {
			t.Errorf("%s is not kept", k)
		}
	}
	m.put("a", make([]byte, 5), "")
	m.put("big", make([]byte, 26), "")
	if _, _, ok := m.get("big"); ok || m.used != 15 {
		t.Errorf("used %d, big kept %v; want 15 and not", m.used, ok)
	}
}

// TestBrowseEncryptedArchive: the archive of an encrypted repo's version is what a client pulls:
// the manifest as the client pushed it, byte for byte, and each layer decrypted under its
// plaintext digest.
func TestBrowseEncryptedArchive(t *testing.T) {
	f := newCryptFixture(t, true, false)
	rr := f.do(http.MethodGet, vaultPath+"/archive", "", admin)
	if rr.Code != http.StatusOK {
		t.Fatalf("archive: %d %s", rr.Code, rr.Body)
	}
	files := untar(t, rr.Body.Bytes())
	var layout ocispec.Index
	must(t, json.Unmarshal(files["index.json"], &layout))
	top := digest.FromBytes(f.client)
	if len(layout.Manifests) != 1 || layout.Manifests[0].Digest != top || layout.Manifests[0].Size != int64(len(f.client)) {
		t.Fatalf("index.json names %+v, want the client's manifest %s", layout.Manifests, top)
	}
	if !bytes.Equal(files["blobs/sha256/"+top.Encoded()], f.client) {
		t.Errorf("the manifest is not the client's: %s", files["blobs/sha256/"+top.Encoded()])
	}
	for _, plain := range f.plain {
		if d := digest.FromBytes(plain); !bytes.Equal(files["blobs/sha256/"+d.Encoded()], plain) {
			t.Errorf("the layer %s is not its plaintext (%d bytes)", d, len(files["blobs/sha256/"+d.Encoded()]))
		}
	}
	for name, b := range files {
		if enc, ok := strings.CutPrefix(name, "blobs/sha256/"); ok && digest.FromBytes(b).Encoded() != enc {
			t.Errorf("%s holds bytes of another digest", name)
		}
	}

}

// TestBrowseEncryptedArchiveRefused: a manifest whose client form its row of blob_map does not
// name is 500; a layer changed in the registry ends the tar short.
func TestBrowseEncryptedArchiveRefused(t *testing.T) {
	f := newCryptFixture(t, true, false)
	vault, err := f.st.GetRepo(context.Background(), "pypi", "vault")
	must(t, err)
	rows, err := f.st.ListBlobMap(context.Background(), vault.ID, "secrets")
	must(t, err)
	for _, row := range rows {
		if row.Kind == index.BlobMapManifest {
			row.ID, row.Plain = 0, digest.FromString("another manifest")
			must(t, f.st.PutBlobMap(context.Background(), []index.BlobMap{row}))
		}
	}
	if rr := f.do(http.MethodGet, vaultPath+"/archive", "", admin); rr.Code != http.StatusInternalServerError {
		t.Errorf("a manifest whose client form blob_map does not name: %d, want 500", rr.Code)
	}

	bad := newCryptFixture(t, true, true)
	rr := bad.do(http.MethodGet, vaultPath+"/archive", "", admin)
	tr := tar.NewReader(bytes.NewReader(rr.Body.Bytes()))
	err = nil
	for err == nil {
		if _, err = tr.Next(); err == nil {
			_, err = io.Copy(io.Discard, io.LimitReader(tr, 1<<20))
		}
	}
	if errors.Is(err, io.EOF) {
		t.Error("the archive with a changed layer is a whole tar")
	}
}
