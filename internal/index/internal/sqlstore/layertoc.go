package sqlstore

import (
	"context"
	"fmt"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/lajstrom/lajstrom/internal/index"
)

// The tables of contents of archive layers (layer_tocs; ADR 0039, #1446).

const tocCols = "digest, kind, entries, truncated, toc, built_at, used_at"

func tocDests(t *index.LayerTOC) []any {
	return []any{(*string)(&t.Digest), &t.Kind, &t.Entries, textDest{&t.Truncated}, blobDest{&t.TOC}, timeDest{&t.BuiltAt},
		timeDest{&t.UsedAt}}
}

// GetLayerTOC returns the row of the layer of digest d, index.ErrNotFound when there is none.
func (c *conn) GetLayerTOC(ctx context.Context, d digest.Digest) (*index.LayerTOC, error) {
	return getOne(ctx, c, fmt.Sprintf("layer_tocs %s", d), tocDests, "SELECT "+tocCols+" FROM layer_tocs WHERE digest = ?", d.String())
}

// PutLayerTOC inserts t or replaces the row of its digest; BuiltAt and UsedAt are now when zero.
func (c *conn) PutLayerTOC(ctx context.Context, t *index.LayerTOC) error {
	var trunc any
	if t.Truncated != "" {
		trunc = t.Truncated
	}
	_, err := c.exec(ctx, fmt.Sprintf("layer_tocs %s", t.Digest),
		"INSERT INTO layer_tocs ("+tocCols+") VALUES (?, ?, ?, ?, ?, ?, ?)"+
			" ON CONFLICT (digest) DO UPDATE SET kind = excluded.kind, entries = excluded.entries, truncated = excluded.truncated,"+
			" toc = excluded.toc, built_at = excluded.built_at, used_at = excluded.used_at",
		t.Digest.String(), t.Kind, t.Entries, trunc, blobArg(t.TOC), c.d.EncodeTime(stamp(&t.BuiltAt, now())),
		c.d.EncodeTime(stamp(&t.UsedAt, t.BuiltAt)))
	return err
}

// TouchLayerTOC sets used_at of the row of d to at; a digest without a row is no error.
func (c *conn) TouchLayerTOC(ctx context.Context, d digest.Digest, at time.Time) error {
	_, err := c.exec(ctx, fmt.Sprintf("layer_tocs %s", d), "UPDATE layer_tocs SET used_at = ? WHERE digest = ?", c.d.EncodeTime(at), d.String())
	return err
}

// PruneLayerTOCs deletes the rows whose used_at is before before, and returns how many.
func (c *conn) PruneLayerTOCs(ctx context.Context, before time.Time) (int, error) {
	return c.exec(ctx, "layer_tocs unused", "DELETE FROM layer_tocs WHERE used_at < ?", c.d.EncodeTime(before))
}
