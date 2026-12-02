# Quick start: a Conan 2 repository

Conan hosted repositories serve recipes and binary packages to the unmodified Conan 2 client.
Each recipe revision and each binary package revision is an immutable OCI artifact. Uploads
stream through publication sessions; `conanmanifest.txt` commits the revision. `lajstrom reindex`
can recover the index from the backend registry.

## Create the repository

With the development stack running (`make dev-up`, then `make run`), create a hosted repository:

```sh
bin/lajstrom admin repo create conan/cpp --registry local \
  --config deploy/compose/lajstrom.example.yaml
```

Use a Lajstrom personal access token belonging to a user with write access, or a deploy token
with read and write scopes, as the Conan password. Local account passwords are not accepted by
the Conan login endpoint. Tokens keep their existing expiry, scope and revocation behaviour.

```sh
conan remote add internal http://localhost:8080/conan/cpp
conan remote login internal alice
# Enter the Lajstrom token at the password prompt. Use HTTPS outside local development.
```

Deploy tokens use `deploy` as the username. Anonymous downloads work when the repository has
anonymous read enabled. Deleting revisions needs a personal token with the user's delete rights;
deploy tokens cannot delete.

## Publish and consume

From a project with a `conanfile.py`:

```sh
conan profile detect
conan create .
conan upload 'hello/1.0' --remote=internal --confirm
conan list 'hello/1.0#*:*#*' --remote=internal
conan install --requires=hello/1.0 --remote=internal
conan remove 'hello/1.0' --remote=internal --confirm
```

Both `name/version` and `name/version@user/channel` references are supported. Recipe revisions,
package IDs and package revisions remain distinct; latest means most recently published, with
an index-ID tie breaker. Repeating an identical upload succeeds; replacing an existing revision
with different files is a conflict. An incomplete upload is not listed.

## Scope and verification

This implementation supports hosted repositories, Conan 2 revision APIs, recipe and package
searches, file lists/downloads, upload and removal. Proxy/group repositories, Conan 1 protocol
operations and mutable `metadata/` files are not implemented. Archives may use `.tgz` or
`.tar.zst`; their contents are opaque to the server and checked by Conan when downloaded.
Control files (`conanmanifest.txt`, `conanfile.py`, `conaninfo.txt`) are limited to 1 MiB;
archive sizes use the repository's normal `maxFileSize` policy.

The optional client test uses an isolated Conan cache, a real SQLite index and ingest pipeline,
and an in-memory OCI provider. It checks login, upload, listing, reindex, installation from a
cleared cache, and deletion:

```sh
CONAN_TEST_BIN="$(command -v conan)" go test ./internal/format/conan -run TestRealClient -v
```

See [ADR 0039](../adr/0039-conan2-hosted-repositories.md) for the storage mapping and limits.
