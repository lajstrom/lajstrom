package gomod

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lajstrom/lajstrom/internal/config"
	"github.com/lajstrom/lajstrom/internal/testutil"
)

// sumDBOf is a fake checksum database, at a path of its server, and the option of newProxyEnv that
// makes it the upstream's; name is the database's.
func sumDBOf(t *testing.T) (db *fakeGoproxy, name string, set func(*config.Upstream)) {
	t.Helper()
	db = newFakeGoproxy(t)
	db.put("db/latest", "go.sum database tree\n", time.Time{})
	db.put("db/lookup/example.com/!lib@v1.0.0", "1\nexample.com/Lib v1.0.0 h1:x=\n", time.Time{})
	db.put("db/tile/8/0/x001/234.p/5", "\x00\x01", time.Time{})
	base := db.srv.URL + "/db"
	return db, strings.TrimPrefix(base, "http://"), func(u *config.Upstream) { u.SumDB = base }
}

// TestSumDB: a proxy repo answers for the checksum database of its upstream: supported by itself,
// the rest from the database, which gets no credentials of the upstream; for another database, and
// for what is no request of one, 404 without a request.
func TestSumDB(t *testing.T) {
	db, name, set := sumDBOf(t)
	e := newProxyEnv(t, "", set)
	at := "sumdb/" + name
	e.serves("public", at+"/supported", "")
	if got := db.requests(); len(got) != 0 {
		t.Errorf("supported asked the database for %q", got)
	}
	for path, contentType := range map[string]string{"latest": contentTypeText, "lookup/example.com/!lib@v1.0.0": contentTypeText,
		"tile/8/0/x001/234.p/5": "application/octet-stream"} {
		rr := e.get("public", at+"/"+path)
		if want := string(db.files["db/"+path].body); rr.Code != http.StatusOK || rr.Body.String() != want || rr.Header().Get("Content-Type") != contentType {
			t.Errorf("GET %s = %d %q %q, want 200 %q %q", path, rr.Code, rr.Header().Get("Content-Type"), rr.Body, contentType, want)
		}
	}
	if slices.ContainsFunc(db.auth, func(s string) bool { return s != "" }) {
		t.Errorf("the database got the upstream's credentials: %q", db.auth)
	}
	db.requests()
	for _, path := range []string{"sumdb/sum.example.com/supported", "sumdb/sum.example.com/latest", at + "/lookup/example.com/lib",
		at + "/lookup/example.com/lib@main", at + "/lookup/example.com/Lib@v1.0.0", at + "/tile/8/0/1",
		at + "/other", "sumdb/supported", "sumdb/"} {
		e.refuses("public", path, http.StatusNotFound, "")
	}
	if got := slices.Concat(db.requests(), e.up.requests()); len(got) != 0 {
		t.Errorf("requests that are none of the database were sent: %q", got)
	}
	e.refuses("public", at+"/lookup/example.com/none@v1.0.0", http.StatusNotFound, "GONOSUMDB")
	db.fail("", true)
	e.refuses("public", at+"/latest", http.StatusBadGateway, "Bad Gateway")
	e.refuses("team", at+"/supported", http.StatusNotFound, "hosted repo")
}

// TestSumDBOfUpstream: an upstream without a database of its own in the configuration is asked
// below its URL, as the go command asks a GOPROXY: another Lajstrom answers there.
func TestSumDBOfUpstream(t *testing.T) {
	e := newProxyEnv(t, "")
	e.up.put("sumdb/sum.golang.org/supported", "", time.Time{})
	e.up.put("sumdb/sum.golang.org/lookup/example.com/lib@v1.0.0", "2\n", time.Time{})
	e.serves("public", "sumdb/sum.golang.org/supported", "")
	e.serves("public", "sumdb/sum.golang.org/lookup/example.com/lib@v1.0.0", "2\n")
	e.refuses("public", "sumdb/sum.example.com/supported", http.StatusNotFound, "")
}

// TestSumDBPrivate: the name of a private module does not leave the server: one that the deny list
// refuses is 403, one that the hosted member of a group holds 404 through the group, and neither is
// asked for. A module of the group that the hosted member does not hold is, and so is one of
// group.merge. An offline proxy serves no database.
func TestSumDBPrivate(t *testing.T) {
	db, name, set := sumDBOf(t)
	e := newProxyEnv(t, "", set)
	at := "sumdb/" + name + "/lookup/"
	for _, m := range []string{"example.com/both", "example.com/public"} {
		db.put("db/lookup/"+m+"@v1.0.0", m, time.Time{})
	}
	for _, m := range []string{"example.com/Own", "example.com/both"} {
		e.publish(testutil.GoModuleOptions{Path: m, Version: "v1.0.0"})
	}
	e.serves("all", "sumdb/"+name+"/supported", "")
	e.refuses("all", at+"example.com/!own@v1.0.0", http.StatusNotFound, `go/team holds "example.com/Own"`)
	e.refuses("all", at+"example.com/!own@v2.0.0+incompatible", http.StatusNotFound, "GONOSUMDB")
	if got := slices.Concat(db.requests(), e.up.requests()); len(got) != 0 {
		t.Errorf("a private module was asked for: %q", got)
	}
	e.serves("all", at+"example.com/public@v1.0.0", "example.com/public")
	e.serves("all", at+"example.com/both@v1.0.0", "example.com/both")
	db.requests()

	settings := func(s string) {
		t.Helper()
		e.public.Upstream = json.RawMessage(s)
		must(t, e.st.UpdateRepo(t.Context(), &e.public))
	}
	settings(`{"name": "golang", "deny": ["example.com/public"]}`)
	e.refuses("public", at+"example.com/public@v1.0.0", http.StatusForbidden, "deny: example.com/public")
	e.refuses("all", at+"example.com/public@v1.0.0", http.StatusForbidden, "deny: example.com/public")
	settings(`{"name": "golang", "offline": true}`)
	e.refuses("public", "sumdb/"+name+"/supported", http.StatusNotFound, "offline")
	e.refuses("all", "sumdb/"+name+"/supported", http.StatusNotFound, "offline")
	if got := db.requests(); len(got) != 0 {
		t.Errorf("a denied module, or an offline proxy, asked for %q", got)
	}
}

func TestParseSumDB(t *testing.T) {
	const at = "sumdb/sum.golang.org/"
	for path, want := range map[string]sumDBRequest{
		at + "supported":                      {"sum.golang.org", "supported", ""},
		at + "latest":                         {"sum.golang.org", "latest", ""},
		at + "lookup/github.com/!a/x@v1.0.0":  {"sum.golang.org", "lookup/github.com/%21a/x@v1.0.0", "github.com/A/x"},
		at + "lookup/a.b/tile/latest@v1.0.0":  {"sum.golang.org", "lookup/a.b/tile/latest@v1.0.0", "a.b/tile/latest"},
		at + "tile/8/data/x001/x234/067":      {"sum.golang.org", "tile/8/data/x001/x234/067", ""},
		at + "tile/8/1/000.p/17":              {"sum.golang.org", "tile/8/1/000.p/17", ""},
		"sumdb/localhost:8080/my/db/latest":   {"localhost:8080/my/db", "latest", ""},
		"sumdb/localhost:8080/../db/latest":   {},
		"sumdb/user@sum.golang.org/supported": {},
		"sumdb/sum.golang.org?x/supported":    {},
		at + "lookup/a.b/c@v1.0.0?x=1":        {},
		at + "tile/8/0/000/":                  {},
		at + "tile/8/0/../../001":             {},
		"example.com/sumdb/@v/list":           {},
	} {
		got, ok := parseSumDB(path)
		if ok != (want != sumDBRequest{}) || ok && got != want {
			t.Errorf("parseSumDB(%q) = %+v, %v; want %+v", path, got, ok, want)
		}
	}
}
