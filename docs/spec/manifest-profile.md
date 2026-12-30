# Spec: Lajstrom manifest profile

- Status: normative, v1 (2026-11-06; section 4.3 changed by ADR 0017 on 2026-11-11; the pypi
  variant of a wheel with a build tag, sections 3 and 4.2, on 2026-11-12, #726; the rpm
  profile, sections 1 to 5, on 2026-11-12, #64; the pypi yank in the journal, sections 3, 4.2
  and 8, on 2026-11-14, #81, ADR 0012's Amendment; maven SNAPSHOT builds, sections 2 to 5, on
  2026-11-14, #80; attachments, section 6, on 2026-11-14, #89; the deb source package and the
  file list of a binary one, sections 2 to 5, on 2026-11-14, #79; keyless verification and the
  identity from the predicate, sections 6.2 and 6.3, on 2026-11-14, #89; the snapshots of the
  control plane, section 9, on 2026-11-14, #76; the maven file a proxy fetched, sections 2 to
  5, on 2026-11-15, #1152; the terraform profile, sections 1 to 5, on 2026-11-15, #66, ADR
  0023; encrypted repos, section 11 and sections 5 and 6, on 2026-11-15, #114, ADR 0009's
  Amendment; the label read by a repo's required attachments, section 6.3, on 2026-11-18, #1287,
  ADR 0033; a snapshot sealed with the key the index names, read with any key held, and its
  `sealingKey`, section 9, on 2026-11-18, #1288, ADR 0034; the wrapped master keys of a snapshot,
  `wrappedMasterKeys` and `lajstrom.snapshot.wrappedKey`, section 9, on 2026-11-19, #1388, ADR
  0036; the go profile, sections 1 to 5, on 2026-12-30, #1497, ADR 0041). Changes need an issue
  labelled `contract` and, if the wire format changes, an ADR.
- Implemented by: `internal/oci/profile` (pure Go, no I/O).
- Related: [ADR 0005](../adr/0005-manifest-profile-and-immutable-tags.md),
  [ADR 0017](../adr/0017-the-grammar-of-oci-names.md),
  [index-schema.md](index-schema.md).

Every artifact Lajstrom stores is an OCI image manifest (OCI image-spec 1.1) in the backend
registry. This document defines exactly what that manifest looks like, so that `oras push`,
the protocol frontends, `reindex` and third-party tools all agree.

## 1. Manifest

nginx `1:1.18.0-6ubuntu14.4` for `amd64` in the suite `jammy`, component `main`, of the apt repo
`ubuntu-internal`: the tag is `1_3a1.18.0-6ubuntu14.4__jammy_2fmain_2famd64` (section 4.2).

```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.manifest.v1+json",
  "artifactType": "application/vnd.lajstrom.deb.v1",
  "config": {
    "mediaType": "application/vnd.oci.empty.v1+json",
    "digest": "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
    "size": 2
  },
  "layers": [
    {
      "mediaType": "application/vnd.lajstrom.deb.package.v1",
      "digest": "sha256:9f3…",
      "size": 1258496,
      "annotations": { "org.opencontainers.image.title": "nginx_1.18.0-6ubuntu14.4_amd64.deb" }
    },
    {
      "mediaType": "application/vnd.lajstrom.deb.metadata.v1+json",
      "digest": "sha256:c01…",
      "size": 1830,
      "annotations": { "org.opencontainers.image.title": "metadata.json" }
    }
  ],
  "annotations": {
    "lajstrom.schema": "1",
    "lajstrom.format": "apt",
    "lajstrom.repo": "ubuntu-internal",
    "lajstrom.name": "nginx",
    "lajstrom.version": "1:1.18.0-6ubuntu14.4",
    "lajstrom.variant": "jammy/main/amd64",
    "lajstrom.deb.arch": "amd64",
    "lajstrom.deb.suite": "jammy",
    "lajstrom.deb.component": "main",
    "org.opencontainers.image.created": "2026-11-06T10:00:00Z"
  }
}
```

Rules:

| Element | Rule |
| --- | --- |
| `mediaType` | always `application/vnd.oci.image.manifest.v1+json`. Image indexes are never used for a package version (they are mutable). |
| `artifactType` | `application/vnd.lajstrom.<type>.v1`. `<type>` is the profile type of the repo's format, the format's name but `deb` for apt: `raw`, `pypi`, `deb`, `maven` in the MVP; `npm` in M4 (ADR 0012); `rpm` in M6 (#64); `terraform` (#66, ADR 0023); `go` (#1497, ADR 0041); `nuget`, `cargo` later. It selects the plugin and filters referrers. Note: the apt *protocol* stores `deb` *packages*; the artifactType is `deb`, the annotation `lajstrom.format` is `apt` (the repo format). An npm package's OCI repository also holds the journal of its dist-tags, manifests of their own types (section 8). |
| `config` | always the OCI empty descriptor (`application/vnd.oci.empty.v1+json`, the 2-byte blob `{}`). No logic in config. |
| `layers` | one or more file layers (exactly one for `raw`, `npm`, `terraform` and `go`) plus at most one metadata layer (none for `terraform`). Order: file layers first, metadata layer last. Every layer carries `org.opencontainers.image.title` with the exact file name (no directories, except for `raw`, whose title is the original `/`-separated path, section 4.1). |
| `subject` | not set by Lajstrom. Referrers (signatures, SBOMs) set `subject` to our manifest. |
| `annotations` | the search keys listed in section 3. Anything large goes to the metadata layer. |

## 2. Media types

### File layers

`application/vnd.lajstrom.<type>.<role>.v1[.tar][+suffix]`, `<type>` that of the `artifactType`.
The role says what the file is; the suffix follows the OCI convention for the encoding of the
bytes.

| Format | Role media type | File |
| --- | --- | --- |
| raw | `application/vnd.lajstrom.raw.file.v1` | any file |
| pypi | `application/vnd.lajstrom.pypi.wheel.v1+zip` | `*.whl` |
| pypi | `application/vnd.lajstrom.pypi.sdist.v1.tar+gzip` | `*.tar.gz` sdist |
| pypi | `application/vnd.lajstrom.pypi.sdist.v1+zip` | `*.zip` sdist (legacy) |
| deb | `application/vnd.lajstrom.deb.package.v1` | `*.deb` (ar archive), exactly one per manifest of a binary package |
| deb | `application/vnd.lajstrom.deb.dsc.v1` | the `.dsc` of a source package (`lajstrom.deb.arch` `source`, #79), exactly one per manifest of a source package and its first layer, titled `<source>_<version without the epoch>.dsc` (`hello_2.10-3.dsc`), the name `dpkg-source` gives it; its bytes as uploaded, an OpenPGP clearsigned `.dsc` with its signature |
| deb | `application/vnd.lajstrom.deb.source.v1` | a file the `.dsc` names (`.orig.tar.*`, `.orig-<component>.tar.*`, their `.asc`, `.debian.tar.*`, `.diff.gz`, the `.tar.*` of a native package): one layer per file it names, after the `.dsc` in the order of its `Checksums-Sha256`, titled with the name it gives the file |
| maven | `application/vnd.lajstrom.maven.artifact.v1` | jar, war, aar, zip, … (layer annotations `lajstrom.maven.extension`, `lajstrom.maven.classifier`, the latter absent when the file has none); the file name is `<artifactId>-<version>[-<classifier>].<extension>`, the extension can have dots (`tar.gz`), and an `.asc` signature is an artifact too, with the extension of the signed file and `.asc` (`jar.asc`, `pom.asc`); the version of a SNAPSHOT build's file name is the build's, `lib-core-1.0-20261114.101112-3.jar` (§4.2) |
| maven | `application/vnd.lajstrom.maven.pom.v1+xml` | `*.pom` |
| rpm | `application/vnd.lajstrom.rpm.package.v1` | `*.rpm`, a binary or a source package of rpm v3 or v4 (a lead, a signature header, a header), exactly one per manifest, titled `<name>-<version>-<release>.<arch>.rpm` from the header's `NAME`, `VERSION`, `RELEASE` and the arch of `lajstrom.variant` (`hello-2.12-1.el9.x86_64.rpm`, `hello-2.12-1.el9.src.rpm`), the name `rpmbuild` gives it and dnf's `Packages/` serves it under: no epoch |
| npm | `application/vnd.lajstrom.npm.tarball.v1.tar+gzip` | the package tarball, exactly one per manifest, titled `<name without the scope>-<version>.tgz` (`widgets-1.2.0.tgz` for `@acme/widgets`), the file name npm serves it under; layer annotations `lajstrom.npm.integrity` (`sha512-<base64>`, npm's `dist.integrity`) and `lajstrom.npm.shasum` (sha1, lowercase hex, npm's `dist.shasum`), so that a version without its metadata layer still renders its `dist` |
| terraform | `application/vnd.lajstrom.terraform.module.v1.tar+gzip` | the module archive, a gzip-compressed tar, exactly one per manifest, titled `<name>-<system>-<version>.tar.gz` from the two parts of `lajstrom.name` and from `lajstrom.version` (`vpc-aws-1.2.0.tar.gz`), the file name the archive route serves it under (http-routing.md, terraform). Its entries are paths without a leading `/` or a `..` component, of regular files, directories and links whose target is such a path, a regular file among them |
| go | `application/vnd.lajstrom.go.module.v1+zip` | the module zip, exactly one per manifest, titled `<version>.zip` (`v1.2.0.zip`), the last element of its URL. It is a zip that the go command takes ([zip files](https://go.dev/ref/mod#zip-files)): every entry is below `<lajstrom.name>@<lajstrom.version>/`, a regular file or a directory, at least one of them a file, with a name that extracts on every system (no `..`, no backslash, no name that Windows keeps for itself), no two names that differ in case only; `go.mod` in lower case and at the root only; the zip and its files at most 500 MiB each, `LICENSE` at most 16 MiB, `go.mod` at most 1 MiB; at most 2^18 entries and names |

### Metadata layer

`application/vnd.lajstrom.<type>.metadata.v1+json`, file name `metadata.json`. One JSON object
whose content is defined per format:

| Format | Content of `metadata.json` |
| --- | --- |
| raw | `{"path": "<original path>", "contentType": "<as uploaded>", "size": n, "sha256": "<hex>"}` |
| pypi | the core metadata (PEP 566 JSON form) of the distribution: the fields with their keys in lowercase and `-` as `_` (`name`, `version`, `summary`, `requires_python`, `requires_dist`, `classifier`, …), the multiple-use fields as lists, the body as `description`; plus `filename`, `sha256`, `packagetype` (`bdist_wheel`/`sdist`) and `core_metadata`, the `METADATA` or `PKG-INFO` file as the distribution has it, which the simple index serves for PEP 658 for a wheel only (a build may change an sdist's `PKG-INFO`) |
| deb | a binary package: `{"control": {<control fields as strings>}, "md5sums": {<path>: <md5>}, "size": n, "sha256": "<hex>", "md5": "<hex>", "sha1": "<hex>", "filename": "…", "files": ["<path>", …]}`; `md5` and `sha1` of the whole file are optional (apt's `Packages` carries `MD5sum`, `SHA1` and `SHA256`; an upload through Lajstrom writes all three, a manifest pushed without the two still validates). `files` is optional too (#79): the path of every member of the package's `data.tar` that is not a directory (a regular file, a symbolic or hard link, a device), in the order of the archive, without the leading `./` or `/`, what the `Contents-<arch>` indexes list (http-routing.md, apt). An upload through Lajstrom writes it from the data member, which it reads as the file streams in (`data.tar`, `.gz`, `.xz`, `.zst`, `.bz2`, `.lzma`), and leaves out a path that is not UTF-8, has a control character, or has a `.` or `..` component; it writes no `files` when the member does not read within the bounds of the upload (at most 64 MiB and 100 times the member's size uncompressed, #243), or when the list would make the layer larger than its bound, and the upload goes on: a version without `files` is listed in `Contents-<arch>` by its `md5sums`. `Validate` checks the form of `files`, a list of such paths, relative, without an empty, `.` or `..` component, not its agreement with the data member, which it would have to read whole: like `md5` and `sha1`, it is the uploader's claim on a push. A source package (`lajstrom.deb.arch` `source`, #79): `{"control": {<the fields of the .dsc as strings>}, "size": n, "sha256": "<hex>", "md5": "<hex>", "sha1": "<hex>", "filename": "…"}`, `control` the `.dsc` as `control` is a control file, without its OpenPGP armor, `filename` the title of the `.dsc` layer and the size and the three checksums those of the `.dsc`, all required; the other files are described by the `.dsc` itself, its `Files` (md5), `Checksums-Sha1` and `Checksums-Sha256`, which `control` holds. `Validate` reads the `.dsc` (at most 1 MiB), checks its checksums and its fields against the metadata, field by field, and that it names exactly the other file layers, each with its size and, as `Checksums-Sha256`, the layer's sha256 digest; the md5 and sha1 it gives a file are its claim on a push, checked as the file streams in on an upload. At most 16 MiB |
| maven | `{"groupId", "artifactId", "version", "packaging", "files": [{"name", "extension", "classifier", "sha1", "md5", "sha256", "sha512", "size"}], "pom": {<parsed essentials: parent, dependencies>}}`; one entry per file layer, the POM included; the four checksums are of the whole file, computed at ingest, and are what the `.md5`, `.sha1`, `.sha256` and `.sha512` files serve (Gradle asks for `.sha512`). `version` is `lajstrom.version`, for a SNAPSHOT build the build's (`1.0-20261114.101112-3`), whose POM keeps the version it has in the project, its SNAPSHOT version (`1.0-SNAPSHOT`; §4.2). A file a proxy repo fetched is a version of that one file (§4.2): `packaging` is `""` and `pom` `{"dependencies": []}`, a POM's too |
| rpm | `{"name", "epoch", "version", "release", "arch", "summary", "description", "packager", "url", "license", "vendor", "group", "buildhost", "sourcerpm", "buildtime", "installedSize", "archiveSize", "headerStart", "headerEnd", "provides", "requires", "conflicts", "obsoletes", "recommends", "suggests", "supplements", "enhances", "files", "changelogs", "filename", "size", "sha256"}`: what the repodata of a version needs (http-routing.md, rpm), read from the header. `epoch` is the header's `EPOCH`, `0` without one; `version`, `release` and `arch` are those of the annotations (`arch` `src` or `nosrc` for a source package); the strings are the header's, the C locale's of an internationalised one, `""` for a tag the header lacks; `buildtime` is seconds since 1970; `installedSize` is `LONGSIZE` or `SIZE`, `archiveSize` the payload's uncompressed size (the signature header's `LONGARCHIVESIZE` or `PAYLOADSIZE`, else the header's `ARCHIVESIZE`), `0` when the package has none; `headerStart` and `headerEnd` are the offsets of the header in the file, primary's `rpm:header-range`. Each of the eight relations is a list, `[]` when empty, of `{"name", "flags", "epoch", "version", "release", "pre"}` in the order of the header: `flags` the header's sense flags as a number, `epoch`, `version` and `release` the parts of its version (`""` each when it has none), `pre` true for a requirement of the install scripts (the flags `PREREQ`, `SCRIPT_PRE` or `SCRIPT_POST`). `files` is `[{"path", "type"}]` in the order of the header, `type` `dir` for a directory, `ghost` for a `%ghost`, absent otherwise; `changelogs` is `[{"author", "date", "text"}]` in the order of the header, the newest first. `filename` is the file layer's title, `size` and `sha256` those of the file. `Validate` reads the header of the file layer and refuses a metadata layer that is not what the header says, field by field. At most 16 MiB (a header that makes more is `400`) |
| npm | `{"name", "version", "manifest": {<the version document>}, "readme", "filename", "size", "integrity", "shasum", "sha256", "hasShrinkwrap", "hasInstallScript"}`; `manifest` is the version object of the publish body (http-routing.md, npm) without `dist`, `readme` and every key that begins with `_` (`_id`, `_resolved`, `_from`, `_nodeVersion`, …): what the packument serves in `versions`, with the `dist`, `_id` and `deprecated` it renders; an `oras push` writes the tarball's `package.json` there. `readme` is the version document's, or the body's top-level one (yarn), absent for npm's placeholder `ERROR: No README data found!`. `size` and the checksums are of the tarball. `hasShrinkwrap`: the tarball has `npm-shrinkwrap.json` in its top directory (`package/`); `hasInstallScript`: its `package.json` has a `preinstall`, `install` or `postinstall` script, or the top directory has `binding.gyp` (npm runs `node-gyp rebuild`); both are read from the tarball, never from the body. `Validate` checks `name`, `version`, `filename`, `size` and the checksums against the annotations and the tarball layer, and the tarball's `package.json` for the name and version. At most 2 MiB (a publish above it is `413`) |
| go | `{"goMod": "<the go.mod>"}`: the text of the `go.mod` at the root of the zip, UTF-8, what `.mod` answers. For a zip without one, `module <lajstrom.name>` and a line feed, what the go command makes up for such a module. The module that the `go.mod` names may be another than `lajstrom.name`: a fork that is used through a `replace` directive keeps the path of the original. `Validate` reads the zip's `go.mod` and refuses a metadata layer with another |

The metadata layer is optional for `raw`, absent for `terraform` (a terraform manifest with one is
refused on ingest, `400`: the protocol needs nothing of a module but its versions and its
archive), and mandatory for every other format: a manifest of another format without one is
refused on ingest (`400`), and reindex does not index it (the
report lists it in `errors`). Reindex reads the layer without unpacking the package. When a
manifest lists it and the registry does not have its blob, or its bytes are not JSON, reindex
writes the row from the annotations alone, without the plugin's `Validate`: a degraded row
(`versions.degraded`), flagged, not dropped; ingest refuses such a manifest.

**The summary** of a manifest is one line of its metadata layer, which the package list and the
search of the management API show (#954; index-schema.md, `versions.summary`). Its field is pypi's
`summary`, deb's `control.Description` (a source package's `.dsc` has none), npm's
`manifest.description` and rpm's `summary`; the metadata layers of maven and raw have no such
field, and their manifests have no summary. It is the field's first line, up to the first line
feed, without the spaces, tabs and carriage returns around it, and at most its first 256
characters. A manifest has none when the field is absent, is not a string, or leaves nothing.

## 3. Annotations

All keys are prefixed `lajstrom.`. Values are strings. Keys marked **R** are required on every
manifest of a version, and reindex indexes no manifest without them: one without
`lajstrom.schema` (or that is no image manifest) is foreign, listed in the report's `foreign` and
skipped; one with `lajstrom.schema` that lacks another is listed in the report's `errors` and
skipped. The journal manifests of npm and pypi have a set of their own (section 8).

| Key | R | Value |
| --- | --- | --- |
| `lajstrom.schema` | R | `"1"`. Bump only with an ADR. |
| `lajstrom.format` | R | repo format: `raw`, `pypi`, `apt`, `maven`, … (the *protocol*, matches the first URL segment) |
| `lajstrom.repo` | R | repo name as created in the control plane, e.g. `ubuntu-internal` |
| `lajstrom.name` | R | package name in the format's own spelling (original case): `nginx`, `com.example:lib-core` (maven `groupId:artifactId`), raw: the full path; deb: the control file's `Package`, the `.dsc`'s `Source` for a source package; for pypi the PEP 503 normalized name, `requests` for `Requests`, so that every spelling of a project is one package (the original spelling is the `name` of the metadata layer; decided on #31); rpm: the header's `NAME`; terraform: `<name>/<system>`, the module's name as written and its target system (`vpc/aws`), each in the grammar of a module address (http-routing.md, terraform), which has no `/`; go: the module path, with its case (`github.com/Azure/go-autorest`, `example.com/lib/v2`) |
| `lajstrom.version` | R | version string exactly as the format spells it: `1:1.18.0-6ubuntu14.4`, `2.32.3`, `1.2.0`; maven: a release version, or a SNAPSHOT build's timestamped version, `1.0-20261114.101112-3`, never `1.0-SNAPSHOT` (§4.2); raw: the first 16 hex digits of the sha256 of its file, whose layer digest is sha256; rpm: `[<epoch>:]<version>-<release>` from the header's `EPOCH`, `VERSION` and `RELEASE`, the epoch written only when it is not `0` (`2.12-1.el9`, `1:2.12-1.el9`), so that what rpm compares as one version is one tag; terraform: a SemVer 2.0.0 version without build metadata and without a leading `v` (`1.2.0`, `2.0.0-rc.1`), the form in which Terraform asks for the version it picked; go: a canonical version of the module path, with its `v`: a release, a pre-release, a pseudo-version or one with `+incompatible` (`v1.2.0`, `v2.0.0-rc.1`, `v0.0.0-20260102030405-abcdef123456`, `v2.0.0+incompatible`), whose major version is the one the path ends with |
| `lajstrom.variant` | | platform discriminator, present when the format has one: deb `<suite>/<component>/<arch>`, the values of `lajstrom.deb.suite`, `.component` and `.arch` joined with `/` (`jammy/main/amd64`, `bookworm/main/all`, `jammy/main/source` for a source package); rpm the arch, as the repodata writes it: the header's `ARCH` (`x86_64`, `aarch64`, `noarch`) for a binary package, `src` for a source package (`nosrc` when it lacks a source or a patch, `NOSOURCE`, `NOPATCH`); pypi: the wheel's compressed tag set (`py3-none-any`, `cp311-cp311-manylinux_2_17_x86_64`), after its PEP 427 build tag and `-` when the file name has one (`1-py3-none-any`, section 4.2), or `sdist`; maven: on a file a proxy repo fetched only, its extension, and `:` and its classifier when it has one (`jar`, `jar:sources`, section 4.2). Absent for npm, raw, terraform, go. |
| `lajstrom.deb.arch`, `lajstrom.deb.suite`, `lajstrom.deb.component` | deb | upload metadata and the three parts of `lajstrom.variant`, kept as annotations (and in `versions.attrs`) so that the apt indexes group by them without parsing the variant; `arch` is the control file's `Architecture`, or `source` for a source package (#79), the architecture a `.changes` gives the source, which no binary package may have. Suite and component are properties of the upload, not separate repos: the same `.deb` in two suites is two manifests over the same blobs |
| `lajstrom.rpm.*` | rpm | none: the variant is the arch, and the parts of the version are in the metadata layer |
| `lajstrom.terraform.*` | terraform | none: the namespace is the repo, `lajstrom.repo`, and the name and the system are the two parts of `lajstrom.name` |
| `lajstrom.go.*` | go | none |
| `lajstrom.pypi.nonstandard` | pypi | `true` when the version is not a PEP 440 version: accepted and kept as written; pip 22 and later ignore such versions. The other `lajstrom.pypi.*` keys are the journal's, section 8 |
| `lajstrom.maven.groupId`, `lajstrom.maven.artifactId`, `lajstrom.maven.packaging` | maven | coordinates; the packaging is the POM's, absent on a file a proxy repo fetched (section 4.2) |
| `lajstrom.npm.*` | npm | on a version, none beyond the layer annotations of section 2; `lajstrom.name` is the name as npm writes it, `@acme/widgets` with its scope. The journal's keys are in section 8 |
| `lajstrom.raw.path` | raw | original path, case preserved, `/`-separated; the same as `lajstrom.name` and as the `org.opencontainers.image.title` of the file layer |
| `lajstrom.uploaded-by` | | the principal that performed the ingest, in its canonical form: `user:<uid>`, `token:<id>` (informational, not trusted for authz; a user's name is looked up by its uid, rbac.md §1) |
| `org.opencontainers.image.created` | R | RFC 3339 UTC time of ingest |
| `org.opencontainers.image.source`, `org.opencontainers.image.revision` | | passed through from the client if present (CI provenance) |

Clients that push with `oras` set the required annotations themselves
(`oras push --annotation lajstrom.format=apt …`). The frontends set them from the protocol.
The plugin's `Validate` checks that annotations and metadata layer agree with the bytes
(for example the control file inside the `.deb` says the same name, version and arch).

### 3.1 Proxied artifacts

An artifact that a proxy repo fetched from its upstream ([ADR 0013](../adr/0013-proxy-and-group-repos.md),
[proxy-and-group.md](proxy-and-group.md) §5) is an ordinary manifest of its format's profile,
built and validated as an upload of the same files would be, with two annotations more and
without `lajstrom.uploaded-by`. The one exception is maven's, whose proxy fetches a version file
by file: each file is a manifest of its own, with a variant (section 4.2).

| Key | Value |
| --- | --- |
| `lajstrom.origin.url` | the URL the file was asked for, before any redirect, without userinfo, query or fragment: `https://registry.npmjs.org/left-pad/-/left-pad-1.3.0.tgz`. For an artifact of several files, the URL of the first file layer |
| `lajstrom.origin.checksum` | the upstream's checksum that was verified before the ingest, `<algorithm>:<lowercase hex>`: `sha512:…`, `sha256:…`, `sha1:…`. Absent on a file fetched unchecked, a maven signature whose upstream publishes no checksum (section 4.2): nothing was verified |

`org.opencontainers.image.created` of such a manifest is the upstream's publish time of the
version when the upstream's document gives one (npm: the packument's `time`; #441), and the time
of the fetch otherwise: a version keeps its date when its proxy becomes a hosted repo
(proxy-and-group.md §2.6), and two fetches of the same bytes build the same manifest.

Only the fetcher writes them: a manifest that a client pushes or uploads with a key that starts
with `lajstrom.origin.` is rejected with `400` (section 5) on every manifest Lajstrom manages, a
version's manifest and a referrer (section 6), on a hosted repo and on a proxy one alike. An
`oci` repo's pass-through is not checked (section 7): Lajstrom stores its manifests, a referrer
among them, as they came, and never indexes them. Reindex reads the keys as it reads every
annotation, so a proxy repo is rebuilt from the registry like a hosted one, and the index keeps
them in `versions.attrs`.

## 4. Naming: OCI repository and tag

### 4.1 Repository path

The OCI repository for a package is

```
<prefix><format>/<repo>/<package path>
```

- `<prefix>` is the backend-registry prefix of the Lajstrom instance (e.g. `art/`), may be empty.
- `<format>` and `<repo>` are already OCI-safe (repo names are validated on creation:
  `^[a-z0-9]+(?:[-._][a-z0-9]+)*$`, max 64 chars, and none that section 4.3 reserves, nor
  `tags`).
- `<package path>` is produced by the plugin's `EscapeName`:

| Format | Package path |
| --- | --- |
| raw | each path component escaped with `EscapeComponent` (section 4.3), joined with `PackagePath`: `Docs/Readme.MD` → `docs/readme.md` (the original case is in `lajstrom.raw.path`). A component whose escaped form (section 4.3 step 2) is longer than 64 bytes is replaced by `h0_h` + the first 32 hex characters of `sha256(component)`, as in section 4.3 step 3 (`EscapeComponentMax`): registries limit the OCI repository name to 255 characters, and `reindex` reads `lajstrom.raw.path`, so nothing decodes the path. A path whose OCI repository name is still longer than the registry takes is refused with `400`: 255 bytes with the instance prefix on distribution and most registries, 256 on ECR (`provider.Capabilities.MaxNameLength`). A raw path is unique without regard to case, since the OCI repository name is lowercase: the first spelling wins, and a path whose package path is taken by another spelling is a `409`. |
| pypi | `EscapeComponent(lajstrom.name)`, the normalized name: `Requests` → `requests` |
| deb | `EscapeComponent(package)`: `libstdc++6` → `libstdc_2b_2b6`; a source package's `EscapeComponent(source)`, so that a source and a binary of one name share the OCI repository, as they share a directory of a Debian pool |
| rpm | `EscapeComponent(NAME)`: `libstdc++` → `libstdc_2b_2b`, `NetworkManager` → `networkmanager` (the case stays in `lajstrom.name`) |
| terraform | `PackagePath(EscapeComponent(name), EscapeComponent(system))` of the two parts of `lajstrom.name`: `vpc/aws` → `vpc/aws`, `My_Network/aws` → `my_5fnetwork/aws` (the case stays in `lajstrom.name`) |
| maven | `PackagePath(EscapeComponent(groupId lowercased), EscapeComponent(artifactId))`: `com.example:Lib-Core` → `com.example/lib-core` |
| npm | `EscapeComponent(name)`; a scoped name `@scope/name` is two components without the `@`, `PackagePath(EscapeComponent(scope), EscapeComponent(name))`: `lodash` → `lodash`, `@acme/widgets` → `acme/widgets`, `@types/node` → `types/node`, `JSONStream` → `jsonstream` (an old npmjs.org name; the case stays in `lajstrom.name`). An unscoped name has no `/`, so a path of one component is an unscoped package and one of two a scoped one |
| go | `PackagePath` of the elements of the module path, each `EscapeComponent(element)` and, when it has ASCII capitals, `_u` and the set of their places as a lowercase hexadecimal number, bit *i* for byte *i* (the first is bit 0): `github.com/acme/lib` → `github.com/acme/lib`, `github.com/Azure/go-autorest` → `github.com/azure_u1/go-autorest`, `github.com/BurntSushi/toml` → `github.com/burntsushi_u21/toml`. Module paths are case-sensitive, so two that differ in case are two packages. No other component has `_u`: `EscapeComponent` writes `_` only before two hexadecimal digits, or the `h` of a hash |

Examples: `art/apt/ubuntu-internal/nginx`, `art/pypi/internal/requests`,
`art/maven/releases/com.example/lib-core`, `art/raw/assets/docs/readme.md`,
`art/npm/internal/acme/widgets`.

Names that differ only in ASCII case have one package path, but for a go module path (above), unless a component is replaced by
its hash (section 4.3 step 3, or a long raw component), which is of the original spelling but
for a maven groupId, lower-cased first: a raw path, a maven artifactId, an npm name and a
terraform module name keep their case in `lajstrom.name` and in the hash; pypi and deb names
and terraform systems are lowercase already. The
first spelling published holds the package path, and a publish of another spelling is a `409`
naming the first, refused before its manifest is pushed (index-schema.md, Coordination; #244).

### 4.2 Tag

```
tag = Escape(version) [ "__" Escape(variant) ]
```

- Tags are **immutable and append-only**. A new architecture, a new suite or component of a
  `.deb`, or a new wheel is a new tag. A tag
  is never re-pointed. Ingest of a tag that exists with a different digest is a `409 Conflict`;
  with the same digest it is idempotent, answered with the route's success (`201` on `/v2`;
  http-routing.md §3 has each frontend's). A frontend upload of the same files under a tag
  that holds them is the idempotent repeat as well, whatever `org.opencontainers.image.created`
  the new build carries: two builds of one file differ in nothing but that, so the file layers
  decide, and the manifest in the registry stays the first. Through the OCI facade another
  manifest under the tag is always the `409`.
- Tags keep their case. A registry that folds it, storing a tag lower-cased and resolving tags
  without case (Gitea and Forgejo: `provider.Capabilities.TagsFoldCase`, set by the vendor
  table and by `capabilities.tagsFoldCase`), holds two tags that differ only in case as one.
  There a version whose tag has capitals is stored as on any registry, and reindex matches the
  listed tag to the annotations' tag without case, which it detects per tag. Two versions of a
  package whose tags differ only in case cannot both be stored: ingest claims the tag
  lower-cased, so two such publishes at once are one claim and the second is a `409` before
  anything is pushed, and a tag the registry resolves to a version whose tag differs only in
  case is a `409` that names that version and says that the registry folds the case of tags.
  Tags are not escaped per registry: a tag is the same on every registry.
- The separator between version and variant is `__` (two underscores). `Escape` never produces
  `__`, so the split is unambiguous.
- If the resulting tag is longer than 128 characters it is replaced by
  `_h` + first 40 hex characters of the `sha256` of the unhashed tag string
  (`Escape(version)[__Escape(variant)]`, injective in the pair because `Escape` is prefix-free and
  never produces `__`). `Escape` output never starts with `_h`, so hashed tags cannot collide
  with escaped ones. The index stores the tag; the
  truth is in annotations, so nothing needs to decode a hashed tag.

Examples:

| version | variant | tag |
| --- | --- | --- |
| `1:1.18.0-6ubuntu14.4` | `jammy/main/amd64` | `1_3a1.18.0-6ubuntu14.4__jammy_2fmain_2famd64` |
| `2.32.3` | `py3-none-any` | `2.32.3__py3-none-any` |
| `2.32.3` | `1-py3-none-any` (build tag `1`) | `2.32.3__1-py3-none-any` |
| `2.32.3` | `sdist` | `2.32.3__sdist` |
| `1.2.0` | | `1.2.0` |
| `1.0.0+build.7` | | `1.0.0_2bbuild.7` |
| `2.1~rc1` | `jammy/main/all` | `2.1_7erc1__jammy_2fmain_2fall` |
| `2.10-3` | `jammy/main/source` (deb source) | `2.10-3__jammy_2fmain_2fsource` |
| `2.12-1.el9` | `x86_64` (rpm) | `2.12-1.el9__x86_5f64` |
| `1:2.12-1.el9` | `src` (rpm) | `1_3a2.12-1.el9__src` |
| `1.0-20261114.101112-3` (a maven SNAPSHOT build) | | `1.0-20261114.101112-3` |
| `1.2.0` (a maven file a proxy fetched) | `jar:sources` | `1.2.0__jar_3asources` |
| `2.0.0-rc.1` (terraform) | | `2.0.0-rc.1` |
| `v2.0.0+incompatible` (go) | | `v2.0.0_2bincompatible` |
| `manylinux_2_17` (as a variant) | | `…__manylinux_5f2_5f17` |

The deb tag is `Escape(version)__Escape(suite/component/arch)`: the `/` of the variant becomes
`_2f`, and the same `.deb` in `jammy` and `jammy-updates` is two tags,
`1.0.0-1__jammy_2fmain_2famd64` and `1.0.0-1__jammy-updates_2fmain_2famd64`, over one file
layer with one file name. A deb tag longer than 128 characters is hashed like any other. A source
package's tag is `Escape(version)__Escape(suite/component/source)`, beside the tags of the binaries
of its name: one per suite and component of a source version, over the blobs of its files. Two
revisions of a source share their `.orig.tar.*`, a layer with one title and one digest in two
manifests, as a Debian pool holds one `.orig.tar.*` for both.

The pypi variant of a wheel is the file name's parts after the version: the build tag, when
there is one, and the tag set. `foo_bar-1.1.0-1-py3-none-any.whl` is `1.1.0__1-py3-none-any`,
beside `1.1.0__py3-none-any` of `foo_bar-1.1.0-py3-none-any.whl`: a build tag re-releases a fixed
wheel of a version, and pip prefers the higher build (PEP 427). A build tag starts with a digit
and no part of a wheel file name has a `-`, so the variant of a wheel with a build tag is never
that of a wheel without one. Before #726 the variant was the tag set alone, so a wheel with a
build tag uploaded then keeps the tag of its tag set: written in the newest form, read in all.
Validation takes both forms for such a file name, an upload of a file the index has in the
earlier form goes to its tag (the same bytes are the idempotent repeat, other bytes `409`), and
the wheel of the same version and tag set without a build tag is a `409` that names it.

The rpm tag is `Escape(version)__Escape(arch)`: one tag per architecture of a version, and the
source package beside them (`2.12-1.el9__src`). Two versions that differ only in the epoch are two
tags over two file layers with one title, since the file name has no epoch: a repo holds one
content per file name, so the upload route refuses the second with a `409` (http-routing.md, rpm).

The terraform tag is `Escape(version)`; a module has no variant, and a version has no build
metadata, so its tag is the version as written (`1.2.0`, `2.0.0-rc.1`).

The go tag is `Escape(version)`; a module has no variant. `v1.2.0` is the tag as written, and
`v2.0.0+incompatible` is `v2.0.0_2bincompatible`.

The maven tag is `Escape(version)`; maven has no variant, but on a file a proxy repo fetched
(below). A SNAPSHOT version is never a version
of the profile, nor a tag: `1.0-SNAPSHOT` names whatever was deployed last, and a tag is written
once. Each deploy of a SNAPSHOT version is a **build**, a version of its own, whose version is
the timestamped version that Maven 3 and Gradle name its files with (unique snapshot versions),
`<base>-<timestamp>-<buildNumber>`: `1.0-20261114.101112-3` is the third build of `1.0-SNAPSHOT`,
deployed at 2026-11-14T10:11:12Z, and its tag is `1.0-20261114.101112-3`. Two deploys of one
SNAPSHOT version are two builds under two tags; a client reaches the latest through the
`maven-metadata.xml` of the SNAPSHOT version, which Lajstrom renders from the index
(http-routing.md, maven). What else a build has is read from its version, never stored apart, so
that reindex rebuilds a build from its annotations as it rebuilds a release: its SNAPSHOT version
is the base and `-SNAPSHOT`, its timestamp the UTC time `yyyyMMdd.HHmmss`, its build number the
decimal after it. A version is a build when it ends in `<8 digits>.<6 digits>-<digits>` at its
start or after a `-`, the rule by which Maven tells one; then the base, before that `-`, must be
a version that is not itself a build and does not end in `SNAPSHOT`, the timestamp a real date
and time, and the build number from 1 to 999999999 without a leading zero, or the version is
refused (a timestamp without a base among them). A version that ends in `SNAPSHOT`, in any case,
is refused, and so is the non-unique file name of a SNAPSHOT version
(`lib-core-1.0-SNAPSHOT.jar`, Maven 2's `uniqueVersion=false`). Which of the two kinds a repo
takes is its policy (§5).

A file that a maven proxy repo fetched (proxy-and-group.md §5, http-routing.md, maven, **Proxy**)
is a version of that one file, with a variant: the file's extension, followed by `:` and its
classifier when it has one, in the order of Maven's coordinates `g:a:extension:classifier:v`.
`lib-core-1.2.0.jar` is `1.2.0__jar`, `lib-core-1.2.0-sources.jar` `1.2.0__jar_3asources`,
`lib-core-1.2.0.pom` `1.2.0__pom`, `lib-core-1.2.0.jar.asc` `1.2.0__jar.asc`, and a build's file
has the build's version (`1.0-20261114.101112-3__jar`). A Maven 2 repository lists no files of a
version, so a proxy fetches the files clients ask for, one at a time, and a tag is written once:
a version fetched whole would never take the classifier files asked after it. No extension has a
`:` and no classifier has one, so the variant names one file of the version. Such a manifest
has one file layer, the file, no `lajstrom.maven.packaging`, and the origin annotations of
section 3.1. Its bytes are the upstream's, checked against the upstream's sha1 (a signature,
`.asc`, that the upstream publishes without one is not checked, and has no
`lajstrom.origin.checksum`) and not read: a
POM's neither, which an upstream may publish in a form a deploy would refuse (`${revision}` left
in it). A maven manifest with a variant and without `lajstrom.origin.url` is refused, so only the
fetcher writes one; a hosted repo keeps a version as one manifest without a variant.

The npm tag is `Escape(version)` (`1.2.0`, `2.0.0-rc.1`); npm has no variant. The tags `_j…`
of an npm or a pypi package's OCI repository are its journal (section 8): every `_` that
`Escape` writes is followed by two hex digits and a hashed tag begins with `_h`, so no version
has such a tag, with a variant or without.

### 4.3 `Escape` and `EscapeComponent`

`Escape(s string) string`, for tags. Operates on the UTF-8 bytes of `s`:

1. bytes `A–Z a–z 0–9 . -` are copied;
2. every other byte, including `_`, becomes `_` followed by two lowercase hex digits
   (`_` → `_5f`, `:` → `_3a`, `+` → `_2b`, `~` → `_7e`, `/` → `_2f`, space → `_20`);
3. if the first output character is `.` or `-` (not allowed as the first character of an OCI tag)
   it is encoded as `_2e` / `_2d` as well.

The output matches `^[A-Za-z0-9_][A-Za-z0-9._-]*$` and the encoding is prefix-free (every `_` is
followed by exactly two hex digits), so `Unescape` is unambiguous. Note the deliberate deviation
from the 2026-11-05 draft, which encoded `_` as `__`: that made the version/variant separator
ambiguous (`a_` + `_b` vs `a` + `__b`). See ADR 0005.

`EscapeComponent(s string) string`, for repository path components
([ADR 0017](../adr/0017-the-grammar-of-oci-names.md)):

1. lower-case ASCII letters (the original spelling is kept in `lajstrom.name` / `lajstrom.raw.path`);
2. apply `Escape`;
3. if the result does not match the path-component grammar of the distribution specification
   1.1, `^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*$` (for example because it starts with `_` or
   contains `.-`), replace it with `h0_h` + first 32 hex characters of `sha256(s)`, and stop.
   `Escape` writes `_` only before two hex digits and `h` is none, so a hashed component cannot
   collide with an escaped one;
4. write each `-` of a run of two or more as `_2d`: `a--b` → `a_2d_2db`;
5. if the result ends in `blobs`, `.uploads` or `.sync`, or is `index.json`, `oci-layout`,
   `manifests` or `referrers`, write its last byte as `_` and two lowercase hex digits:
   `blobs` → `blob_73`, `my.uploads` → `my.upload_73`, `x.sync` → `x.syn_63`,
   `index.json` → `index.jso_6e`, `manifests` → `manifest_73`, `referrers` → `referrer_73`.

`PackagePath(components ...string) string` joins escaped components into a package path with
`/`, and writes the last byte of a component `tags` that a component starting with `list`
follows as `_73`: `x/tags/list` → `x/tag_73/list`, `x/tags/listing.txt` →
`x/tag_73/listing.txt` (the amendment of ADR 0017 for Harbor's routes; revisited when Harbor
fixes them). The first component follows the repo name, which `PackagePath` does not see: repo
names that step 5 reserves, and `tags`, are refused at creation.

The output matches the grammar of ADR 0017, `^[a-z0-9]+(?:[._-][a-z0-9]+)*$` (the distribution
specification's 1.0 grammar, which Gitea and Forgejo check), and is no word of step 5, which
Zot's storage and Harbor's routes keep for themselves; a package path has no `tags` before a
`list…`. Steps 4 and 5 and `PackagePath` write `_` and two hex digits for a byte that `Escape`
copies, a form `Escape` never writes, so the encoding stays injective but for case; the
component of a name that keeps to the grammar is that name, unless step 5 reserves it or it is a
`tags` before a `list…`. Package names of the MVP formats are
ASCII-restricted by their own specs, so step 3 is a safety net, not a normal path; a raw path
meets it with a leading `.` or `_` (`.gitignore`, `_config.yml`).

**Written in the newest form, read in all.** Before ADR 0017, step 3 wrote `h0__` and steps 4
and 5 did not exist; before its amendment, step 5 had no `manifests` and `referrers` and
`PackagePath` no `tags`. A package keeps the OCI repository it was first written to: a writer
looks the package up in the index at its package path and at each earlier form of it
(`EarlierPackagePaths`, `index.PackageAt`), and writes to the `name_oci` it finds; the newest
form is for a package the index does not have. Reindex, and validation on ingest (section 5),
take any form as the package path of the annotations; a push to an earlier form is for a package
the index has there only, and a push to the newest form of a package the index has at an earlier
one is a `409`. A package that is at two forms all the same keeps one `name_oci`; reindex indexes
the versions at the other form with the OCI repository where it found them (`versions.oci_repo`)
and reports the split (index-schema.md, Invariants and rules). `PackagePathForms` lists every
form of a package path in any form, the newest first: it writes the marks of ADR 0017 and its
amendment into an earlier form and adds the earlier forms of the result, a path for a path, as
`EarlierPackagePaths` does, and decodes no name. `index.PackageOf` looks the package of an OCI
repository up at each, for the readers that start from a path: the `/v2` tag list and delete,
and reindex.

`Unescape`, `UnescapeComponent` (which decodes a component of any form to the same lower-cased
name, and refuses a hashed one) and `UnescapePackagePath` (the same for a package path, with the
mark of `tags`) are provided for tooling and tests; **no server code
path depends on decoding a tag or a path**. Reindex reads `lajstrom.*` annotations.

## 5. Validation on ingest

The ingest pipeline rejects a manifest with `400` (facade: `MANIFEST_INVALID`) when:

- `artifactType` is not `application/vnd.lajstrom.<type>.v1` of the target repo's format
  (section 1; repos of type `oci` accept anything and index nothing);
- `config` is not the empty descriptor;
- a required annotation is missing, or `lajstrom.format` / `lajstrom.repo` do not match the URL
  the manifest was pushed to;
- an annotation key starts with `lajstrom.origin.` and the proxy fetcher did not write the
  manifest (section 3.1): a version's manifest or a referrer (section 6), on a hosted or a proxy
  repo; an `oci` repo's manifests are not checked;
- the repository path computed from the annotations (section 4.1) differs from the path pushed
  to in every form of section 4.3, or the path pushed to is an earlier form and the index has no
  package there;
- the tag computed from the annotations (section 4.2) differs from the tag pushed to;
- a layer media type is not one of the format's roles, or a layer has no
  `org.opencontainers.image.title` (or a title with a directory, except for `raw`);
- a layer descriptor is malformed: the digest is not `<algorithm>:<encoded>` of a known
  algorithm, or the size is negative;
- the plugin's `Validate` finds the bytes and the annotations disagree (deb control vs
  annotations, a `.dsc` vs annotations, metadata layer and file layers, rpm header vs annotations
  and metadata layer, a terraform archive that is no gzip-compressed tar of the paths of section
  2 or not titled after the annotations, a go zip that the go command would refuse as the version
  of the annotations, wheel file name vs version/variant in either form of
  section 4.2, POM coordinates vs path, where the POM of a maven SNAPSHOT build has the build's
  SNAPSHOT version or the build's own; a maven variant vs the one file layer's name, or without
  the origin annotations, section 4.2);
- the plugin's `Admit` refuses a version its repo's policy does not take: a maven SNAPSHOT build
  in a repo whose `policy.maven.versionPolicy` is `release` (or absent), a release in one where it
  is `snapshot` ([api.md](../api.md#policy)). On every publish, the commit of a frontend's upload
  and a manifest of `/v2` alike, and never on reindex, which keeps what the registry has whatever
  the policy says now;
- a layer referenced by the manifest has not been uploaded; on `/v2` the facade checks blob
  existence in the backend first and answers `400 MANIFEST_BLOB_UNKNOWN` naming the digest; on an
  encrypted repo, a layer that was not uploaded there encrypted (section 11);
- a layer's media type ends in `+encrypted`, or a layer has an annotation that starts with
  `org.opencontainers.image.enc.`: on every managed repo, encrypted or not (section 11); on an
  encrypted repo also a manifest whose change of section 11 could not be undone exactly (a
  layer `digest` written with an escape, a descriptor member twice, `annotations` `null`);
- pushed on `/v2`, `org.opencontainers.image.created` is more than `server.maxCreatedAhead`
  (5 minutes) after the server's clock or more than `server.maxCreatedBehind` (an hour) before
  it, and the repo does not have the manifest already (the facade checks it first). It is a
  version's publish time, which retention reads; the frontends write the server's.

`409 Conflict` (facade: `TAG_INVALID` with a message) when the tag exists with another digest
(on a registry that folds the case of tags, a tag that differs only in case is that tag:
section 4.2), when the index has the package at an earlier form of its path (section 4.3), or when the
package path is another spelling's, or is being published under another spelling
(section 4.1). They are found under the claims, before the registry write.
Sizes: a file, and a blob of `/v2`, is bounded by the smaller of the repo's bound and the
registry's `capabilities.maxBlobSize` (the configuration's, or the vendor table's: GHCR's
10 GB a layer). The repo's bound is the `maxFileSize` of its policy in the control plane, on
every repo, an `oci` one included; when the policy sets none, the default of its format (#246,
from the package size survey of #439): npm 512 MiB, pypi and maven 4 GiB, apt and raw 8 GiB,
`oci` 16 GiB, and 8 GiB for a format this list does not name. A policy's `maxFileSize` overrides
the default, higher or lower: an `oci` repo of ML models needs 64 to 256 GiB, a mirror of Ollama
models terabytes.

## 6. Referrers

Signatures and attestations attach with `subject` = our manifest and are passed through to the
backend unchanged, by the referrer path of ingest (`PutReferrer`), which indexes nothing but
the attachments of section 6.1; so is a manifest under cosign's legacy tag `sha256-<hex>.sig`,
`.att` or `.sbom`. Lajstrom lists referrers with the referrers API when the provider has it, and
with the `sha256-<digest>` tag schema otherwise (`Capabilities.Referrers`). With the registry's
`referrers.alwaysTag` (`Capabilities.ReferrersAlwaysTag`), a referrer push also writes the
subject's `sha256-<digest>` index where the registry has the API, as insurance against a garbage
collector that deletes referrers no tag names, and the listing merges both, each digest once,
the API's first; a delete removes the referrer from both. Lajstrom never
rewrites a referrer. `profile.ReferrerKind` tells a referrer's kind from its manifest alone, one
of the kinds of section 6.1, for the `kind` of its audit row: from its predicate type, cosign's
legacy tag, or the media types it knows, cosign (`application/vnd.dev.cosign.*`), notation
(`application/vnd.cncf.notary.signature`), SPDX, CycloneDX, the sigstore bundle, in-toto/DSSE.
On an encrypted repo a referrer's layers are encrypted and its `subject` names the stored digest
of its subject (section 11), and Lajstrom's own keys referrers (section 11.1) are among the
referrers the registry lists.

### 6.1 Attachments (#89)

A referrer of a version's manifest on a managed repo carries the version's **attachments**: its
signatures, SBOMs, scan reports, provenance and other attestations, made and signed by whoever
produced them (the lead's decisions on #89: no scanner in the server, results live in the
registry as referrers, every distinct result is kept). Lajstrom stores them as they came, lists
them per version ([index-schema.md](index-schema.md#attachments-89)), and labels each with
whether a key the operator trusts signed it (section 6.3). It never signs one on a producer's
behalf, never rewrites one, and never refuses a push for its label. An `oci` repo's referrers
are not attachments: such a repo has no versions. Neither is a referrer of a referrer.

An attachment is one layer of a referrer manifest. A sigstore bundle (cosign v3) has one layer;
cosign's legacy manifests under `sha256-<hex>.sig` and `.att` hold one layer per signature or
attestation, and cosign moves the tag to a manifest with one layer more for each new one; an
SBOM pushed with `oras attach` is a layer of its own. A manifest without layers is one
attachment. `profile.Attachments` lists the attachments of a referrer manifest. Each has a
kind:

| Kind | Recognised by |
| --- | --- |
| `signature` | the predicate type `https://sigstore.dev/cosign/sign/v1` (cosign v3 signs with a bundle); the layer media type `application/vnd.dev.cosign.simplesigning.v1+json` (cosign's legacy `.sig`), the artifact type `application/vnd.dev.cosign.artifact.sig.v1+json`; notation's `application/vnd.cncf.notary.signature` |
| `sbom` | the predicate types `https://spdx.dev/Document` and `https://cyclonedx.org/bom`, and those that begin with them and a `/` (`https://cyclonedx.org/bom/v1.6`); unsigned: a layer of SPDX (`application/spdx+json`, `text/spdx`) or CycloneDX (`application/vnd.cyclonedx`, `application/vnd.cyclonedx+json`), cosign's legacy `.sbom` |
| `scan` | the predicate type `https://cosign.sigstore.dev/attestation/vuln/v1` (trivy `--format cosign-vuln`); a CycloneDX statement whose predicate has a non-empty `vulnerabilities` (a combined document, accepted and classified as a scan) |
| `provenance` | the predicate types that begin with `https://slsa.dev/provenance/` |
| `attestation` | any other DSSE envelope or sigstore bundle, with its predicate type: OpenVEX, a custom predicate, the verdicts of ADR 0008 (`https://lajstrom.dev/verdict/v1`, section 6.4) |
| `other` | anything else |

The predicate type is the signed statement's where Lajstrom reads one (section 6.3), else
cosign's annotation: `dev.sigstore.bundle.predicateType` on the manifest (v3), `predicateType`
on the layer (legacy). A CycloneDX document with vulnerabilities is a scan only where its
statement is read; `profile.ReferrerKind`, which has the manifest alone, calls it an SBOM.

### 6.2 Attachment annotations

A producer may set these on a referrer manifest, so that a listing filters without reading a
blob. All are optional and unsigned: Lajstrom copies them into the index as they are.

| Key | Value |
| --- | --- |
| `lajstrom.attachment.tool` | the producer: `trivy`, `syft`, `grype` |
| `lajstrom.attachment.toolVersion` | its version: `0.60.0` |
| `lajstrom.attachment.database` | the snapshot of the vulnerability database a scan used; absent on an SBOM |
| `lajstrom.attachment.input` | the digest of the SBOM a scan was computed from, `<algorithm>:<hex>`: its referrer manifest's, or its layer's, the blob the scanner read; either keeps the SBOM from a delete (index-schema.md, Attachments) |

They mirror the identity of a result (#89, decision 3): a scan is (tool, tool version,
database, artifact, input), an SBOM (tool, tool version, artifact), the artifact being the
subject. Another key that begins with `lajstrom.attachment.` is kept with the other
annotations and has no meaning. An `input` that is not a digest is not indexed as one (the row
keeps it in `annotations` only). `oras attach --annotation` sets them; `cosign attest` (v3.1)
sets no manifest annotation, so an attestation made with it has none of them.

When the annotations leave the tool, its version or the database out, the index takes them
from the statement's predicate, which is what the producer signed (decided by the maintainer on
2026-11-14, #89 option B); an annotation that is set wins, and `input` comes from the annotation
only:

| Predicate type | tool, toolVersion | database |
| --- | --- | --- |
| `https://cosign.sigstore.dev/attestation/vuln/v1` (trivy `--format cosign-vuln`) | the name of the purl in `scanner.uri` (`pkg:github/aquasecurity/trivy@0.60.0` is `trivy`), else `scanner.uri`; `scanner.version` | `scanner.db.version`, else `scanner.db.uri` |
| CycloneDX | the first of `metadata.tools.components` (CycloneDX 1.5 and later), else of the list `metadata.tools`: its `name` and `version` | none |
| SPDX | the first `Tool: <name>-<version>` of `creationInfo.creators`, split at its last `-` | none |

A statement that does not parse, or a predicate without these fields, leaves them empty. The
predicate is read as the statement has it, signed or not: like an annotation, a value is the
producer's word, and the label says whether a trusted key or identity signed it.

### 6.3 Verification

The operator's trust ([configuration.md](../configuration.md), `attachments`) names public keys
(`attachments.trust`) and keyless identities (`attachments.keyless`), each trusted for every
predicate type or for those it lists; a signature counts as the predicate type
`https://sigstore.dev/cosign/sign/v1`. Each attachment gets one label:

| Verification | Meaning |
| --- | --- |
| `verified` | a trusted key or a trusted keyless identity, trusted for its predicate type, signed it, and what it signed names the version's manifest |
| `untrusted` | it carries a signature that no trusted key verifies, or a keyless signature that does not verify against the trusted root or whose identity is not trusted for its predicate type |
| `unsigned` | it carries no signature: a raw SBOM, an envelope without signatures, an `other` |
| `invalid` | its envelope does not parse, or its payload is not an in-toto statement, or a trusted key signed a statement or a payload that names another manifest |
| `unsupported` | signed in a way Lajstrom does not verify: a keyless signature while `attachments.keyless` is not configured, cosign's legacy keyless signature (a `.sig` or `.att` layer with a certificate annotation), notation, a bundle with a message signature instead of a DSSE envelope, a layer larger than `attachments.maxBlobSize` |

What is checked:

- **DSSE**: a sigstore bundle's `dsseEnvelope` (media types
  `application/vnd.dev.sigstore.bundle.v0.3+json` and `application/vnd.dev.sigstore.bundle+json;version=0.1`,
  `0.2`, `0.3`), and the layer of a legacy `.att` (`application/vnd.dsse.envelope.v1+json`). A
  signature over the envelope's pre-authentication encoding of `payloadType` and `payload`
  (DSSE v1), the payload type `application/vnd.in-toto+json`, and a statement whose `subject`
  has a `sha256` digest equal to the version's manifest digest. Without the last check a signed
  attestation of another artifact would verify on this one.
- **cosign's simple signing** (a legacy `.sig` layer): the signature, base64 in the layer's
  annotation `dev.cosignproject.cosign/signature`, over the layer's bytes, whose
  `critical.image.docker-manifest-digest` is the version's manifest digest.
- **Keys**: PEM `PUBLIC KEY` (PKIX): ECDSA P-256, P-384 and P-521, over SHA-256, SHA-384 and
  SHA-512 of the signed bytes (cosign's `cosign.pub` is P-256); Ed25519; RSA with PKCS #1 v1.5
  and SHA-256. A KMS key that `cosign attest --key awskms://…` uses verifies with its public
  key.
- **Keyless** (#89 option A, decided by the maintainer on 2026-11-14): a sigstore bundle whose
  verification material is a certificate (`cosign attest` without `--key`), verified with
  `sigstore-go` against the operator's **trusted root**, a `trusted_root.json` file
  (`attachments.keyless.trustedRoot`). It is verified when:
  - the certificate chains to a certificate authority of the trusted root and was valid when
    the signature was made;
  - the bundle's transparency log entry verifies against a log of the trusted root (its
    inclusion proof and checkpoint, or its signed entry timestamp), and so do its RFC 3161
    timestamps when it has them; the time of the signature is the log's or a timestamp
    authority's, at least one (`sigstore-go`'s observer timestamps);
  - the certificate carries `attachments.keyless.signedCertificateTimestamps` signed
    certificate timestamps (1 by default; 0 for a Fulcio without a CT log) of a CT log of the
    trusted root;
  - the certificate's key signed the DSSE envelope;
  - its identity matches a trusted identity: the OIDC issuer of the certificate (its Fulcio
    extension `1.3.6.1.4.1.57264.1.8`, or the deprecated `.1.1`) equals the identity's
    `issuer`, and its subject alternative name (a URI or an email address) equals its
    `subject` or matches its `subjectRegex` (Go regular expression syntax, anchored by the
    operator);
  - that identity is trusted for the statement's predicate type;
  - and the statement names the version's manifest, as for a key.

  `signedBy` is the identity's `name`. A bundle that does not verify against the trusted root
  is `untrusted`, with sigstore-go's reason; a valid one whose identity is not trusted is
  `untrusted`, naming the certificate's issuer and subject. A key in `attachments.trust` that
  verifies the envelope makes it verified too, whatever the certificate. cosign's legacy
  keyless signatures (the certificate and the signed entry timestamp in layer annotations of a
  `.sig` or `.att`) stay `unsupported`: sigstore-go reads bundles, not that layout.
- **No network at verification.** Nothing is fetched to label an attachment: the bundle carries
  its log entry and its proofs, and the trusted root is a file read at start. No transparency
  log is asked online, for no bundle form needs it: a bundle v0.1 carries a signed entry
  timestamp, later ones an inclusion proof. The trusted root changes only when the operator
  replaces the file: `lajstrom admin trusted-root fetch` fetches the public-good one through
  TUF (sigstore-go's embedded TUF root), the one command that touches the network, and writes
  it to a file; a private Sigstore's root is its operator's file.
- **Not checked for a key**: a transparency log or a timestamp. A key signature needs no Rekor
  entry (`cosign attest --tlog-upload=false`), and one it has is not looked at.

The server's policy key ([policy.md](policy.md) §5, #101) is trusted beside `attachments.trust`,
for the predicate type `https://lajstrom.dev/verdict/v1` only, with the name `lajstrom`: a verdict the
server signed is `verified` with `signedBy` `lajstrom`.

The label is decided when the attachment is indexed, by ingest and by reindex, against the
trust of the replica that indexes it, and a change of the trust (a key, an identity, the trusted
root, the number of signed certificate timestamps) reaches each attachment at the next reindex
of its repo (index-schema.md). The layers are read through the provider, at most
`attachments.maxBlobSize` of each.

A label refuses no push. A repo that requires attachments ([policy.md](policy.md) §11, #1287)
reads it: such a repo serves a version only once the version's manifest has an attachment
`verified`, of each predicate type the repo names, whose `signedBy` is a name the repo names.

### 6.4 Verdicts (#101)

A verdict ([policy.md](policy.md) §2, ADR 0008) is an in-toto statement whose `subject` is the
artifact's manifest (its `sha256` digest), whose `predicateType` is
`https://lajstrom.dev/verdict/v1` (ADR 0008, Amendment K), and whose predicate is:

```json
{
  "verdict": "deny",
  "reason": "CVE-2026-1234: remote code execution",
  "source": "lajstrom:manual",
  "scope": "pypi/proxy-pypi",
  "validUntil": "2027-01-01T00:00:00Z"
}
```

`verdict` is `allow`, `deny` or `quarantine`; `reason` a string; `source` a string, `lajstrom:`
followed by `manual` or `quarantine` for the verdicts the server makes; `scope` a repo mask of
rbac.md §3, `""` or absent for the repo that holds the referrer; `validUntil` RFC 3339, absent for
none. Other keys are kept and have no meaning. A predicate whose `verdict` is none of the three,
or whose `scope` or `validUntil` does not parse, makes no verdict: the attachment is indexed as it
is, and the `verdicts` table has no row of it.

The verdicts the server makes, by the policy key, have the form `cosign attest --key
--tlog-upload=false` gives (cosign v3): a referrer manifest of artifact type
`application/vnd.dev.sigstore.bundle.v0.3+json` with the empty config, one layer of that media
type, a sigstore bundle v0.3 whose `dsseEnvelope` signs the statement (DSSE, payload type
`application/vnd.in-toto+json`, one ECDSA P-256 signature over SHA-256 of the pre-authentication
encoding) of the statement (`_type` `https://in-toto.io/Statement/v0.1`, as cosign writes it), and
whose `verificationMaterial` names the public key by `publicKey.hint`, the base64 of the SHA-256 of
its PKIX DER, with no transparency log entry; the layer titled `sha256-<hex>.sigstore.json`; and
the annotations
`dev.sigstore.bundle.content: dsse-envelope`, `dev.sigstore.bundle.predicateType:
https://lajstrom.dev/verdict/v1` and `org.opencontainers.image.created`. `cosign verify-attestation --key
<the policy key> --type https://lajstrom.dev/verdict/v1 --insecure-ignore-tlog=true` verifies it.
The server writes each verdict it signs also as one layer more of cosign's legacy attestation of
the subject, the manifest under `sha256-<hex>.att` that `cosign attest --new-bundle-format=false`
writes (a config whose `rootfs.diff_ids` are the layers, each layer a DSSE envelope of media type
`application/vnd.dsse.envelope.v1+json` with the annotations `predicateType` and
`dev.cosignproject.cosign/signature: ""`), written again with the tag moved as cosign moves it:
the Sigstore policy controller reads a key's attestations in that form only. A producer may sign
a verdict in any form of section 6.3.

## 7. Repos of type `oci` (passthrough)

Anything pushed to `/v2/oci/<repo>/…` is passed to the backend as-is (http-routing.md §2). No
annotations are required, and nothing is indexed but the repository, in `oci_repos`; its tags and
digests are the backend's. Recognising known conventions (Helm, OpenTofu, Flux, Timoni, CUE, Wasm,
ModelPack, Docker images) by artifactType or config media type is for the UI, after the MVP.

## 8. The journal: npm's dist-tags and deprecations, pypi's yanks (ADR 0012)

What changes on a package after its versions are published is an append-only journal in the
package's OCI repository: one manifest per change, never rewritten, its tag never re-pointed.
npm journals a package's dist-tags and the deprecation of its versions; pypi journals the yank
of its versions (PEP 592; ADR 0012, Amendment). No other format has a journal. The index holds
the current state (index-schema.md, the journal), and reindex replays the journal. The 7th
change of `@acme/widgets` in the repo `internal`, under the tag `_j00000007` of
`art/npm/internal/acme/widgets`:

```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.manifest.v1+json",
  "artifactType": "application/vnd.lajstrom.npm.dist-tags.v1",
  "config": {
    "mediaType": "application/vnd.oci.empty.v1+json",
    "digest": "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
    "size": 2
  },
  "layers": [
    {
      "mediaType": "application/vnd.oci.empty.v1+json",
      "digest": "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
      "size": 2
    }
  ],
  "annotations": {
    "lajstrom.schema": "1",
    "lajstrom.format": "npm",
    "lajstrom.repo": "internal",
    "lajstrom.name": "@acme/widgets",
    "lajstrom.npm.seq": "7",
    "lajstrom.npm.op": "add",
    "lajstrom.npm.tag": "beta",
    "lajstrom.npm.version": "1.3.0-beta.2",
    "lajstrom.uploaded-by": "user:019a6b1e-5c3d-7f00-8a11-2b3c4d5e6f70",
    "org.opencontainers.image.created": "2026-11-10T10:00:00Z"
  }
}
```

A yank of `requests` 2.32.0 in the repo `internal`, its package's 3rd entry, under the tag
`_j00000003` of `art/pypi/internal/requests`, has the same config and layer and these
annotations:

```json
{
  "lajstrom.schema": "1",
  "lajstrom.format": "pypi",
  "lajstrom.repo": "internal",
  "lajstrom.name": "requests",
  "lajstrom.pypi.seq": "3",
  "lajstrom.pypi.op": "yank",
  "lajstrom.pypi.version": "2.32.0",
  "lajstrom.pypi.reason": "breaks proxies with HTTPS_PROXY set",
  "lajstrom.uploaded-by": "user:019a6b1e-5c3d-7f00-8a11-2b3c4d5e6f70",
  "org.opencontainers.image.created": "2026-11-14T10:00:00Z"
}
```

The artifact type decides the entry's `lajstrom.format`, and so its keys: `lajstrom.<format>.`
and a name (`lajstrom.npm.seq`, `lajstrom.pypi.seq`).

| artifactType | `lajstrom.format` | op (`lajstrom.<format>.op`) | Keys of the op | Meaning |
| --- | --- | --- | --- | --- |
| `application/vnd.lajstrom.npm.dist-tags.v1` | `npm` | `add` | `lajstrom.npm.tag`, `lajstrom.npm.version` | the dist-tag names the version from now on |
| `application/vnd.lajstrom.npm.dist-tags.v1` | `npm` | `rm` | `lajstrom.npm.tag` | the dist-tag is removed |
| `application/vnd.lajstrom.npm.deprecation.v1` | `npm` | `deprecate` | `lajstrom.npm.version`, `lajstrom.npm.message` | the version is deprecated with the message |
| `application/vnd.lajstrom.npm.deprecation.v1` | `npm` | `undeprecate` | `lajstrom.npm.version` | the version's deprecation is cleared |
| `application/vnd.lajstrom.pypi.yank.v1` | `pypi` | `yank` | `lajstrom.pypi.version`, and `lajstrom.pypi.reason` when there is one | every file of the version is yanked (PEP 592), with the reason or without one; a yank of a yanked version sets its reason anew |
| `application/vnd.lajstrom.pypi.yank.v1` | `pypi` | `unyank` | `lajstrom.pypi.version` | the version's yank is cleared |

| Element | Rule |
| --- | --- |
| `config`, `layers` | the empty descriptor, and one layer that is the empty descriptor again (image-spec 1.1's form of an artifact without blobs): the change is in the annotations |
| annotations | required: `lajstrom.schema`, `lajstrom.format` (the artifact type's), `lajstrom.repo`, `lajstrom.name`, `lajstrom.<format>.seq`, `lajstrom.<format>.op`, the keys of the op (`lajstrom.pypi.reason` is optional) and `org.opencontainers.image.created`; `lajstrom.uploaded-by` as on a version. No key of another op has a value. No `lajstrom.version` nor `lajstrom.variant`: an entry is not a version |
| `lajstrom.<format>.seq` | the entry's number in the package's journal, decimal: `1` for the first, one more for each next, whatever the artifact type |
| tag | `_j` and the `seq` zero-padded to eight digits (`_j00000007`; more digits after `_j99999999`) |
| `lajstrom.npm.tag` | `^[A-Za-z][A-Za-z0-9._-]{0,127}$`: never begins with a digit, so never read as a version. `latest` is moved by an `add` and never removed |
| `lajstrom.npm.version`, `lajstrom.pypi.version` | a version the package has when the entry is written, as its `lajstrom.version` spells it. A pypi yank names the version, every variant of it: PyPI yanks releases, not files |
| `lajstrom.npm.message` | 1 to 4096 bytes of UTF-8 |
| `lajstrom.pypi.reason` | 1 to 4096 bytes of UTF-8; absent for a yank without a reason, and an empty value is read as absent |

**Writing** (ingest only: the npm routes of http-routing.md, and the yank routes of its §4 for
pypi). An append holds the package's
**journal lock**: the referrers lock of index-schema.md (`Store.WithReferrersLock`) keyed by the
package's OCI repository and the digest of the empty blob (`sha256:44136fa…`, the config's
digest above), which no manifest has, so the key never meets the referrers lock or the tag lock
of a manifest. Under it the writer takes `n`, the highest `seq` the index has for the package;
looks up the tag of `n + 1` in the registry and, while there is one (an entry whose index row
was lost), validates it, indexes it and looks up the next; pushes its own entries as `n + 1`,
`n + 2`, …; and writes their `journal` rows, the package's new `journal_state` and the
invalidation of its documents in `index_cache` before it lets the lock go. The order of the
journal is the order of the lock. An append is never made under another lock: a publish appends
after its version is confirmed and its claims released, an unpublish after its deletes. An entry
of another format's artifact type is refused (`ErrInvalid`): an npm package journals no yank,
a pypi package no dist-tag.

**Replay.** The state of a package is the fold of its entries in `seq` order: `add` sets the
dist-tag to the version, `rm` removes it, `deprecate` sets the version's message, `undeprecate`
clears it, `yank` sets the version's yank with its reason (none: `""`), `unyank` clears it. An
entry may name a version deleted since; the state keeps it, and the packument and the simple
index leave it out (http-routing.md, npm and pypi). So the yank of a version that is deleted and
uploaded again holds for the new files, until an `unyank`: it names the version, not the bytes,
as an npm dist-tag does (ADR 0012).

**Reindex.** The `_j` tags of an npm or a pypi package's OCI repository are read as its version
tags are (mark and sweep: a digest the index has is seen without a read), and the package's
state is replayed once the repository is read. An entry is reported and skipped when its
annotations break the rules above, when its tag is not the tag of its `seq`, when its
`lajstrom.format` is not the repo's, or when its `lajstrom.name` is not the package of the
repository. A missing `seq` is reported and the replay goes on over the rest. Entries in a
repository without versions are reported as orphans (the report's `orphanJournal`) and not
indexed: no package row holds them, and the next append to a package of that name adopts them.

**Deleting.** A journal entry goes with its package only: the unpublish of a whole npm package
deletes its versions, then every entry, under the journal lock and no other (no other writer
touches a `_j` tag, so no tag lock is taken for an entry). pypi has no unpublish of a package:
when its last version is deleted, its entries stay in the registry as orphans. Through `/v2` the
facade pushes none (section 5: not the artifactType of the format) and deletes none, in an npm
or a pypi repo (http-routing.md, npm). A proxy repo (ADR 0013) journals nothing: a proxied
package's dist-tags and deprecations are the upstream's.

## 9. Snapshots of the control plane (#76)

A snapshot is the control plane of the index
([index-schema.md](index-schema.md#snapshots-of-the-control-plane): repos, group members, users,
OIDC identities, tokens, bindings, keys, webhooks, the CI trust policies of the API, and audit rows
when asked) written into the
registry by Lajstrom itself, so that a database lost without a backup comes back from the registry:
`lajstrom admin snapshot create` writes one, `lajstrom admin snapshot restore` writes it into an
empty database, and `lajstrom reindex` rebuilds the derived tables after it
([operations.md](../operations.md#disaster-recovery)). A snapshot is one manifest, the one made at
10:30:00 UTC on 2026-11-14 from a database at migration 25, under the tag
`20261114T103000Z-3f2a9c0d1e4b` of `art/lajstrom/control-plane`:

```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.manifest.v1+json",
  "artifactType": "application/vnd.lajstrom.snapshot.v1",
  "config": {
    "mediaType": "application/vnd.oci.empty.v1+json",
    "digest": "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
    "size": 2
  },
  "layers": [
    {
      "mediaType": "application/vnd.lajstrom.snapshot.control-plane.v1.sealed",
      "digest": "sha256:8e1…",
      "size": 5120,
      "annotations": { "org.opencontainers.image.title": "control-plane.sealed" }
    }
  ],
  "annotations": {
    "lajstrom.schema": "1",
    "lajstrom.snapshot.version": "1",
    "lajstrom.snapshot.schema": "25",
    "lajstrom.snapshot.binary": "v0.2.0",
    "org.opencontainers.image.created": "2026-11-14T10:30:00Z"
  }
}
```

| Element | Rule |
| --- | --- |
| repository | `lajstrom/control-plane` below the instance prefix of the registry it is written to (`art/lajstrom/control-plane`): one registry of the configuration, the one the command names. `lajstrom` is a reserved first segment (http-routing.md §1): no format has the name, so no repo's OCI repositories are below it, no reindex lists it, and `/v2` has no route to it |
| `artifactType` | `application/vnd.lajstrom.snapshot.v1` |
| `config` | the empty descriptor |
| `layers` | exactly one, the document (below): `application/vnd.lajstrom.snapshot.control-plane.v1.json+gzip` titled `control-plane.json.gz`, or sealed, `application/vnd.lajstrom.snapshot.control-plane.v1.sealed` titled `control-plane.sealed` |
| `subject` | not set |
| annotations | `lajstrom.schema` (`"1"`); `lajstrom.snapshot.version`, the version of the document (`"1"`); `lajstrom.snapshot.schema`, the newest migration applied to the database it was read from, decimal (`"25"`); `lajstrom.snapshot.binary`, the version of the lajstrom that wrote it; `org.opencontainers.image.created`, the time of the read, RFC 3339 UTC to the second; on a sealed snapshot whose sealing key is a data key of a KMS (index-schema.md, A master key in a KMS, #1388), `lajstrom.snapshot.wrappedKey`, the row of that key in `wrapped_master_keys` as compact JSON, `{"keyId", "kms", "wrapped"}`, `wrapped` the KMS's ciphertext in base64, so that a restore into an empty database unwraps it before the layer opens. No `lajstrom.format`, `lajstrom.repo` or `lajstrom.name`: a snapshot is no repo's |
| tag | `<created as YYYYMMDDTHHMMSSZ>-<the first 12 hex digits of the manifest's sha256 digest>`: the tags sort by time, two snapshots of one second have two tags, and the push of a manifest again is its own tag over the same bytes |

**Tags.** A snapshot's tag is never moved, as no tag is (section 4.2): the writer resolves it
before the push, and refuses a tag that names another digest. There is no `latest`, which would
have to move: a restore of `latest` lists the repository's tags and takes the greatest one of the
grammar above. Old snapshots are removed by the registry's own retention rules, if at all.

**Writing.** The writer reads the control plane in one transaction and closes it (index-schema.md,
Snapshots of the control plane), then pushes through the provider of the registry, like every
other write: the repository where the registry needs it made (`EnsureRepository`), the empty blob
and the layer, the manifest under its tag (`PushReference`), and reads the tag back
(`provider.ReadBack`) before it reports the snapshot written. It is not a publish: no repo, no
claim, no index row; an audit row `snapshot.create`, the tag as its subject and the manifest's
digest, after the read, so that a snapshot never holds its own row.

**The document** is one JSON object, gzip-compressed:

| Key | Value |
| --- | --- |
| `version` | `1`, as `lajstrom.snapshot.version` |
| `schema` | the newest migration of the database, as `lajstrom.snapshot.schema` |
| `createdAt` | the database's time of the read, RFC 3339 UTC |
| `binary` | as `lajstrom.snapshot.binary` |
| `auditSince` | the start of the window of `audit`, RFC 3339; absent when `audit` holds every row, or is absent |
| `repos` | `[{"id", "format", "name", "registry", "prefix", "kind", "anonymousRead", "policy", "upstream", "group", "createdAt", "updatedAt", "revision"}]` |
| `groupMembers` | `[{"group", "member", "position"}]`: repo ids, and the place from 0 |
| `users` | `[{"id", "uid", "name", "passwordHash", "kind", "disabled", "createdAt", "deletedAt", "deletedName", "owner", "revision", "lastSeenAt", "mustChange", "passwordHistory"}]`: the live and the deleted users; `passwordHash` the argon2id hash, absent without a password; `owner` a service account's; `lastSeenAt` the last activity (rbac.md §1), absent without one and before migration 0034, when the restore fills it as that migration does (index-schema.md, Snapshots of the control plane); `mustChange` `true` while the password must be changed, absent otherwise; `passwordHistory` the argon2id hashes of the three passwords before the current one, the latest first, absent without any and before migration 0037 (index-schema.md, A password's history) |
| `identities` | `[{"id", "user", "issuer", "subject", "createdAt", "loginAt", "groupsExpireAt"}]`: `user` a user id |
| `identityGroups` | `[{"identity", "name"}]`: an identity id and a group |
| `tokens` | `[{"id", "kind", "user", "repo", "repoMask", "name", "hash", "scopes", "expiresAt", "lastUsedAt", "createdAt", "revokedAt", "dpopJkt", "authTime", "amr", "acr"}]`: `user` and `repo` ids, `repoMask` the mask of a deploy token over a mask (absent for every other token), `hash` the hex sha256 of the secret, `dpopJkt` the thumbprint of the DPoP key a web UI's token is bound to, `authTime`, `amr` and `acr` those of the ID token of its OIDC login (absent for every other token, and before migrations 0033 and 0038; rbac.md §10) |
| `bindings` | `[{"id", "principal", "role", "repoMask", "createdAt"}]` |
| `keys` | `[{"id", "repo", "kind", "public", "privateEnc", "fingerprint", "createdAt", "retiredAt"}]`: `repo` a repo id, absent for a server key; `public` and `privateEnc` base64, `privateEnc` the ciphertext of the table (index-schema.md, `keys`) |
| `webhooks` | `[{"id", "uid", "mask", "url", "events", "secretEnc", "active", "description", "createdBy", "createdAt", "updatedAt", "revision"}]`: `events` absent for every type; `secretEnc` base64, the ciphertext of the table (index-schema.md, Webhooks). Not their deliveries |
| `policyRules` | `[{"id", "repoMask", "name", "version", "variant", "effect", "reason", "createdBy", "createdAt", "expiresAt"}]` (#101); absent in a snapshot of a database before 0030 |
| `ciPolicies` | `[{"id", "name", "issuer", "claims", "grants", "state", "expiresAt", "renewalExpiresAt", "createdBy", "createdAt", "updatedBy", "updatedAt", "approvedBy", "approvedAt", "revision"}]`: the CI trust policies made through the API (index-schema.md, `ci_policies`), `expiresAt`, `renewalExpiresAt`, `approvedBy` and `approvedAt` absent when the row has none; absent from a snapshot of before migration 0033 |
| `sealingKey` | `{"keyId", "source", "host", "auditId", "setAt"}`: the row of `sealing_key`, the id of the master key that sealed when the snapshot was made (index-schema.md, The master key and its replacement, #1288), never a key; absent when the database had none, and before migration 0040 |
| `wrappedMasterKeys` | `[{"keyId", "kms", "wrapped", "createdAt", "wrappedAt", "auditId"}]`: the rows of `wrapped_master_keys`, the data keys of `keys.masterKeyKMS` (index-schema.md, A master key in a KMS, #1388), `wrapped` the KMS's ciphertext in base64, never a key in clear; absent when the table has none, and before migration 0041 |
| `audit` | `[{"id", "at", "principal", "principalName", "action", "repo", "subject", "digest", "ip", "details", "state", "error"}]`; absent when the snapshot was made without audit rows, `[]` when its window held none |

Each object is a row of its table with its id; its keys are the columns, camelCase, a json column
(`policy`, `upstream`, `group`, `scopes`, `events`, `claims`, `grants`, `details`) its JSON, a timestamp RFC 3339 UTC
with the fraction the database keeps. A key that is absent or `null` is the column's NULL or empty
value. Every array is ordered by `id`, `groupMembers` by `group` and `position`, `identityGroups`
by `identity` and `name`, `wrappedMasterKeys` by `keyId`. There is no plaintext secret in the
document, since the tables hold none: passwords as argon2id hashes, token secrets as sha256,
private keys and webhook secrets encrypted with the master key. The master key itself is never in
it: a data key of a KMS only as the KMS's ciphertext, which only the KMS opens.

**Sealed.** By default the layer is sealed: `nonce ‖ AES-256-GCM(gzip(document))`, a random 12-byte
nonce, the key HKDF-SHA256 of the 32 bytes of the master key that the index names to seal
(index-schema.md, The master key and its replacement, #1288) with no salt and the info
`lajstrom snapshot v1`, 32 bytes, so that the cipher of `keys.private_enc` is not used for anything
else, and the layer's media type as the additional data. A snapshot holds password hashes, user
names, OIDC subjects and the audit trail, and a registry often has more readers than the database. A
sealed snapshot is read only with the master key it was sealed under, which must be one of the keys
the restore holds: the restore tries each, the sealing key of the database first when it has one.
When that key is a data key of a KMS, the manifest's `lajstrom.snapshot.wrappedKey` carries its
row, outside the layer: a restore whose configuration names that id and that KMS key, into a
database without a row of it, has the KMS unwrap it from there, holds it when the answer has that
id, and writes the document's `wrappedMasterKeys` with the rest (index-schema.md, A master key in
a KMS). A rewrap seals no snapshot again: keep the key a snapshot was sealed with as long as the
snapshot, and the KMS key of a data key as long as a snapshot that holds it wrapped. The writer
makes the unsealed form, `…control-plane.v1.json+gzip`, when the operator asks for it, and
refuses a sealed one without a master key.

**Versions: written in the newest form, read in every form.** A field added to the document with
a column that an expand migration adds (index-schema.md, Upgrades) keeps the version: an older
document lacks it, and it is read as the column's default. A change that a contract migration
makes to a table of the document, a field that changes its meaning or goes away, increments the
version, and the reader converts each version it knows. A restore refuses a version it does not
know, and a `schema` newer than the newest migration of its binary (`index.ErrSchemaTooNew`):
restore with a binary that knows that migration.

**Reading.** The restore resolves the tag (or takes a digest), and refuses a manifest that is not
an image manifest of `application/vnd.lajstrom.snapshot.v1` with one layer of the two media types
above, a layer whose bytes do not have its digest, a sealed layer that does not open with the
master key, and a document larger than 1 GiB unpacked. Nothing else reads a snapshot: reindex
does not list it, ingest never receives one.

## 10. The deny list (#101)

The deny list ([policy.md](policy.md) §8) is written by Lajstrom into the registry
`policy.denylist.registry`, one manifest per list, as a snapshot is (section 9):

| Element | Rule |
| --- | --- |
| repository | `lajstrom/policy/denylist` below the instance prefix of the registry (`art/lajstrom/policy/denylist`), under the reserved first segment `lajstrom` (section 9) |
| `artifactType` | `application/vnd.lajstrom.policy.denylist.v1` |
| `config` | the empty descriptor |
| `layers` | two: the document of policy.md §8, `application/vnd.lajstrom.policy.denylist.v1+json` titled `denylist.json`; and its signature, `application/vnd.lajstrom.policy.denylist.signature.v1` titled `denylist.json.sig`: the base64 (standard, padded) of the ASN.1 DER ECDSA signature by the policy key over the SHA-256 of the first layer's bytes, as `cosign sign-blob --key` writes one |
| `subject` | not set |
| annotations | `lajstrom.schema` (`"1"`); `lajstrom.policy.generation`, the policy generation of the document, decimal; `lajstrom.policy.key`, the policy key's fingerprint; `org.opencontainers.image.created`, the document's `createdAt` to the second |
| tag | `<createdAt as YYYYMMDDTHHMMSSZ>-<generation, 12 decimal digits>-<the first 12 hex digits of the manifest's sha256 digest>`: the tags sort by the database's time and then by generation, a restored database included |

`oras pull <registry>/<prefix>lajstrom/policy/denylist:<the greatest tag>` writes both files, and `cosign verify-blob
--key <the policy key> --signature denylist.json.sig --insecure-ignore-tlog=true denylist.json`
verifies the list. The writer pushes the blobs and the manifest under its tag through the provider
(`EnsureRepository`, `PushReference`) and never moves a tag; old lists are removed by the
registry's own retention, if at all. It is not a publish: no repo, no claim, no index row, no
audit row. Reindex does not list it, and ingest never receives one.


## 11. Encrypted repos (#114, ADR 0009)

A repo whose `policy.encryption.mode` is `at-rest` ([api.md](../api.md#policy)) keeps the bytes
of its layers encrypted in the registry, in the format of OCI encrypted layers as
`containers/ocicrypt` defines it, so that `skopeo` and `ctr-enc` decrypt them with the private key
of a recipient. Such a repo has at least one recipient in `policy.encryption.recipients`, the
recovery recipient: a policy with `at-rest` and none is refused (`400`). The manifest of a version is the manifest of sections 1 to 5, its layers
encrypted and nothing else changed. The raw file of section 1, encrypted:

```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.manifest.v1+json",
  "artifactType": "application/vnd.lajstrom.raw.v1",
  "config": {
    "mediaType": "application/vnd.oci.empty.v1+json",
    "digest": "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
    "size": 2
  },
  "layers": [
    {
      "mediaType": "application/vnd.lajstrom.raw.file.v1+encrypted",
      "digest": "sha256:7d2…",
      "size": 1258496,
      "annotations": {
        "org.opencontainers.image.enc.keys.jwe": "eyJwcm90ZWN0ZWQiOi…",
        "org.opencontainers.image.enc.pubopts": "eyJjaXBoZXIiOiJBRVNfMjU2X0NUUl9ITUFDX1NIQTI1NiIs…",
        "org.opencontainers.image.title": "dist/app-1.2.0.tar.gz"
      }
    }
  ],
  "annotations": { "lajstrom.schema": "1", "lajstrom.format": "raw", "…": "…" }
}
```

| Element | Rule |
| --- | --- |
| which layers | every layer of every manifest that Lajstrom stores in the repo while `at-rest` is on: the file layers, the metadata layer, the layers of a referrer. Never the config, which is the empty descriptor and stays the 2-byte blob `{}` in plain; never the manifest, its annotations, or its tag. A manifest stored before the repo turned `at-rest` on keeps its plain layers, and one stored while it was on keeps its encrypted ones after it is turned off: each layer says by its media type which it is |
| `mediaType` | the media type of the layer's role (section 2) with the suffix `+encrypted`: `application/vnd.lajstrom.deb.package.v1+encrypted`, `application/vnd.lajstrom.pypi.wheel.v1+zip+encrypted`, `application/vnd.lajstrom.deb.metadata.v1+json+encrypted` |
| `digest`, `size` | the ciphertext's: the blob the registry has. The digest is sha256. The size is the plaintext's too: the cipher does not change the length |
| `org.opencontainers.image.enc.keys.jwe` | the private options, wrapped: the standard base64 of a JWE in JSON serialization (RFC 7516 §7.2) whose content cipher (`enc`) is `A256GCM` and whose plaintext is the private options. One recipient for the repo's active key, `alg` `RSA-OAEP-256`, `kid` the key's fingerprint (index-schema.md, `keys`), then one per key of `policy.encryption.recipients` (at least one), in their order, `RSA-OAEP-256` for an RSA key, `ECDH-ES+A256KW` for an EC key, `kid` its fingerprint (the uppercase hex sha256 of its SubjectPublicKeyInfo) |
| `org.opencontainers.image.enc.pubopts` | the public options: the standard base64 of `{"cipher":"AES_256_CTR_HMAC_SHA256","hmac":"<base64>","cipheroptions":{}}` |
| other annotations | the layer's own, `org.opencontainers.image.title` among them, as in sections 1 and 2 |

**The private options** are the JSON object `{"symkey": "<base64>", "digest": "<algorithm>:<hex>",
"cipheroptions": {"nonce": "<base64>"}}`: the blob's data key, 32 random bytes, its plaintext
digest, the digest of the file as the client sent it (sha256, or the algorithm of the client's
digest on `/v2`), and its nonce, 16 random bytes. A data key and a nonce are made for each blob
and never used for another.

**The cipher** is `AES_256_CTR_HMAC_SHA256`: the ciphertext is AES-256 in counter mode over the
plaintext, with the data key and the nonce as the initial counter block, a 128-bit big-endian
counter; `hmac` is HMAC-SHA256 under the data key over the whole ciphertext. A reader decrypts
from any offset, and the HMAC proves a whole blob only.

**The plaintext digest** is never in the clear in the registry: it is in the private options,
and in the index (`blob_map`, index-schema.md). What the index calls a layer's digest
(`files.digest`) is the ciphertext's. What the metadata layers carry about a file, the
`sha256` of a deb, a wheel, a raw file or a tarball, its `md5`, `sha1` and `sha512`, the
checksums of a maven file, an npm `integrity`, are the file's own, computed before the cipher, and
so are the version of a raw file (section 3) and every annotation and tag. The protocol indexes
render them as for a plain repo.

**The stored manifest and the client's.** Lajstrom stores the manifest that a client pushed, or
that a frontend's upload built, changed in place and nowhere else, so that the facade can answer
it again exactly as it was (http-routing.md §2.1). For each layer descriptor, in its bytes:

1. the value of `digest` is replaced with the ciphertext's digest, a string of the form
   `"sha256:<hex>"`;
2. `+encrypted` is written into the string value of `mediaType`, before its closing quote;
3. the two annotations above are added: in a descriptor with `annotations`, as its first two
   members, the text `"org.opencontainers.image.enc.keys.jwe":"<value>","org.opencontainers.image.enc.pubopts":"<value>"`
   after the opening `{`, followed by `,` when the object has members; in a descriptor without
   `annotations`, the text `,"annotations":{<the same two members>}` before the descriptor's
   closing `}`.

A manifest with a `subject` has the value of the subject's `digest` replaced in the same way with
the stored digest of the subject, when the subject is a manifest of the repo that Lajstrom stored
changed. Nothing else is written: whitespace, the order of members and every other byte stay.
The manifest as the client had it is the stored one with these changes undone, its digests taken
from `blob_map`; its digest is the one the client computed. A pushed manifest that the change could
not undo exactly is refused (section 5): a layer whose `digest` is written with an escape, a
descriptor with a member twice, `annotations` that is `null`.

**Validation.** A manifest pushed to a managed repo, encrypted or not, whose layer has a media type
that ends in `+encrypted` or an annotation that starts with `org.opencontainers.image.enc.` is
refused with `400 MANIFEST_INVALID`: Lajstrom encrypts, and it validates the plaintext. On an
encrypted repo every layer of a pushed manifest must have been uploaded into that OCI repository
encrypted (`blob_map`), else `400 MANIFEST_BLOB_UNKNOWN` naming the digest: a blob uploaded
before the repo turned `at-rest` on is uploaded again. The plugin's `Validate` reads the plaintext,
through the cipher. An attachment whose layer is encrypted is labelled `unsupported` (§6.3), its
reason that the layer is encrypted at rest: the verification does not decrypt it.

### 11.1 The keys referrer

A data key is wrapped again for a new repo key without changing a manifest, whose digest and tag
never change (section 4.2): `lajstrom admin key rotate --encryption` pushes a referrer of each
stored manifest whose layers are wrapped for another key.

| Element | Rule |
| --- | --- |
| `artifactType` | `application/vnd.lajstrom.keys.v1` |
| `config` | the empty descriptor |
| `layers` | none |
| `subject` | the stored manifest, by its stored digest |
| annotations | `lajstrom.schema` (`"1"`); `lajstrom.keys`, the standard base64 of `{"key": "<fingerprint>", "layers": {"<stored layer digest>": "<the value of org.opencontainers.image.enc.keys.jwe for that key alone>", …}}`, one member per encrypted layer of the subject; `org.opencontainers.image.created` |

It is pushed by digest, without a tag, through the referrer path of ingest and the referrers lock
of its subject (section 6). The newest keys referrer of a manifest, by `created`, then digest,
names the wrapping that reads and reindex take for its layers; the manifest's own annotation is
the wrapping before the first rotation. Only Lajstrom writes one: a client's manifest of this
artifact type is no referrer on `/v2` (http-routing.md §2) and is refused as a version (`400
MANIFEST_INVALID`), the facade's referrers listing leaves it out, and it is no attachment
(section 6.1). It goes with its subject when the version is deleted, as every referrer does.
