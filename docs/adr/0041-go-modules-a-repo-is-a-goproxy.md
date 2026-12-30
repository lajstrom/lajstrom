# 0041. Go modules: a repo is a GOPROXY, the publish a PUT of the module zip

- Status: proposed
- Date: 2026-12-30
- Deciders: gecube

## Context

Issue #1497 asks for Go modules: private modules published to Lajstrom, public ones cached from
proxy.golang.org, both under one URL. The go command reads modules from a proxy by the GOPROXY
protocol, plain GETs below a base URL ([its reference](https://go.dev/ref/mod#goproxy-protocol)).

What the client does, read from Go 1.27.5 (`cmd/go/internal/modfetch`, `web`, `auth`;
`golang.org/x/mod` v0.42.0) and tried with it on 2026-12-30:

- **Requests.** `<base>/<module>/@v/list`, `/@v/<version>.info`, `.mod`, `.zip` and `/@latest`,
  each capital of a module path or a version written as `!` and its lowercase letter
  (`github.com/!azure/x`). `list` leaves out pseudo-versions. Without a version that fits in
  `list`, and for `@latest` of a module without versions, it asks for `@latest`; a branch or a
  commit is asked for as `<revision>.info`.
- **Errors.** `404` and `410` take the next entry of a `GOPROXY` list, any other status ends a
  list written with commas. The text of a `text/plain` error is printed to the user.
- **Module paths are case-sensitive.** `github.com/Sirupsen/logrus` and
  `github.com/sirupsen/logrus` are two modules, and one module graph may have both.
- **The zip** has every file below `<module>@<version>/`, and rules on names, sizes and `go.mod`,
  which the go command checks before it extracts it (`golang.org/x/mod/zip`).
- **Hashes.** `go.sum` has a hash over the names and the contents of the zip's entries, so another
  compression gives the same hash, and an entry for a directory another one. `go mod verify`
  computes it from the files on disk, where no such entry is, and fails for a zip that had one.
- **Credentials** go as `Authorization: Basic` from `.netrc` or `GOAUTH`, over https only: the go
  command refuses a URL with a user over http, and sends nothing of `.netrc` there.
- **No publish.** The protocol has no write: proxies fetch from version control.

What proxy.golang.org answers, tried on the same day: `list`, `@latest` and `.info` have neither
`ETag` nor `Last-Modified`; the `Time` of a `.info` is the commit's; the `Last-Modified` of a `.mod`
and of a `.zip` is the time [index.golang.org](https://index.golang.org/index) has for the version,
when the proxy first had it (7 of 7 versions compared). No answer has a checksum.

## Considered options

For the publish:

- **PUT of the module zip** at the path it is then read from. One request with one file, as raw's
  and terraform's; the `go.mod` is in the zip.
- **Three PUTs**, `.info`, `.mod` and `.zip`, as Artifactory's and Athens's storage has them. The
  three may disagree, and a version appears before it is whole.
- **Lajstrom fetches from Git.** A proxy of version control, with credentials for it and the VCS
  tools on the server: another product.

For the package path of a module, since OCI repository names are lowercase:

- **One package per spelling without its case**, as npm and terraform have it: the first spelling
  published holds the name. In a proxy repo, a module graph with two spellings then fails.
- **The `!x` of the protocol**, with `!` escaped: `github.com/_21azure/x`. Exact, and unreadable
  where a name has several capitals; each costs four bytes of the 255 that a repository name has.
- **The lowercase element and a mark of its capitals.**

For a zip with entries for directories, which `git archive` and `zip -r` write:

- **Take it**, as the go command does: everything works but `go mod verify`, which reports a
  modified module on each machine that has it.
- **Refuse it** at the publish, with the command that takes the entries out.
- **Rewrite it**: the stored bytes are no longer those of the client.

For the clock of a quarantine in a proxy repo:

- **The `Time` of the `.info`.** One request, and the author of a module sets it: a commit dated a
  year ago passes any quarantine on the day it is pushed.
- **The first time the repo saw the version.** Nobody outside sets it, and on the day the quarantine
  is turned on every version of every module is new, so no build passes.
- **index.golang.org**, which has the times: one feed of every version of every module, and no
  lookup by module.
- **The `Last-Modified` of the `.mod`**, a request per version once.

## Decision

**A repo of format `go` is a GOPROXY.** `GOPROXY=https://<host>/go/<repo>`, and on a repo host
(http-routing.md §1.1) `https://<repo>.<domain>`. The package of the plugin is
`internal/format/gomod`, `go` being a keyword; the format, the first URL segment and the artifact
type are `go`.

**The model** (normative in manifest-profile.md). A module is a package, `lajstrom.name` its path
as written; a version is a canonical version of it; no variant. One file layer, the module zip,
media type `application/vnd.lajstrom.go.module.v1+zip`, titled `<version>.zip`. A metadata layer
with the text of the `go.mod`: the go command reads the `.mod` of every version in a module graph
and the zip of the few it builds, so the `.mod` is answered from the index. The `go.mod` is held
to 1 MiB for that, where the go command takes 16.

**The package path** has each element of the module path in lowercase and, when it has capitals,
`_u` and the set of their places in hexadecimal: `github.com/Azure/x` is `github.com/azure_u1/x`.
A path without capitals is as written, and no two modules share a package.

**Publish.** `PUT /go/<repo>/<module>/@v/<version>.zip` with the zip as its body, `write`,
streamed into the registry (ADR 0014); its directory, at its end, and the `go.mod` are read back
by ranges. It is checked by the rules of the go command, with `golang.org/x/mod` for the paths,
the versions and the `go.mod`, and Lajstrom's own reader (ADR 0039) for the zip, bounded in the
entries it holds. A zip with entries for directories is `400`, and the message has the command
that takes them out. The rule is the publish's alone: a version that is in the registry already is
taken with them, since its hash is in the `go.sum` of those who use it.

The `go.mod` may name another module than the path it is published under. That is how a fork is
used with a `replace` directive, and the go command checks the name where it matters.

**`.info`, `.mod` and the policy.** The time of a `.info` is that of the publish: the zip has
nothing of a commit. A version that the policy refuses is out of `list` and `@latest`, and its zip
is `403` with the reason. Its `.info` and `.mod` are still answered: the go command asks for them
first, and would print "unknown revision" where the user needs the reason.

**The list and `@latest` are cached** in `index_cache`, by module. The `.info` and the `.mod` are
one row of the index each, and are not: a module of a CI that publishes every commit has thousands
of versions, whose documents would be rendered again at each publish.

**A proxy repo** keeps the four documents of a GOPROXY each under its kind, and those of a version
for a year: they do not change, and a module graph has hundreds. The `.mod` lists the zip, which is
taken without a checksum, there being none, and read as a publish is; its `go.mod` must be the
`.mod`. The go command has the hash of the zip, in `go.sum` or from the checksum database, and
checks it.

**The clock of a quarantine** is the `Last-Modified` of the `.mod`, and the first time the repo saw
the version for an upstream that sends none. The core asks for it before it renders a list, for the
versions that have no clock yet, and keeps the time and not the document. `@latest` of a refused
version is `403` and not `404`: after a `404` the go command goes on to the next `GOPROXY`, past the
quarantine.

**A group** merges the lists and takes the higher `@latest`; the hosted member's module hides the
upstream's of the same path, as in every format.

**The checksum database** is passed on, `/sumdb/<db>/…`, and not kept: what it says is signed, the
go command checks it, and a cache would be one more thing to be stale. proxy.golang.org answers
`404` there, so the upstream's configuration names the database, sum.golang.org by default. The go
command asks a proxy that supports the database and nothing else, so a lookup is also where a
private name would leave: a name that `deny` refuses or that the group's hosted repo holds is not
sent.

## Consequences

- With a quarantine, the first list of a module costs a request per version: 1862 of
  `github.com/aws/aws-sdk-go` took 4 to 5 s, 16 at a time. The lists after it ask for the new
  versions.
- A quarantine holds as far as the upstream's `Last-Modified` does. Another GOPROXY than
  proxy.golang.org may send the time of a file it wrote again, which lengthens it, or none.
- A build machine without a way to the internet or to Git builds private modules with one `GOPROXY`
  and one `.netrc` entry.
- `GONOSUMDB` must name the private modules: the go command would ask
  sum.golang.org about them, and send it their names.
- Lajstrom must be on https for a repo without anonymous read: the go command sends no credentials
  over http.
- Two packages whose names differ in case only may be in a repo, and `docker` and `oras` users see
  `_u1` in their names.
- `golang.org/x/mod` becomes a direct dependency; it was in the module graph.
- A machine whose one way out is Lajstrom builds and adds modules with the hashes checked against
  sum.golang.org. While that cannot be reached, a version that `go.sum` does not have cannot be added;
  a build with a complete `go.sum` does not ask.
- A private module that `GONOSUMDB` does not name fails with a text that says so, where the group
  holds it. A misspelt private path is held by nobody and is looked up, as it is without Lajstrom.
