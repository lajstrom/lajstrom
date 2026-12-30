# Architecture decision records

This directory holds the architecture decision records (ADRs) of Lajstrom: short documents that
capture one significant decision, its context and its consequences. They explain *why* the
project is built the way it is, so that later contributors do not have to reverse-engineer it.

The format is a trimmed-down [MADR](https://adr.github.io/madr/) (Markdown Architectural Decision
Records).

## When to write one

Write an ADR for a change that alters a design principle, the storage model, a public protocol or
API, the security model (RBAC, audit) or the project's legal terms, or that adds a significant
dependency. See [CONTRIBUTING.md](../../CONTRIBUTING.md#architecture-decision-records-adrs).

## How to write one

1. Copy [`0000-template.md`](0000-template.md) to `NNNN-short-title-with-dashes.md`, where `NNNN`
   is the next free number, zero-padded to four digits. Numbers are never reused.
2. Fill in context, decision and consequences. Keep it under a page; link to issues or
   discussions for the details.
3. Open a pull request with status `proposed`. The ADR is discussed in review, together with the
   code change if there is one.
4. Before merging, set the status to `accepted`, or to `rejected`: rejected ADRs are merged as
   well, so the reasoning is kept.

Accepted ADRs are not rewritten. To change a decision, write a new ADR and set the old one's status
to `superseded by NNNN`, or to `accepted; <the part> superseded by NNNN` when the new ADR replaces
a part of it only (0005). An amendment takes the place of a new ADR only when it keeps the
decision and extends it to a case the ADR did not foresee (0011, 0017): a section
`## Amendment: <title> (<issue>, <date>)` at the end, with its context and decision, the text
above it left as it was, and the status `accepted; amended … (below, Amendment)`, in a pull
request labelled `contract`. Typos and broken links may be fixed in place.

## Statuses

| Status | Meaning |
| --- | --- |
| `proposed` | Under discussion in a pull request. |
| `accepted` | In force. |
| `accepted; amended … (below, Amendment)` | In force, extended by the Amendment section at its end. |
| `accepted; <the part> superseded by NNNN` | In force, but for the part a later ADR replaced. |
| `rejected` | Considered and declined; kept for the record. |
| `deprecated` | No longer relevant, without a replacement. |
| `superseded by NNNN` | Replaced by a later ADR. |

## Index

| ADR | Title | Status |
| --- | --- | --- |
| [0001](0001-oci-registry-as-sole-storage.md) | The OCI registry is the only storage | accepted |
| [0002](0002-server-side-protocol-emulation.md) | Server-side protocol emulation, no client plugins | accepted |
| [0003](0003-license-and-contribution-terms.md) | License and contribution terms | accepted |
| [0004](0004-path-first-addressing.md) | Path-first addressing: one host, `/<format>/<repo>/` | accepted |
| [0005](0005-manifest-profile-and-immutable-tags.md) | Manifest profile: OCI 1.1 artifacts with one immutable tag per variant | accepted; the hashed path component `h0__` superseded by [0017](0017-the-grammar-of-oci-names.md) |
| [0006](0006-derived-index-and-control-plane.md) | Derived index plus a small control plane; SQLite and Postgres | accepted |
| [0007](0007-rbac-model.md) | Authentication and RBAC model | accepted |
| [0008](0008-policy-verdicts-and-enforcement.md) | Policy verdicts: deny lists, quarantine, and where enforcement lives | accepted |
| [0009](0009-encryption-at-rest-in-the-registry.md) | Encryption at rest in the registry: OCI encrypted layers, keys held by Lajstrom | accepted; amendment proposed (#114) |
| [0010](0010-bearer-token-signing-key.md) | Where the bearer-token signing key lives: the database, under the master key | accepted |
| [0011](0011-client-address-behind-a-proxy.md) | The client address behind a reverse proxy: a list of trusted proxies, nothing else | accepted; amended by #248 |
| [0012](0012-npm-profile-routes-and-dist-tags-journal.md) | npm: the profile, the routes, and dist-tags as a journal in the registry | accepted; amended by #81 (pypi yanks in the journal) |
| [0013](0013-proxy-and-group-repos.md) | Proxy and group repos: fetch on miss into the one write path, hosted names hide the upstream | accepted; `oci` proxies superseded by [0018](0018-oci-proxy-repos-pull-through-from-any-registry.md), `oci` groups by [0019](0019-oci-groups-one-member-per-repository-path.md) |
| [0014](0014-uploads-stream-into-the-registry.md) | Uploads stream into the registry: no request spool | accepted |
| [0015](0015-declarative-management-one-owner-per-object.md) | Declarative management: one owner per object | accepted |
| [0016](0016-go-the-language-of-the-network-os.md) | Go: the language of the network operating system | accepted |
| [0017](0017-the-grammar-of-oci-names.md) | The grammar of OCI names | accepted; amended for Harbor's routes |
| [0018](0018-oci-proxy-repos-pull-through-from-any-registry.md) | An oci proxy repo pulls through from any OCI registry | accepted; amended by #876, #875; groups of `oci` repos superseded by [0019](0019-oci-groups-one-member-per-repository-path.md) |
| [0019](0019-oci-groups-one-member-per-repository-path.md) | Groups of oci repos: read-only, one member per repository path | accepted |
| [0020](0020-repo-signing-keys-in-a-cloud-kms.md) | Repo signing keys in a cloud KMS: the key stays there, the database seals its name | proposed |
| [0021](0021-service-accounts.md) | Service accounts: users of kind service, with an owner and long-lived tokens | proposed |
| [0022](0022-web-ui-sign-in-with-short-lived-tokens.md) | Web UI sign-in: a short-lived DPoP-bound token from `POST /api/v1/login`, an OIDC code redeemed with PKCE | proposed; the DPoP binding and an idle bound (#1277) decided 2026-11-16 |
| [0023](0023-terraform-modules-the-repo-is-the-namespace.md) | Terraform modules: the module registry protocol, the repo is the namespace | proposed |
| [0025](0025-node-and-workload-identity.md) | Node and workload identity: client certificates and Kubernetes service-account tokens at `/v2/token` | proposed |
| [0026](0026-token-exchange-for-ci.md) | Token exchange for CI: a CI platform's OIDC token for a short-lived Lajstrom token | proposed |
| [0027](0027-inactive-users-disabled-at-authentication.md) | Inactive users: a last activity per user, and a disabling at the next authentication | proposed |
| [0028](0028-local-passwords-off-or-locked-out.md) | Local passwords: off where an IdP logs people in, else a lockout counted in the index | proposed |
| [0029](0029-administrative-access-with-a-second-factor.md) | Administrative access with a second factor: the admin role only for a web UI's OIDC sign-in | proposed |
| [0030](0030-approval-of-privileged-changes.md) | Approval of privileged changes: a second admin for what grants most, a reason with each | proposed |
| [0031](0031-export-and-retention-of-the-audit-log.md) | Export and retention of the audit log: a line per row, an ascending feed, a prune | proposed |
| [0032](0032-access-report-and-its-review.md) | The access report and its review: who has what in one document, a review as an audit row | proposed |
| [0033](0033-required-attachments-of-a-version.md) | Required attachments: a repo serves a version only with the verified attachments it names | proposed |
| [0034](0034-replacing-the-master-key.md) | Replacing the master key: the keys a process holds, the one the index names to seal | proposed |
| [0035](0035-second-admin-is-another-person.md) | A second admin is another person: no token requests, no admin's password set by another | proposed |
| [0036](0036-the-master-key-in-a-kms.md) | The master key in a KMS: a data key wrapped by a symmetric KMS key, named by its id | proposed |
| [0037](0037-asking-the-idp-again-about-each-login.md) | Asking the IdP again: each login's sealed refresh token, a refusal ends the login | proposed |
| [0038](0038-telling-the-second-admin.md) | Telling the second admin: webhook events of a request's life, a count for admins | proposed |
| [0039](0039-browsing-what-an-artifact-holds.md) | Browsing what an artifact holds: its layers, and each file in them | accepted |
| [0040](0040-conan2-hosted-repositories.md) | Conan 2 hosted repositories: immutable recipe and binary revisions in OCI | accepted |
| [0041](0041-go-modules-a-repo-is-a-goproxy.md) | Go modules: a repo is a GOPROXY, the publish a PUT of the module zip | proposed |
