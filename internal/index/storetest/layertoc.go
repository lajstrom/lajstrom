package storetest

import (
	"bytes"
	"errors"
	"testing"

	"github.com/lajstrom/lajstrom/internal/index"
)

// testLayerTOC: a table of contents is stored by its digest and read back as written, replaced by
// a later put of the digest, its used_at moved by a touch, and pruned once unused before the
// cut-off; a digest without a row is ErrNotFound, and a touch of one no error.
func testLayerTOC(t *testing.T, s index.Store) {
	ctx := t.Context()
	if _, err := s.GetLayerTOC(ctx, dg("none")); !errors.Is(err, index.ErrNotFound) {
		t.Fatalf("GetLayerTOC of no row: %v, want ErrNotFound", err)
	}
	a := index.LayerTOC{Digest: dg("layer a"), Kind: "tar+gzip", Entries: 3, TOC: []byte{0x28, 0xb5, 0x2f, 0xfd, 1, 2}, BuiltAt: at(100)}
	b := index.LayerTOC{Digest: dg("layer b"), Kind: "tar", Entries: 1000, Truncated: "maxEntries", TOC: []byte("x"), BuiltAt: at(200), UsedAt: at(300)}
	must(t, s.PutLayerTOC(ctx, &a))
	must(t, s.PutLayerTOC(ctx, &b))
	got, err := s.GetLayerTOC(ctx, a.Digest)
	must(t, err)
	if got.Kind != "tar+gzip" || got.Entries != 3 || got.Truncated != "" || !bytes.Equal(got.TOC, a.TOC) ||
		!got.BuiltAt.Equal(at(100)) || !got.UsedAt.Equal(at(100)) {
		t.Errorf("a: %+v, want as written with used_at its built_at", got)
	}
	got, err = s.GetLayerTOC(ctx, b.Digest)
	must(t, err)
	if got.Truncated != "maxEntries" || !got.UsedAt.Equal(at(300)) {
		t.Errorf("b: %+v", got)
	}
	testLayerTOCChanges(t, s, a, b)
}

// testLayerTOCChanges: a put replaces the row of its digest, a touch moves used_at (of no row: no
// error), and a prune deletes the rows unused before its cut-off.
func testLayerTOCChanges(t *testing.T, s index.Store, a, b index.LayerTOC) {
	ctx := t.Context()
	a.Entries, a.Kind, a.BuiltAt, a.UsedAt = 4, "tar+zstd", at(400), at(400)
	must(t, s.PutLayerTOC(ctx, &a))
	got, err := s.GetLayerTOC(ctx, a.Digest)
	if err != nil || got.Entries != 4 || got.Kind != "tar+zstd" {
		t.Errorf("a replaced: %+v", got)
	}
	must(t, s.TouchLayerTOC(ctx, b.Digest, at(500)))
	must(t, s.TouchLayerTOC(ctx, dg("none"), at(500)))
	if got, err = s.GetLayerTOC(ctx, b.Digest); err != nil || !got.UsedAt.Equal(at(500)) {
		t.Errorf("b touched: used_at %v, want %v", got.UsedAt, at(500))
	}

	n, err := s.PruneLayerTOCs(ctx, at(450)) // a used at 400 goes, b at 500 stays
	must(t, err)
	if n != 1 {
		t.Errorf("PruneLayerTOCs = %d, want 1", n)
	}
	if _, err := s.GetLayerTOC(ctx, a.Digest); !errors.Is(err, index.ErrNotFound) {
		t.Errorf("a after the prune: %v, want ErrNotFound", err)
	}
	if _, err := s.GetLayerTOC(ctx, b.Digest); err != nil {
		t.Errorf("b after the prune: %v", err)
	}
}
