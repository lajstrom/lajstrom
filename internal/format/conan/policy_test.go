package conan

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/ingest"
	"github.com/lajstrom/lajstrom/internal/policy"
)

// withPolicy rebuilds the pipeline and the routes of e with a Decider over its index.
func (e *testEnv) withPolicy() {
	d := policy.New(policy.Options{Index: e.st})
	log := slog.New(slog.DiscardHandler)
	e.pipe = ingest.New(ingest.Options{Index: e.st, Providers: e.deps.Providers, Log: log, Policy: d,
		Plugins: func(name string) (format.Plugin, bool) { return Plugin{}, name == Name }})
	e.deps.Ingest, e.deps.Sessions, e.deps.Policy = e.pipe, e.pipe, d
	mux := http.NewServeMux()
	Plugin{}.Routes(format.NewRouter(mux, Name, e.deps), e.deps)
	e.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Kind: auth.KindUser, Name: "alice"})))
	})
}

// TestPolicyDeny: a rule that denies a recipe makes its files 403 with the rule's reason, as every
// frontend's download is decided (docs/spec/policy.md §6.2), and refuses a new revision of it.
func TestPolicyDeny(t *testing.T) {
	e := newEnv(t)
	e.withPolicy()
	e.request(t, "PUT", recipePath+"/files/conanfile.py", "recipe", 201)
	e.request(t, "PUT", recipePath+"/files/conanmanifest.txt", manifest("conanfile.py", "recipe"), 201)
	e.request(t, "GET", recipePath+"/files/conanfile.py", "", 200)

	rule := index.PolicyRule{RepoMask: "conan/cpp", Name: "hello/_/_", Version: "*", Variant: "*", Effect: "deny",
		Reason: "CVE-2026-1234", CreatedBy: "user:u"}
	if err := e.st.CreatePolicyRule(t.Context(), &rule); err != nil {
		t.Fatal(err)
	}
	rr := e.request(t, "GET", recipePath+"/files/conanfile.py", "", http.StatusForbidden)
	if !strings.Contains(rr.Body.String(), "denied by policy: CVE-2026-1234") {
		t.Errorf("the denied file: %s", rr.Body)
	}
	other := strings.Replace(recipePath, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "dddddddddddddddddddddddddddddddd", 1)
	e.request(t, "PUT", other+"/files/conanfile.py", "recipe 2", 201)
	e.request(t, "PUT", other+"/files/conanmanifest.txt", manifest("conanfile.py", "recipe 2"), http.StatusForbidden)
}
