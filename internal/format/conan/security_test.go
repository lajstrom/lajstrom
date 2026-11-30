package conan

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
)

type readerOnly struct{}

func (readerOnly) Allowed(_ context.Context, p auth.Principal, a auth.Action, _, _ string) (bool, error) {
	return p.Kind != auth.KindAnonymous && a == auth.ActionRead, nil
}

type unreadableBody struct{ t *testing.T }

func (r unreadableBody) Read([]byte) (int, error) {
	r.t.Fatal("unauthorized request read its body")
	return 0, nil
}
func (unreadableBody) Close() error { return nil }

func TestAuthorizationBeforeInput(t *testing.T) {
	e := newEnv(t)
	deps := e.deps
	deps.Auth = readerOnly{}
	mux := http.NewServeMux()
	Plugin{}.Routes(format.NewRouter(mux, Name, deps), deps)
	for _, principal := range []auth.Principal{auth.Anonymous, {Kind: auth.KindUser, Name: "reader"}} {
		for _, method := range []string{"PUT", "DELETE"} {
			req := httptest.NewRequest(method, "/conan/cpp/invalid", unreadableBody{t})
			req = req.WithContext(auth.WithPrincipal(req.Context(), principal))
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, req)
			want := 403
			if principal.Kind == auth.KindAnonymous {
				want = 401
			}
			if rr.Code != want {
				t.Fatalf("%s as %s = %d: %s", method, principal, rr.Code, rr.Body)
			}
		}
	}
}

func TestManifestChecks(t *testing.T) {
	e := newEnv(t)
	e.request(t, "PUT", recipePath+"/files/conanfile.py", "recipe", 201)
	e.request(t, "PUT", recipePath+"/files/conanmanifest.txt", manifest("conanfile.py", "different"), 400)
	e.request(t, "GET", recipePath+"/files", "", 404)
	withSource := manifest("conanfile.py", "recipe") + "export_source/hello.h: d41d8cd98f00b204e9800998ecf8427e\n"
	e.request(t, "PUT", recipePath+"/files/conanmanifest.txt", withSource, 400)
	e.request(t, "PUT", recipePath+"/files/conan_sources.tgz", "opaque archive", 201)
	e.request(t, "PUT", recipePath+"/files/conanmanifest.txt", withSource, 201)
	e.request(t, "PUT", recipePath+"/files/conanfile.py", strings.Repeat("x", maxControlFile+1), 413)
	for _, bad := range []string{"bad", "1\n../escape: d41d8cd98f00b204e9800998ecf8427e\n", "1\na: nope\n", "1\na: d41d8cd98f00b204e9800998ecf8427e\na: d41d8cd98f00b204e9800998ecf8427e\n"} {
		if _, err := parseManifest(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRevisionsAndNamespaces(t *testing.T) {
	e := newEnv(t)
	paths := []string{recipePath, strings.Replace(recipePath, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "dddddddddddddddddddddddddddddddd", 1), strings.Replace(recipePath, "/_/_/", "/team/stable/", 1)}
	for _, path := range paths {
		e.request(t, "PUT", path+"/files/conanfile.py", path, 201)
		e.request(t, "PUT", path+"/files/conanmanifest.txt", manifest("conanfile.py", path), 201)
	}
	rr := e.request(t, "GET", "v2/conans/hello/1.0/_/_/latest", "", 200)
	if !strings.Contains(rr.Body.String(), "dddddddddddddddddddddddddddddddd") {
		t.Fatalf("latest: %s", rr.Body)
	}
	rr = e.request(t, "GET", "v2/conans/search?q=hello/*", "", 200)
	if !strings.Contains(rr.Body.String(), "hello/1.0@team/stable") {
		t.Fatalf("namespace: %s", rr.Body)
	}
	e.request(t, "DELETE", paths[1], "", 200)
	rr = e.request(t, "GET", "v2/conans/hello/1.0/_/_/latest", "", 200)
	if !strings.Contains(rr.Body.String(), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") {
		t.Fatalf("remaining revision: %s", rr.Body)
	}
	e.request(t, "GET", paths[2]+"/files/conanfile.py", "", 200)
}
