package main

import (
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/index/sqlite"
)

// TestPruneLayerTOCs: a pass deletes the tables of contents unused for browse.tocTTL, 30 days
// when it is 0, and keeps the others.
func TestPruneLayerTOCs(t *testing.T) {
	st, err := sqlite.Open(t.Context(), "file:"+filepath.Join(t.TempDir(), "toc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	put := func(name string, used time.Time) digest.Digest {
		d := digest.FromString(name)
		if err := st.PutLayerTOC(t.Context(), &index.LayerTOC{Digest: d, Kind: "tar", TOC: []byte("x"), BuiltAt: used, UsedAt: used}); err != nil {
			t.Fatal(err)
		}
		return d
	}
	old, recent, week := put("old", now.Add(-31*24*time.Hour)), put("recent", now.Add(-time.Hour)), put("week", now.Add(-8*24*time.Hour))
	log := slog.New(slog.DiscardHandler)
	pruneLayerTOCsOnce(t.Context(), st, log, 0, now)
	for d, want := range map[digest.Digest]bool{old: false, recent: true, week: true} {
		if _, err := st.GetLayerTOC(t.Context(), d); (err == nil) != want || (err != nil && !errors.Is(err, index.ErrNotFound)) {
			t.Errorf("after the default ttl, %s kept %v (err %v), want %v", d, err == nil, err, want)
		}
	}
	pruneLayerTOCsOnce(t.Context(), st, log, 7*24*time.Hour, now)
	if _, err := st.GetLayerTOC(t.Context(), week); !errors.Is(err, index.ErrNotFound) {
		t.Errorf("after a ttl of 7 days, the row unused for 8: %v, want gone", err)
	}
	if _, err := st.GetLayerTOC(t.Context(), recent); err != nil {
		t.Errorf("the recent row: %v", err)
	}
}
