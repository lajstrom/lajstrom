-- 0044: layer_tocs (#1446, ADR 0039; docs/spec/index-schema.md, Derived). The table of contents
-- of an archive layer, by its plaintext digest: the entries' names and offsets as JSON lines,
-- zstd-compressed, never the bytes of a file. A GET that finds no row builds it with a pass over
-- the layer; reindex does not rebuild it, and ResetDerived leaves it. The reconcile loop deletes
-- the rows unused for browse.tocTTL. A new table: the binaries before it never read it (SQLite).

CREATE TABLE layer_tocs (
    digest    TEXT PRIMARY KEY,
    kind      TEXT NOT NULL,
    entries   INTEGER NOT NULL,
    truncated TEXT,
    toc       BLOB NOT NULL,
    built_at  TEXT NOT NULL,
    used_at   TEXT NOT NULL
);
CREATE INDEX layer_tocs_used ON layer_tocs (used_at);
