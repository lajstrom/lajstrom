# Roadmap: the first month (2026-11-06 → 2026-12-06)

- Owner: @gecube. Updated when a milestone closes; dates move only by a decision recorded here.
- Tracking: GitHub milestones M0–M6 and the issues in [`docs/plan/`](plan/). This page is the
  narrative; the issues are the truth for status.

## Goal

**v0.1.0 by Friday 2026-12-04**: a single Go binary that serves hosted repositories for six
formats (raw, pypi, apt, maven and, ahead of their milestones, npm of M4 and rpm of M6) on top of
an OCI registry (Zot and docker distribution verified in CI; the ECR adapter measured on a live
ECR, #19), with local users, tokens and RBAC, retention as a scheduled `lajstrom admin retention`
over a conditional delete API (#72), a reindex command that is proven to rebuild the index from
the registry, an OCI facade that `oras` and `cosign` can use, end-to-end tests with the real
clients, a container image and installation docs. It runs as two replicas behind one edge with
Postgres (SQLite is for a single node) and the e2e suite proves it: concurrent pushes to
different replicas, a replica killed mid-upload.

Not this month (post-MVP, tracked as `post-mvp` issues): terraform (#66), proxy and group repos
for pypi and maven (#67, #68), UI (#70), server-side multi-arch stitching
([architecture.md](architecture.md) §7, not built by #71), Harbor and GHCR adapters beyond the
spike (#73, #74), FQDN mode (#75).

On `main` already, ahead of their milestones (status of 2026-11-13): npm with its proxy and group
repos (M4, below); docker passthrough with RBAC and audit (#71), `oci` proxy repos, a
pull-through cache of Docker Hub, ghcr.io and quay.io (#442), and the Helm chart (#82), of M5;
rpm (#64) and OIDC login with groups (#69), of M6; and groups of `oci` repos (#848, no
milestone).

## Milestones

| Milestone | Due | Done when (the demo) |
| --- | --- | --- |
| **M0 — Skeleton and raw end-to-end** | Fri 2026-11-13 | `make dev-up && make run`; `curl -T file.txt http://localhost:8080/raw/assets/docs/file.txt` then `curl http://localhost:8080/raw/assets/docs/file.txt` returns the bytes; the manifest is visible in Zot with the profile annotations; `make check` and the integration job are green on SQLite and Postgres. Interfaces for plugin, provider, index and ingest merged. |
| **M1 — Facade, reindex, pypi** | Fri 2026-11-20 | `oras push localhost:8080/raw/assets/hello:1.0 …` works through the facade with a token; `twine upload` + `pip install --index-url` works; drop the derived tables, `lajstrom reindex`, every row is back (test asserts equality); `cosign sign` + `cosign verify` through the facade; the registry capability matrix is filled from spikes, not memory. |
| **M2 — apt and auth** | Fri 2026-11-27 | an Ubuntu container does `apt-get update && apt-get install hello` from `http://host/apt/ubuntu-internal jammy main` with `signed-by` our key; a user with a `writer` binding can push, a `reader` cannot, a deploy token works on one repo only, anonymous read toggles per repo; writes are in the audit log; all of it via `/api/v1` and the `admin` CLI. |
| **M3 — maven and v0.1.0** | Fri 2026-12-04 | `mvn deploy` of a multi-file artifact and `mvn dependency:get` from a clean `~/.m2`; `goreleaser` produces binaries, `ghcr.io/lajstrom/lajstrom:v0.1.0`, `docker.io/lajstrom/lajstrom:v0.1.0`, SBOM and a cosign signature; the install guide works on a fresh machine; tag `v0.1.0` with release notes. |
| Buffer | Sat–Sun 2026-12-05/06 | slack for whatever slipped; no new scope. |
| **M4 — npm: hosted, proxy, group** | Fri 2026-12-18 | A Verdaccio-style npm registry: npm, pnpm and yarn publish a scoped package to a hosted repo and install it, with a public dependency, from a clean cache through one `.npmrc` line (`registry=https://host/npm/<group>/`), the group serving the hosted repo and a caching proxy of npmjs.org; `npm login`, `dist-tag`, `unpublish`; dist-tags kept in the registry as a journal, so reindex restores them. Spec first: #302 (npm, ADR 0012), #303 (proxy and group, ADR 0013). |

**M4 status, 2026-11-11: ahead of its date.** The npm plugin, the dist-tags journal, the npm
CLI routes, and proxy and group repos are merged (#302 to #311). The demo is one script,
`make e2e E2E=npm` ([test/e2e/npm.sh](../test/e2e/npm.sh), #312), and CI runs it against Zot
and distribution. The docs are [quickstart/npm.md](quickstart/npm.md), with "Coming from
Verdaccio", and the proxy and group parts of [api.md](api.md) and
[configuration.md](configuration.md) (#313). One check is left before the milestone closes:
someone who did not write the code follows the quick start on a clean machine (#313).

**The milestones on GitHub, 2026-11-13.** M0's 18 issues are closed. M1, M2 and M4 each have one
docs issue open (#38, #49, #313). M3 has the release itself open: goreleaser (#57), the install
and deploy docs (#58) and v0.1.0 (#59). M5 has two open, both waiting for a decision (#908,
#911), and M6's 21 issues are all closed.

Priority inside a milestone: `priority/p0` issues define "done"; `p1` are planned and get cut
first if the week runs out; `p2` are opportunistic.

## Lanes

Three lanes so that two people do not touch the same packages in the same week: the lead takes
core and platform, the second contributor takes formats. A person claims from one lane as a
rule; crossing lanes is fine when the lane is empty.

| Lane | Packages | Week 1 | Week 2 | Week 3 | Week 4 |
| --- | --- | --- | --- | --- | --- |
| **core** (lead) | `cmd`, `config`, `server`, `provider`, `index`, `ingest`, `facade`, `auth`, `api`, `keys` | M0-01 skeleton, M0-03 provider, M0-04 index, M0-06 ingest, M0-08 repo API | M1-01..05 facade, M1-06 reindex, M1-13 ECR | M2-03 keys/GPG, M2-05..09 auth, API | M3-02 sessions, M3-10, M3-12 |
| **formats** | `oci/profile`, `format/*`, `testutil` fixtures | M0-02 profile, M0-05 plugin iface, M0-16 fixtures, M0-07 raw | M1-08..10 pypi | M2-01 deb parse, M2-02 apt index, M2-04 pool/upload | M3-01 maven, M3-03 deploy, M3-04 resolve |
| **platform** (lead) | `deploy/`, CI, e2e, `docs/`, release, spikes | M0-09 compose, M0-10 CI, M0-11..15 spikes, M0-17 observability | M1-11 e2e harness, M1-12 matrix, M1-15 docs | M2-10 apt e2e, M2-11 docs, M2-12 hardening | M3-05 mvn e2e, M3-06 goreleaser, M3-07 docs, M3-08 release |

## Week by week

**Kickoff, Fri 2026-11-06 – Sun 2026-11-08.** Everyone reads `docs/onboarding.md` and the
specs, installs the toolchain, claims a week-1 issue. The lead opens the skeleton pull request
(M0-01) so that by Monday there is a module to build on. Formats lane starts on the pure
packages (M0-02, M0-16), platform lane on the compose stack (M0-09) and spikes; none of these
need the skeleton.

**Week 1, 2026-11-09 – 11-13: M0.** Skeleton merged Monday; provider and index land by
Wednesday with integration tests; ingest and raw by Friday. Friday demo: the raw round trip.

**Week 2, 2026-11-16 – 11-20: M1.** Facade (proxy, hook, token, redirect) and reindex in core;
pypi in formats; e2e harness in platform. Friday demo: `oras push`, `twine`/`pip`, reindex proof,
cosign.

**Week 3, 2026-11-23 – 11-27: M2.** apt (parse, index, GPG, pool, upload) in formats; users,
tokens, RBAC, API, audit in core; apt e2e, hardening, docs in platform. Friday demo: apt-get on
Ubuntu, RBAC matrix.

**Week 4, 2026-11-30 – 12-04: M3.** maven in formats; sessions in core; release engineering and
docs in platform. Thursday: feature freeze, release candidate from `main`. Friday: v0.1.0.

## Capacity assumption and cut line

The generated effort table in [`plan/backlog.md`](plan/backlog.md) puts the `p0` set at roughly
17–23 person-days per milestone on the size scale (S = 0.5, M = 1.5, L = 4 days). The team is
two people (decision of 2026-11-06, below): the lead on core and platform, the second
contributor on formats, both with AI assistance. Two people near full time cover that; at 10–15
hours a week they cover about a quarter of it. So the plan is honest only with one of two
readings:

- **Full-time reading.** Each week ships its milestone as written. Review the actual burn on
  Friday of week 1: if M0's p0 set closed, keep the dates.
- **Part-time reading (the baseline).** The formats lane slips by one milestone: pypi lands in
  week 3, apt in week 4, maven after the MVP; v0.1.0 on 2026-12-04 then contains raw, pypi and
  apt with auth and reindex. Core and platform lanes keep their order, because facade, reindex,
  auth and release engineering are what make the thing shippable at all.

Inside a milestone the cut order is: `p2`, then `p1`, then the format of the week moves to the
next milestone. Facade, reindex, auth and the e2e harness are never cut, only re-dated. The lead
decides on Friday and records the change in this page's decision log.

The Friday review of week 1 (2026-11-13) decides which reading applies and whether M3 maven
stays in v0.1.0 or becomes the first post-MVP milestone.

**Status, 2026-11-13.** maven, npm and rpm are all on `main` already, npm with its proxy and
group repos (M4, above) and rpm from M6 (#64), so neither reading cuts a format: v0.1.0, cut from
`main`, serves raw, pypi, apt, maven, npm and rpm ([releases/v0.1.0.md](releases/v0.1.0.md),
the README's [What works](../README.md#what-works)).

## Risks and what we do about them

| Risk | Mitigation |
| --- | --- |
| ECR referrers push returns 405 (aws/containers-roadmap#2783) | M0-13 spike first; tag-schema fallback (M1-14) is the plan B; ECR adapter is p1 |
| apt signing details (InRelease, by-hash, `Acquire-By-Hash`) eat the week | M2-02/03 use a fixture repo checked with real `apt-get` in a container from day one (M2-10 harness is ready in week 2) |
| maven session semantics (checksum PUTs, partial uploads, retries) | M3-02 sessions are designed in week 3 (issue has the state machine), implemented week 4; `seal` vs `abort` policy is explicit |
| two people and their AI assistants rewrite the same package | contracts in `docs/spec/`, lanes, small PRs, draft PRs on day one, `contract` label and lead approval for interface changes |
| CI flakiness with registries in containers | pinned images, health checks, one retry at the job level only, flaky tests disabled with an issue |
| dependency licenses (GPL debian parsers) | parse `.deb` with the standard library; allowlist enforced by CI |
| scope creep from the ecosystem table | anything not in this page is a `post-mvp` issue, discussed on Fridays, not implemented |

## Decisions recorded while planning (2026-11-06)

- Format order raw → pypi → apt → maven (complexity order; apt before maven because of the
  signing work; rpm and npm after the MVP).
- Tag escape scheme changed from the draft (`_` → `_5f`, separator `__`): ADR 0005.
- No auto-creation of repos on push; one API call creates a repo.
- Maven SNAPSHOT versions are post-MVP; releases only.
- Static users from config are allowed in M1 only, replaced by the control plane in M2.
- Zot is the primary development registry; distribution is the second one in CI; ECR by spike.
- The team is two people (@gecube, @megative) and there is no chat for now: issues and
  Discussions are the only channels; a chat is added when the team grows.
- Multi-replica from day one: the server keeps no state in memory across requests; what must be
  coordinated (tag claims, upload sessions, background jobs) goes through the database. HA is N
  replicas behind one edge with Postgres. Prometheus metrics live on a separate listener
  (`server.metricsListen`), never on the public host.
- The web UI is a separate deliverable: its own repository,
  [lajstrom-ui](https://github.com/lajstrom/lajstrom-ui), built as a static bundle that an nginx
  container serves at `/ui/` behind the same edge as Lajstrom: one origin (#136). The Go server
  never serves `/ui/` and never uses cookies; the UI signs in with a personal access token, sent
  as a bearer. Object storage behind a CDN is another origin, which `server.corsOrigins` lists
  (#949). The UI is post-MVP; `GET /api/v1/info` and the version detail, the browsing set of
  #136, come before v0.1.0.

## After v0.1.0 (preview, not committed)

M4 (above, decided on 2026-11-10) is npm with its proxy and group repos. Month 2 candidates after
it, in rough order: proxy repos for pypi and maven on M4's core (#67), UI read-only
([lajstrom-ui](https://github.com/lajstrom/lajstrom-ui)), Harbor adapter (#73),
apt-transport-oci export. Docker passthrough with RBAC, rpm and OIDC, candidates here on
2026-11-10, are on `main` already.

Two milestones after M4 are open on GitHub:

- **M5 — Docker and Kubernetes**, due 2027-01-15: docker images with RBAC and audit (#71), a
  pull-through cache of Docker Hub, ghcr.io and quay.io as an `oci` proxy repo (#442), a Helm
  chart (#82), moving in from another registry (#441), Talos nodes that pull only from Lajstrom
  (#340); all five are closed. Open: `POST /v2/token` for containerd (#908) and one read
  credential for a fleet of nodes (#911), both waiting for a decision.
- **M6 — rpm and OIDC**, after M5, no date yet: rpm hosted repos with a GPG-signed `repomd`
  (#64), OIDC login with groups from claims bound to roles (#69). Both are on `main`, and every
  issue of the milestone is closed.

Go modules (#1497, [ADR 0041](adr/0041-go-modules-a-repo-is-a-goproxy.md)) are in no milestone: a
repo is a `GOPROXY`, hosted, a proxy of proxy.golang.org or a group of both, with the checksum
database passed through.
