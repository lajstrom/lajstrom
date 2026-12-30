package gomod

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/lajstrom/lajstrom/internal/testutil"
)

// countingAt counts what is read of a zip.
type countingAt struct {
	*bytes.Reader
	n int64
}

func (c *countingAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.Reader.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// TestReadZipReads: readZip reads the end of a zip and its go.mod, and nothing of its other files,
// so that a publish reads a few ranges of the registry whatever the size of the module (INV-25).
func TestReadZipReads(t *testing.T) {
	const pre = "example.com/lib@v1.0.0/"
	b := zipWith(t, zipFile{name: pre + "data.bin", body: strings.Repeat("x", 32<<20)},
		zipFile{name: pre + "go.mod", body: "module example.com/lib\n"}, zipFile{name: pre + "more.bin", body: strings.Repeat("y", 32<<20)})
	r := &countingAt{Reader: bytes.NewReader(b)}
	z, err := readZip(t.Context(), r, int64(len(b)), lib)
	must(t, err)
	if string(z.goMod) != "module example.com/lib\n" || r.n > 1<<20 {
		t.Errorf("go.mod %q, %d of %d bytes read", z.goMod, r.n, len(b))
	}
}

// TestPublishRefusedStoresNothing: a publish that is refused leaves no manifest, no package and no
// open upload session.
func TestPublishRefusedStoresNothing(t *testing.T) {
	other, _ := testutil.GoModule(testutil.GoModuleOptions{Path: "example.com/other"})
	for name, body := range map[string][]byte{"no zip": []byte(strings.Repeat("not a zip ", 200)), "another module": other, "cut short": other[:len(other)-30]} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.prov.ChunkSize = 64
			if rr := e.send(http.MethodPut, "example.com/lib/@v/v1.0.0.zip", strings.NewReader(string(body))); rr.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d %s, want 400", rr.Code, rr.Body)
			}
			pkgs, err := e.st.ListPackages(t.Context(), e.repo.ID, "")
			must(t, err)
			if e.prov.OpenUploads() != 0 || len(e.prov.PushReferences()) != 0 || len(pkgs) != 0 {
				t.Errorf("%d sessions open, %d manifests pushed, %d packages; want none", e.prov.OpenUploads(), len(e.prov.PushReferences()), len(pkgs))
			}
		})
	}
}
