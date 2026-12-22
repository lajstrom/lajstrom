# 0039. Browsing what an artifact holds: its layers, and each file in them

- Status: accepted
- Date: 2026-12-22
- Deciders: gecube

## Context

An artifact leaves Lajstrom whole: a frontend serves the format's file, and `/v2` serves the
manifest and its blobs. Nothing looks inside it. Images matter most here. A file that one layer
adds and a later layer deletes is not in the running container, but it is still in the pushed
blob: a private key, an `.env`, a token in a build cache. Today, finding it means pulling the
image and unpacking it layer by layer on a client that has the credentials, the tool and the
bytes. Artifactory browses an archive and serves one entry from it. #1446 asks for that, and for
layered images it asks for both views: what each layer holds, and what the image shows.

This decision is constrained by what Lajstrom already decided:
- The registry is the only store of artifact bytes (ADR 0001).
- Every blob read goes through `format.ServeBlob`, which also decrypts the blobs of an encrypted
  repo (ADR 0009).
- Reads are in the access log, not the audit log (operations.md, Audit).
- A version's verdict refuses its downloads (policy.md §6.2).
- The browsing set reads a version's manifest live through the provider (#951).

## Considered options

For the view inside a layer:

1. **Nothing on the server.** Clients pull and unpack. This keeps the server simple, but it is
   what #1446 is about.
2. **Whole layers only.** The search through a multi-gigabyte layer is still the user's, and a
   UI has nothing to show.
3. **Layers, and the entries of archive layers, read as a stream.** No random access: every file
   read decompresses its layer from the start.
4. **Option 3 with a table of contents per layer**, plus random access that keeps no artifact
   bytes outside the registry.

For the random-access state of a `tar+gzip` layer, whose checkpoints are 32 KiB windows of
plaintext:
- (a) in the database: rejected, because those windows are artifact bytes (ADR 0001);
- (b) pushed to the registry as an attachment through ingest: a write on a read path, under
  ingest's locks;
- (c) in memory on the replica that built them.

## Decision

Option 4, with checkpoints kept in memory (c). The routes hang under a version:
`…/packages/<name>/versions/<version>[?variant=]`, and in an `oci` repo the repository path
below the repo is `<name>`, with a tag or a digest as `<version>`. All of them need `read`. The
shapes are in http-routing.md §4 and api.md:

- `…/layers` lists the config and the layers of the version's manifest: digest, media type,
  size, title, and the archive kind Lajstrom reads (`tar`, `tar+gzip`, `tar+zstd`, `zip`, or
  none). For an image index, it lists the index's manifests, and the other routes take
  `?platform=`.
- `…/layers/<digest>` serves the layer as `ServeBlob` serves a file. `?decompress=true` serves
  the tar inside, streamed through Lajstrom.
- `…/layers/<digest>/entries` is a page of the layer's entries, as the archive stores them: path
  without normalisation, type, size, mode, mtime, link target, and the index of the entry.
  Whiteouts and duplicates are entries like the others.
- `…/layers/<digest>/file?path=<p>` or `?entry=<n>` serves one entry's bytes. A query parameter,
  not a path, because ServeMux cleans `..` and `//` out of paths.
- `…/tree` and `…/tree/file?path=` are the merged view: the layers applied in order, whiteouts
  as the OCI image-spec defines them, with the layer each path comes from.
- `…/hidden` lists what the merged view does not show. For each path: the layer it is in, the
  layer that hides it, and how it is hidden (`whiteout`, `opaque`, `replaced`).
- `…/archive` serves the version whole, as an OCI image layout in a tar.

The rules:

- **Policy.** These routes are a download of the version (policy.md §6.2, the new surface
  `browse`): a verdict other than `allow` refuses them, as it refuses the format's file, with the
  same audit row. A caller with `manage` on the repo is answered anyway, because triage needs to
  look inside a quarantined artifact. That answer carries `Lajstrom-Verdict`, and it writes the
  audit row `browse.override`.
- **Audit.** Plain reads go to the access log, which gains the layer digest, the path, the view
  and the bytes sent.
- **Limits.** Entries are streamed and nothing is unpacked to disk.
  - Server-wide limits per pass over a layer (`browse.*` in configuration.md): 32 GiB
    decompressed and at most 200 times the compressed size, 1 million entries, and 1 MiB of
    headers per entry.
  - At most 2 passes at a time per replica and 1 per principal; beyond that the answer is `429`
    with `Retry-After`.
  - A listing that hits a limit is `200` with `truncated` naming the limit. A file read that
    hits one is `422`.
  - Nested archives are not opened, for now.
- **Links and headers.**
  - A symlink is never followed: its entry names the target, and reading it as a file is `409`.
  - A hardlink serves its target from the same layer (from the merged tree in the merged view).
  - Files are served as `application/octet-stream` with `Content-Disposition: attachment` and
    the base name only, stripped of `/`, `\` and control characters. This closes the defence in
    depth that B-1 of the threat model left open.
- **Speed.**
  - The first listing of a layer is one sequential pass. Its table of contents goes into the
    derived table `layer_tocs`, keyed by the layer's plaintext digest. That table holds
    metadata, not bytes: it is shared by every repo that holds the layer, rebuilt on a `GET` when
    absent, and pruned when unused (index-schema.md).
  - The same pass keeps a gzip checkpoint every 4 MiB in a bounded per-replica memory cache
    (`browse.memory`, 256 MiB). Without checkpoints, a file read streams from the start of the
    layer.
  - eStargz and `zstd:chunked` layers are listed by Lajstrom's own pass, as any `tar+gzip` and
    `tar+zstd` layer; a file read starts at the file's own gzip member or zstd frame (amended
    below: their own table of contents is not read).
  - A layer over `browse.syncSize` (1 GiB) is indexed in the background, and the request is
    answered `202` with `Retry-After`.
  - In an encrypted repo, a table of contents is kept in memory only. The database holds no
    plaintext names of an encrypted repo.

## Consequences

- The UI (#70) can show and serve any file of any layer. Security reviews and incident response
  stop needing a client with the bytes.
- A file read costs the server CPU, which `/v2` never did. The limits and the queue bound it, and
  the access log shows it.
- A replica restart loses its checkpoints. The next file read of a large `tar+gzip` layer
  streams from the start, and leaves the checkpoints it passes for the reads after it.
- `manage` gains a read that a verdict does not stop. That is deliberate, and it is audited.
- Follow-ups, each its own issue: nested archives (a jar in a layer, the `data.tar` of a `.deb`),
  `ar` and `cpio`, per-repo limits, `Range` on a file, and keeping checkpoints across restarts as
  an attachment (option b) if large layers show the need.

## Amendment: eStargz and zstd:chunked by Lajstrom's own pass (#1446, 2026-12-22)

The decision read eStargz and `zstd:chunked` layers through their own table of contents. That
table is written by whoever pushed the layer: a JSON list of entries beside the tar, which nothing
obliges to match the tar. A listing read from it shows what the pusher declared, and a layer can
hide a file from the listing, from the merged view and from what the image hides, while its tar
holds it. Checking the declared table against the tar takes the very pass it was to save.
Browsing exists to show what a layer really holds, so:

- eStargz and `zstd:chunked` layers are listed by Lajstrom's own pass, as any `tar+gzip` and
  `tar+zstd` layer. Their tables of contents are not read, and `layer_tocs.kind` is the
  compression, as for any layer.
- What the formats give is kept. They write a gzip member or a zstd frame for each file and
  chunk, which Lajstrom's pass keeps as checkpoints (#1477), so a file read starts at the file's
  own member or frame (#1478). Inside a single gzip member, the most common layer, the pass keeps
  a deflate block's start every 4 MiB with its window (#1479).
- The cost is the first listing of such a layer: one pass, as for a plain image layer, in the
  background over `browse.syncSize`.
- Not decided: comparing the declared table with what the pass read, and marking a layer whose
  table does not match its content, which an honest writer never produces. That is its own issue
  if it is wanted.
