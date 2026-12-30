# Spec: proxy and group repos

- Status: normative ([ADR 0013](../adr/0013-proxy-and-group-repos.md), accepted 2026-11-10); §11,
  `oci` proxy repos, since [ADR 0018](../adr/0018-oci-proxy-repos-pull-through-from-any-registry.md)
  (2026-11-12); §12, groups of `oci` repos, since
  [ADR 0019](../adr/0019-oci-groups-one-member-per-repository-path.md) (2026-11-13). Changes need
  an issue labelled `contract`.
- Implemented by: `internal/proxy` (the fetcher, the metadata cache and the resolution of
  groups; format-independent), the plugins of the formats that have the kinds (npm first,
  ADR 0012; pypi and maven with #67, #68), `internal/api` and `internal/config` for the
  settings; `internal/facade` for the `/v2` of `oci` proxies and groups.
- Related: [index-schema.md](index-schema.md#proxy-and-group-repos) (the tables),
  [http-routing.md](http-routing.md) §6 (routes and statuses), [rbac.md](rbac.md) §7,
  [manifest-profile.md](manifest-profile.md) §3.1 (the origin annotations),
  [ADR 0008](../adr/0008-policy-verdicts-and-enforcement.md) (policy).

## 1. Kinds

| Kind | Holds | Reads | Writes |
| --- | --- | --- | --- |
| `hosted` | what was published to it | from the index and the registry | the format's publish routes, `/v2` |
| `proxy` | what it fetched from its upstream, as ordinary manifests; an `oci` proxy the upstream's own manifests and blobs (§11) | the upstream's documents, cached (§4); files from the registry, fetched on a miss (§5) | none from clients but the delete of a held version and referrers on `/v2` (http-routing.md §6) |
| `group` | nothing; an apt group the documents it renders from its members, in `index_cache` (§8.6) | its members' documents merged, files from the member that has them (§8); an `oci` group, each path from the one member its routes choose (§12) | sent to its hosted member (§8.4); none through an `oci` group (§12.3) |

The kind is set when the repo is created; the one change is a proxy that becomes a hosted repo
(§2.6), once and one way. A repo of any kind has the routes
of its format: a client cannot tell a proxy or a group from a hosted repo. A format has the
kinds `proxy` and `group` when its plugin provides the hooks of §10; in M4 that is npm; maven
and pypi have both since #67 and #68, go since #1497.
`oci` repos, which have no plugin, are `hosted`, `proxy` (§11) or `group` (§12): the facade
serves their `/v2`.

apt has the kind `group` and not `proxy` (#68): an apt group's members are hosted apt repos,
and its plugin renders the group's documents from their versions (§8.6, §10).

## 2. Settings

### 2.1 Upstreams: the configuration

An upstream is the operator's, like a registry: the configuration names it, and repos refer to
it by name. The API never takes a URL or a file path (§9). Keys, for configuration.md:

| Key | Type | Default | Description |
| --- | --- | --- | --- |
| `upstreams[].name` | name | required | Unique; the grammar of `registries[].name`. Example: `npmjs`. |
| `upstreams[].format` | plugin name | required | The format it serves; a plugin of this build that has the kind `proxy`. Only a proxy repo of this format names it. |
| `upstreams[].url` | absolute `http(s)` URL | required | Base of every request, e.g. `https://registry.npmjs.org/`; a path is allowed, credentials, a query and a fragment are not. `http` is accepted with a warning at start: what it serves is not authenticated. An `oci` upstream's URL is the root of the registry, `https://ghcr.io`, without a path: the API is at `/v2/` of the host. |
| `upstreams[].auth.username` | string | empty | With `passwordFile`: HTTP Basic. |
| `upstreams[].auth.passwordFile` | path | empty | File that holds the password. |
| `upstreams[].auth.passwordEnv` | environment variable name | empty | Variable that holds the password of `username`, as `registries[].auth.passwordEnv`; not with `passwordFile`. |
| `upstreams[].auth.tokenFile` | path | empty | File that holds a bearer token (`Authorization: Bearer`), npm's `_authToken`. Not with `username`. |
| `upstreams[].auth.ecr` | map | unset | An `oci` upstream's: Amazon ECR's authorization token for the AWS SDK's credentials, as Basic (§11.1). Not with another key of `auth`; refused on another format. |
| `upstreams[].auth.ecr.region` | AWS region | the URL's, else the SDK's | The region whose ECR API gives the token; empty takes the one in the URL's host (`<account>.dkr.ecr.<region>.amazonaws.com`), else the SDK's. |
| `upstreams[].auth.ecr.endpoint` | absolute `http(s)` URL | the SDK's | The ECR API's endpoint instead of the SDK's for the region: a VPC endpoint. |
| `upstreams[].auth.gcp` | map, no keys | unset | An `oci` upstream's: an access token of the workload's service account from the GCP metadata server, as Basic (§11.1). Written `gcp: {}`. Not with another key of `auth`; refused on another format. |
| `upstreams[].sumdb` | absolute `http(s)` URL | `https://sum.golang.org` when the host of `url` is `proxy.golang.org`, else unset | A `go` upstream's: the checksum database that its proxy repos answer for (http-routing.md, go, **Checksum database**); its name is the URL without the scheme. Unset: the upstream is asked, below its own URL. Refused on another format. |
| `upstreams[].tokenRealmHosts` | list of host names | the vendor table's | An `oci` upstream's: the hosts besides its own that the realm of its bearer challenge may be on, over `https` (§11.1), as `registries[].tokenRealmHosts`. |
| `upstreams[].dockerHub` | bool | `true` on `registry-1.docker.io` and `docker.io`, else `false` | An `oci` upstream's: it is Docker Hub or a mirror of it, and a path of one component is `library/<path>` (§11.7). |
| `upstreams[].timeout` | duration | `30s` | Bounds the wait for the response headers (connecting and TLS at most 10 s each) and every wait for the next bytes of a body. `0s` means the default. |
| `upstreams[].retries` | integer | `2` | Retries of a request, as `registries[].retries` defines them: `429`, `5xx` but `501` and `505`, timeouts, connections refused or reset; backoff from 250 ms, at most 3 s. On an `oci` upstream, also the resumes in a row of a blob's body that get no byte (§11.5). `0` means the default, a negative value none. |
| `upstreams[].revalidateTimeout` | duration | `5s` | An `oci` upstream's: bounds, whole, the `HEAD` that revalidates a tag whose row expired, sent once without retries; on a failure or no answer within it the row is served (§11.4). A tag without a row keeps `timeout` and `retries`. `0s` means the default; refused on another format. |
| `upstreams[].maxMetadataSize` | bytes | `67108864` (64 MiB) | Largest document the upstream may answer for one name; a larger one is not cached (§6). `0` means the default. |
| `upstreams[].maxConcurrentTransits` | integer | unset: no cap | An `oci` upstream's: how many requests of one blob a replica streams from the upstream at once while its copy runs (a transit, §11.8, rule 5). `-1` or unset: no cap; `0`: none; below `-1` is invalid, and so is the key on another format. |

A credential file is read when `serve` starts, as `keys.masterKeyFile` is: missing, unreadable
or empty is a configuration error of `serve`, and a mode that lets the group or others read it
is used, with a warning. A rotated secret takes a restart. Spaces and line breaks around the
value are ignored. A cloud credential (`auth.ecr`, `auth.gcp`) is no file: it is asked for at the
first request that needs it and replaced before it expires, without a restart (§11.1).

An egress proxy is the environment's: `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`, as the
connections to the registries read them. A deployment whose registry must not go through it
lists the registry in `NO_PROXY`.

A repo that names an upstream the configuration no longer has is served as if it were offline
(§4.4), with an error at every start naming the repo and the upstream; `serve` starts anyway,
as it does with a registry that does not answer.

### 2.2 A proxy repo: `upstream`

The repo resource of `/api/v1/repos` has `upstream`, an object, on a proxy repo only:

| Key | Values | Absent | Changes |
| --- | --- | --- | --- |
| `name` | one of `upstreams[].name`, of the repo's format | required | the admin role (rbac.md §7); the change drops the repo's `proxy_meta` rows |
| `metadataTTL` | duration, `0s` to `168h`; `0s` revalidates on every read | `"10m"` | `manage` |
| `negativeTTL` | duration, `0s` to `24h`; `0s` keeps no negative entry | `"2m"` | `manage` |
| `offline` | bool: never ask the upstream (§4.4) | `false` | `manage` |
| `allow` | list of name patterns (§3), at most 256 | every name | `manage` |
| `deny` | list of name patterns (§3), at most 256 | none | `manage` |

`PATCH` merges `upstream` as it merges `policy` (RFC 7396), and the result is checked whole. A
change counts from the next request on every replica: the TTLs apply to the rows already
cached, since a row's expiry is computed when it is read (§4.1).

### 2.3 A group: `group`

| Key | Values | Changes |
| --- | --- | --- |
| `members` | the names of 1 to 16 repos of the group's format, in order; each `hosted` or `proxy` (a group is not a member), at most one `hosted` (any number in an `oci` group, §12.1, and in an apt group, §8.6), no repo twice | the admin role; replaced whole |
| `merge` | list of name patterns (§3), at most 256: names whose versions are merged across members even when the hosted member holds them (§8.2); refused on an `oci` group, and empty on an apt group, which hides no member (§8.6) | `manage` |
| `paths` | an `oci` group's routes (§12.1): each member's name to its list of path patterns; refused on a group of another format | the admin role; merged as RFC 7396, each list replaced whole |

A group has no registry and no policy: `registry` and `policy` are absent from its resource,
and a create or a `PATCH` that sets them is `400`.

### 2.4 The resource, the API and the bootstrap

A proxy of npmjs.org, and a group of a hosted repo `npm/internal` and that proxy:

```json
{"format": "npm", "name": "npmjs", "registry": "local", "kind": "proxy", "anonymousRead": false,
 "policy": null,
 "upstream": {"name": "npmjs", "metadataTTL": "10m", "negativeTTL": "2m", "offline": false,
              "allow": [], "deny": ["@acme/*"]},
 "createdAt": "2026-12-01T10:00:00Z", "updatedAt": "2026-12-01T10:00:00Z"}
```

```json
{"format": "npm", "name": "all", "kind": "group", "anonymousRead": false,
 "group": {"members": ["internal", "npmjs"], "merge": []},
 "createdAt": "2026-12-01T10:00:00Z", "updatedAt": "2026-12-01T10:00:00Z"}
```

The configuration that goes with them:

```yaml
upstreams:
  - name: npmjs
    format: npm
    url: "https://registry.npmjs.org/"
repos:
  - { name: internal, format: npm, registry: local }
  - { name: npmjs, format: npm, registry: local, kind: proxy,
      upstream: { name: npmjs, deny: ["@acme/*"] } }
  - { name: all, format: npm, kind: group, group: { members: [internal, npmjs] } }
```

`POST /api/v1/repos` takes `kind`, `upstream` and `group` beside the fields of a hosted repo. The
resource shows the upstream's name, never its URL or credentials. The `repos` section of the
configuration takes the same keys, `repos[].kind`, `repos[].upstream` and `repos[].group`, with
the same checks; the bootstrap creates the hosted and proxy repos of the list before its groups,
so that a group may name a member listed after it. A repo that is present is left as it is,
with a warning for each of `upstream` and `group` that differs, as for `policy`.

### 2.5 Validation

Each is `400` on the API, naming the field first, and a configuration error at start
(`repos[3].group.members[1]: "npmjs" is a group`):

- `kind` not one of the three, or a kind the format does not have (`format raw has no proxy
  repos`);
- `upstream` on a repo that is not a proxy, or missing on one; `group` likewise;
- `upstream.name` not a configured upstream, or one of another format;
- a TTL that is not a duration in its range; a pattern that is empty, longer than 256 bytes, or
  has a space or a control character; more than 256 patterns in a list;
- a member that does not exist, is a group, is of another format, is named twice, or is the
  second hosted member of a group that is neither `oci` nor apt; more than 16 members;
- on a group, a `registry` or a `policy`;
- on an `oci` group, `merge`, or `paths` that §12.1 refuses; on another group, `paths`;
- on an apt group, a pattern in `merge`.

Deleting a repo that is a member of a group is `409` naming the groups, `force` or not.

### 2.6 A proxy becomes a hosted repo

`PATCH /api/v1/repos/<format>/<repo>` with `{"kind": "hosted"}`, alone in the body, by the admin
role (rbac.md §7), turns a proxy repo into a hosted one that keeps everything it holds (#441,
ADR 0013 point 1). It is the end of a move from another registry (§5.1): the repo then takes
publishes, and its format's state that a proxy reads from its upstream's documents lives in its
own journal in the registry (npm: the dist-tags and the deprecations, manifest-profile.md §8),
where it survives the loss of the database.

1. **Refused:** a repo that is a group (`400`); a format whose plugin cannot adopt a proxy's
   documents (§10, `format.Adopter`; `400`); a proxy with a fetch claim that is not stale, a
   fetch running (`409`); a proxy that is a member of a group that has a hosted member already
   (`409` naming the group: a group has at most one hosted member, §2.3).
2. **The ops.** For each package the repo holds, the plugin turns the document the proxy kept of
   it (`proxy_meta`, the kind of `Adopter.AdoptKind`; npm the full packument) into journal ops
   (`Adopter.AdoptOps`): npm adds each dist-tag whose version the repo holds, and the
   deprecation of each held version that has one. A dist-tag of a version the repo does not hold
   is left out and reported. A package without a kept document gets no op: its packument is then
   what a hosted repo renders of its versions, `latest` the highest.
3. **The flip,** in one transaction: `kind` becomes `hosted` and `upstream` NULL
   (`index.Store.ConvertRepo`, which refuses a live fetch claim in the same transaction), the
   repo's rendered documents are invalidated, and the audit row `repo.convert` is written with
   the counts and what was left out. From the next request on, every replica serves the repo as
   a hosted one; a group that has it as a member has it as its hosted member. A fetch that a
   request started just before the flip may still end: its version is then one of the hosted
   repo, with its origin, as the prefetched ones are.
4. **The journal.** The ops of each package go through the one write path
   (`Publisher.Journal`: the package's journal lock, the claims, the `_j<seq>` tags, the
   visibility barrier, an audit row per op by the admin). Then the proxy's cached documents of
   the repo are deleted, and so is the rest of `proxy_meta` of it.
5. **Nothing moves in the registry.** A version's OCI repository is `<format>/<repo>/<package
   path>` whatever the kind, and the versions keep their `lajstrom.origin.*` annotations
   (manifest-profile.md §3.1): they say where the bytes came from, and the hosted repo serves
   them as its own.

The answer is `200` with the repo's resource, now `hosted`, without `upstream`. A failure after
the flip (the registry or the index during step 4) leaves a hosted repo whose journal lacks the
ops of some packages and that still has their cached documents: the same `PATCH` on it, a hosted
repo, resumes from those documents, since ops written twice fold to the same state (INV-29). On
a hosted repo without cached documents it changes nothing and answers `200`. A converted repo
cannot become a proxy again.

The times: the packument of a hosted repo dates each version by
`org.opencontainers.image.created` (`versions.created_at`), which a proxied ingest sets to the
upstream's publish time when the upstream gives one (manifest-profile.md §3.1, #441), so the
dates survive the conversion; a version fetched before that change keeps the time of its fetch.

## 3. Names: allow, deny and merge

A pattern is matched against the plugin's key of a name (§10: npm the name, `@scope/name`; pypi
the PEP 503 name; maven `groupId:artifactId`), ignoring ASCII case. `*` matches any run of
characters, `/` and `:` included, and every other character matches itself: `@acme/*`,
`com.acme:*`, `*-internal`.

A proxy fetches a name when `allow` is empty or a pattern of it matches, and no pattern of
`deny` matches; `deny` wins. A name it does not fetch is `403 DENIED` naming the list and the
pattern that refused it (`deny: @acme/*`, or `allow` when no pattern of it matches), as ADR
0008's rules will answer, and no request goes to the upstream for it; through a group, the
member does not have the name (§8.1), so a name that no other member has is the group's `404`.
The lists say what a proxy mirrors; refusing a version for a reason, with `403`, is ADR 0008's
rules and verdicts, asked at §5, step 3 ([policy.md](policy.md) §6.4, #101).

`deny` also bounds what a proxy forwards for a client (§9.2): a name it refuses never leaves the
server (#514). The plugin asks the core (layout.md, `Proxy.Denies`) and leaves the name out of
the request before it goes, and a request that cannot lose a name without losing others (npm
6's audit tree) is refused when it names one (http-routing.md, npm, Audit). `allow` does not
bound a forwarded request: a name outside it is not mirrored, and is not private either.

## 4. The metadata cache

### 4.1 The rows

`proxy_meta` (index-schema.md) keeps, per proxy repo, name key and document kind, the upstream's
document as the plugin chose to keep it (§10), its `ETag` and `Last-Modified`, and `checked_at`,
when the upstream last answered for it. A row is `present` (a document) or `absent` (the
upstream answered `404` or `410`). It is fresh while `checked_at` plus the repo's current
`metadataTTL` (`negativeTTL` for an absent row) is in the future. A document that the upstream
never changes once it has it (`format.Unchanging`, §10: go's `.info` and `.mod` of a version) is
fresh for a year instead, unless it was made stale (§4.3).

### 4.2 A read

1. A name outside the lists (§3): `403`, no row, no request.
2. A fresh row: used as it is.
3. No row, or an expired one: a request to the upstream (`If-None-Match` and
   `If-Modified-Since` from the row when it has them):
   - `200`: the plugin parses the document (§10); the row is replaced, `present`;
   - `304`: `checked_at` moves, nothing else;
   - `404`, `410`: the row becomes `absent`, unless `negativeTTL` is `0s`, which deletes it;
   - anything else, or a document above `maxMetadataSize` or one the plugin cannot parse: the
     row stays as it was and is used, however old; without a row the document is rendered
     from the versions the repo holds (§7), and without those the read fails with the status
     of §6. Logged at warn with the upstream, the name and the status.
4. A row that is written invalidates the repo's rendered documents of the name (`index_cache`)
   in the same transaction; a `304` invalidates nothing.

Two replicas that refresh one name at once each ask the upstream and the second write wins;
the documents are small beside the files, and one replica asks once per name at a time.

### 4.3 Invalidation

A row is dropped or made stale by its TTL; by a file of the name that the upstream answers
`404` or `410` (§5, step 7), which makes the row stale; by
`DELETE /api/v1/repos/<format>/<repo>/upstream-cache[?name=<name>]` (http-routing.md §6); by a
change of `upstream.name`; by deleting the repo. A change of `allow` or `deny` needs none: the
lists are read on every request. Reindex neither reads nor writes `proxy_meta`, and
`ResetDerived` leaves it: it is a cache of the upstream, not of the registry. Dropping the table
costs upstream requests and nothing else.

Expired `absent` rows are deleted once a minute, with the expired sessions; `present` rows stay
until replaced or dropped.

### 4.4 Offline

A proxy is offline when `upstream.offline` is true or its upstream is not configured. It
sends no request: a row is used whatever its age, a name without a row is rendered from the
versions the repo holds (§7), and a file it does not hold is `404`.

## 5. Fetch on miss

A request for a file of a proxy repo, directly or through a group, runs these steps.

1. The plugin maps the path to the artifact and the file (§10): name, version, variant, file
   name. A path it cannot map is the format's `404`.
2. A name outside the lists (§3): `403` (through a group: the member does not have it).
3. The index has the version, with the file: it is served as a hosted file is
   (`format.ServeBlob`), and nothing else happens. Before this step, for a held version and a
   fetch alike, `policy.Decider` decides ([policy.md](policy.md) §6.4, #101): a decision other
   than `allow` is `403` with the reason, an audit row `policy.refuse`, and no request to the
   upstream. A version the repo does not hold is decided on the entry of step 5 (its publish time
   is the quarantine's clock), read before the decision.
4. Offline (§4.4): `404`.
5. The name's document (§4.2) lists the version and the file: their URL and the upstream's
   checksums. A version it does not list, or a name it does not have, is `404`. A format whose
   upstream lists no files may have a document per file: maven's is the upstream's `.sha1` of
   the file, and a maven signature without one is listed all the same, without a checksum
   (http-routing.md, maven, **Proxy**). go's is the `.mod` of the version, and lists the zip
   without a checksum, which the protocol does not have (there, go, **Proxy**).
6. **The claim.** On one replica, concurrent misses of one artifact share one fetch. Across
   replicas, the fetch takes a `fetch_claims` row keyed by repo, package path and tag (the
   plugin's `EscapeName` and the profile's `Tag`). A fresh claim of another replica: the request
   waits, looking the version up in the index after 250 ms and then twice as long each time, at
   most 2 s apart, until the version appears (step 3), the claim is gone without it (this
   request takes the claim, once), or the claim goes stale (it takes it over). The claim beats
   every 30 seconds and is stale 2 minutes after its last beat.
7. **The download.** First, a name the registry does not take (`provider.Capabilities.CheckName`:
   the depth or the length of its OCI repository; and `CheckNew` for a package the index does
   not have: Quay's `…/build`, #662) stops the fetch before any request (`403` naming the limit,
   §6; an audit row `proxy.reject`, #599): ingest would not publish it, and the upstream is not
   at fault. The file the entry lists (npm: the tarball; maven: the file asked,
   a version of its own, manifest-profile.md §4.2; an entry lists one) is
   requested from the upstream (§9.2), and its body streams into an upload session of the
   registry through the one write path, as a client's upload does (`Publisher.UploadStream`,
   [ADR 0014](../adr/0014-uploads-stream-into-the-registry.md)): ingest computes sha256 and the
   checksums the plugin needs, the plugin's inspector reads it as it passes, and the fetcher
   hashes it with the algorithm of step 8. Nothing of it is written to a disk. A
   `Content-Length`, or a body, above the repo's `policy.maxFileSize` or the registry's
   `capabilities.maxBlobSize` stops the fetch (`403`, §6; an audit row `proxy.reject`). An
   upstream `404` or `410` makes the name's row stale (§4.3).
8. **The check.** The strongest checksum the entry gives (sha512, then sha256, then sha1) must
   match the bytes, which the fetcher knows when the body ends, before the session is closed.
   A mismatch refuses the fetch: the session is cancelled and nothing is stored, an audit row
   `proxy.reject` and a warning name both values. A body that the plugin's inspector refuses
   before its end is read to it, so that bytes other than the upstream's are refused for their
   checksum. An entry without a checksum is refused the same way, before the file is asked,
   unless the format takes that file unchecked, as its ADR says (maven: a signature whose
   upstream publishes no `.sha1`, ADR 0013, Amendment): such a file is stored as the upstream
   served it, bounded as in step 7.
9. **The ingest.** The plugin builds the upload from the streamed file as it would a client's
   (`Plugin.Build`, from what its inspector read), with `StreamUpload.Origin` set (§10), and
   `Publisher.UploadStream` runs with the principal of the request: Build, Validate, the tag
   claims, the close of the session, the push of the manifest, the index rows, the audit row
   `proxy.fetch` instead of `push`, as for any upload. The manifest carries
   `lajstrom.origin.url`, `lajstrom.origin.checksum` but on a file fetched unchecked, and no
   `lajstrom.uploaded-by`
   (manifest-profile.md §3.1). An artifact that Validate refuses is `proxy.reject` and `502`:
   the upstream served it, the client did nothing wrong. A tag that holds other bytes keeps
   them (ADR 0005): the repo serves what it holds, and the change upstream is logged at warn.
   A refusal, a body the upstream cuts short, and a failure of the registry cancel the session:
   nothing of the fetch is stored.
10. The claim is released whatever the outcome; on success the file is served from the
    registry as in step 3.

The fetch runs on a context of its own, bounded by the upstream's timeouts and the server's
shutdown, so that a client that disconnects does not cancel it for the requests that wait on
it. It holds a connection to the upstream and an upload session of the registry, and no
temporary file; `server.maxConcurrentUploads`, which counts the requests that upload, does not
count it.

### 5.1 Prefetch

A prefetch fetches the versions of a list of names into a proxy repo before a client asks for
them, through the steps of §5. It is how packages move from another registry (#441): a proxy
repo whose upstream is the old registry, a prefetch of its names, and then the upstream switched
off (§4.4). It is `POST /api/v1/repos/<format>/<repo>/prefetch` (http-routing.md §6) with
`manage` on the repo (rbac.md §7), of a format whose plugin has the hook of §10
(`format.Prefetcher`; npm). An `oci` proxy, which has no plugin, takes images instead of names,
and the core answers it (§11.10).

1. A repo that is not a proxy is `400`, and so is a format without the hook, but `oci`. An
   offline repo (§4.4) is `409`: it asks its upstream nothing.
2. For each name: the lists (§3), then the documents of the hook's kinds, read as §4.2 reads
   them: used while fresh, else asked again. The first kind lists the entries (npm: the full
   packument); the others are read so that the repo keeps them when it goes offline (npm: the
   abbreviated packument, which `npm install` asks for). A name the lists refuse, one the
   upstream does not have, one whose first document lists no version, and one whose first
   document cannot be had, is one `failed` result with the status of §6. Another kind that
   cannot be had is a `failed` result of the name too, after its entries. The other names go
   on.
3. The versions it takes: with `allVersions`, every entry of the document. Without it, the
   entries of the versions that the document's pointers name (npm: the targets of its
   dist-tags); when they name none of the listed versions, the newest entry by publish time.
4. Each entry runs §5 from step 3, as a miss of its first file would. A version the repo holds
   is `held`, and nothing else happens. Otherwise come the claim, the download, the check and
   the ingest, with the principal of the request, its audit rows `proxy.fetch` and
   `proxy.reject`, and its statuses. One request fetches at most 4 entries at a time.
5. The answer is `200` with one result per entry, and one per name that failed before its
   entries, in the order of the names: `fetched`; `held`; `shared`, fetched meanwhile by
   another request or replica; or `failed`, with the status a request of the file would have
   had and its message. A request whose client goes away fetches no further entry; a fetch that
   has started ends (§5).

A prefetch is idempotent. Run again, it finds held what it fetched, at the cost of an index
lookup per entry, and it fetches again what failed. It takes 1 to 100 names a request; a client
sends a long list in batches (`lajstrom admin repo prefetch`). It reads no list of every name of
the upstream: npm has no standard one, and the operator makes the list (docs/migrating.md).

## 6. Errors

| The upstream, or the fetch | A document | A file |
| --- | --- | --- |
| answers | served (§7) | ingested, then served |
| a name outside the lists | `403` naming the list and the pattern; through a group, the member does not have it | the same |
| offline and nothing held | `404` | `404` |
| `404`, `410` | `404`; an `absent` row | `404`; the name's row made stale |
| `401`, `403` (Lajstrom's own credentials) | the cached row, else the held versions, else `502` | `502`; logged at error |
| on an `oci` proxy, `401`, `403` on a repository read after a token was granted, or any `401`, `403` of an upstream without credentials (§11.7) | `404`; an `absent` row | `404` |
| `429` | the cached row, else the held versions, else `503` with `Retry-After` (the upstream's, at most 60 s; 5 s without one) | `503` with `Retry-After` |
| `5xx`, a connection or TLS error, a refused redirect (§9.2), a document too large or unparsable | the cached row, else the held versions, else `502` | `502` |
| a timeout (§2.1) | as above, `504` | `504` |
| a name the registry does not take (`Capabilities.CheckName`, #599; `CheckNew` for a new package, #662) | | `403`, naming the limit, before any download; `proxy.reject` |
| a file above `maxFileSize` (else the format's default) or `maxBlobSize` | | `403`, naming the bound; `proxy.reject` |
| a checksum mismatch; an artifact Validate refuses | | `502`; `proxy.reject` |
| the registry or the index during the ingest | | as for an upload (layout.md, `StatusOf`) |

"The held versions" is the document rendered from what the repo holds (§7) when there is at
least one; otherwise the status of the row. A message names the upstream by its `name`, never
its URL, a credential or a body the upstream sent. A format answers in its own error form
(npm's JSON `error`) with these statuses.

## 7. What a proxy serves

The plugin renders a proxy's document from the cached upstream document and the versions the
repo holds (§10, `RenderProxy`), and it is kept in `index_cache` as a hosted repo's is:

- While the upstream answers, its listing is the listing: a version that the repo holds and the
  upstream no longer lists is not listed, so resolvers do not choose it, and its file stays
  downloadable at its URL, so lockfiles keep working.
- For a version the repo holds, what the index says of the bytes (checksums, size) wins over
  the upstream's document: the client checks what it is served.
- Every link to a file names this repo (or the group the request came through, §8), under
  `server.externalURL`, or relative to the document as a hosted repo's (pypi); a client never
  gets an upstream URL.
- Without a document (offline, or the upstream down and no row), the plugin renders what the
  repo holds, as a hosted repo's document.

## 8. Groups

This section is the groups of the formats that have a plugin. A group of `oci` repos is §12, and
of this section only §8.5 holds for it. A group of apt repos, whose members are hosted repos, is
§8.6.

### 8.1 Resolution

A request on group `G` for name `N` asks the members of `G` in order. A member takes part unless
it is hidden (§8.2). The hosted member answers from its index; a proxy member as a proxy does
(§4, §7), and a name outside its lists (§3) is one it does not have, with every request it makes upstream counted as its own, not the group's.

A proxy member that fails for `N` (§6: its upstream errs, and it has neither a row nor a held
version) does not take part in this answer, and the failure is logged at warn with the member and
its upstream: the group answers from the members that have `N`. When none has it, the group
answers with the first such failure's status, and with `404` when no member failed.

### 8.2 Hosted names hide the upstream

When the hosted member of `G` holds `N`, that is, its index has a package of the package path
of `N` (so spellings that differ in ASCII case count, manifest-profile.md §4.1), every proxy
member is hidden for `N`: none of its versions of `N` is listed, none of its files of `N` is
served, and no request goes to its upstream for `N`. A name that matches a pattern of
`group.merge` is not hidden: its versions are merged as in §8.3.

The rule holds only while the hosted member has the name. A scope with nothing published yet,
or a package whose last version was deleted, is open to the upstream: an operator protects
internal names by `deny` on the proxy (`"deny": ["@acme/*"]`), which holds whether the hosted
member has the name or not.

### 8.3 Merging

The plugin merges the documents of the members that take part, in member order
(§10, `MergeGroup`): the union of their versions, and for a version that several members have,
the first member's entry; format-level fields (npm's `dist-tags`) by the format's rules (npm:
[http-routing.md](http-routing.md), npm, **Group**; maven: there, maven, **Group**; pypi: there,
pypi, **Group**). Every link names the group. A name that no member has is `404`. The hosted
member's document is the one its own URL serves, from its `index_cache` (under the scope of the
name's key, or the plugin's `HostedScope` of it, §10), or the plugin's `HostedDocument` for a kind
that `index_cache` does not keep (go's `.info` and `.mod`); a proxy member's is the one of §7.

A file of `N` is served by the first member taking part that holds it, or, for a proxy member
whose document lists it, fetched there (§5) and served. When the hosted member holds `N` and
not the version, the answer is `404`.

### 8.4 Writes

A write route of the format on `G` (npm `publish`, `unpublish`, `dist-tag`) is the same request
on the hosted member `H`: the ingest, the audit row and the index rows are `H`'s, with
`details.via` the group, and the permission is `H`'s (rbac.md §7). A group without a hosted
member answers a write with `405`. So does a group with more than one hosted member, which only
an apt group has (§8.6): none of them is the group's.

The read that a write of the format starts from, the format's write form of a document (npm's
`GET /<name>?write=true`, which `deprecate` and `unpublish` send back changed), is `H`'s own
document, with its links under the group, once the principal may read the group: a write sends
back what it read, and `H` takes no version of another member. Without a hosted member it is
`405`, as the write would be.

### 8.5 Caching

A group stores nothing: no `packages`, `versions`, `files`, `oci_repos`, `index_cache` or
`proxy_meta` rows. Its documents are merged on every request from the members' cached ones, so
a member's change is seen on the next request and nothing is invalidated. The `ETag` of a
group's document is the sha256 of the group's `updatedAt` and of the `sha256` of each
member document that took part, in order, so that a conditional request is answered `304`
without sending the body. The merge runs for it too in M4: `format.Proxy.Document` takes no
validator, and the merge is of documents already in memory.

A group of apt repos is the exception: it keeps what it renders (§8.6).

### 8.6 Groups of apt repos

apt has no proxy repos (§1), so an apt group's members are hosted apt repos, 1 to 16 of them,
and `group.merge` is empty: no member is hidden (§8.2). A suite is one render, whose `Release`
lists the hash of every index and one key signs (http-routing.md, apt), so an apt group has
documents of its own, rendered from its members' versions as a hosted repo's are from its own
(§10, `format.IndexGrouper`):

- The documents of a suite are rendered on the first request after a change, from the versions
  of the members in member order, and kept in `index_cache` under the group, as a hosted repo
  keeps its own (index-schema.md). An invalidation of a member's documents (its ingest, a delete,
  a reindex, a rotation of its key) invalidates the group's in the same transaction, and so does
  a change of the group's members: a member's change is seen on the next request, as through any
  group.
- What the group's `Packages`, `Sources`, `Contents-<arch>` and `Release` hold, and which member
  serves a pool file: http-routing.md, apt, **Group**.
- The group signs its `Release` with a key of its own, made on its first request as a hosted
  repo's (in the KMS of `keys.kms` when it is set), and `key.asc` is its keyring; `lajstrom admin
  key rotate --repo apt/<group>` rotates it. A member's key signs the member's documents only.
- `ETag` is the sha256 of the bytes, as on a hosted repo, and the by-hash routes serve the
  documents the group keeps: the rule of §8.5 is not used.
- A write is §8.4's: a group of one member passes it to that member, a group of several answers
  `405`.

## 9. Security

### 9.1 Who sets what

The URL of an upstream and its credentials are the operator's, in the configuration; no API call
and no role sets them (threat model S-1 stays as it is for configured URLs). The admin role
chooses the upstream of a proxy repo and the members of a group; `manage` the rest (§2, rbac.md
§7).

### 9.2 Requests to an upstream

- **Credentials** are sent only to the origin (scheme, host, port) of `upstreams[].url`. A
  redirect to another origin is followed without them. The client's `Authorization`, cookies
  and other headers are never forwarded: the request to the upstream is the fetcher's own, with
  `User-Agent: lajstrom/<version>`.
- **Redirects**: at most 5. `https` to `http` is refused (`502`), whatever the host; `http` to
  `https` is followed.
- **Addresses**: the host of `upstreams[].url` is the operator's choice and may be internal. A
  URL on any other host, from the upstream's document (pypi's files host, a CDN) or from a
  redirect, must be `https` and must resolve, when the connection is made, to public unicast
  addresses only: loopback, private (RFC 1918, RFC 4193), link-local (the cloud metadata
  endpoint), CGNAT, unspecified and multicast addresses are refused (`502`). With an egress
  proxy (§2.1) Lajstrom does not resolve the target: it refuses an address literal of those
  ranges, and the egress proxy enforces the rest.
- **What is kept**: the URL a file was asked for, before redirects, without userinfo, query or
  fragment, becomes `lajstrom.origin.url`. A redirect's target, which may be a presigned URL, is
  never stored and never logged.
- **Forwarded requests**: a request that only the upstream can answer (npm audit, go's checksum
  database, http-routing.md) is sent by the core as these rules say, below `upstreams[].url`, or
  below `upstreams[].sumdb`, whose host is the operator's choice too and gets no credentials, with what
  the plugin chose of the client's request (layout.md, `Proxy.Forward`): its body, at most
  16 MiB, without the names `deny` refuses (§3), and a `Content-Type`, never a header the
  client sent. The answer is returned to that client and kept nowhere, bounded by
  `maxMetadataSize`; an offline proxy (§4.4) sends nothing. A request that names a package
  (`ForwardRequest.Name`) is `403` when `deny` refuses it, and through a group it goes to the proxy
  members in order, and to none when the hosted member hides the name (§8.2).

### 9.3 Logs and audit

Every upstream request is logged at debug: upstream name, method, path without the query,
status, duration. A proxied ingest is logged at info and is the audit row `proxy.fetch`; a
refused one is `proxy.reject` (rbac.md §7). A credential file's content, a token and the
upstream's response body never reach a log or an error.

## 10. Plugin hooks

This section describes what a plugin provides for `proxy` and `group`. The Go shapes are
[layout.md](layout.md) §2, "Proxy and group repos": `format.Proxier` (#309), and
`format.Grouper`, a `Proxier` with `MergeGroup` (#311), and `format.HostedScoper`, a `Grouper`
whose hosted repos keep the document of a name under another scope than its key (pypi
`simple/<project>`, #68); the write target is `format.WriteTarget`. A plugin says more of its
upstream or its repos with small interfaces of their own (#1497): `format.Unchanging`, the documents
that do not change (§4.1); `format.Dater`, the document whose `Last-Modified` is when the upstream
first had a version ([policy.md](policy.md) §4); `format.HostedDocumenter`, the documents of a
hosted repo that are not in `index_cache` (§8.3). The sketch they came from:

```go
// Proxier: a format with proxy and group repos.
type Proxier interface {
    // Key is the name as the cache and the patterns see it: npm the name, pypi the PEP 503
    // name, maven groupId:artifactId.
    Key(name string) (string, error)
    // MetadataRequest is the request for the document of kind of name, relative to the
    // upstream URL, with its Accept header (npm: the abbreviated packument).
    MetadataRequest(name, kind string) (UpstreamRequest, error)
    // ParseMetadata reads the upstream's document: what to keep in proxy_meta (it may trim),
    // and the artifacts it lists.
    ParseMetadata(name, kind string, body []byte) (*UpstreamIndex, error)
    // FileRequest maps a path below /<format>/<repo>/ to the artifact and the file it asks for.
    FileRequest(path string) (ArtifactRef, error)
    // RenderProxy renders a proxy's document of name (§7): kept is nil without a document.
    RenderProxy(ctx context.Context, repo index.Repo, name, kind string, kept []byte, held []index.Version, base string) (Document, error)
    // MergeGroup merges the documents of the members that take part, in order (§8.3).
    MergeGroup(ctx context.Context, group index.Repo, name, kind string, docs []MemberDocument, base string) (Document, error)
}
type UpstreamIndex struct {
    Keep    []byte
    Entries []UpstreamEntry          // one per artifact: version and variant
}
type UpstreamEntry struct {
    Version, Variant string
    Files     []UpstreamFile         // what one fetch downloads (npm: the tarball)
    Published time.Time              // the upstream's publish time, zero when none (ADR 0008 quarantine)
}
type UpstreamFile struct {
    Name      string
    URL       string                 // absolute, or relative to the upstream URL
    Checksums map[string]string      // sha512, sha256, sha1 → lowercase hex
}
```

Policy (#101, [policy.md](policy.md) §6.1) adds `format.Trimmer`, a `Proxier` with one method; a
format whose plugin lacks it renders its upstream's versions whatever the policy says, and their
files are refused when they are asked for:

```go
// Trimmer: a Proxier whose kept documents can lose versions.
type Trimmer interface {
    Proxier
    // Trim returns kept, the document of kind of name as ParseMetadata kept it, without the
    // versions for which drop is true; kept as it is when it drops none. npm also leaves out a
    // dist-tag that names a version dropped, and moves latest to the greatest version left that
    // is not a prerelease.
    Trim(name, kind string, kept []byte, drop func(version, variant string) bool) ([]byte, error)
}
```

The rest is the core's and no plugin repeats it: the lists, the cache and its TTLs, the claims,
the upstream client, the stream and the check, the ingest call, the statuses, which members take
part in a group. The plugin's handlers ask the core for a document or a file of a repo of any
kind and do not branch on the kind; a write asks the core for its target repo (the repo itself,
a group's hosted member, or `405`).

The same contract step added: `Upload.Origin` (the URL and the verified checksum), from which
ingest writes the origin annotations and the audit row `proxy.fetch`; the index methods of
`proxy_meta`, `fetch_claims`, `group_members` and the new `repos` columns; and the sentinels
for `405`, `502`, `503` and `504` in `format.StatusOf`.

The conversion of a proxy (§2.6, #441) adds `format.Adopter`, a `Proxier` with two methods; a
format whose plugin lacks it has proxies that stay proxies:

```go
// Adopter: a Proxier whose proxy repos may become hosted repos.
type Adopter interface {
    Proxier
    // AdoptKind is the kind of the kept document AdoptOps reads (npm: the full packument).
    AdoptKind() string
    // AdoptOps returns the journal ops that give a hosted repo holding the versions held of
    // name the pointers and the deprecations of kept, and describes what it left out.
    AdoptOps(name string, kept []byte, held []string) (ops []JournalOp, skipped []string, err error)
}
```

A prefetch (§5.1, #441) adds `format.Prefetcher`, a `Proxier` with two methods; a format whose
plugin lacks it has no prefetch, and its proxies still serve misses:

```go
// Prefetcher: a Proxier whose proxy repos take a prefetch.
type Prefetcher interface {
    Proxier
    // PrefetchKinds are the kinds of the documents a prefetch reads: the first lists the
    // entries it fetches (npm: the full packument), the others it keeps for offline (npm: the
    // abbreviated packument).
    PrefetchKinds() []string
    // Pointed returns the versions that the pointers of a document of kind of name, as
    // ParseMetadata kept it, name (npm: the targets of its dist-tags).
    Pointed(name, kind string, kept []byte) ([]string, error)
}
```

A format whose groups have documents of their own (apt, §8.6) has `format.IndexGrouper` instead
of `Grouper`, with one method; a format has the kind `group` when its plugin implements either.
`format.CachedDocument` renders a group's scope with it, from the group's members, and keeps the
documents under the group; the core does not serve such a group, and the plugin's handlers serve
it as a hosted repo, a file from the first member that holds it:

```go
// IndexGrouper: a format whose groups render documents of their own from hosted members.
type IndexGrouper interface {
    // RenderGroupIndex renders every document of scope of group from the versions of its
    // members, in member order, as RenderIndex renders a hosted repo's (apt: http-routing.md,
    // apt, Group).
    RenderGroupIndex(ctx context.Context, group index.Repo, members []index.Repo, scope IndexScope, st index.Reader) ([]Document, error)
}
```

## 11. `oci` proxy repos

[ADR 0018](../adr/0018-oci-proxy-repos-pull-through-from-any-registry.md). An `oci` proxy pulls
through from any registry of the distribution API: `docker pull <lajstrom>/oci/<repo>/<path>:<tag>`
asks the upstream for `<path>:<tag>` on a miss and keeps what it fetched in the backend at the
repo's OCI name of `<path>` (http-routing.md §2). It has no plugin and no format routes: the core
answers it on `/v2` (http-routing.md §6). §3's lists, §4's TTLs, negative rows and offline mode,
§5's claims, §6's statuses and §9 hold, with the changes below. What it keeps is the upstream's
bytes: no manifest of the profile and no `lajstrom.origin.*` annotation, which would change a
digest the client asked for (manifest-profile.md §3.1 does not apply).

### 11.1 The upstream

`upstreams[].format: oci` names a registry by the root URL of its API (§2.1). Lajstrom asks it
through the generic provider's client, read-only: its retries (but for the revalidation of a
tag with a row, §11.4) and its circuit breaker, no instance prefix, no capability probe. Its
authentication is the upstream's own:

- none: anonymous, with an anonymous bearer token where the registry asks for one;
- `auth.username` with `auth.passwordFile` or `auth.passwordEnv`: Basic where the registry asks
  for it, and the credentials of its token realm;
- `auth.tokenFile`: a static bearer token;
- `auth.ecr`: Amazon ECR's authorization token, which `GetAuthorizationToken` gives the AWS
  SDK's default chain of credentials (the environment, the shared profile, web identity as with
  IRSA, the container or instance role), as `registries[].type: ecr` gets it: Basic
  `AWS:<token>`, replaced an hour before its 12 hours end. The region is `auth.ecr.region`, else
  the one in the URL's host, else the SDK's; AWS documents the token as valid for every registry
  of the region that the principal may read;
- `auth.gcp`: an access token of the workload's service account from the GCP metadata server
  (GKE Workload Identity, Compute Engine, Cloud Run): `GET
  /computeMetadata/v1/instance/service-accounts/default/token` with `Metadata-Flavor: Google`,
  at `169.254.169.254` or at the host of `GCE_METADATA_HOST` as Google's libraries read it, never
  through an egress proxy. Basic `oauth2accesstoken:<token>`, replaced 4 minutes before it
  expires, or at half its life when it lives less than 8.

A cloud credential is taken from its cache by every request that answers a Basic challenge and by
every token request, so a replaced one goes out from the next request on, without a `401` first.
A refresh that fails leaves the current one in use until it expires, logged, and asked again at
most once a minute (ECR) or every 10 s (GCP). One that cannot be had fails the request as a `401`
of Lajstrom's own credentials does (§6): the cached row, else `502`, logged without the token. A
key of a Google service account is not a cloud credential here: `auth.username: _json_key` with
the key file as `auth.passwordFile` is Basic, which Artifact Registry and Container Registry
take.

A bearer challenge is answered at its realm when the realm is on the upstream's host name, or
over `https` on a host of `upstreams[].tokenRealmHosts` or of the vendor table (`auth.docker.io`
for `registry-1.docker.io` and `docker.io`); any other realm is `502`, naming its host. The
credentials go to the upstream's origin and to that realm only. A manifest or a blob that the
upstream redirects to another host (registry.k8s.io's regional mirrors, a CDN, object storage) is
followed without them, over `https` only and to public addresses only, as §9.2 says of a URL on
another host. Not in this version: federation into GCP from outside it (a workload of AWS or of
an OIDC issuer reading Artifact Registry), and ECR Public with credentials.

### 11.2 Names, lists and limits

The path below the repo is the upstream's repository, `library/nginx`: the lists of §3 match it
as a name, `*` within a component. Before any request to the upstream, in this order: the lists
(`403 DENIED`); `Capabilities.CheckName` of the backend on the repo's OCI name of the path, and
`Capabilities.CheckNew` when `oci_repos` does not have it (`400 NAME_INVALID`, naming the limit:
Quay's `…/build`, `capabilities.buildRoutes`, #662); offline mode (§4.4). A backend that refuses
the name of a push by a rule the capabilities do not say is a `4xx` that names the backend and an
audit row `proxy.reject`, never a `500`.

### 11.3 What is kept, and where

Every `proxy_meta` row of an `oci` proxy has the path as its name, but `oci.holders`, which is
the repo's and named `""` (index-schema.md):

| Kind | Content | Written when |
| --- | --- | --- |
| `oci.tag:<tag>` | `{"digest", "mediaType", "size"}` of what the upstream's tag names, and `"pushed"` once the tag was pushed to the backend at that digest (§11.6); the digest is also the row's `etag`; `absent` for a tag the upstream does not have | the tag is resolved upstream (§11.4), and pushed |
| `oci.manifest:<digest>` | the exact bytes of a manifest or an index, checked against the digest; `absent` for a digest the upstream does not have | it is fetched (§11.4) |
| `oci.ref:<digest>` | `{"mediaType", "size", "parents", "tags"}`: what a manifest or an index at the path says of a blob or a child it lists, the digests of the manifests and indexes that list it, and the upstream's tags seen naming it, whose push follows its own | a manifest or an index that lists it is fetched; a tag that names it is resolved |
| `oci.held:<digest>` | empty | the backend holds the blob, or the manifest or index under its keep-tag (§11.5) |
| `oci.holders:<digest>`, named `""` | `{"paths"}`: up to 8 paths of the repo where the backend holds the blob, the newest last | the blob becomes held at a path (§11.5, step 2) |
| `oci.fixed-tags` | empty | the backend refused to move a tag of the OCI repository (§11.6) |

The backend holds the blobs that were asked for, the blobs of each platform that a client
pulled (§11.5, step 5), each manifest whose blobs it holds and each index whose children it
holds, every one under its keep-tag (§11.6), and the upstream's tags where it lets tags move. A
row is fresh for `metadataTTL`, an `absent` one for `negativeTTL` (§4.1); `present` rows stay
until replaced or purged (§4.3). The `oci.ref`, `oci.held`, `oci.holders` and `oci.fixed-tags`
rows have no TTL: they say what was listed, held or refused. An `oci.holders` row is read and
replaced without a lock, so two replicas may each lose the other's path: that costs a fetch,
never a wrong answer, since a blob is mounted only from a path that answers its `HEAD`.

### 11.4 A manifest

`HEAD` or `GET` of `manifests/<ref>`:

1. **A tag** is the digest of its `oci.tag` row while the row is fresh, with no request. An
   expired row, or none, is revalidated with a `HEAD` of the tag upstream: the same digest moves
   `checked_at`, another replaces the row, and a tag the upstream does not have is an `absent`
   row and `404 MANIFEST_UNKNOWN`. The `HEAD` of a tag that has a row is sent once, without
   retries, within `upstreams[].revalidateTimeout` (5 s by default) for the whole of it, its
   token round trip included; the `HEAD` of a tag without one has the upstream's `timeout` and
   `retries`. A tag of the keep-tag form (§11.6) is `404`.
2. **When the upstream fails or does not answer within the budget** of step 1 (no answer,
   `429`, `5xx`, §6), the row is used however old: containerd, which waits 30 s for the
   response headers, gets it in time. Without a row, the tag the backend holds answers, unless
   the repository has an `oci.fixed-tags` row: its backend tags are stale. Without either, the
   status of §6: `503` with `Retry-After` for a `429`, `502`, `504`. Offline (§4.4): the row
   whatever its age, else the backend's tag with the same exception, else `404`.
3. **The digest** is answered from the backend when it holds the manifest; else from its
   `oci.manifest` row; else, unless offline, it is fetched: a `GET` of the digest upstream, under
   the claim (repo, path, digest) of §5 and once per replica. The bytes must have the digest and
   be at most `server.maxManifestSize`; a manifest the upstream answered by tag must agree with
   its `Docker-Content-Digest` when it sends one. A mismatch is `502` and `proxy.reject`. The
   `oci.manifest` row and an `oci.ref` row per blob it lists (a manifest: its config and layers;
   an index: its manifests) are written in one transaction.
4. **The answer** carries the manifest's own media type, `Docker-Content-Digest` and
   `Content-Length`, and on a `GET` its bytes. A child of an index is fetched when it is asked for,
   so a pull of one platform fetches that platform alone. When every blob of a cached manifest is
   held, the read pushes it (§11.5, step 3), as a completion lost to a concurrent write is caught;
   and when the backend holds what a tag's row names and the row is not `pushed`, the read pushes
   the tag (§11.6). Both run in the background after the answer, once per replica: no client's
   request waits for a push.
   A `GET` of a platform's manifest answered from its row mounts the blobs it lists that the
   backend holds at another path of the repo, and fetches nothing (§11.5, step 5); a `HEAD` does
   not, nor does a `GET` of an index.

### 11.5 A blob, and the push

`GET` of `blobs/<digest>` that the backend does not hold:

1. The digest's `oci.ref` row gives its size and media type. A digest that no manifest held or
   cached at the path lists is `404 BLOB_UNKNOWN`, with no request to the upstream. A size above
   the repo's `policy.maxFileSize` or the backend's `maxBlobSize` is `403` naming the bound and
   `proxy.reject`, before the download. A `HEAD` is answered from the row, without a fetch.
2. **A mount, else a fetch.** A client keeps layers by digest across images (containerd does)
   and asks only for those it does not hold, so a layer two images share is often held at the
   other image's path only. The repo's `oci.holders` row lists where the backend holds the blob:
   the newest path but this one whose OCI repository answers a `HEAD` of it is the source of a
   mount through `internal/ingest`, `POST …/blobs/uploads/?mount=<digest>&from=<source>`, with
   no byte moved, read back as a commit is. It asks nothing of the upstream, so an offline repo
   mounts too (§4.4 sends no request to the upstream; the backend is not one). A backend that
   opens a session instead, which is cancelled (`202`: Nexus's `docker` format, JFrog, ECR
   without `BLOB_MOUNTING`, [quirks.md](../registries/quirks.md)), or that fails, gets the blob
   fetched; offline, it is `404 BLOB_UNKNOWN`. A mount is the result `mounted` of
   `lajstrom_proxy_fetches_total` and a log line that names its source; like a fetched blob, it
   has no audit row of its own.

   The fetch: under the claim (repo, path, digest), the blob is asked of the upstream and
   streamed into a backend upload session, hashed on the way, and committed with its digest
   ([ADR 0014](../adr/0014-uploads-stream-into-the-registry.md)); nothing is spooled. Bytes
   whose digest or size differ are not committed: `502`, `proxy.reject`. The `oci.held` row
   follows the commit or the mount, and the path joins the blob's `oci.holders` row. While the
   copy runs, the other `GET`s of the blob without `Range`, on any replica, get a transit (§11.8);
   a request beyond the transits' cap, a `Range` request and a `HEAD` wait as §5, step 6, says, and
   are served from the backend.

   **A body that breaks is resumed.** A read of the upstream's body that fails before the last
   byte (a connection reset or closed, a body cut by `upstreams[].timeout`, §2.1), or a body that
   ends short, is not the end of the fetch: the blob is asked again with
   `Range: bytes=<n>-`, `n` the bytes read, redirects and credentials as for the first `GET`,
   and the copy goes on in the same stream. The backend's upload session and the tee (§11.8) see
   a pause, and the digest and size are checked over the whole blob. Only a `206` whose
   `Content-Range` starts at `n`, of the blob's size, continues it; a `200` or a `206` that starts
   elsewhere fails the fetch as a broken body does. Each resume is logged with the offset. A
   resume after a body that got no byte since the previous one waits the retries' backoff, and
   more than `upstreams[].retries` of them in a row fail the fetch; a resume after progress is
   not otherwise bounded. Neither the claim nor the session is given up meanwhile; a resume does
   not survive the replica (its state is in memory).
3. **The completion.** Each manifest of the blob's `oci.ref` parents whose every blob is held is
   pushed by digest under its keep-tag; then each index that lists such a manifest, once every
   child is held; then the upstream's tags that name what was pushed (§11.6). Every push goes
   through `internal/ingest`, waits for the visibility barrier, records the OCI name in
   `oci_repos`, and writes the audit row `proxy.fetch` with `details.upstream` and `details.ref`
   (the digest, and the tag of a tag push).
4. The claim holder is answered from the stream as it goes into the backend, and a `GET` without
   `Range` that does not hold the claim, while the copy runs, by a transit (§11.8); every other
   request from the backend.
5. **A platform a client pulled is held whole.** Since a client asks only for the layers it does
   not hold, an image whose layers it holds from another image would never be held whole at its
   path. So every blob a platform's manifest lists is made held at the path, whatever layers the
   client asks for, in the background and never before an answer, in two parts:
   - **The mounts.** Once a `GET` of the manifest was answered from its row (§11.4, step 4),
     each blob the backend does not hold at the path is mounted as step 2 says, offline too.
     Nothing is fetched from the upstream.
   - **The fetches** start once a client asked, with a `GET`, for one of the manifest's layers at
     the path: a blob it lists in `layers`, not its config. A `GET` that is not a pull
     (Renovate, Dependabot, `crane manifest`, `skopeo inspect`) reads a manifest and maybe its
     config, never a layer. A layer that another manifest cached at the path lists too (two
     versions that share a base layer) does not tell which one is pulled, and starts neither;
     the pulled one's own layers do.
   - Then, unless the repo is offline, each blob still missing waits: a replica fetches at most
     4 such blobs at once, and only once none of its clients asked for a blob of the path for 10
     seconds, at the latest 5 minutes after the `GET` of the layer that started the fetches, so
     that a client's own requests take their claims first and get the tee (§11.8);
   - right before its fetch, the blob is looked at again, since a client or the completion at
     another path may have made the backend hold it meanwhile: held at the path, or mounted as
     step 2 says, it is not fetched;
   - otherwise the completion takes the repo's claim of the digest, (repo, `""`, digest), then
     fetches the blob as step 2 does, under its claim (repo, path, digest). The completions at
     two paths that share a blob, on one replica or several, thus fetch it once: the one that
     waits on the repo's claim mounts the blob once the other's copy is committed. The replicas
     fetch a blob of one path once between them (INV-31), and a client that asks for it
     meanwhile waits on that fetch as on any other. A client's miss does not take the repo's
     claim;
   - a blob above the repo's `policy.maxFileSize` or the backend's `maxBlobSize` is left out,
     with no `proxy.reject`, and the manifest stays incomplete;
   - each blob held pushes what became complete (step 3); each one fetched is the result
     `completed` of `lajstrom_proxy_fetches_total`.

   It is never done for the other platforms of an index, nor on a `HEAD`. It is what a pull
   costs: for each platform a client pulled, every layer of that platform, though no client
   asked for some of them. A `GET` of a platform's manifest that is not a pull
   (`crane manifest`, Renovate reading an image's labels) costs mounts only: point 1, option C of
   ADR 0018, rejected there for what such a `GET` would copy, is taken for a platform a client
   pulled (#876). A layer the backend holds nowhere and that no client asks for, because the
   nodes got it from outside Lajstrom, stays out until a client asks for a layer of that
   platform, or until a prefetch fetches it (§11.10).

A blob that the backend held and lost, to a garbage collection of a blob no pushed manifest named
yet, is fetched again on its next miss.

### 11.6 Tags

- **The keep-tag.** Every manifest and every complete index Lajstrom pushes is pushed under the
  tag `_keep.<algorithm>.<encoded>` of its digest (`_keep.sha256.<64 hex>`), cut to 128
  characters: written once, never moved, never shown by `tags/list`, clear of the referrers tag
  schema `sha256-<hex>` (manifest-profile.md §6). The collection of untagged manifests leaves it,
  so a digest that clients pin stays when an upstream tag moves on.
- **Live tags.** Where the backend lets tags move, the upstream's tag is pushed once what it
  names is held: the manifest, or the index with every child. When the upstream moves the tag and
  the new manifest or index is held, it is pushed again. A tag whose index is not complete stays
  in `proxy_meta` only, until it is.
- **The lock of a tag.** Every push of an upstream tag holds the lock of (repo, path, tag)
  across replicas, the referrers lock (index-schema.md, Coordination) of the path's OCI
  repository and of the digest of `oci.tag:<tag>`, and inside it the tag lock of the digest it
  pushes; a replica holds one such lock at a time. Under it the `oci.tag` row is read again: the
  tag is pushed only while the row names the digest and is not `pushed`, and `pushed` is then set
  on the row as it is, only while it still names the digest, its `checked_at` kept. No replica
  writes back a copy of the row read before its push, so two replicas that push one tag to two
  digests leave the backend and the row on the digest the row names last.
- **Repair.** A row marked `pushed` can still disagree with the backend: a push that landed
  after its replica lost the lock, a replica that died between its push and its record, or a tag
  moved behind Lajstrom's back. A revalidation that finds the same digest on a `pushed` row asks
  the backend for the tag, one `HEAD`, when the row's previous revalidation was in an earlier
  window of 10 minutes, and pushes the tag again under its lock when the backend names another
  digest or none; a tag that clients read is so checked about once per window, by the replica
  that revalidates it first, with no state but `checked_at`.
- **Backends whose tags do not move.** Lajstrom tells them by `Capabilities.ImmutableTags` (the
  vendor table, the probe, `registries[].capabilities.immutableTags`; on ECR an
  `imageTagMutability` of `IMMUTABLE*`), and otherwise by trying: a tag push that the backend
  refuses as a conflict (`provider.ErrConflict`: Quay's `409 TAG_IMMUTABLE`, Harbor's `412`,
  GitLab's `IMMUTABLE_TAG`, ECR's refusal) writes the repository's `oci.fixed-tags` row, since
  policies go by repository and tag pattern, and is logged at warn with the registry. From then
  on the upstream's tags of that repository stay in `proxy_meta` only, on every replica; a purge
  of the cache (§4.3) tries once more. The read that met the refusal is answered from the rows;
  the tags pushed before it keep their first digest in the backend and answer nothing (§11.4,
  step 2). Zot behind a policy without `update` answers `403 DENIED`, which reads as refused
  credentials: its operator sets `capabilities.immutableTags: true`.
- **The exception, and its bounds.** This is the one place where Lajstrom moves a tag: only in an
  `oci` proxy repo, only one of the upstream's tags, only to a digest the upstream named for it
  and the backend holds. It never moves a keep-tag, a tag of a hosted or managed repo, or a tag on
  a conflict with a client's push.
- `tags/list` of an `oci` proxy is the backend's, without the keep-tags.

### 11.7 Docker Hub

- **`library/`.** On an upstream with `dockerHub` (§2.1), a path of one component is
  `library/<path>` on every `/v2` route, where the facade splits the name: `oci/hub/nginx` and
  `oci/hub/library/nginx` are one repository, stored once, as `library/nginx`.
- **A repository that does not exist.** Docker Hub and quay.io grant an anonymous token without
  the `pull` action for it and then answer the read `401`, as for a private one; ghcr.io refuses
  the token, `403 DENIED`. A `401` or `403` of a repository read after a token was granted is
  `404` with an `absent` row; a refused token request, a wrong password, stays `502`. On an
  upstream without credentials, any `401` or `403` is `404`.
- **Rate limits.** A tag is revalidated with `HEAD`, which Docker Hub does not count, and a
  manifest or a blob the backend or the cache holds is never asked for with `GET`: a cold pull
  costs Docker Hub one counted pull per manifest fetched, the index and each platform pulled, and
  revalidation none. The `ratelimit-limit` and `ratelimit-remaining` headers of any upstream feed
  the gauges `lajstrom_proxy_upstream_ratelimit_limit`, `_remaining` and `_window_seconds` per
  upstream, the window read from `w=` and never assumed; below 10 % remaining, a warning. A
  `429` serves the stale row (§11.4, step 2), otherwise `503 TOOMANYREQUESTS` with `Retry-After`
  (the upstream's, at most 60 s; 5 s without one). Every replica behind one egress address shares
  one anonymous budget; an upstream credential raises it.

### 11.8 The verified tee

The request that holds a blob's claim (§11.5, step 2) is served from the upstream's bytes as
they go into the backend, an exception to §5's "served from the registry" so that a large layer's
first byte does not wait for its whole copy (containerd cancels a pull that gets no byte for
`image_pull_progress_timeout`, 5 minutes by default):

1. Only a blob whose digest and size a held or cached manifest gives tees: the `Content-Length`
   is known. A `Range` request, and every request that waits on the claim (rule 5), are served
   from the backend once the blob is held.
2. The last byte is held back, as INV-40 does on a download, until the bytes have the digest
   **and** the backend has committed the blob. No client completes a blob the backend does not
   hold or whose bytes are not its digest; a refusal aborts the connection, and the client tries
   the layer again.
3. The copy never waits for the client: the client reads through a bounded buffer of a few MiB
   and is dropped, its connection aborted, when it falls behind or leaves; the fetch goes on.
4. Nothing is kept outside the registry but that buffer
   ([ADR 0001](../adr/0001-oci-registry-as-sole-storage.md)).
5. **The transit.** containerd also gives up on an answer whose headers take 30 s
   (`ResponseHeaderTimeout`, which `hosts.toml` cannot change), and an ingress after 60 s, so a
   request that does not hold the claim is not made to wait for the commit. While the claim's
   copy runs, under this replica's flight or another replica's claim, a `GET` without `Range` of
   the blob opens a `GET` of its own from the upstream, with the redirect, credential and digest
   rules of the fetch and its resumes (§11.5, step 2), and streams it to its client:
   - its last byte is held until the bytes have the digest; other bytes abort the connection and
     write `proxy.reject`, as rule 2 says of the tee;
   - it writes nothing anywhere: the backend gets the claim holder's one copy, and the transit
     costs one more transfer from the upstream;
   - `upstreams[].maxConcurrentTransits` caps the transits of one blob on a replica: unset or
     `-1`, no cap (the default, as distribution's proxy serves a blob in flight from the remote);
     `N`, at most `N`, and a request beyond them waits for the copy; `0`, none. With several
     replicas the cap is per replica;
   - an upstream that does not answer the transit's `GET` leaves the request waiting for the
     copy;
   - each transit is the result `transit` of `lajstrom_proxy_fetches_total`, or `error`, and a
     log line.

   Once the blob is held, every request is served from the backend.

### 11.9 What an `oci` proxy does not do

A group of `oci` repos has an `oci` proxy as a member as §12 says. A client's `PUT` of a manifest
that is not a referrer is `405 UNSUPPORTED`; referrers, their blob
uploads and deletes are as on a hosted `oci` repo (http-routing.md §6). Nothing but `oci_repos`
is indexed of what the backend holds; reindex rebuilds those rows from the backend's catalog or
`oci_repos`, and neither reads nor writes `proxy_meta`.

### 11.10 Prefetch

A prefetch (§5.1, [#886](https://github.com/lajstrom/lajstrom/issues/886)) of an `oci` proxy
fetches images before a client pulls them: before a rollout over a poor link to the upstream, so
that the nodes are then served from the backend whatever the link does, or before the upstream
is switched off (§4.4). It is `POST /api/v1/repos/oci/<repo>/prefetch` (http-routing.md §6),
with `manage` on the repo (rbac.md §7), and the core answers it as it answers `/v2`:

```json
{"images": ["library/nginx:1.27", "bitnami/redis@sha256:…"], "platforms": ["linux/amd64", "linux/arm64"]}
```

1. **The request.** `images` holds 1 to 100 references below the repo, as a client names them:
   `<path>[:<tag>][@<digest>]`, `latest` without a tag or a digest, the digest when both are
   given (as `docker pull` does), and on a Docker Hub upstream a path of one component is
   `library/<path>` (§11.7). `platforms` holds `<os>/<architecture>[/<variant>]`, compared as
   containerd normalises them: `linux/arm64/v8` is `linux/arm64`, `linux/arm` is
   `linux/arm/v7`, `linux/amd64/v1` is `linux/amd64`. A body with `names` or `allVersions`, a
   platform that is not that form, or no image is `400`; a repo that is not an `oci` proxy is
   `400`, an offline one `409` (§5.1, step 1).
2. **Each image goes the way a pull goes**, with the principal of the request, its claims and
   its audit rows `proxy.fetch` and `proxy.reject`:
   - the path as `/v2` checks it (http-routing.md §2), the lists and `CheckName` or `CheckNew` (§11.2);
   - the tag (§11.4, steps 1 and 2): its row while it is fresh, else a `HEAD`, and the row
     however old when the upstream fails;
   - what the tag or the digest names (§11.4, step 3): the backend's, else the cached row, else
     fetched under its claim (repo, path, digest);
   - for an index, the manifest of each platform of `platforms` that it lists, the same way.
     `platforms` is required for an index: without it the image is one `failed` result, `400`,
     whose message lists the index's platforms, since an index of eight platforms would cost
     eight counted pulls on Docker Hub and the room of eight in the backend. A platform the index
     does not list is a `failed` result, `404`; an attestation manifest (`unknown/unknown`) is
     fetched only when named. A reference that names a manifest takes no `platforms`: it is
     fetched as it is;
   - every blob of a manifest the backend does not hold, config and layers (§11.5, steps 1 and
     2): held at the path, else mounted from another path of the repo, else fetched under its
     claim (repo, path, digest), streamed into the backend and checked, without a tee. A blob
     that one request lists at two paths is fetched once and mounted at the other, where the
     backend mounts. A manifest the backend holds has its blobs (§11.5, step 3), and they are
     not looked at;
   - the completion (§11.5, step 3) before the answer: each manifest whose blobs are held is
     pushed under its keep-tag, an index once every child is held, and the upstream's tag where
     the backend lets it move (§11.6). An index whose platforms are not all fetched is not
     complete: it and its tag stay in `proxy_meta`, from where the repo answers them, offline
     too (§11.4, step 2).
3. **At most 4 at a time.** One request resolves at most 4 images at a time, and then fetches
   at most 4 blobs at a time. The fetches run as §5 says, on contexts of their own: a request
   whose client goes away starts no further image or blob, and a fetch that has started ends.
4. **The answer** is `200` with the results in the order of the images. For each image:
   - one result for what the reference names, `kind` `index` or `manifest`, with its `digest`;
   - one for each platform of an index, `kind` `manifest`, with its `platform` and `digest`;
   - one for each blob that was not held, `kind` `blob`, with its `platform` and `digest`;
   - or, for an image that failed before what it names was known, one result without `kind`.

   Each is `fetched`; `held`, the repo had it and nothing was asked of the upstream for it (a
   blob mounted from another path included); `shared`, fetched meanwhile by another request or
   replica; or `failed`, with the status a pull would have had (`400`, `403`, `404`, `502`;
   `503` with `retryAfter`, in seconds, for the upstream's `429`; `504`) and its message. A
   manifest is `failed` when one of its blobs is, `fetched` when this request fetched it or one
   of them, else `shared` when another did, else `held`. `bytes` is what this request got from
   the upstream, for a manifest with its blobs.

A prefetch is idempotent: run again, it finds held what it fetched, at the cost of the tag's row
(a `HEAD` once it expired) and a lookup of the backend per manifest, and it fetches again what
failed, which a broken body resumes within its fetch (§11.5, step 2). On Docker Hub a cold image
costs one counted pull for its index and one per platform (§11.7): 50 images of two platforms are
150, above the anonymous 100 an hour. A `429` is a `failed` result, `503`, and the client sends
those images again later (`lajstrom admin repo prefetch --failed`).

## 12. Groups of `oci` repos

[ADR 0019](../adr/0019-oci-groups-one-member-per-repository-path.md). A group of `oci` repos is
one pull address over hosted and proxy `oci` repos: `docker pull <lajstrom>/oci/<group>/<path>`.
Each path is served by exactly one member, which the group's routes choose, and that member
answers everything for it as at its own URL. It is read-only. It has no plugin: the facade
answers it on `/v2` (http-routing.md §6). §8's resolution, hiding, merge and writes do not apply
to it; §8.5 does: the group stores nothing, and reindex and the reconcile loop pass it by.

### 12.1 Members and routes

```json
{"format": "oci", "name": "all", "kind": "group", "anonymousRead": false,
 "group": {"members": ["internal", "hub", "ghcr"],
           "paths": {"internal": ["acme/*"], "ghcr": ["oras-project/*"], "hub": ["*"]}},
 "createdAt": "2026-12-01T10:00:00Z", "updatedAt": "2026-12-01T10:00:00Z"}
```

- **`members`**: 1 to 16 `oci` repos, each `hosted` or `proxy`, none twice, any number of them
  hosted. Their order means nothing to an `oci` group; it is kept so that the API, the
  `group_members` rows and the `409` on deleting a member are those of every group (§2.5).
- **`paths`** maps each member to the patterns of the paths it serves. A pattern is `<path>`,
  that path alone (`acme/api`); `<prefix>/*`, every path below the prefix, not the prefix itself
  (`acme/*` matches `acme/api` and `acme/tools/lint`, not `acme`); or `*`, every path.
  `<path>` and `<prefix>` are of the grammar of an OCI name (http-routing.md §2), and no other
  `*` is allowed.
- **Refused**, `400` naming the field, and at start, where the bootstrap creates the group
  through the API (§2.4) and a refused group stops `serve`: a member without a pattern; a key of
  `paths` that is not a member; a pattern that is not of the three forms; a pattern twice in one
  member's list; more than 256 patterns in all; **the same pattern on two members**, naming both
  (`group.paths.ghcr[0]: "*" is also group.paths.hub[0]`); `merge`. Nested patterns are not
  refused: the most specific one wins (§12.2).
- **Changes.** The admin role changes `members` and `paths` (rbac.md §7); `manage` changes
  `anonymousRead`. A `PATCH` merges `group` as RFC 7396: `members` and each list of `paths` are
  replaced whole, and a key of `paths` set to `null` is removed. The result is checked whole, so a
  `PATCH` of `members` sends the routes that go with it.

`members` are `group_members` rows; `paths` is kept in `repos.group` (index-schema.md). The
configuration's `repos[].group` takes the same keys.

### 12.2 Routing

- **The most specific pattern wins.** A path's member is the one whose pattern matching it is the
  most specific: the path itself, then the longest prefix, then `*`. No pattern is on two members,
  so one wins.
- **The path as the client sent it.** The route matches the path below `oci/<group>/`, before
  any rule of the member. A member whose upstream is Docker Hub (§11.7) then keeps a path of one
  component as `library/<path>`: docker sends `oci/all/nginx`, containerd as a mirror
  `oci/all/library/nginx`, and both reach a `*` member that is Docker Hub, which stores
  `library/nginx` once. containerd's `?ns=` is ignored, as on a proxy (http-routing.md §6).
- **No I/O.** A route is decided from the group's row and its members, after the principal's
  read on the group is checked, so a path goes to the same member on every replica whatever the
  members hold and whatever an upstream answers. A path that no route selects is
  `404 NAME_UNKNOWN`.
- **No fallback.** The member's answer is the group's: its `404`, its `5xx`, its `503
  TOOMANYREQUESTS`. Another member is never asked, and a digest is never looked up in another
  member: an index and its children, a manifest and its blobs, always come from one member.
- **The member's own rules hold.** A proxy member checks its lists (§11.2): a path they refuse is
  one the member does not have, `404 NAME_UNKNOWN` through the group. Its backend checks the
  member's OCI name of the path (`CheckName`), and an offline member is offline through the group
  (§4.4). The client's name, `oci/<group>/<path>`, is bounded at 255 bytes as every name is.
- **Internal names.** A route to a proxy sends the paths it selects upstream. Route every internal
  prefix to the hosted member (`acme/*`), and `acme` alone when it is a repository, or a `*` that
  is Docker Hub asks it for `library/acme`. The proxy's `deny` stays the guard of its own URL.
- **One mirror per registry.** The routes do not know which registry a path is from: a mirror of
  `ghcr.io` pointed at the group would send its paths without a route of their own to the `*`
  member. A group serves the internal paths and one registry, usually `docker.io`; each other
  registry is mirrored at its proxy member's own URL.

### 12.3 What a group answers

| Request | Through the group |
| --- | --- |
| `GET`, `HEAD` of `manifests/<tag>` and `manifests/<digest>` | the member's answer: a hosted member's backend; a proxy member as §11.4 says, a fetch on a miss included |
| `GET`, `HEAD` of `blobs/<digest>` | the member's: a proxy member serves only a blob that a manifest held or cached at the path lists (§11.5), with the tee and the transits of §11.8 |
| `GET` of `tags/list` | the member's list, with `n` and `last`; `name` and the `Link` name the group's path. A proxy member's is its backend's without the keep-tags (§11.6) |
| `GET` of `referrers/<digest>` | the member's, `artifactType` included; never merged |
| `GET /v2/_catalog` | to a principal who may read the group, each member's repositories (`oci_repos`) that the routes send to that member, as `oci/<group>/<path>` |
| a path no route selects, or one a proxy member's lists refuse | `404 NAME_UNKNOWN` |
| a `PUT` of a manifest, a referrer's included; every route below `blobs/uploads/`; a `DELETE` of a manifest or a blob | `405 UNSUPPORTED` with `Allow: GET, HEAD`, whatever the path, once the principal may read the group; the group's denial otherwise (rbac.md §3) |
| a mount whose `from` is a group's path | from the routed member's OCI repository when it is on the target's registry and the principal may read the group; otherwise a plain upload session |
| `/v2/token`, a scope of a group's path | `pull` at most: no action pushes or deletes through a group |

The member's statuses pass through: `404 MANIFEST_UNKNOWN` and `BLOB_UNKNOWN`, `400 NAME_INVALID`
from its backend's name check, `403` naming a size bound, `502`, `503 TOOMANYREQUESTS` with
`Retry-After`, `504` (§6, §11, http-routing.md §2 and §6).

A path routed to a proxy member behaves as at the proxy's own URL: its tags follow the upstream,
its first pull is fetched, its `tags/list` has the tags pushed to its backend only, and its
referrers are those pushed to the proxy repo. A signature for such a path is pushed to the proxy's
URL, with `write` on the proxy, and is then seen through the group; one pushed to another member
at the same path is not. A blob two members hold is held by each: §11.5's mounts stay within one
repo.

### 12.4 Permissions and audit

Read on the group is the whole permission, as for every group (rbac.md §7): the members'
bindings, deploy tokens and `anonymousRead` are not asked, and the reader needs nothing on a proxy
member for its fetches. A proxy member's fetch through the group writes the member's rows,
`proxy.fetch` and `proxy.reject`, with `details.via` the group, `oci/<group>`; the background
completion of §11.5, step 5, keeps the values of the request that started it. Reads and refused
writes write no row. The access log has the path the client sent; the routed member is logged at
debug.
