package api

import (
	"context"
	"fmt"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/format/maven"
	"github.com/lajstrom/lajstrom/internal/index"
)

// KeepRules are the rank rules of a batch delete (docs/api.md, Delete versions in a batch): the
// rules of `lajstrom admin retention` that keep a version by its place among the versions of its
// package, which the server checks again against the versions the package has when it deletes
// the item. None set: no rank is checked.
type KeepRules struct {
	// KeepLast keeps the KeepLast newest versions: of the package, of a maven package's releases.
	KeepLast *int `json:"keepLast,omitempty"`
	// KeepBuilds keeps the KeepBuilds newest builds of each SNAPSHOT version of a maven package.
	KeepBuilds *int `json:"keepBuilds,omitempty"`
	// KeepNewest keeps the newest version: of the package, of a maven package's releases, and of
	// the builds of each SNAPSHOT version.
	KeepNewest bool `json:"keepNewest,omitempty"`
}

// given reports whether k has a rule.
func (k KeepRules) given() bool { return k.KeepLast != nil || k.KeepBuilds != nil || k.KeepNewest }

// Rank is the place of a version among the versions it is ranked with: all of its package's, or
// in a maven repo a release among the releases and a SNAPSHOT build among the builds of its
// SNAPSHOT version (docs/spec/manifest-profile.md §4.2). 1 is the newest.
type Rank struct {
	Rank  int
	Build bool // a SNAPSHOT build of a maven repo
}

// rankGroup is the group a version is ranked in: its SNAPSHOT version for a build of a maven
// repo, none otherwise (rankGroupOf).
type rankGroup struct {
	snapshot string
	build    bool
}

// rankGroupOf returns the group of version in a repo of formatName.
func rankGroupOf(formatName, version string) rankGroup {
	if formatName == maven.Name {
		if s, ok := maven.SnapshotOf(version); ok {
			return rankGroup{snapshot: s, build: true}
		}
	}
	return rankGroup{}
}

// Ranks returns the rank of each of versions, which are newest first as GET …/versions lists
// them (versionKey): the number of versions of its group before it, and 1. It is RankOf for
// each, in one pass.
func Ranks(formatName string, versions []VersionEntry) []Rank {
	seen := map[rankGroup]int{}
	out := make([]Rank, len(versions))
	for i, v := range versions {
		g := rankGroupOf(formatName, v.Version)
		seen[g]++
		out[i] = Rank{Rank: seen[g], Build: g.build}
	}
	return out
}

// RankOf returns the rank of v among versions, in the order of GET …/versions (versionKey), v
// where its key puts it whether versions hold it or not: 1 and the number of the others of its
// group whose key comes before v's.
func RankOf(formatName string, v VersionEntry, versions []VersionEntry) Rank {
	g := rankGroupOf(formatName, v.Version)
	r := Rank{Rank: 1, Build: g.build}
	for _, w := range versions {
		if w.Version != v.Version && rankGroupOf(formatName, w.Version) == g && keyOf(w).compare(keyOf(v)) < 0 {
			r.Rank++
		}
	}
	return r
}

// Keeps returns the rule of k that keeps a version of rank r, as the batch names it
// (`keepLast 2`), or "" when none does.
func (k KeepRules) Keeps(r Rank) string {
	limit, name := k.KeepLast, "keepLast"
	if r.Build {
		limit, name = k.KeepBuilds, "keepBuilds"
	}
	switch {
	case k.KeepNewest && r.Rank == 1:
		return "keepNewest"
	case limit != nil && r.Rank <= *limit:
		return fmt.Sprintf("%s %d", name, *limit)
	}
	return ""
}

// kept refuses the delete of the version whose rows item are, as the request read them, when k
// keeps it among the package's versions whose rows are rows: a *format.RefusedError,
// format.RefusedKept. The version keeps the place its rows gave it when they were read, so
// that its own variants deleted one by one do not move it.
func (k KeepRules) kept(formatName, subject string, item, rows []index.Version) error {
	if !k.given() || len(item) == 0 {
		return nil
	}
	r := RankOf(formatName, groupVersions(item, nil, nil)[0], groupVersions(rows, nil, nil))
	if rule := k.Keeps(r); rule != "" {
		return &format.RefusedError{Reason: format.RefusedKept, Subject: subject, Rank: r.Rank, Rule: rule}
	}
	return nil
}

// rank is the format.Condition.Rank of the delete of the version whose rows item are: kept,
// under ingest's locks, with the package's versions as they are then; nil without a rule.
func (k KeepRules) rank(formatName, subject string, item []index.Version) func(context.Context, []index.Version) error {
	if !k.given() {
		return nil
	}
	return func(_ context.Context, rows []index.Version) error { return k.kept(formatName, subject, item, rows) }
}

// check refuses rules that do not fit the repo of formatName: a negative count, or KeepBuilds
// outside maven.
func (k KeepRules) check(formatName string) error {
	switch {
	case k.KeepLast != nil && *k.KeepLast < 0:
		return invalid("keepLast: %d is negative", *k.KeepLast)
	case k.KeepBuilds != nil && *k.KeepBuilds < 0:
		return invalid("keepBuilds: %d is negative", *k.KeepBuilds)
	case k.KeepBuilds != nil && formatName != maven.Name:
		return invalid("keepBuilds: only a maven repo has SNAPSHOT builds, not a %s repo", formatName)
	}
	return nil
}
