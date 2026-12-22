package api

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/ingest"
	"github.com/lajstrom/lajstrom/internal/provider"
	"github.com/lajstrom/lajstrom/internal/provider/providertest"
)

// rankEntry is a version published days before testNow, as GET …/versions lists it.
func rankEntry(version string, days int) VersionEntry {
	at := testNow.Add(-time.Duration(days) * 24 * time.Hour)
	return VersionEntry{Version: version, PublishedAt: at, LastModified: at}
}

// TestRanks: a version's rank is its place among the versions of its group, newest first as the
// list has them: all of a package's, or in a maven repo the releases and the builds of each
// SNAPSHOT version apart; RankOf, of a version among others, agrees with Ranks of the list; and
// the rules keep by the rank of the version's group.
func TestRanks(t *testing.T) {
	n := func(i int) *int { return &i }
	maven := []VersionEntry{rankEntry("1.1-20261110.000000-3", 1), rankEntry("1.0", 2), rankEntry("1.1-20261109.000000-2", 3),
		rankEntry("1.0-20261001.000000-5", 50), rankEntry("0.9", 100)}
	pypi := []VersionEntry{rankEntry("2.0", 1), rankEntry("1.1-20261109.000000-2", 2), rankEntry("1.0", 3)}
	for _, tt := range []struct {
		format   string
		versions []VersionEntry
		want     []Rank
	}{
		{"maven", maven, []Rank{{1, true}, {1, false}, {2, true}, {1, true}, {2, false}}},
		{"pypi", pypi, []Rank{{1, false}, {2, false}, {3, false}}},
	} {
		got := Ranks(tt.format, tt.versions)
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: Ranks %v, want %v", tt.format, got, tt.want)
		}
		for i, v := range tt.versions {
			if r := RankOf(tt.format, v, slices.Concat(tt.versions[:i], tt.versions[i+1:])); r != got[i] {
				t.Errorf("%s: RankOf %s %v, Ranks %v", tt.format, v.Version, r, got[i])
			}
		}
	}
	for _, tt := range []struct {
		rules KeepRules
		rank  Rank
		want  string
	}{
		{KeepRules{}, Rank{1, false}, ""},
		{KeepRules{KeepNewest: true}, Rank{1, false}, "keepNewest"},
		{KeepRules{KeepNewest: true}, Rank{2, false}, ""},
		{KeepRules{KeepNewest: true}, Rank{1, true}, "keepNewest"},
		{KeepRules{KeepLast: n(2)}, Rank{2, false}, "keepLast 2"},
		{KeepRules{KeepLast: n(2)}, Rank{3, false}, ""},
		{KeepRules{KeepLast: n(0)}, Rank{1, false}, ""},
		{KeepRules{KeepLast: n(5)}, Rank{2, true}, ""},
		{KeepRules{KeepLast: n(5), KeepBuilds: n(2)}, Rank{2, true}, "keepBuilds 2"},
		{KeepRules{KeepBuilds: n(2)}, Rank{2, false}, ""},
	} {
		if got := tt.rules.Keeps(tt.rank); got != tt.want {
			t.Errorf("%+v keeps %+v: %q, want %q", tt.rules, tt.rank, got, tt.want)
		}
	}
}

// rankFixture is a fixture whose Deleter is the ingest pipeline on its store, over a registry
// without the manifests (a version the registry does not have goes from the index all the
// same), and pypi/libs with requests 1.0 to 1.3, older than the cut-off, newest last.
func rankFixture(t *testing.T) (*fixture, map[string]string) {
	t.Helper()
	late := &lateDeleter{}
	f := newFixture(t, Options{Deleter: late})
	late.d = ingest.New(ingest.Options{Providers: provider.Map{"local": &providertest.Fake{RegistryName: "local"}}, Index: f.st,
		Now: func() time.Time { return testNow }, Log: slog.New(slog.DiscardHandler)})
	repo := f.create(t, "pypi", "libs")
	digests := map[string]string{}
	for i, v := range []string{"1.0", "1.1", "1.2", "1.3"} {
		publish(t, f.st, repo.ID, "requests", v, testNow.Add(-time.Duration(200-i)*24*time.Hour))
		digests[v] = `"` + dgOf("requests"+v) + `"`
	}
	return f, digests
}

// dgOf is the digest publish gives a version of one variant: of its name and version.
func dgOf(s string) string { return digest.FromString(s).String() }

// lateDeleter is the Deleter of a fixture whose pipeline needs the fixture's store.
type lateDeleter struct{ d *ingest.Pipeline }

func (l *lateDeleter) Delete(ctx context.Context, repo index.Repo, del format.Deletion, p auth.Principal) (*format.Deleted, error) {
	return l.d.Delete(ctx, repo, del, p)
}

// batchOf is the body of a batch of versions of requests, newest first, with rules, the JSON of
// KeepRules' fields.
func batchOf(digests map[string]string, rules string, versions ...string) string {
	items := make([]string, len(versions))
	for i, v := range versions {
		items[i] = `{"package": "requests", "version": "` + v + `", "digests": [` + digests[v] + `]}`
	}
	if rules != "" {
		rules = ", " + rules
	}
	return `{"cutoff": "2026-01-01T00:00:00Z", "job": "retention-1", "items": [` + strings.Join(items, ", ") + `]` + rules + `}`
}

// left returns the versions of requests the index has, newest first.
func left(t *testing.T, f *fixture) []string {
	t.Helper()
	var list VersionList
	rr := f.do(http.MethodGet, "/api/v1/repos/pypi/libs/packages/requests/versions", "", admin)
	if rr.Code == http.StatusNotFound {
		return nil
	}
	decodeJSON(t, rr, http.StatusOK, &list)
	var out []string
	for _, v := range list.Versions {
		out = append(out, v.Version)
	}
	return out
}

// TestBatchDeleteKeep: the rank rules of a batch keep, under the locks of each item's delete,
// the versions they keep among the package's versions as they are then: kept, with a message
// that names the rank and the rule, and nothing deleted; a batch without them ranks nothing, as
// before; the versions deleted earlier in the batch count as gone; a dry run says the same and
// deletes nothing.
func TestBatchDeleteKeep(t *testing.T) {
	const target = "/api/v1/repos/pypi/libs/versions:delete"
	for _, tt := range []struct {
		name, rules string
		dryRun      bool
		want, left  string
	}{
		{"no rules", "", false, "deleted deleted deleted deleted", ""},
		{"keepNewest", `"keepNewest": true`, false, "kept deleted deleted deleted", "1.3"},
		{"keepLast 2", `"keepLast": 2`, false, "kept kept deleted deleted", "1.3 1.2"},
		{"keepLast 0 and keepNewest", `"keepLast": 0, "keepNewest": true`, false, "kept deleted deleted deleted", "1.3"},
		{"a dry run", `"keepLast": 3, "dryRun": true`, true, "kept kept kept deleted", "1.3 1.2 1.1 1.0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, digests := rankFixture(t)
			var res BatchDeleteResult
			decodeJSON(t, f.do(http.MethodPost, target, batchOf(digests, tt.rules, "1.3", "1.2", "1.1", "1.0"), admin), http.StatusOK, &res)
			if got := statuses(res); got != tt.want {
				t.Errorf("statuses %q, want %q", got, tt.want)
			}
			if got := strings.Join(left(t, f), " "); got != tt.left {
				t.Errorf("left %q, want %q", got, tt.left)
			}
			if r := res.Results[0]; r.Status == "kept" && !strings.Contains(r.Message, "rank 1 among its package's versions now") {
				t.Errorf("message %q", r.Message)
			}
		})
	}
	f, digests := rankFixture(t)
	for body, want := range map[string]string{
		batchOf(digests, `"keepLast": -1`, "1.0"):  "keepLast: -1 is negative",
		batchOf(digests, `"keepBuilds": 1`, "1.0"): "keepBuilds: only a maven repo has SNAPSHOT builds",
	} {
		if rr := f.do(http.MethodPost, target, body, admin); rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), want) {
			t.Errorf("%s: %d %s, want 400 %q", body, rr.Code, rr.Body, want)
		}
	}
	if got := left(t, f); len(got) != 4 {
		t.Errorf("a refused batch deleted: left %v", got)
	}
}

// TestBatchDeleteKeptAfterAnotherDelete: a retention run lists requests (1.3 to 1.0) and decides
// with --keep-last 1 to delete 1.2 and older; before its batch arrives, another client deletes
// 1.3. With the rules in the batch the server ranks each item again: 1.2 is the newest now, and
// kept; 1.1 and 1.0 go. Without them, the same batch would leave requests without a version.
// (#72; found with a TLA+ model of retention.)
func TestBatchDeleteKeptAfterAnotherDelete(t *testing.T) {
	f, digests := rankFixture(t)
	if rr := f.do(http.MethodDelete, "/api/v1/repos/pypi/libs/packages/requests/versions/1.3", "", admin); rr.Code != http.StatusNoContent {
		t.Fatalf("DELETE 1.3: %d %s", rr.Code, rr.Body)
	}
	var res BatchDeleteResult
	body := batchOf(digests, `"keepLast": 1, "keepNewest": true`, "1.2", "1.1", "1.0")
	decodeJSON(t, f.do(http.MethodPost, "/api/v1/repos/pypi/libs/versions:delete", body, admin), http.StatusOK, &res)
	if got := statuses(res); got != "kept deleted deleted" {
		t.Errorf("statuses %q, want kept deleted deleted; %+v", got, res.Results)
	}
	if got := left(t, f); !slices.Equal(got, []string{"1.2"}) {
		t.Errorf("left %v, want [1.2]", got)
	}
}
