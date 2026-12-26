package postgres

import (
	"fmt"
	"slices"
	"testing"

	"github.com/opencontainers/go-digest"

	"github.com/lajstrom/lajstrom/internal/index"
)

// joinMethods are the planner's join methods, as the settings enable_<method> name them.
var joinMethods = []string{"mergejoin", "hashjoin", "nestloop"}

// TestDeleteEmptyPackagesJoins deletes the packages without a version, as reindex does, with
// each join method the planner has for it. The few rows of the other tests get one of them, and
// which one a server gets depends on its rows and settings: with random_page_cost = 1.1, usual on
// SSDs, a statement of this form over 300,000 rows was a merge join, which pgrust 0.4-beta refuses
// (0A000) where it runs the other two (malisper/pgrust#157).
func TestDeleteEmptyPackagesJoins(t *testing.T) {
	dsn := testDSN(t)
	if onCockroach(t, openDB(t, dsn)) {
		t.Skip("CockroachDB has no enable_<method> settings")
	}
	for _, method := range joinMethods {
		t.Run(method, func(t *testing.T) {
			s := openWithJoin(t, dsn, method)
			repo, want := seedPackages(t, s, "swept", 30)
			other, _ := seedPackages(t, s, "other", 1) // its one package is empty

			for _, deleted := range []int{10, 0} { // the second time none is left
				if n, err := s.DeleteEmptyPackages(t.Context(), repo); err != nil || n != deleted {
					t.Fatalf("DeleteEmptyPackages = %d, %v; want %d", n, err, deleted)
				}
			}
			if got := packageNames(t, s, repo); !slices.Equal(got, want) {
				t.Errorf("the packages left: %v, want %v", got, want)
			}
			if got := packageNames(t, s, other); !slices.Equal(got, []string{"p00"}) {
				t.Errorf("the packages of the other repo: %v, want its empty one", got)
			}
		})
	}
}

// seedPackages creates a repo with n packages, p00 on, and returns its id and the names of the
// packages with versions: every third package, the first included, has none, the others two each.
func seedPackages(t *testing.T, s *Store, name string, n int) (repoID int64, versioned []string) {
	t.Helper()
	ctx := t.Context()
	r := index.Repo{Format: "raw", Name: name, Registry: "local", Prefix: "raw/" + name, Kind: "hosted"}
	if err := s.CreateRepo(ctx, &r); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		pkg := fmt.Sprintf("p%02d", i)
		p := index.Package{RepoID: r.ID, Name: pkg, NameOCI: pkg}
		if err := s.UpsertPackage(ctx, &p); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			continue
		}
		versioned = append(versioned, pkg)
		for _, tag := range []string{"1", "2"} {
			if err := s.UpsertVersion(ctx, &index.Version{PackageID: p.ID, Version: tag, Tag: tag,
				Digest: digest.FromString(pkg + tag), ArtifactType: "a"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return r.ID, versioned
}

// openWithJoin opens a store on a migrated namespace of its own, as a role for whose sessions
// every join method but method is off. The settings are the role's and not the DSN's, which a
// pooler in transaction mode does not carry to the server (docs/deploy/databases.md).
func openWithJoin(t *testing.T, dsn, method string) *Store {
	t.Helper()
	role, password := newRole(t, dsn) // before the namespace: dropped after the grants in it
	ns := newNamespace(t, dsn)
	openMigrated(t, ns.dsn(dsn))
	owner := openDB(t, ns.dsn(dsn))
	if _, err := owner.ExecContext(t.Context(), fmt.Sprintf(dataGrants, ns.schema, role)); err != nil {
		t.Fatal(err)
	}
	for _, m := range joinMethods {
		if m == method {
			continue
		}
		if _, err := owner.ExecContext(t.Context(), "ALTER ROLE "+role+" SET enable_"+m+" = off"); err != nil {
			t.Fatal(err)
		}
	}
	return openAs(t, ns.dsn(withUser(t, dsn, role, password)))
}

// packageNames returns the names of the packages of a repo, in the store's order.
func packageNames(t *testing.T, s *Store, repoID int64) []string {
	t.Helper()
	pkgs, err := s.ListPackages(t.Context(), repoID, "")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(pkgs))
	for i := range pkgs {
		names[i] = pkgs[i].Name
	}
	return names
}
