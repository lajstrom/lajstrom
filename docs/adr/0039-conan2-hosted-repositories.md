# 0039: Conan 2 hosted repositories

- Status: accepted
- Date: 2026-11-30
- Deciders: gecube
- Issue: [#1444](https://github.com/lajstrom/lajstrom/issues/1444)

## Context

Conan 2 uploads a recipe or binary revision as several HTTP PUTs, with `conanmanifest.txt`
last. Lajstrom must preserve immutable tags, stream bytes into OCI through ingest, and rebuild
its index without an additional persistent store. Recipes and binaries have independent revisions.

## Decision

Add the `conan` format, mounted at `/conan/<repo>`. The native client uses `/v1/ping` for
capabilities and `/v2/` for the revision protocol. Only `revisions` is advertised. Authentication
returns an already authenticated PAT or deploy token for subsequent Bearer requests; it creates
no additional token and preserves existing scope, expiry and revocation checks.

Map a reference to the existing index model as follows:

| Field | Value |
| --- | --- |
| package name | `name/user/channel`, `_` for absent user/channel |
| version | Conan version |
| recipe variant | recipe revision |
| binary variant | `recipe-revision/package-id/package-revision` |
| OCI package path | each package-name component escaped with the existing profile |
| tag | `profile.Tag(version, variant)`, including its long-tag hashing |
| artifact type | `application/vnd.lajstrom.conan.v1` |
| file layer | `application/vnd.lajstrom.conan.file.v1`, title is the Conan filename |

The standard annotations carry all coordinates and publication time. No format-specific metadata
layer or database schema change is needed. The bounded `conaninfo.txt` supplies binary settings,
options and requirements for package searches. Reindex uses the same plugin validation as ingest.

Publication sessions are keyed by package name and `version#variant`. Each file streams to OCI;
the final `conanmanifest.txt` PUT commits the session through ingest. Validation requires the
control files, verifies their manifest checksums, and requires the archives named by a recipe's
manifest. Archives are opaque; this change does not execute recipes or extract package archives.
Uncommitted sessions expire under the existing session policy. Other content under an existing
revision is a conflict. Latest orders by original publication time and index ID.

Accepted by the lead on 2026-12-02.

## Consequences

No changes to the exported ingest, provider or index interfaces are required. No runtime
dependencies are added. Hosted repositories support upload, search, revisions, download and
removal with the ordinary Conan 2 client. Token-backed authorization uses the existing middleware.

Conan's optional mutable `metadata/` uploads are refused: mutating an existing manifest would
violate immutability. Supporting them needs a separate design. Conan 1, upstream proxying and
groups are outside this implementation. Deleting a recipe revision deletes its binary revisions
through the existing per-manifest delete path; deletion of the whole subtree is not atomic.

The optional client conformance test exercises the real pipeline over a fake OCI provider;
it is not a measurement of a particular external registry's behaviour.
