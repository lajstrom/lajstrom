package conan

import (
	"crypto/md5" //nolint:gosec // Conan manifest fixtures require MD5.
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/index/reindex"
	"github.com/lajstrom/lajstrom/internal/index/sqlite"
	"github.com/lajstrom/lajstrom/internal/ingest"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/provider/providertest"
	"github.com/lajstrom/lajstrom/internal/server"
)

const recipePath = "v2/conans/hello/1.0/_/_/revisions/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const binaryPath = recipePath + "/packages/" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" + "/revisions/cccccccccccccccccccccccccccccccc"

type testEnv struct {
	handler http.Handler
	st      *sqlite.Store
	repo    index.Repo
	deps    format.Deps
	pipe    *ingest.Pipeline
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := index.Repo{Format: Name, Name: "cpp", Registry: "local", Kind: "hosted"}
	if err := st.CreateRepo(ctx, &repo); err != nil {
		t.Fatal(err)
	}
	providers := provider.Map{"local": &providertest.Fake{RegistryName: "local"}}
	log := slog.New(slog.DiscardHandler)
	pipe := ingest.New(ingest.Options{Index: st, Providers: providers, Log: log, Plugins: func(name string) (format.Plugin, bool) { return Plugin{}, name == Name }})
	deps := format.Deps{Index: st, Ingest: pipe, Sessions: pipe, Providers: providers, Log: log}
	mux := http.NewServeMux()
	Plugin{}.Routes(format.NewRouter(mux, Name, deps), deps)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Kind: auth.KindUser, Name: "alice"}))
		mux.ServeHTTP(w, r)
	})
	return &testEnv{h, st, repo, deps, pipe}
}
func (e *testEnv) request(t *testing.T, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	e.handler.ServeHTTP(rr, httptest.NewRequest(method, "/conan/cpp/"+path, strings.NewReader(body)))
	if rr.Code != status {
		t.Fatalf("%s %s: %d want %d: %s", method, path, rr.Code, status, rr.Body)
	}
	return rr
}
func TestPublication(t *testing.T) {
	e := newEnv(t)
	e.request(t, "PUT", recipePath+"/files/conanfile.py", "recipe", 201)
	e.request(t, "GET", recipePath+"/files", "", 404)
	e.request(t, "PUT", recipePath+"/files/conanmanifest.txt", manifest("conanfile.py", "recipe"), 201)
	e.request(t, "GET", recipePath+"/files", "", 200)
	rr := e.request(t, "GET", recipePath+"/files/conanfile.py", "", 200)
	if rr.Body.String() != "recipe" {
		t.Fatalf("file: %s", rr.Body)
	}
	e.request(t, "PUT", binaryPath+"/files/conaninfo.txt", "[settings]\nos=Linux\n[options]\nshared=False\n", 201)
	e.request(t, "PUT", binaryPath+"/files/conan_package.tgz", "archive", 201)
	e.request(t, "PUT", binaryPath+"/files/conanmanifest.txt", manifest("conaninfo.txt", "[settings]\nos=Linux\n[options]\nshared=False\n"), 201)
	rr = e.request(t, "GET", recipePath+"/search", "", 200)
	if !strings.Contains(rr.Body.String(), `"os":"Linux"`) {
		t.Fatalf("package search: %s", rr.Body)
	}
	e.request(t, "GET", "v2/conans/hello/1.0/_/_/latest", "", 200)
	rr = e.request(t, "GET", "v2/conans/search?q=hello/*", "", 200)
	if !strings.Contains(rr.Body.String(), "hello/1.0") {
		t.Fatalf("search: %s", rr.Body)
	}
	// Identical repeat is idempotent; replacement bytes must not overwrite a revision.
	e.request(t, "PUT", recipePath+"/files/conanfile.py", "recipe", 201)
	e.request(t, "PUT", recipePath+"/files/conanmanifest.txt", manifest("conanfile.py", "recipe"), 201)
	e.request(t, "PUT", recipePath+"/files/conanfile.py", "changed", 201)
	e.request(t, "PUT", recipePath+"/files/conanmanifest.txt", manifest("conanfile.py", "changed"), 409)
	e.request(t, "DELETE", recipePath, "", 200)
	e.request(t, "GET", binaryPath+"/files", "", 404)
}
func TestInvalidUploads(t *testing.T) {
	e := newEnv(t)
	e.request(t, "PUT", binaryPath+"/files/conanmanifest.txt", "incomplete", 400)
	e.request(t, "GET", binaryPath+"/files", "", 404)
	e.request(t, "PUT", recipePath+"/files/metadata/secret", "unsupported", 400)
	e.request(t, "PUT", strings.Replace(recipePath, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bad", 1)+"/files/conanfile.py", "", 400)
}

// TestRealClient runs an isolated Conan cache against the real pipeline and a registry fake.
// CONAN_TEST_BIN selects the installed Conan 2 executable; ordinary unit tests need no Python.
func TestRealClient(t *testing.T) {
	bin := os.Getenv("CONAN_TEST_BIN")
	if bin == "" {
		t.Skip("set CONAN_TEST_BIN to run the Conan 2 client")
	}
	e := newEnv(t)
	user := index.User{Name: "alice", Kind: auth.KindLocal}
	if err := e.st.CreateUser(t.Context(), &user); err != nil {
		t.Fatal(err)
	}
	if err := e.st.CreateBinding(t.Context(), &index.Binding{Principal: auth.UserPrincipal(&user).String(), Role: auth.RoleMaintainer, RepoMask: "conan/cpp"}); err != nil {
		t.Fatal(err)
	}
	tokens := &auth.Tokens{Index: e.st}
	_, secret, err := tokens.CreatePAT(t.Context(), "alice", "conan-test", nil, auth.Expiry{}, auth.Origin{Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	deps := e.deps
	deps.Auth = auth.NewRBAC(auth.RBACOptions{Index: e.st})
	s, err := server.New(server.Options{Listen: "127.0.0.1:0", Plugins: []format.Plugin{Plugin{}}, Deps: deps, Authenticator: auth.NewAuthenticator(auth.Options{Index: e.st}), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	recipe := "from conan import ConanFile\nfrom conan.tools.files import copy\nimport os\nclass Hello(ConanFile):\n    name = 'hello'\n    version = '1.0'\n    package_type = 'header-library'\n    exports_sources = 'hello.h'\n    def package(self):\n        copy(self, 'hello.h', self.source_folder, os.path.join(self.package_folder, 'include'))\n"
	if err := os.WriteFile(filepath.Join(dir, "conanfile.py"), []byte(recipe), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hello.h"), []byte("#define HELLO 42\n"), 0600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "cache")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), bin, args...) //nolint:gosec // Executable explicitly selected by the test operator.
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CONAN_HOME="+home, "CONAN_NON_INTERACTIVE=1")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("conan %v: %v\n%s", args, err, b)
		}
		t.Logf("conan %v\n%s", args, b)
		return string(b)
	}
	run("profile", "detect")
	run("remote", "disable", "conancenter")
	run("remote", "add", "local", srv.URL+"/conan/cpp")
	// Avoid logging the token in the command arguments or test output.
	login := exec.CommandContext(t.Context(), bin, "remote", "login", "local", "alice") //nolint:gosec // Executable explicitly selected by the test operator.
	login.Env = append(os.Environ(), "CONAN_HOME="+home, "CONAN_NON_INTERACTIVE=1", "CONAN_PASSWORD="+secret)
	if b, err := login.CombinedOutput(); err != nil {
		t.Fatalf("Conan login: %v: %s", err, b)
	}
	run("export-pkg", ".")
	run("upload", "hello/1.0", "-r=local", "--confirm")
	run("upload", "hello/1.0", "-r=local", "--confirm", "--force")
	run("list", "hello/1.0#*:*#*", "-r=local")
	if err := e.st.ResetDerived(t.Context(), e.repo.ID); err != nil {
		t.Fatal(err)
	}
	worker := reindex.New(reindex.Options{Index: e.st, Providers: e.deps.Providers, Inspector: e.pipe, Log: slog.New(slog.DiscardHandler)})
	req := reindex.Request{Repo: &e.repo, Verify: true, Source: "cli", Principal: auth.UserPrincipal(&user).String()}
	job, err := worker.Start(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Run(t.Context(), job, req); err != nil {
		t.Fatal(err)
	}
	run("list", "hello/1.0#*:*#*", "-r=local")
	run("remove", "hello/1.0", "--confirm")
	run("install", "--requires=hello/1.0", "-r=local")
	run("remove", "hello/1.0", "-r=local", "--confirm")
}

func manifest(name, body string) string {
	return fmt.Sprintf("1700000000\n%s: %x\n", name, md5.Sum([]byte(body))) //nolint:gosec // Conan manifest fixtures require MD5.
}
