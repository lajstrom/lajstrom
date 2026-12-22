package conan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
)

// as sends a request to e's routes as principal, with basic credentials when user is not "".
func (e *testEnv) as(t *testing.T, principal auth.Principal, method, path, user, secret string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	Plugin{}.Routes(format.NewRouter(mux, Name, e.deps), e.deps)
	req := httptest.NewRequest(method, "/conan/cpp/"+path, body)
	if user != "" {
		req.SetBasicAuth(user, secret)
	}
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req.WithContext(auth.WithPrincipal(req.Context(), principal)))
	return rr
}

var alice = auth.Principal{Kind: auth.KindUser, Name: "alice"}

// TestLogin: authenticate hands back the token the client logged in with, a personal access or a
// deploy token only, never a password; check_credentials refuses an anonymous caller.
func TestLogin(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		secret string
		want   int
	}{
		{auth.PATPrefix + "secret", http.StatusOK},
		{auth.DeployPrefix + "secret", http.StatusOK},
		{"a password", http.StatusUnauthorized},
	} {
		rr := e.as(t, alice, http.MethodGet, "v2/users/authenticate", "alice", tc.secret, nil)
		if rr.Code != tc.want || (tc.want == http.StatusOK && rr.Body.String() != tc.secret) {
			t.Errorf("authenticate with %q: %d %q, want %d", tc.secret[:5], rr.Code, rr.Body, tc.want)
		}
		if tc.want == http.StatusOK && rr.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("the token's answer is cached: %q", rr.Header().Get("Cache-Control"))
		}
	}
	if rr := e.as(t, auth.Anonymous, http.MethodGet, "v2/users/authenticate", "", "", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("authenticate without credentials: %d", rr.Code)
	}
	if rr := e.as(t, auth.Anonymous, http.MethodGet, "v2/users/check_credentials", "", "", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("check_credentials anonymous: %d", rr.Code)
	}
	if rr := e.as(t, alice, http.MethodGet, "v2/users/check_credentials", "", "", nil); rr.Code != http.StatusOK {
		t.Errorf("check_credentials as alice: %d", rr.Code)
	}
}

// TestHostedOnly: a conan repo of another kind is refused before anything is read.
func TestHostedOnly(t *testing.T) {
	e := newEnv(t)
	mirror := index.Repo{Format: Name, Name: "mirror", Registry: "local", Kind: "proxy"}
	must(t, e.st.CreateRepo(t.Context(), &mirror))
	mux := http.NewServeMux()
	Plugin{}.Routes(format.NewRouter(mux, Name, e.deps), e.deps)
	req := httptest.NewRequest(http.MethodPut, "/conan/mirror/"+recipePath+"/files/conanfile.py", unreadableBody{t})
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req.WithContext(auth.WithPrincipal(req.Context(), alice)))
	if rr.Code != http.StatusNotImplemented {
		t.Errorf("a proxy repo: %d %s", rr.Code, rr.Body)
	}
}

// TestControlFileLength: a control file whose Content-Length is over the bound is 413 before its
// body is read.
func TestControlFileLength(t *testing.T) {
	e := newEnv(t)
	mux := http.NewServeMux()
	Plugin{}.Routes(format.NewRouter(mux, Name, e.deps), e.deps)
	req := httptest.NewRequest(http.MethodPut, "/conan/cpp/"+recipePath+"/files/conanfile.py", unreadableBody{t})
	req.ContentLength = maxControlFile + 1
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req.WithContext(auth.WithPrincipal(req.Context(), alice)))
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversized conanfile.py: %d", rr.Code)
	}
}

// TestManifestPaths: an entry of conanmanifest.txt outside the package, absolute, or twice is 400.
func TestManifestPaths(t *testing.T) {
	for _, line := range []string{"../evil", "/etc/passwd", "a/../b", "a\\b"} {
		if _, err := parseManifest("1700000000\n" + line + ": d41d8cd98f00b204e9800998ecf8427e\n"); !errors.Is(err, format.ErrInvalid) {
			t.Errorf("%q: %v, want ErrInvalid", line, err)
		}
	}
	if _, err := parseManifest("1700000000\na: d41d8cd98f00b204e9800998ecf8427e\na: d41d8cd98f00b204e9800998ecf8427e\n"); !errors.Is(err, format.ErrInvalid) {
		t.Errorf("an entry twice: %v", err)
	}
	if m, err := parseManifest("1700000000\nexport_source/a.h: d41d8cd98f00b204e9800998ecf8427e\n"); err != nil || len(m) != 1 {
		t.Errorf("a file of the sources: %v, %v", m, err)
	}
}

// TestValidateManifest: a manifest from the registry (reindex) with a file twice, of another media
// type or digest algorithm, of a file Conan has not, with two archives of one kind, or a control
// file the registry answers with another size than its layer, is refused; the same manifest
// without the fault is taken.
func TestValidateManifest(t *testing.T) {
	content := map[string]string{"conanfile.py": "recipe", "conanmanifest.txt": manifest("conanfile.py", "recipe"),
		"conan_export.tgz": "a", "conan_export.tar.zst": "b", "metadata.json": "{}"}
	layer := func(title string) profile.Layer {
		c := content[title]
		return profile.Layer{Title: title, MediaType: fileType, Digest: digest.FromString(c), Size: int64(len(c))}
	}
	fetch := func(_ context.Context, d digest.Digest) (io.ReadCloser, error) {
		for _, c := range content {
			if digest.FromString(c) == d || digest.SHA512.FromString(c) == d {
				return io.NopCloser(strings.NewReader(c)), nil
			}
		}
		return nil, errors.New("no such blob")
	}
	validate := func(files []profile.Layer) error {
		m, err := profile.Build(profile.Annotations{Format: Name, Repo: "cpp", Name: "hello/_/_", Version: "1.0",
			Variant: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Created: time.Unix(1700000000, 0).UTC()}, files, nil)
		if err != nil { // the profile refuses it already, as Validate's profile.Validate does
			return fmt.Errorf("%w: %w", format.ErrInvalid, err)
		}
		_, err = Plugin{}.Validate(context.Background(), index.Repo{}, m, fetch)
		return err
	}
	good := []profile.Layer{layer("conanmanifest.txt"), layer("conanfile.py")}
	if err := validate(good); err != nil {
		t.Fatalf("a whole recipe: %v", err)
	}
	longer := layer("conanfile.py")
	longer.Size++
	for name, files := range map[string][]profile.Layer{
		"a file twice":        {layer("conanmanifest.txt"), layer("conanfile.py"), layer("conanfile.py")},
		"another media type":  {layer("conanmanifest.txt"), {Title: "conanfile.py", MediaType: "text/plain", Digest: digest.FromString("recipe"), Size: 6}},
		"another algorithm":   {layer("conanmanifest.txt"), {Title: "conanfile.py", MediaType: fileType, Digest: digest.SHA512.FromString("recipe"), Size: 6}},
		"another file":        {layer("conanmanifest.txt"), layer("conanfile.py"), layer("metadata.json")},
		"two export archives": {layer("conanmanifest.txt"), layer("conanfile.py"), layer("conan_export.tgz"), layer("conan_export.tar.zst")},
		"another size":        {layer("conanmanifest.txt"), longer},
	} {
		if err := validate(files); !errors.Is(err, format.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// TestRemovePackages: DELETE …/packages removes a recipe revision's binaries and keeps the recipe.
func TestRemovePackages(t *testing.T) {
	e := newEnv(t)
	e.request(t, "PUT", recipePath+"/files/conanfile.py", "recipe", 201)
	e.request(t, "PUT", recipePath+"/files/conanmanifest.txt", manifest("conanfile.py", "recipe"), 201)
	info := "[settings]\nos=Linux\n"
	e.request(t, "PUT", binaryPath+"/files/conaninfo.txt", info, 201)
	e.request(t, "PUT", binaryPath+"/files/conan_package.tgz", "archive", 201)
	e.request(t, "PUT", binaryPath+"/files/conanmanifest.txt", manifest("conaninfo.txt", info), 201)
	e.request(t, "DELETE", recipePath+"/packages", "", 200)
	e.request(t, "GET", binaryPath+"/files", "", 404)
	e.request(t, "GET", recipePath+"/files/conanfile.py", "", 200)
}

// TestReferenceNames: a name, version, user or channel outside Conan's characters, or starting
// with a dot, is 400.
func TestReferenceNames(t *testing.T) {
	e := newEnv(t)
	for _, ref := range []string{".hello/1.0/_/_", "hel~lo/1.0/_/_", "hello/1%200/_/_", "hello/1.0/-user/_"} {
		if rr := e.as(t, alice, http.MethodGet, "v2/conans/"+ref+"/latest", "", "", nil); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", ref, rr.Code)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
