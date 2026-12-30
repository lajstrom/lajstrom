package gomod

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/config"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/format/formattest"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/policy"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/proxy"
	"github.com/lajstrom/lajstrom/internal/testutil"
)

// fakeGoproxy is an upstream GOPROXY: the answer of each path, and the paths asked for, both as a
// URL has them once it is unescaped.
type fakeGoproxy struct {
	srv   *httptest.Server
	mu    sync.Mutex
	files map[string]goproxyFile
	asked []string
	auth  []string        // the Authorization of each request
	down  map[string]bool // the paths that are 500; "" for every path
}

type goproxyFile struct {
	body     []byte
	modified time.Time // the Last-Modified header; zero: none
}

func newFakeGoproxy(t *testing.T) *fakeGoproxy {
	t.Helper()
	u := &fakeGoproxy{files: map[string]goproxyFile{}, down: map[string]bool{}}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		defer u.mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/")
		u.asked, u.auth = append(u.asked, p), append(u.auth, r.Header.Get("Authorization"))
		f, ok := u.files[p]
		switch {
		case u.down[p] || u.down[""]:
			http.Error(w, "down", http.StatusInternalServerError)
		case !ok:
			http.Error(w, "not found: "+p, http.StatusNotFound)
		default:
			if !f.modified.IsZero() {
				w.Header().Set("Last-Modified", f.modified.UTC().Format(http.TimeFormat))
			}
			_, _ = w.Write(f.body)
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// put makes the upstream answer path with body.
func (u *fakeGoproxy) put(path, body string, modified time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.files[path] = goproxyFile{body: []byte(body), modified: modified}
}

// fail makes the upstream answer path, every one when it is "", 500, or no longer.
func (u *fakeGoproxy) fail(path string, down bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.down[path] = down
}

// requests returns the paths asked for since the last call, sorted.
func (u *fakeGoproxy) requests() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := u.asked
	u.asked = nil
	slices.Sort(out)
	return out
}

// module makes the upstream have the version of the module path, first seen at modified and
// committed a year before, and returns its zip. The list and @latest are left as they are.
func (u *fakeGoproxy) module(path, version string, modified time.Time) []byte {
	b, _ := testutil.GoModule(testutil.GoModuleOptions{Path: path, Version: version})
	u.put(documentPath(path, kindZip+version), string(b), modified)
	u.put(documentPath(path, kindMod+version), "module "+path+"\n\ngo 1.22\n", modified)
	u.put(documentPath(path, kindInfo+version), infoOf(version), time.Time{})
	return b
}

// infoOf is the .info of a version whose commit is years old, with a field that the plugin does
// not know.
func infoOf(version string) string {
	return `{"Version":"` + version + `","Time":"2020-01-01T00:00:00Z","Origin":{"VCS":"git"}}`
}

// proxyEnv is the env with the proxy repo go/public of the fake upstream and the group go/all of
// go/team, which is hosted, and go/public.
type proxyEnv struct {
	*env
	up     *fakeGoproxy
	log    bytes.Buffer // slog's handler writes it one record at a time
	public index.Repo
	now    atomic.Int64
}

// newProxyEnv has repoPolicy as the policy of go/public, and the upstream's configuration as each of
// set changes it.
func newProxyEnv(t *testing.T, repoPolicy string, set ...func(*config.Upstream)) *proxyEnv {
	t.Helper()
	ctx := t.Context()
	e := &proxyEnv{env: newEnv(t), up: newFakeGoproxy(t)}
	e.now.Store(time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC).UnixNano())
	e.public = index.Repo{Format: Name, Name: "public", Registry: "local", Prefix: "go/public", Kind: index.KindProxy,
		Upstream: json.RawMessage(`{"name": "golang"}`)}
	if repoPolicy != "" {
		e.public.Policy = json.RawMessage(repoPolicy)
	}
	must(t, e.st.CreateRepo(ctx, &e.public))
	all := index.Repo{Format: Name, Name: "all", Kind: index.KindGroup, Group: json.RawMessage(`{"merge": ["example.com/both"]}`)}
	must(t, e.st.CreateRepo(ctx, &all))
	must(t, e.st.SetGroupMembers(ctx, all.ID, []int64{e.repo.ID, e.public.ID}))
	log := slog.New(slog.NewTextHandler(&e.log, nil))
	cfg := config.Upstream{Name: "golang", Format: Name, URL: e.up.srv.URL + "/", Timeout: 5 * time.Second, Retries: -1}
	for _, f := range set {
		f(&cfg)
	}
	up, err := proxy.NewUpstream(cfg, proxy.UpstreamOptions{Authorization: "Bearer upstream-only", Log: log,
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil }})
	must(t, err)
	providers := provider.Map{"local": e.prov}
	clock := func() time.Time { return time.Unix(0, e.now.Load()).UTC() }
	core := proxy.New(proxy.Options{Index: e.st, Ingest: e.pipe, Providers: providers, Upstreams: map[string]*proxy.Upstream{"golang": up},
		Plugins: func(name string) (format.Plugin, bool) { return Plugin{}, name == Name }, Now: clock, Log: log,
		Policy: policy.New(policy.Options{Index: e.st, Now: clock})})
	deps := format.Deps{Index: e.st, Ingest: e.pipe, Providers: providers, Proxy: core, Log: log}
	mux := http.NewServeMux()
	Plugin{}.Routes(format.NewRouter(mux, Name, deps), deps)
	e.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Kind: auth.KindUser, Name: "alice"})))
	})
	return e
}

// ago is the time d before the clock of the env.
func (e *proxyEnv) ago(d time.Duration) time.Time { return time.Unix(0, e.now.Load()).Add(-d) }

// get sends a GET of /go/<repo>/<path>.
func (e *proxyEnv) get(repo, path string) *httptest.ResponseRecorder {
	e.t.Helper()
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/go/"+repo+"/"+path, nil))
	return rr
}

// serves checks that a GET of /go/<repo>/<path> is 200 with body.
func (e *proxyEnv) serves(repo, path, body string) {
	e.t.Helper()
	if rr := e.get(repo, path); rr.Code != http.StatusOK || rr.Body.String() != body {
		e.t.Errorf("GET %s of go/%s = %d %.200q, want 200 %.200q", path, repo, rr.Code, rr.Body, body)
	}
}

// refuses checks that a GET of /go/<repo>/<path> has the status, and reason in its text.
func (e *proxyEnv) refuses(repo, path string, status int, reason string) {
	e.t.Helper()
	rr := e.get(repo, path)
	if rr.Code != status || !strings.Contains(rr.Body.String(), reason) || !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/plain") {
		e.t.Errorf("GET %s of go/%s = %d %q %q, want %d with %q", path, repo, rr.Code, rr.Header().Get("Content-Type"), rr.Body, status, reason)
	}
}

// wantRequests checks the paths the upstream was asked for since the last look.
func (e *proxyEnv) wantRequests(what string, want ...string) {
	e.t.Helper()
	slices.Sort(want)
	if got := e.up.requests(); !slices.Equal(got, want) {
		e.t.Errorf("%s: the upstream was asked for %q, want %q", what, got, want)
	}
}

// TestProxy reads through a proxy repo what the go command asks for: the documents are the
// upstream's, each asked for once in its TTL, and the zip is fetched on its first request and then
// held. After the TTL the list is asked for again, the .info of a branch too, and the .info and
// the .mod of a version not. Nothing goes through a temporary file.
func TestProxy(t *testing.T) {
	formattest.NoTempDir(t)
	e := newProxyEnv(t, "")
	b := e.up.module("example.com/Lib", "v1.1.0", e.ago(time.Hour))
	e.up.put("example.com/!lib/@v/list", "v1.1.0\nv1.0.0 2020-01-01T00:00:00Z\n\n", time.Time{})
	e.up.put("example.com/!lib/@latest", infoOf("v1.1.0"), time.Time{})
	e.up.put("example.com/!lib/@v/feature%23x.info", infoOf("v1.1.1-0.20260102030405-abcdef123456"), time.Time{})
	version := []string{"example.com/!lib/@v/v1.1.0.info", "example.com/!lib/@v/v1.1.0.mod"}
	moving := []string{"example.com/!lib/@v/list", "example.com/!lib/@latest", "example.com/!lib/@v/feature%23x.info"}

	read := func() {
		t.Helper()
		e.serves("public", "example.com/!lib/@v/list", "v1.0.0\nv1.1.0\n")
		e.serves("public", "example.com/!lib/@latest", infoOf("v1.1.0"))
		e.serves("public", "example.com/!lib/@v/v1.1.0.info", infoOf("v1.1.0"))
		e.serves("public", "example.com/!lib/@v/v1.1.0.mod", "module example.com/Lib\n\ngo 1.22\n")
		e.serves("public", "example.com/!lib/@v/feature%2523x.info", infoOf("v1.1.1-0.20260102030405-abcdef123456"))
		e.serves("public", "example.com/!lib/@v/v1.1.0.zip", string(b))
	}
	read()
	e.wantRequests("the first build", slices.Concat(version, moving, []string{"example.com/!lib/@v/v1.1.0.zip"})...)
	read()
	e.wantRequests("the second build")
	e.now.Add(int64(24 * time.Hour))
	read()
	e.wantRequests("a build after the TTL", moving...)

	e.refuses("public", "example.com/!lib/@v/v1.2.0.zip", http.StatusNotFound, "v1.2.0")
	e.refuses("public", "example.com/none/@v/list", http.StatusNotFound, "example.com/none")
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, httptest.NewRequest(http.MethodPut, "/go/public/example.com/!lib/@v/v1.1.0.zip", bytes.NewReader(b)))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT to a proxy repo = %d %s, want 405", rr.Code, rr.Body)
	}
}

// TestProxyHeld: without the upstream, a proxy repo answers a version it holds from its index when
// it has none of the documents, and what it has of them is served.
func TestProxyHeld(t *testing.T) {
	e := newProxyEnv(t, "")
	b := e.up.module("example.com/lib", "v1.0.0", e.ago(time.Hour))
	e.serves("public", "example.com/lib/@v/v1.0.0.zip", string(b))
	e.up.fail("", true)
	if _, err := e.st.DeleteProxyMeta(t.Context(), e.public.ID, ""); err != nil {
		t.Fatal(err)
	}
	e.serves("public", "example.com/lib/@v/list", "v1.0.0\n")
	e.serves("public", "example.com/lib/@v/v1.0.0.mod", "module example.com/lib\n\ngo 1.22\n")
	for _, path := range []string{"example.com/lib/@latest", "example.com/lib/@v/v1.0.0.info"} {
		var got info
		// The time is when the upstream first had the version: its commit's is not known.
		if rr := e.get("public", path); rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &got) != nil ||
			got.Version != "v1.0.0" || !got.Time.Equal(e.ago(time.Hour)) {
			t.Errorf("GET %s of a held version = %d %s", path, rr.Code, rr.Body)
		}
	}
	e.serves("public", "example.com/lib/@v/v1.0.0.zip", string(b))
	e.refuses("public", "example.com/other/@v/list", http.StatusBadGateway, "")
}

// TestProxyRefuses: an upstream that serves a go.mod in the zip other than its .mod, a zip of
// another version, or a document that is none, is a 502 whose reason is in the log, and nothing is
// held.
func TestProxyRefuses(t *testing.T) {
	e := newProxyEnv(t, "")
	e.up.module("example.com/lib", "v1.0.0", time.Time{})
	e.up.put("example.com/lib/@v/v1.0.0.mod", "module example.com/lib\n\ngo 1.21\n", time.Time{})
	e.up.module("example.com/lib", "v1.1.0", time.Time{})
	other, _ := testutil.GoModule(testutil.GoModuleOptions{Version: "v1.0.0"})
	e.up.put("example.com/lib/@v/v1.1.0.zip", string(other), time.Time{})
	e.up.put("example.com/lib/@v/list", "<!DOCTYPE html>\n", time.Time{})
	e.up.put("example.com/lib/@latest", `{"Version":"main"}`, time.Time{})
	e.up.put("example.com/lib/@v/v1.2.0.info", infoOf("v1.3.0"), time.Time{})
	for path, reason := range map[string]string{"@v/v1.0.0.zip": "is not the .mod of the upstream", "@v/v1.1.0.zip": "example.com/lib@v1.1.0/",
		"@v/list": "is no version", "@v/v1.2.0.info": "is of v1.3.0", "@latest": "main"} {
		e.log.Reset()
		e.refuses("public", "example.com/lib/"+path, http.StatusBadGateway, "Bad Gateway")
		if !strings.Contains(e.log.String(), reason) {
			t.Errorf("the log of the 502 of %s has no %q: %s", path, reason, e.log.String())
		}
	}
	if _, err := index.PackageAt(t.Context(), e.st, e.public.ID, packagePath("example.com/lib")); !errors.Is(err, index.ErrNotFound) {
		t.Errorf("the repo holds what it refused: %v", err)
	}
}

// TestProxyQuarantine: the clock of a version is the Last-Modified of its .mod, whatever the
// commit's time in its .info says, and the time it was first seen where the upstream does not say.
// A version under quarantine is not in the list, @latest and the zip are 403 with the reason, so
// that the go command does not go on to the next GOPROXY, and each version is asked for once.
func TestProxyQuarantine(t *testing.T) {
	const lib = "example.com/lib/@v/"
	e := newProxyEnv(t, `{"quarantineNewVersions": "72h"}`)
	old := e.up.module("example.com/lib", "v1.0.0", e.ago(73*time.Hour))
	fresh := e.up.module("example.com/lib", "v1.1.0", e.ago(time.Hour))
	e.up.module("example.com/lib", "v1.2.0", time.Time{})
	e.up.put(lib+"list", "v1.0.0\nv1.1.0\nv1.2.0\n", time.Time{})
	e.up.put("example.com/lib/@latest", infoOf("v1.1.0"), time.Time{})

	e.serves("public", lib+"list", "v1.0.0\n")
	e.wantRequests("the list", lib+"list", lib+"v1.0.0.mod", lib+"v1.1.0.mod", lib+"v1.2.0.mod")
	e.refuses("public", "example.com/lib/@latest", http.StatusForbidden, "v1.1.0 is quarantined until 2026-11-18T11:00:00Z")
	e.refuses("public", lib+"v1.1.0.zip", http.StatusForbidden, "v1.1.0 is quarantined until 2026-11-18T11:00:00Z")
	e.refuses("public", lib+"v1.2.0.zip", http.StatusForbidden, "v1.2.0 is quarantined until 2026-11-18T12:00:00Z")
	e.serves("public", lib+"v1.0.0.zip", string(old))
	e.up.requests()

	e.now.Add(int64(71 * time.Hour))
	e.serves("public", lib+"list", "v1.0.0\nv1.1.0\n")
	e.serves("public", "example.com/lib/@latest", infoOf("v1.1.0"))
	e.serves("public", lib+"v1.1.0.zip", string(fresh))
	e.wantRequests("after the quarantine of v1.1.0", lib+"list", "example.com/lib/@latest", lib+"v1.1.0.zip")

	evs, err := e.st.ListAudit(t.Context(), index.AuditFilter{Action: policy.ActionRefuse})
	if err != nil || len(evs) != 3 {
		t.Errorf("%d audit rows of refusals, %v; want one of @latest and one of each zip", len(evs), err)
	}
}

// TestProxyQuarantineZipFirst: a zip asked for before any list has its clock from the .mod that
// lists it, with no request more.
func TestProxyQuarantineZipFirst(t *testing.T) {
	e := newProxyEnv(t, `{"quarantineNewVersions": "72h"}`)
	b := e.up.module("example.com/lib", "v1.0.0", e.ago(73*time.Hour))
	e.up.module("example.com/lib", "v1.1.0", e.ago(time.Hour))
	e.serves("public", "example.com/lib/@v/v1.0.0.zip", string(b))
	e.refuses("public", "example.com/lib/@v/v1.1.0.zip", http.StatusForbidden, "is quarantined until 2026-11-18T11:00:00Z")
	e.wantRequests("two zips", "example.com/lib/@v/v1.0.0.mod", "example.com/lib/@v/v1.0.0.zip", "example.com/lib/@v/v1.1.0.mod")
}

// TestProxyQuarantineFails: an upstream that fails while it is asked when it had a version is a
// 502, and that version gets no clock: one of now would be a quarantine for its whole duration.
// The next request asks for what is left.
func TestProxyQuarantineFails(t *testing.T) {
	const lib = "example.com/lib/@v/"
	e := newProxyEnv(t, `{"quarantineNewVersions": "72h"}`)
	e.up.module("example.com/lib", "v1.0.0", e.ago(73*time.Hour))
	e.up.put(lib+"list", "v1.0.0\n", time.Time{})
	e.up.fail(lib+"v1.0.0.mod", true)
	e.refuses("public", lib+"list", http.StatusBadGateway, "")
	if _, err := e.st.GetPolicySeen(t.Context(), e.public.ID, "example.com/lib", "v1.0.0", ""); !errors.Is(err, index.ErrNotFound) {
		t.Errorf("a clock of a version the upstream did not date: %v", err)
	}
	e.up.fail(lib+"v1.0.0.mod", false)
	e.serves("public", lib+"list", "v1.0.0\n")
}

// TestProxyQuarantineMany dates more versions than are asked for at once, for requests that come
// together: each version is asked for once.
func TestProxyQuarantineMany(t *testing.T) {
	const lib, n = "example.com/lib/@v/", 40
	e := newProxyEnv(t, `{"quarantineNewVersions": "72h"}`)
	var list strings.Builder
	for i := range n {
		v := fmt.Sprintf("v1.%d.0", i)
		e.up.put(lib+v+".mod", "module example.com/lib\n", e.ago(time.Duration(i)*24*time.Hour))
		list.WriteString(v + "\n")
	}
	e.up.put(lib+"list", list.String(), time.Time{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if rr := e.get("public", lib+"list"); rr.Code != http.StatusOK || strings.Count(rr.Body.String(), "\n") != n-3 {
				t.Errorf("the list under a quarantine = %d with %d versions, want %d", rr.Code, strings.Count(rr.Body.String(), "\n"), n-3)
			}
		})
	}
	wg.Wait()
	if got := e.up.requests(); len(got) != len(slices.Compact(slices.Clone(got))) {
		t.Errorf("the upstream was asked twice for a version: %d requests, want %d", len(got), n+1)
	}
}

// TestGroup: a group is one GOPROXY of its hosted repo and its proxy. A publish through it goes to
// the hosted repo, whose module hides the upstream's of the same path; a module of group.merge has
// the versions of both, @latest is the one the go command takes, and a version comes from the
// member that has it.
func TestGroup(t *testing.T) {
	e := newProxyEnv(t, "")
	put := func(path, version string) []byte {
		t.Helper()
		b, _ := testutil.GoModule(testutil.GoModuleOptions{Path: path, Version: version})
		rr := httptest.NewRecorder()
		at := "/go/all/" + documentPath(path, kindZip+version)
		e.h.ServeHTTP(rr, httptest.NewRequest(http.MethodPut, at, bytes.NewReader(b)))
		if rr.Code != http.StatusCreated || rr.Header().Get("Location") != at {
			t.Fatalf("PUT %s = %d %q %s, want 201 at the group's path", at, rr.Code, rr.Header().Get("Location"), rr.Body)
		}
		return b
	}
	upstream := func(path, version string) []byte {
		e.up.put(documentPath(path, kindList), version+"\n", time.Time{})
		e.up.put(documentPath(path, kindLatest), infoOf(version), time.Time{})
		return e.up.module(path, version, time.Time{})
	}
	own := put("example.com/own", "v1.0.0")
	upstream("example.com/own", "v9.0.0")
	public := upstream("example.com/public", "v1.0.0")
	bothOwn := put("example.com/both", "v1.0.0")
	bothPublic := upstream("example.com/both", "v1.1.0")

	e.serves("team", "example.com/own/@v/v1.0.0.zip", string(own))
	e.serves("all", "example.com/own/@v/list", "v1.0.0\n")
	e.serves("all", "example.com/own/@v/v1.0.0.mod", "module example.com/own\n\ngo 1.22\n")
	e.serves("all", "example.com/own/@v/v1.0.0.zip", string(own))
	for _, path := range []string{"@v/v9.0.0.info", "@v/v9.0.0.mod", "@v/v9.0.0.zip"} {
		e.refuses("all", "example.com/own/"+path, http.StatusNotFound, "example.com/own")
	}
	e.wantRequests("a module that the hosted repo holds")

	e.serves("all", "example.com/public/@v/list", "v1.0.0\n")
	e.serves("all", "example.com/public/@v/v1.0.0.info", infoOf("v1.0.0"))
	e.serves("all", "example.com/public/@v/v1.0.0.zip", string(public))

	e.serves("all", "example.com/both/@v/list", "v1.0.0\nv1.1.0\n")
	e.serves("all", "example.com/both/@latest", infoOf("v1.1.0"))
	e.serves("all", "example.com/both/@v/v1.0.0.zip", string(bothOwn))
	e.serves("all", "example.com/both/@v/v1.1.0.zip", string(bothPublic))
	e.serves("all", "example.com/both/@v/v1.1.0.mod", "module example.com/both\n\ngo 1.22\n")
}

// TestGroupQuarantine: a group answers the refusal of its proxy's @latest and not a 404, after
// which the go command would ask the next GOPROXY.
func TestGroupQuarantine(t *testing.T) {
	e := newProxyEnv(t, `{"quarantineNewVersions": "72h"}`)
	e.up.module("example.com/lib", "v1.0.0", e.ago(time.Hour))
	e.up.put("example.com/lib/@v/list", "v1.0.0\n", time.Time{})
	e.up.put("example.com/lib/@latest", infoOf("v1.0.0"), time.Time{})
	e.serves("all", "example.com/lib/@v/list", "")
	e.refuses("all", "example.com/lib/@latest", http.StatusForbidden, "v1.0.0 is quarantined until 2026-11-18T11:00:00Z")
	e.refuses("all", "example.com/lib/@v/v1.0.0.zip", http.StatusForbidden, "v1.0.0 is quarantined until 2026-11-18T11:00:00Z")
}

// TestMetadataRequest: each element of the path is escaped, as the go command does.
func TestMetadataRequest(t *testing.T) {
	for kind, want := range map[string]string{kindList: "example.com/%21lib/@v/list", kindLatest: "example.com/%21lib/@latest",
		kindInfo + "v1.0.0-RC1": "example.com/%21lib/@v/v1.0.0-%21r%21c1.info", kindInfo + "a%2Fb#c": "example.com/%21lib/@v/a%252%21fb%23c.info",
		kindMod + "v1.0.0+incompatible": "example.com/%21lib/@v/v1.0.0+incompatible.mod"} {
		if got, err := (Plugin{}).MetadataRequest("example.com/Lib", kind); err != nil || got.Path != want {
			t.Errorf("MetadataRequest of %s = %q, %v; want %q", kind, got.Path, err, want)
		}
	}
	if _, err := (Plugin{}).MetadataRequest("example.com/lib", kindInfo+"a:b"); !errors.Is(err, format.ErrInvalid) {
		t.Errorf("MetadataRequest of a revision that no path has: %v, want ErrInvalid", err)
	}
}
