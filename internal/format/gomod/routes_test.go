package gomod

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/testutil"
)

// env is the go routes over the real pipeline.
type env struct {
	*ingestEnv
	t *testing.T
	h http.Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{ingestEnv: newIngestEnv(t), t: t}
	deps := format.Deps{Index: e.st, Ingest: e.pipe, Providers: provider.Map{"local": e.prov}, Log: slog.New(slog.DiscardHandler)}
	mux := http.NewServeMux()
	Plugin{}.Routes(format.NewRouter(mux, Name, deps), deps)
	e.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := r.Header.Get("X-Test-User"); name != "" {
			r = r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Kind: auth.KindUser, Name: name}))
		}
		mux.ServeHTTP(w, r)
	})
	return e
}

// send sends a request of alice with body, which may be nil, to /go/team/<path>.
func (e *env) send(method, path string, body io.Reader) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, "/go/team/"+path, body)
	req.Header.Set("X-Test-User", "alice")
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	return rr
}

// publish publishes the fixture of the options at its path and returns its bytes.
func (e *env) publish(o testutil.GoModuleOptions) []byte {
	e.t.Helper()
	b, _ := testutil.GoModule(o)
	if rr := e.send(http.MethodPut, documentPath(o.Path, kindZip+o.Version), bytes.NewReader(b)); rr.Code != http.StatusCreated {
		e.t.Fatalf("PUT %s@%s = %d %s", o.Path, o.Version, rr.Code, rr.Body)
	}
	return b
}

// want checks a GET of path: its status, its Content-Type and its body.
func (e *env) want(path string, status int, contentType, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	rr := e.send(http.MethodGet, path, nil)
	if rr.Code != status || rr.Header().Get("Content-Type") != contentType || rr.Body.String() != body {
		e.t.Errorf("GET %s = %d %q %q, want %d %q %q", path, rr.Code, rr.Header().Get("Content-Type"), rr.Body, status, contentType, body)
	}
	return rr
}

// TestPublishAndGet publishes versions of two modules whose paths differ in case only and reads
// what the go command asks of a GOPROXY.
func TestPublishAndGet(t *testing.T) {
	e := newEnv(t)
	const pseudo = "v1.10.1-0.20260102030405-abcdef123456"
	b := e.publish(testutil.GoModuleOptions{Path: "example.com/Lib", Version: "v1.10.0"})
	for _, v := range []string{"v1.9.0", "v1.11.0-RC1", pseudo} {
		e.publish(testutil.GoModuleOptions{Path: "example.com/Lib", Version: v})
	}
	e.publish(testutil.GoModuleOptions{Path: "example.com/lib", Version: "v0.1.0"})

	e.want("example.com/!lib/@v/list", http.StatusOK, "text/plain; charset=UTF-8", "v1.9.0\nv1.10.0\nv1.11.0-RC1\n")
	e.want("example.com/lib/@v/list", http.StatusOK, "text/plain; charset=UTF-8", "v0.1.0\n")
	e.want("example.com/!lib/@v/v1.10.0.mod", http.StatusOK, "text/plain; charset=UTF-8", "module example.com/Lib\n\ngo 1.22\n")
	e.want("example.com/!lib/@v/v1.11.0-!r!c1.mod", http.StatusOK, "text/plain; charset=UTF-8", "module example.com/Lib\n\ngo 1.22\n")
	for path, version := range map[string]string{"example.com/!lib/@latest": "v1.10.0", "example.com/!lib/@v/v1.9.0.info": "v1.9.0",
		"example.com/!lib/@v/" + pseudo + ".info": pseudo} {
		rr := e.send(http.MethodGet, path, nil)
		var got info
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/json" ||
			got.Version != version || time.Since(got.Time) > time.Hour || time.Since(got.Time) < -time.Minute {
			t.Errorf("GET %s = %d %s", path, rr.Code, rr.Body)
		}
	}
	rr := e.want("example.com/!lib/@v/v1.10.0.zip", http.StatusOK, "application/zip", string(b))
	if rr.Header().Get("Docker-Content-Digest") == "" || rr.Header().Get("ETag") == "" {
		t.Errorf("the zip without digests: %v", rr.Header())
	}
	if rr := e.send(http.MethodHead, "example.com/!lib/@v/v1.10.0.zip", nil); rr.Code != http.StatusOK || rr.Body.Len() != 0 {
		t.Errorf("HEAD of the zip = %d, %d bytes", rr.Code, rr.Body.Len())
	}
}

// TestNotFound: what the repo does not hold, and a path that is none of the protocol, is 404 with
// a text that the go command prints; it goes on to the next GOPROXY. Such a request leaves no row.
func TestNotFound(t *testing.T) {
	e := newEnv(t)
	e.publish(testutil.GoModuleOptions{Path: "example.com/lib", Version: "v1.0.0"})
	for _, path := range []string{"example.com/other/@v/list", "example.com/other/@latest", "example.com/other/@v/v1.0.0.zip",
		"example.com/lib/@v/v1.0.1.info", "example.com/lib/@v/v1.0.1.mod", "example.com/lib/@v/v1.0.1.zip", "example.com/lib/@v/main.info",
		"example.com/lib/@v/main.zip", "example.com/!lib/@v/list", "example.com/lib", "", "sumdb/sum.golang.org/supported"} {
		rr := e.send(http.MethodGet, path, nil)
		if rr.Code != http.StatusNotFound || !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/plain") || rr.Body.Len() == 0 {
			t.Errorf("GET %s = %d %q %q, want 404 with a reason", path, rr.Code, rr.Header().Get("Content-Type"), rr.Body)
		}
	}
	if _, err := e.st.GetIndexCache(t.Context(), e.repo.ID, "example.com/other", kindList); err == nil {
		t.Error("a request for a module that does not exist left a row in index_cache")
	}
}

// TestPublishAnswers: 201 with where the zip is; the same bytes again are the repeat, other bytes
// under the version 409, and what is no module zip 400 with a reason.
func TestPublishAnswers(t *testing.T) {
	e := newEnv(t)
	b, _ := testutil.GoModule(testutil.GoModuleOptions{Path: "example.com/Lib", Version: "v1.0.0"})
	const path = "example.com/!lib/@v/v1.0.0.zip"
	first := e.send(http.MethodPut, path, bytes.NewReader(b))
	var got publishResponse
	must(t, json.Unmarshal(first.Body.Bytes(), &got))
	want := publishResponse{Module: "example.com/Lib", Version: "v1.0.0", Digest: first.Header().Get("Docker-Content-Digest"), Tag: "v1.0.0"}
	if first.Code != http.StatusCreated || got != want || got.Digest == "" || first.Header().Get("Location") != "/go/team/"+path {
		t.Errorf("PUT = %d %+v, Location %q", first.Code, got, first.Header().Get("Location"))
	}
	if rr := e.send(http.MethodPut, path, bytes.NewReader(b)); rr.Code != http.StatusCreated || rr.Header().Get("Docker-Content-Digest") != want.Digest {
		t.Errorf("the repeat = %d %s", rr.Code, rr.Body)
	}
	other, _ := testutil.GoModule(testutil.GoModuleOptions{Path: "example.com/Lib", Version: "v1.0.0", Files: map[string]string{"x.go": "package x\n"}})
	for _, c := range []struct {
		path   string
		body   []byte
		status int
		says   string
	}{
		{path, other, http.StatusConflict, ""},
		{"example.com/!lib/@v/v1.0.1.zip", b, http.StatusBadRequest, "is not below example.com/Lib@v1.0.1/"},
		{"example.com/!lib/@v/v1.0.1.zip", []byte("not a zip"), http.StatusBadRequest, "not a zip"},
		{"example.com/!lib/@v/v2.0.0.zip", b, http.StatusBadRequest, "v2"},
		{"example.com/!lib/@v/main.zip", b, http.StatusBadRequest, "main"},
		{"example.com/!lib/@v/v1.0.1.mod", b, http.StatusBadRequest, "a publish is a PUT of"},
		{"example.com/!lib/@v/list", b, http.StatusBadRequest, "a publish is a PUT of"},
		{"example.com/Lib/@v/v1.0.1.zip", b, http.StatusBadRequest, "a publish is a PUT of"},
		{"example.com/lib", b, http.StatusBadRequest, "a publish is a PUT of"},
	} {
		rr := e.send(http.MethodPut, c.path, bytes.NewReader(c.body))
		if rr.Code != c.status || !strings.Contains(rr.Body.String(), c.says) {
			t.Errorf("PUT %s = %d %s, want %d with %q", c.path, rr.Code, rr.Body, c.status, c.says)
		}
	}
	e.want("example.com/!lib/@v/list", http.StatusOK, "text/plain; charset=UTF-8", "v1.0.0\n")
	if e.prov.OpenUploads() != 0 {
		t.Errorf("%d upload sessions are open", e.prov.OpenUploads())
	}
}

// TestPublishRenders: a publish and a delete show in the documents that were cached before them.
func TestPublishRenders(t *testing.T) {
	e := newEnv(t)
	e.publish(testutil.GoModuleOptions{Path: "example.com/lib", Version: "v1.0.0"})
	e.want("example.com/lib/@v/list", http.StatusOK, contentTypeText, "v1.0.0\n")
	e.publish(testutil.GoModuleOptions{Path: "example.com/lib", Version: "v1.1.0"})
	e.want("example.com/lib/@v/list", http.StatusOK, contentTypeText, "v1.0.0\nv1.1.0\n")
	pkg, err := e.st.GetPackage(t.Context(), e.repo.ID, "example.com/lib")
	must(t, err)
	v, err := e.st.GetVersion(t.Context(), pkg.ID, "v1.1.0", "")
	must(t, err)
	_, err = e.pipe.Delete(t.Context(), e.repo, format.Deletion{Path: pkg.NameOCI, Reference: v.Digest.String()}, alice)
	must(t, err)
	e.want("example.com/lib/@v/list", http.StatusOK, contentTypeText, "v1.0.0\n")
	if rr := e.send(http.MethodGet, "example.com/lib/@v/v1.1.0.zip", nil); rr.Code != http.StatusNotFound {
		t.Errorf("the deleted zip = %d", rr.Code)
	}
}
