# Operations

What running Lajstrom asks of an operator beyond the [configuration](configuration.md). The
dev stack is in [dev-stack.md](dev-stack.md).

## Deployment

Lajstrom runs behind an edge that terminates TLS: [reverse-proxy.md](reverse-proxy.md) has what
the edge must do (`server.externalURL`, uploads, forwarded headers, timeouts) and the rate limits
that belong there, with an nginx and a Caddy configuration.

Its index on Postgres may sit behind a connection pooler or an operator such as CloudNativePG:
[deploy/databases.md](deploy/databases.md) has what was measured behind PgBouncer and Odyssey,
the pool sizes, the idle-in-transaction timeouts that must stay off for Lajstrom's users, how a
restart and a failover look to clients, the two conditions of YugabyteDB (experimental), and
what runs on CockroachDB (experimental) and what does not.

### What Lajstrom answers browsers

Lajstrom's clients are package managers, but a person may open a URL of it in a browser, and a
browser keeps the HTTP Basic credentials it was given. So every answer of the main listener
carries, whatever its route or status (#63):

| Header | Value | Why |
| --- | --- | --- |
| `X-Content-Type-Options` | `nosniff` | a browser takes the type sent, and never guesses HTML in a file |
| `Content-Security-Policy` | `default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'` | a raw file uploaded as `text/html` or `image/svg+xml`, or a POM served as XML, runs no script, loads nothing, submits no form and is framed by no page, on the registry's own origin |
| `Referrer-Policy` | `no-referrer` | a link followed from a PyPI simple page does not send the registry's URL elsewhere |

and no `Server` header. A request that changes something (not `GET`, `HEAD` or `OPTIONS`) and
that a browser sends from another site, by its `Sec-Fetch-Site` or `Origin`, is refused with
`403` before its credentials are checked: a page an admin visits cannot submit a form to
`/api/v1` with the admin's cached credentials. Package clients send neither header and pass. An
origin of `server.corsOrigins`, a web UI served from elsewhere, passes on `/api/` as the
server's own, and gets CORS there and on `/-/version`, never with credentials
([api.md](api.md#a-web-ui-in-a-browser)); everywhere else it is refused as any other site.
`Strict-Transport-Security` is the edge's to set, with the certificate. The threat model is
[security/threat-model.md](security/threat-model.md).

## Users

Users live in the index database, not in the configuration file; [auth.md](auth.md) has the
details. Every `lajstrom admin user` command works on the database of the configuration,
without HTTP, and is audited with the source `cli`.

### The first admin

No admin password goes in the environment or the configuration ([auth.md](auth.md#bootstrap-the-first-admin)).
The first admin is made with a one-time bootstrap token that you make; `serve` never makes or
logs one:

1. **The token.** `openssl rand -hex 32`, in a secret mounted as a file (a Kubernetes Secret, a
   Compose secret), named in `auth.bootstrap.tokenFile` (`LAJSTROM_BOOTSTRAP_TOKEN_FILE`). While
   no enabled user has an admin binding, `serve` makes it valid at start on every replica, for
   `auth.bootstrap.ttl` (24 hours). Without the file, a warning at start says what to do.
2. **The exchange**, from anywhere that reaches the server:

   ```sh
   lajstrom admin bootstrap --server https://art.example.com --name admin
   ```

   It prompts for the token and the password, or takes `--token-file` and `--password-stdin`.
3. **After it**, the token is dead and `POST /api/v1/bootstrap` is `404`. Remove the secret: a
   start warns while its file exists. Check the admin with `curl -u admin
   https://art.example.com/api/v1/whoami`.

With the database at hand no token is needed: `lajstrom admin user create --name admin --admin`,
with the server's configuration, makes the admin straight in the database, after
`lajstrom migrate` or the first start of `serve`; on a database that is not migrated yet it
fails, exit status 1, saying so. The password comes from standard input with `--password-stdin`
or from a prompt on a terminal.

### A lost password

The database is the authority: whoever can run `lajstrom admin` with the server's configuration
can recover any account, with no password and no running server.

```sh
lajstrom admin user set-password alice --config lajstrom.yaml \
  --actor alice@example.com --reason "INC-4711: lost password"   # a prompt, --password-stdin or --password-file
lajstrom admin user create --name rescue --admin --config lajstrom.yaml
```

`set-password` works on a disabled user too; the old password fails at the next request on every
replica. With `auth.approval: second-admin`, the API sets no new password for a user who holds
`admin` (#1393): `set-password` is the break-glass path to one. `create --admin` makes a new
admin when every admin is lost or its password forgotten. Each writes an audit row
(`user.password`, `user.create`) by `anonymous` with the source `cli`, the host name of the
machine it ran on and the
operating-system user it ran as (`osUser`), so that a recovery shows in `GET /api/v1/audit`
afterwards. `--actor` (or `LAJSTROM_ACTOR`) adds who ran it, as your organisation names people,
and `--reason` (or `LAJSTROM_REASON`) why, a ticket, as `actor` and `changeReason`: what the
person says, which nothing checks ([rbac.md](spec/rbac.md) §6). Every command of `lajstrom
admin` that writes against the database takes both; a bastion's login profile can set the
variables once. In a container the OS user names no one: the person who ran `kubectl exec` or
created the Job is in the Kubernetes audit log, which the `host`, the pod's name, and the time
lead to. In Kubernetes, run the command in a pod with the
configuration and the database DSN of the Deployment: the image has no shell, and `kubectl exec
-i deploy/lajstrom -- /lajstrom --config /etc/lajstrom/lajstrom.yaml admin user set-password
admin --password-stdin` runs the binary itself. The Helm chart does it without `kubectl exec`:
`helm upgrade --set recovery.user=admin` runs `set-password` in a Job with a password the chart
generates into a Secret, and NOTES.txt says how to read it and how to turn the Job off again
([helm.md](deploy/helm.md#a-lost-password)).

With `auth.passwords.changeAtFirstUse`, a password set this way, or by `create`, is one the user
must change before anything else: it is `403` everywhere but the user's own change, `lajstrom
change-password` or `POST /api/v1/users/<name>/password` with `currentPassword`
([auth.md](auth.md#password-rules-your-own-password-change-at-first-use)). The admin you
recover with `set-password` changes it so first, then signs in.

The bootstrap token is not a way back in: it is valid only while no enabled user has an admin
binding. This is the Gitea, GitLab and Grafana way (`gitea admin user change-password`,
`gitlab-rake "gitlab:password:reset"`, `grafana cli admin reset-admin-password`, each against
the database), not Vault's quorum of key holders: [auth.md](auth.md#how-others-do-it) compares
them.

### Password rules and their change

Where people keep local passwords, the rules of PCI DSS 8.3.5 to 8.3.7 are three keys
([configuration.md](configuration.md#auth)):

```yaml
auth:
  passwords:
    minLength: 12                  # characters, 8 by default
    requireLettersAndDigits: true  # a letter and a digit, of any script
    changeAtFirstUse: true         # an admin's password is changed by its user first
```

The rules count when a password is set; passwords set before keep working. To have everyone
choose a new one under them, set `mustChange` on each user with a password, which is also how
to rotate passwords every 90 days (8.3.9), there being no maximum age. Do it with an admin's
personal access token, which keeps working when the admin's own password must change too:

```sh
auth="Authorization: Bearer $ADMIN_TOKEN"
for u in $(curl -s -H "$auth" "$LAJSTROM/api/v1/users?kind=local&limit=1000" | jq -r '.users[].name'); do
  curl -s -H "$auth" -X PATCH "$LAJSTROM/api/v1/users/$u" -H 'Content-Type: application/json' -d '{"mustChange": true}'
done
```

Each is a `user.mustchange` row; `lajstrom admin user list` marks the users who have not
changed yet `(must change its password)`. Their tokens keep working, so CI with a personal access
token is not stopped; a package client with a stored password gets `403` saying how to change it.
A user's own change refuses the user's last four passwords. Set the keys once every replica runs a
release that knows them: one before refuses the configuration, and takes a password that must
change (migration 0037).

### Disabling a user

```sh
lajstrom admin user disable alice
lajstrom admin user enable alice
```

A disabled user's credentials are refused with `401` from the next request on, on every
replica: the user is read from the database on every request, and the cache of verified
passwords never outlives a change. `lajstrom admin user list` shows who is disabled. A disabled
user's personal access tokens are refused too. To remove a user for good, `lajstrom admin user
delete alice` (or `DELETE /api/v1/users/alice`) revokes its tokens, deletes its bindings and
frees its name; it is not undone, and the audit rows keep the name. The last enabled user with
an admin binding cannot be disabled or deleted (exit status 1, `409` over the API): create
another admin first.

With `auth.disableInactiveUsersAfter` set, a user who has not authenticated for that long is
disabled at its next authentication, and `lajstrom admin user list` marks it `(inactive)` before
([Inactive users](auth.md#inactive-users)); enabling it starts its time again.

### A credential for CI

A CI job gets a deploy token: a principal of its own, bound to one repo, with `write` (and
`read` when the job also reads, as an OCI push through `/v2` does), never `delete` or
`manage` ([auth.md](auth.md#tokens)):

```sh
lajstrom admin token create --repo raw/assets --name "ci $(date -u +%Y-%m)" --scopes read,write --expires 90d
```

or `POST /api/v1/repos/raw/assets/deploy-tokens` with `{"name": "ci 2026-11", "scopes":
["read", "write"], "expiresIn": "90d"}`. Put the `secret` of the answer into the CI system's
secret store at once: it is shown this once. The job sends it as Basic credentials,
`deploy:<secret>` (`curl -u`, `oras login -u deploy --password-stdin`, `auth.conf` with
`login deploy`); a client that insists on another user name may send any.

To rotate it, create the next token, switch the CI secret to it, check its `LAST USED` in
`lajstrom admin token list --repo raw/assets`, and revoke the old one by its id:

```sh
lajstrom admin token revoke 41
```

A revoked token is refused from the next request on, on every replica. The names of live
tokens are unique per repo, so a date in the name keeps the old and the new apart.

To make the rotation mandatory, as PCI DSS 8.6.3 asks ([compliance.md](compliance.md)), set
`auth.deployTokens.maxTTL` to the period of the risk analysis, `2160h` for 90 days: a deploy
token created without `--expires` then expires at it, and one asked to expire later is refused,
on the command line and through the API (#1286). The bound counts at creation: the tokens made
before keep their expiry, or none, until they are replaced as above. `serve` logs at warn at
start how many live ones are beyond the bound, and `GET /api/v1/tokens?kind=deploy&live=true`
marks each `beyondMaxTTL` ([api.md](api.md#every-token-get-apiv1tokens)). A token over a mask that
a node fleet shares is replaced on every node within the bound.

### Administrative access with a second factor

PCI DSS 8.4.1 asks for a second factor on every administrative access that is not at the console.
With an IdP that asks for one, `auth.admin.requireMFA` makes the admin role count only for a web
UI's sign-in through OIDC with a second factor ([auth.md](auth.md#administrative-access-with-a-second-factor)):

1. **The IdP.** Set `auth.oidc` ([OIDC login](auth.md#setting-it-up)) and make the IdP ask the
   admins, or everyone, for a second factor, and put it in the ID token: `amr` with `mfa` or two
   kinds of factor (`pwd` and `otp`), or an `acr` of its own. Sign in to the web UI and read the
   token's `signIn` (`GET /api/v1/users/<you>/tokens`) to see what it sends.
2. **What counts.** Without `auth.oidc.mfa`, `amr` decides by RFC 8176. Otherwise list the
   values: `auth.oidc.mfa.amr: [hwk, swk]`, or `auth.oidc.mfa.acr: [<the IdP's level>]`, such as
   the `acr` of a Keycloak flow with a second factor.
3. **An admin who signs in through the IdP.** Give an OIDC user or a group the role first, against
   the database: `lajstrom admin binding create --principal group:<admins> --role admin --mask '*/*'`.
   Service accounts and local users with `admin` keep the binding, which counts for nothing under
   the mode; give the ones that publish a `maintainer` binding on what they publish, and run
   `admin retention` and `admin repo prefetch` with such a binding.
4. **The mode.** `auth.admin.requireMFA: true`, once every replica runs a release that knows the
   key (a replica of the release before refuses the configuration), then a restart, recorded as
   `config.change`. `serve` says at start that the mode is on, warns of the `admin` bindings that
   count for nothing, and warns when no request can reach the role.

While the IdP is down, the command line against the database does the admin's work
(`lajstrom admin user|binding|token|ci-policy`); a token it makes reaches no admin role. Using the
API without the IdP takes turning the mode off, a restart that writes a `config.change` row: the
documented exception of PCI DSS 8.5.1. Under the mode, an admin's personal access token reaches
no admin route, so the loop of [Password rules and their change](#password-rules-and-their-change)
is refused with it (`403`): set `mustChange` in a web UI signed in with a second factor.

### Approval of privileged changes

PCI DSS 7.2.3 and 8.2.4 ask that privileges, and user IDs and their factors, change with an
approval. Two settings tie the changes to theirs ([auth.md](auth.md#approval-of-privileged-changes)):

1. **A reason.** `auth.requireReason: true`: every change of the control plane takes
   `changeReason` through the API (`400` without it) and `--reason` or `LAJSTROM_REASON` on the
   command line (exit status 2 without it), kept in its audit row. Name the ticket of the
   change's approval, `CHG-1042`, so that an assessor matches a row to it. Scripts and pipelines
   that change the control plane send one from then on.
2. **A second admin.** Have two admins who can sign in: under the admin mode, two OIDC users
   with an `admin` binding. Then `auth.approval: second-admin`: an `admin` binding, a binding on
   `*/*` and a deploy token over a mask with `write`, made through the API, answer `202` with a
   request that another admin approves (`POST /api/v1/approvals/<id>/approve`, with a password or
   a web UI's fresh sign-in). A script or a Terraform provider that makes these gets the `202`, and
   no binding or working token until the approval. The request takes a password or a fresh sign-in
   too: one made with a token, a service account's included, is `403` (#1393), so such a script
   sends the admin's password, or the change is made on the command line. The API then sets no new
   password for a user who holds `admin` (`400`): once the setting is on, have each admin change
   its own password, so that none knows another's.
3. **Each key** once every replica runs a release that knows it (a replica of the release before
   refuses the configuration), then a restart, recorded as `config.change`. With `second-admin`,
   `serve` says at start that the setting is on, and warns when fewer than two users could approve
   a request.

The requests that wait are `GET /api/v1/approvals?state=pending` and `lajstrom admin approval
list --state pending`. Lajstrom sends no mail: route the events `approval.requested`,
`approval.approved`, `approval.rejected` and `approval.expired` of a webhook of `*/*` to the
admins' chat or mail gateway ([Webhooks](#webhooks), [auth.md](auth.md#telling-the-second-admin)),
and a web UI shows an admin `pendingApprovals` of `GET /api/v1/info`, the requests it could
approve (#1336). A request expires after 7 days. The command line against the database makes
these changes at once, without a second admin, and sets an admin's lost password
([A lost password](#a-lost-password)): it is the break-glass path, and the way to the second
admin of a server that has one; guard its credentials, and give it a reason. Turning
`auth.approval` back to `none` makes every change at once again; the requests made before stay,
to be decided or to expire. During a rolling update to the release with #1393's rules, a replica
of the release before still takes a request made with a token and sets an admin's password: to
leave no gap, reject the requests made during the update and read the `user.password` rows of
that window.

### Reviewing access

PCI DSS 7.2.4 asks for a review of every user account and its privileges at least every six
months, with management's acknowledgement that access remains appropriate; 7.2.5.1 asks for one
of the system accounts at the frequency of your risk analysis. The access report is what it reads,
and its record is an `access.review` row ([auth.md](auth.md#the-access-report-and-its-review)).
Step by step, for the people (`--scope people`) and, at its own frequency, for the systems
(`--scope systems`):

1. **Take the report** and keep it with the review's ticket. On the command line, against the
   database (it works under the admin mode and while the IdP is down):

   ```sh
   lajstrom admin access-report --scope people > access-people-2026-h2.json # sha256:<hex> on standard error
   sha256sum access-people-2026-h2.json                                      # the same digest
   lajstrom admin access-report --scope people --format csv > access-people-2026-h2.csv # for a spreadsheet
   ```

   or, as an admin, `GET /api/v1/access-report?scope=people` (a web UI's sign-in with a second
   factor under the admin mode), saved as it is, and `sha256sum` of the file. The sha256 names
   the bytes you review: a second run gives another document as soon as a token is used, so
   review and record the copy you kept. The CSV of a second run is of another read: the sha256 a
   review names is the JSON's.
2. **Read it.** Each entry has its flags: `admin` and `allRepos`, who can do the most; `unused`,
   no use in 90 days (`--unused-days`); `inactive`, a user that its next authentication disables;
   `noExpiry` and `beyondMaxTTL`, tokens to replace; `ownerDisabled`, a service account whose
   person left; `adminWithoutEffect`, an `admin` binding that the admin mode leaves idle. A user's
   `bindings` include its groups' (`via`): a person's access through a group is decided at the
   IdP, so review the group's members there too. `anonymous` lists what anyone reads.
3. **Fix what you find**, with a reason (`--reason` or `changeReason`, the review's ticket):
   `lajstrom admin user disable|delete`, `lajstrom admin binding delete`, `lajstrom admin token
   revoke`, a CI trust policy deleted, a repo's `anonymousRead` turned off. Each change is its own
   audit row.
4. **Record the review**, as the admin who did it, with the sha256 of the copy you kept, its
   `generatedAt` and scope, and a note: what you found and did, who in management acknowledged,
   the ticket. The command line records none: a review is a person's.

   ```sh
   jq -n --arg sha "$(sha256sum access-people-2026-h2.json | cut -d' ' -f1)" \
     --arg at "$(jq -r .generatedAt access-people-2026-h2.json)" \
     --arg note "$(printf 'Disabled bob, revoked 2 unused tokens (CHG-2210).\nAcknowledged by the CISO on 2026-11-20.')" \
     '{sha256: $sha, generatedAt: $at, scope: "people", note: $note}' |
     curl -fsS -u admin "$LAJSTROM/api/v1/access-reviews" -H 'Content-Type: application/json' --data-binary @-
   ```

5. **The evidence** for an assessor: the rows, `GET /api/v1/audit?action=access.review` (who, when,
   which sha256, the note), and the documents you kept with the tickets, whose sha256 the rows
   name; the changes of step 3 are rows of their own, with the ticket as `changeReason`.

### Failed logins and the edge

Lajstrom throttles what only it can see ([auth.md](auth.md#failed-logins)): failed password
logins per account (10 a minute) and per client address (30 a minute), and requests to
`/v2/token` per client address (100 a second); beyond, `429` with `Retry-After`. The per-address
throttles need `server.trustedProxies`, so that the address is the client's and not the edge's;
with an empty list they are off, and the startup line says so. Without an edge, with
`server.tls`, the peer is the client and they are on with an empty list too (#248).

The counts live in the memory of each replica and are not shared: N replicas are N budgets, and
a restart starts over. That makes guessing a password slow and keeps argon2id from eating a
replica; it is not a bound across replicas, and it is no volume limit. The lockout is the bound
on an account across replicas: with `auth.lockout.duration` (`30m` for PCI DSS 8.3.4), 10 wrong
passwords in a row, counted in the index, lock the account's password for that duration, and
`lajstrom admin user list` shows `(locked until <time>)` ([auth.md](auth.md#the-lockout)). A
person locked out keeps their tokens; after you have checked who asks,
`lajstrom admin user unlock <name>` or `POST /api/v1/users/<name>/unlock` ends the lock, and an
admin's new password does too. Where people log in through an IdP, `auth.localPasswords: false`
leaves no password to guess at all ([auth.md](auth.md#turning-local-passwords-off)). Both belong to the edge:
a request limit per client address there, on every route, is the bound across replicas, and the
one that holds when the per-address throttle is off. Each throttled request is a `throttled`
line at info with the throttle, the account's uid when it is an account's, and the client
address, and a count in `lajstrom_auth_throttled_total`: an account that keeps showing up is
being guessed, or has a stale password in a job somewhere.

Every refused credential is an `authentication refused` line at info beside its access line
([rbac.md](spec/rbac.md) §1): the kind of credential (`password`, `pat`, `deploy`, `ci`,
`certificate`, `kubernetes`, `bootstrap`, `bearer`), the account (`user:<uid>`, `token:<id>`, or
`unknown`; never the name as it was typed, which may be a password), the token's id when one was
found, the reason, the client address and the request id:

```json
{"level":"INFO","msg":"authentication refused","credential":"password","account":"user:0190f3c2-…","reason":"wrong password","address":"203.0.113.7","requestId":"9c00…"}
```

A bearer token of `/v2` that only expired stays at debug: every client gets a new one each 20
minutes. These lines are the record of each failed attempt (PCI DSS 10.2.1.4).

A throttle that trips is also an audit row, `login.block`, by `anonymous`: the 10th failed
password of an account in its minute, the 30th of an address, the 10th wrong bootstrap token of
an address. Its subject is the account's `user:<uid>`, `unknown` for a name that no user has, or
the address; its details the throttle (`limit`), the failures, the window and `until`, when
credentials are checked again. A replica writes at most 60 a minute, and the next row after the
bound counts in `suppressed` the trips it left out, so a flood from many addresses costs the
database little: `GET /api/v1/audit?action=login.block` lists the accounts and addresses being
guessed.

## Keys and apt signing

Every apt repo is signed with a key of its own: `InRelease` is the `Release` clearsigned,
`Release.gpg` its detached signature, and `GET /apt/<repo>/key.asc` serves the public key that
clients pin with `signed-by=` ([http-routing.md](spec/http-routing.md) §3). One more key signs
the bearer tokens of `/v2` ([below](#the-bearer-token-key)). The keys are made and kept by
Lajstrom, encrypted with one master key that only the operator holds, or a repo's key is held
in AWS KMS or GCP Cloud KMS and never leaves it ([below](#keys-in-a-kms)).

### The master key

The master key is 32 random bytes written as 64 hexadecimal characters:

```sh
openssl rand -hex 32
```

It lives in the environment variable that `keys.masterKeyEnv` names (`LAJSTROM_MASTER_KEY` in
the examples), or in a file of its own that `keys.masterKeyFile` (`LAJSTROM_MASTER_KEY_FILE`)
names, never in the configuration file. Setting the file and the variable both is a configuration
error. A third source, `keys.masterKeyDir`, is a directory with one key per file, a Kubernetes
Secret or a Secrets Store CSI volume mounted whole: it is what a
[replacement](#replacing-the-master-key) adds the new key to, and its keys join the one of the
variable or the file, 8 at most in all. A fourth, `keys.masterKeyKMS`, names data keys that a
symmetric KMS key wraps, so that no file or Secret holds the key in clear ([The master key in a
KMS](#the-master-key-in-a-kms)). `serve`, `lajstrom reindex` and the `lajstrom admin`
commands that read the keys read every source once, when they start. A variable or a file that is
empty, or is not 64 hexadecimal characters (spaces and line breaks around them are ignored), stops
them with an error that names the variable or the file and the format, never the value; so does a
file that is missing or cannot be read, a directory without a key, and an entry of the directory
that is neither a file nor a link to one. A file that the group or others may read or write is
used, with a warning: make it `0400` or `0600`.

**Which key seals.** The configuration gives no key a role: the index names the one that seals
(the row of `sealing_key`), and a value opens with any key a process holds, that one first. A key is
named everywhere by its **id**, 16 hexadecimal characters derived one-way from it (HKDF-SHA256),
which shows nothing of the key. At its start `serve` logs them:

```json
{"level":"INFO","msg":"master keys","keys":{"3f3b91c7ca2e6906":"LAJSTROM_MASTER_KEY"},"sealing":"3f3b91c7ca2e6906"}
```

and writes the ids it holds in its row of `replicas`. The first start of a release with migration
0040 records its one key as the key that seals, once that key has opened the first key of the
index; a process that holds several keys on a database that names none refuses to start, and says
`no master key seals yet: name one with lajstrom admin key rewrap --to <id>`. A process that does
not hold the key the index names never seals: `serve` refuses to start and a command exits `1`,
with `the index seals with master key <id>, which this process does not hold` and the ids it holds;
a running replica that reads such an id at a beat stops sealing, answers `503` to what would seal
(a repo's first signing key, a webhook made, an upload to an encrypted repo, the callback of an
OIDC login that keeps a refresh token), refreshes no OIDC login, and is not ready
([Readiness](#readiness)), and serves reads all the while. Add the key to its sources and start it
again, or name a key it holds.

Without a master key (no source set, or the variable not set) signing is off: `serve` logs a
warning for every apt repo, `InRelease`, `Release.gpg` and `key.asc` are `404`, and clients have to
mark the source `[trusted=yes]`; bearer tokens are signed with an ephemeral key
([below](#the-bearer-token-key)). Once the index holds apt signing keys, `serve` refuses to start
without the master key: those keys are useless without it, and the clients that pinned them would
see the repos turn unsigned. The token key does not count: no client pins it.

With Docker Compose the master key is a Compose secret, the file
`/run/secrets/lajstrom-master-key` of `keys.masterKeyFile`; the file on the host must belong to
the image's user 65532 ([deploy/compose.md](deploy/compose.md#1-secrets)).

In Kubernetes the master key is a Secret, passed to the container as the variable:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: lajstrom-master-key
stringData:
  LAJSTROM_MASTER_KEY: "<the output of openssl rand -hex 32>"
---
# in the Deployment's container
env:
  - name: LAJSTROM_MASTER_KEY
    valueFrom:
      secretKeyRef:
        name: lajstrom-master-key
        key: LAJSTROM_MASTER_KEY
```

A Secret mounted as a volume would be a file, but the kubelet makes its files owned by root:
with `defaultMode: 0400` the user 65532 cannot read it, and with `fsGroup: 65532` it becomes
`0440` (tried on kind, Kubernetes 1.37), which Lajstrom warns about. The variable is the cleaner
fit for one key; a replacement mounts a Secret or a CSI volume as `keys.masterKeyDir` beside it
(the Helm chart's `masterKey.dir`, [deploy/helm.md](deploy/helm.md#values)), and the warning of
`0440` is expected there.

Keep a copy of the master key apart from the database backups: a backup of the index holds the
private keys only as ciphertext (`keys.private_enc`, AES-256-GCM), and the master key alone
holds nothing. **Losing the master key loses every repo key**: no signature can be made with
them any more. It loses every sealed snapshot of the control plane too
([Snapshots of the control plane](#snapshots-of-the-control-plane)), which opens with no other
key; a snapshot made with `--unsealed` does not need it. Recover with a new master key: add it to
the sources, name it with `lajstrom admin key rewrap --to <new id> --allow-lost` ([A lost
key](#a-lost-key)), and rotate every apt repo (below), then distribute the new `key.asc` to every
client at once: the retired keys cannot sign beside the new ones, so clients that pinned only the
old key fail until they have the new one. The token key is lost with it too: `serve` refuses to
start with a token key it cannot decrypt, and `lajstrom admin key drop --token` under the new
master key lets the next start make a new one.

### Replacing the master key

A custodian who leaves, a key that may have leaked, or the end of its cryptoperiod: the master key
is replaced with no client pinning anything again and no request failing on the way (#1288,
[ADR 0034](adr/0034-replacing-the-master-key.md)). It takes two changes of the sources and one
command, in this order, and a process that starts at any step, for any reason, is safe:

1. **Add the new key** to the sources of every process, beside the old one: a file of the directory
   of `keys.masterKeyDir`. Every process holds it from its next start: a rolling update of `serve`,
   and the next run of each Job of `lajstrom admin` and `lajstrom reindex`. The old key still
   seals. `lajstrom admin key rewrap --dry-run` lists the keys of each live replica: every one must
   hold the new key's id.
2. **`lajstrom admin key rewrap --to <new id>`**. It refuses while a live replica does not hold the
   key, makes it the key that seals, waits a minute for every replica to read it, seals every
   private key of the index, every webhook secret and every OIDC login's refresh token again under
   it, and counts again. It prints one line of JSON and ends `ok`, or `failed` with what is `left`
   under the old key, which a run again seals.
3. **Remove the old key** from the sources once a rewrap run again with the same `--to`, after every
   command started before the switch has ended, ends `ok` with nothing sealed again
   (`"resealed":{"keys":0,"webhooks":0,"refresh":0}`), and `--dry-run` shows no open upload
   session under the old key (they end an hour after their last request). Nothing needs to
   restart: a process that still holds the old key holds a key no value is under. Archive the old
   key ([below](#archiving-the-old-key)).

The ids come from `--dry-run`, which writes nothing: the sealing key (`sealing`), the keys of the
command with their sources (`held`), each live replica with the ids it holds (`replicas`), the
values under each id (`values`) and under none (`lost`, by row), the open upload sessions under
each id (`sessions`), and, with `--to`, what a run would refuse (`refusals`). The image has no
shell; run the command in a pod or a container of `serve`, which holds its keys:

```sh
kubectl -n lajstrom exec deploy/lajstrom -- /lajstrom --config /etc/lajstrom/lajstrom.yaml admin key rewrap --dry-run
kubectl -n lajstrom exec deploy/lajstrom -- /lajstrom --config /etc/lajstrom/lajstrom.yaml admin key rewrap \
  --to <new id> --reason "CHG-1234: the custodian left"
```

Each run writes the audit row `key.rewrap`, subject `master:<new id>`, with the ids `from` and
`to`, the values found under each other key, what it sealed again and what is left, and
`--actor` and `--reason` (`auth.requireReason` requires the reason); the row of `sealing_key`
names the row of the run that switched. No row, line or output holds a key or a value.

**With Docker Compose**, where the key is the secret `lajstrom-master-key`
([deploy/compose.md](deploy/compose.md#1-secrets)):

1. Write the new key beside the old one, owned by the image's user:

   ```sh
   openssl rand -hex 32 > secrets/master-key-new
   sudo chown 65532 secrets/master-key-new && chmod 0400 secrets/master-key-new
   ```

2. Give it to the service as a second secret, in a directory of its own, and name that directory
   in `lajstrom.yaml`; `docker compose up -d` starts the service with both keys:

   ```yaml
   # compose.yaml
   services:
     lajstrom:
       secrets:
         - lajstrom-master-key
         - {source: lajstrom-master-key-new, target: /run/secrets/lajstrom-master-keys/new}
   secrets:
     lajstrom-master-key-new: {file: ./secrets/master-key-new}
   # lajstrom.yaml, beside keys.masterKeyFile
   keys:
     masterKeyDir: /run/secrets/lajstrom-master-keys
   ```

3. Rewrap, after a dry run:

   ```sh
   docker compose exec lajstrom /lajstrom --config /etc/lajstrom/lajstrom.yaml admin key rewrap --dry-run
   docker compose exec lajstrom /lajstrom --config /etc/lajstrom/lajstrom.yaml admin key rewrap --to <new id>
   ```

4. Once a run again says nothing is left: point the secret `lajstrom-master-key` at
   `./secrets/master-key-new`, remove `lajstrom-master-key-new` and `keys.masterKeyDir`, and
   `docker compose up -d`. Move `secrets/master-key` off the host, to where the old key is
   archived.

**With a Kubernetes Secret volume** (the Helm chart's `masterKey.dir.volume.secret`):

1. Make a Secret with the new key, one data key per master key, and mount it whole as
   `keys.masterKeyDir`, never with `subPath`, beside `LAJSTROM_MASTER_KEY`; with the chart,
   `masterKey.dir.volume` and `fsGroup` ([deploy/helm.md](deploy/helm.md#1-the-secrets)), and
   `helm upgrade` rolls the replicas, each with both keys:

   ```sh
   kubectl -n lajstrom create secret generic lajstrom-master-keys --from-literal=new="$(openssl rand -hex 32)"
   ```

2. `lajstrom admin key rewrap --to <new id>`, as above.
3. Once a run again says nothing is left: put the new key in the place of the old one,
   `LAJSTROM_MASTER_KEY` of the Secret of `masterKey`, and drop `masterKey.dir` (or keep the
   directory and set `masterKey.env: false`); `helm upgrade`. Archive the old key.

**With a Secrets Store CSI volume** (Vault, AWS Secrets Manager, …; the chart's
`masterKey.dir.volume.csi`), one object of the store per master key, each a file of the volume:

1. Add the new key to the store and its object to the `SecretProviderClass`. The driver writes
   every object of the class when a pod mounts the volume, so roll the replicas
   (`kubectl rollout restart`, or a change of the chart): each starts with both keys.
2. `lajstrom admin key rewrap --to <new id>`, as above.
3. Once a run again says nothing is left: remove the old object from the class and the old key from
   the store, and archive it apart. The pods keep the old file until they restart, holding a key no
   value is under.

#### Archiving the old key

The old key is archived, not destroyed, as long as a backup of the database or a sealed snapshot
made under it is kept: neither is sealed again. A restore of one brings back the values under the
key of its time and the row of `sealing_key` that names it, so the old key is added back to the
sources for the restore: while the index names a key no process holds, every `serve` refuses to
start and every command exits `1`, naming it. A rewrap to the current key then seals the restored
values again. Keep the archive apart from the store, the database and its backups, under the
custody the key had.

#### A lost key

When the old key is lost, not merely leaked, the values under it cannot be opened: a rewrap stops
before it writes, naming each such row (`keys id 12 (gpg 3B2C…)`, `webhooks id 4`). `--allow-lost`
leaves those values as they are, names them in its output, counts them in its row, and goes on:

```sh
lajstrom admin key rewrap --to <new id> --allow-lost --reason "INC-77: the master key is lost"
```

Then make again what the lost key held: `lajstrom admin key rotate --repo` for each signing key
named, `lajstrom admin key drop --token` for the bearer-token key, `rotate --encryption` for an
encrypted repo's key (whose files wrapped for the lost key are lost with it), and a rotation of
each webhook's secret named.

**During the rolling update to the release with migration 0040**, a replica of the release before
seals with its one key whatever the index says, and lists no key in its `replicas` row, so a rewrap
refuses to run until every replica runs the new release. Keep one key in the sources until then.

### Repo keys

A repo gets its key on first use: the first `GET` of its `InRelease`, `Release.gpg` or
`key.asc`, or `lajstrom admin key export`. The key is an OpenPGP key of `keys.algorithm`:
`ed25519` by default (EdDSA, which apt verifies since 2.0: Debian 11, Ubuntu 20.04 and later),
or `rsa4096` for older clients; the user id is `Lajstrom apt/<repo>`, it does not expire, and
it signs with SHA-256. The private key is stored encrypted with the master key, its fingerprint
as the additional data; the public key and the fingerprint are stored as they are
([index-schema.md](spec/index-schema.md), `keys`). Replicas that make a repo's first key at the
same moment end up with one: the index keeps one key that is not retired per repo, and the
replica whose insert loses reads the other's key.

### Clients

A client pins the repo's `key.asc` and names it in its source. Nothing is open by default, so
the client reads with a deploy token of the repo with `read`, `APT_TOKEN` here (`lajstrom admin
token create --repo apt/ubuntu-internal --name "apt clients" --scopes read`): apt takes it from
`/etc/apt/auth.conf.d`, as the password of the login `deploy`, and `curl` with `-u`. Without it
`curl -f` fails with `401` and leaves an empty keyring behind, and `apt-get update` fails with
`401`. A repo with anonymous read needs neither.

```sh
printf 'machine art.example.com/apt/ubuntu-internal\nlogin deploy\npassword %s\n' "$APT_TOKEN" |
  sudo tee /etc/apt/auth.conf.d/ubuntu-internal.conf > /dev/null
sudo chmod 600 /etc/apt/auth.conf.d/ubuntu-internal.conf
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL -u "deploy:$APT_TOKEN" https://art.example.com/apt/ubuntu-internal/key.asc | sudo tee /etc/apt/keyrings/ubuntu-internal.asc > /dev/null
echo "deb [signed-by=/etc/apt/keyrings/ubuntu-internal.asc] https://art.example.com/apt/ubuntu-internal jammy main" |
  sudo tee /etc/apt/sources.list.d/ubuntu-internal.list
sudo apt-get update
```

The general form is
`deb [signed-by=/etc/apt/keyrings/<repo>.asc] https://host/apt/<repo> <suite> <component>`.
A `machine` without a scheme is used for `https` only; over plain `http` apt sends the
credentials only to a `machine http://…` ([quickstart/apt.md](quickstart/apt.md#4-install-it-with-apt-get-a-04)
runs this on `http://localhost:8080`).
The apt of Ubuntu 22.04 and 24.04 and of Debian 12 reads the armored `.asc` in `signed-by` as
it is (the integration tests run all three); for an older apt, `gpg --dearmor` makes the binary
`.gpg` form. For configuration management, `lajstrom admin key export --repo apt/<repo>` prints
the same keyring.

### Rotation

```sh
lajstrom admin key rotate --repo apt/ubuntu-internal
```

prints the fingerprint of the new key. In one transaction the repo's key is retired, the new
one becomes active, the repo's cached indexes are dropped, so that the next `GET` renders and
signs again, and an audit row `key.rotate` names the new fingerprint (the retired one in its
details). For `keys.retireGrace` (default `720h`, 30 days) after a rotation the retired key
still signs `InRelease` and `Release.gpg` beside the new one and stays in `key.asc`:

- a client that pinned `key.asc` before the rotation verifies the new `InRelease` through the
  retired key's signature;
- a client that fetches `key.asc` after it gets both keys, and verifies through either;
- an `InRelease` signed before the rotation, from a mirror or a cache, verifies against the new
  `key.asc`.

When the grace ends the retired key leaves `key.asc` and stops signing. The signed `InRelease`
and `Release.gpg` are cached, so every replica checks a cached one before it serves it: the next
request after the end of the grace, on any replica, signs them again with the keys that still
sign. Nothing else needs to happen: no publish, no reindex, no reconcile loop. The `Release` and
the `Packages` stay as they are; the new `InRelease` has a newer `Last-Modified`, so `apt-get
update` fetches it. From then on a client that still has only the old key fails `apt-get update`
with `NO_PUBKEY`.

The runbook:

1. `lajstrom admin key rotate --repo apt/<repo>`; note the fingerprint it prints.
2. Distribute the new `key.asc` to every client: fetch it again into `/etc/apt/keyrings/`, or
   roll out `lajstrom admin key export --repo apt/<repo>` with configuration management.
   `gpg --show-keys /etc/apt/keyrings/<repo>.asc` lists the new fingerprint.
3. Finish before `keys.retireGrace` runs out.

Rotate when the algorithm changes (`keys.algorithm` applies to keys made from then on), when a
new master key replaces a lost one, and when a key may have leaked. For a leaked key, set
`keys.retireGrace: 0s` first and restart the replicas, which read it at start, then rotate: the
retired key stops signing and leaves `key.asc` at once, and clients fail until they have the new
`key.asc`. When the rotation came first, the restart is enough: the grace of the retired key is
over, and the next request for an `InRelease` or a `Release.gpg` signs it again without that
key.

### Keys in a KMS

A repo's signing key can be a key of AWS KMS or GCP Cloud KMS instead of one Lajstrom makes
([ADR 0020](adr/0020-repo-signing-keys-in-a-cloud-kms.md)). The private key never leaves the
KMS. Lajstrom builds an OpenPGP key around the KMS public key, the one that `key.asc` serves,
and asks the KMS for every signature. The database keeps that public key and the key's name,
sealed with the master key; the master key is still required for signing.

**Which key.** In AWS KMS, usage `SIGN_VERIFY` with spec `RSA_4096` (recommended: every apt,
dnf and zypper verifies it), `RSA_3072`, `RSA_2048` or `ECC_NIST_P256`. In Cloud KMS, an enabled
version of `RSA_SIGN_PKCS1_4096_SHA256` (recommended), `RSA_SIGN_PKCS1_3072_SHA256`,
`RSA_SIGN_PKCS1_2048_SHA256` or `EC_SIGN_P256_SHA256`. apt 2.7 and later (Ubuntu 24.04,
Debian 13) take each of these under their `--assert-pubkey-algo`, and the integration tests run
`apt-get update` on Ubuntu 24.04 against a P-256 key. Lajstrom refuses any other key when a
repo's key is made from it, with an error that names the spec:

- `ECC_NIST_P384`, `ECC_NIST_P521` and `EC_SIGN_P384_SHA384`, which sign with another hash than
  the repo's other keys;
- Ed25519 (`EC_SIGN_ED25519`), which the OpenPGP library cannot sign with through a KMS;
- PSS and raw PKCS #1, ML-DSA and secp256k1.

The OpenPGP key's creation time is the KMS key's creation date, so its fingerprint depends on
the KMS key alone. Every repo on the same KMS key has the same fingerprint, and a repo that
rotates back to a KMS key gets the fingerprint its clients pinned before.

**Permissions.** `kms:Sign` and `kms:GetPublicKey` on the key wherever repos are signed: `serve`
on every replica. `kms:DescribeKey` is needed where a repo's key is made from the KMS key: by
`lajstrom admin key`, and by `serve` for a repo's first key when `keys.kms` is set. DescribeKey
gives the creation date and resolves an alias to its key. For example:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": ["kms:Sign", "kms:GetPublicKey", "kms:DescribeKey"],
    "Resource": "arn:aws:kms:eu-west-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"
  }]
}
```

Credentials come from the SDK's default chain, as for an ECR registry: the environment, IRSA
(web identity), EKS Pod Identity, ECS, the instance profile, or the shared configuration. A
key's region is the region of its ARN, else `AWS_REGION`. A VPC endpoint, a FIPS endpoint or an
emulator is set with `AWS_ENDPOINT_URL_KMS`, else `AWS_ENDPOINT_URL`. A partition other than
`aws`, `aws-cn` and `aws-us-gov` needs one of those variables.

**Putting a repo on a KMS key.** Make the key and an alias:

```sh
aws kms create-key --key-spec RSA_4096 --key-usage SIGN_VERIFY --description "Lajstrom apt and rpm signing"
aws kms create-alias --alias-name alias/lajstrom-apt --target-key-id <the KeyId it printed>
```

Then use one of these:

- **Every new repo:** `keys.kms: awskms:///alias/lajstrom-apt` in the configuration, and restart.
  A repo made from then on gets that key at its first signed request. A repo that already has a
  key keeps it until it is rotated.
- **One repo:** `lajstrom admin key rotate --repo apt/<repo> --kms awskms:///alias/lajstrom-apt`.
  With `keys.kms` set, a plain `lajstrom admin key rotate --repo apt/<repo>` does the same.

Either way it is a [rotation](#rotation). The repo's old key keeps signing and stays in
`key.asc` for `keys.retireGrace`, and the runbook of the rotation applies: distribute the new
`key.asc` before the grace ends. `lajstrom admin key rotate --repo apt/<repo> --local` moves a
repo back to a key Lajstrom makes, even with `keys.kms` set. A rotation to the key that is
already active is refused.

Moving the alias to another KMS key later changes no existing repo, because each row holds the
key's ARN. Rotate the repos onto the alias again to move them. AWS's own rotation of a KMS key
does not apply: KMS does not rotate asymmetric keys. A new key is a new KMS key and a rotation
here.

**GCP Cloud KMS.** The key URI names a key version:
`gcpkms://projects/<project>/locations/<location>/keyRings/<ring>/cryptoKeys/<key>/cryptoKeyVersions/<n>`.
A new version is a new key here, and a rotation onto it. Make the key and use its first
version:

```sh
gcloud kms keyrings create lajstrom --location europe-west1
gcloud kms keys create apt --keyring lajstrom --location europe-west1 \
  --purpose asymmetric-signing --default-algorithm rsa-sign-pkcs1-4096-sha256 --protection-level hsm
```

The access token is the workload's service account's, from the metadata server: GKE Workload
Identity, Compute Engine or Cloud Run, as for an oci upstream's `auth.gcp`. `GCE_METADATA_HOST`
names another metadata server. A service-account key file and workload identity federation are
not supported. Grant the service account `roles/cloudkms.signerVerifier` on the key, which has
the signing and the public key. Where a repo's key is made, also grant
`cloudkms.cryptoKeyVersions.get`, for the version's creation time and algorithm, e.g. with
`roles/cloudkms.viewer`. Requests go to the global endpoint `cloudkms.googleapis.com`. Each
signature carries the CRC32C checks of Cloud KMS, and a signature whose check fails is treated
as an unavailable KMS. The GCP client is tested against a fake of the API, not against Cloud KMS
itself.

**When the KMS fails.** The signed documents are made once per render and kept, so a repo whose
indexes do not change asks the KMS nothing. `key.asc` never asks it, except for a repo's first
key. Once a publish changes an index:

- **The KMS does not answer, times out, answers 5xx or throttles.** Lajstrom tries again twice,
  then answers **`503` with `Retry-After: 5`** for `InRelease`, `Release.gpg` and
  `repomd.xml.asc`, and logs the key and the KMS's error. Nothing unsigned is served and
  nothing is stored; the next request after the KMS is back signs them. `apt-get update` and
  `dnf` fail visibly meanwhile.
- **The KMS refuses: access denied, a disabled key, a key pending deletion.** The answer is
  `500` with the KMS's error in the log, until the permission is fixed or the repo is rotated
  onto another key.
- **A retired key whose KMS refuses** is left out of the signatures, with a warning. Disabling
  the old KMS key after a rotation therefore stops its signatures before the grace ends.

Do not schedule the deletion of a KMS key while a repo's active key, or a key in its grace, is
that key. `aws kms schedule-key-deletion` waits at least 7 days, and `cancel-key-deletion`
undoes it within that time; a Cloud KMS version scheduled for destruction can be restored
within its own waiting period.

**Requests to the KMS.** For each render: two `Sign` requests per KMS key that signs an apt
suite (`InRelease` and `Release.gpg`), and one per KMS key that signs an rpm repo. During a
grace, a retired KMS key signs too. Making a key costs one `DescribeKey`, one `GetPublicKey` and
one `Sign`.

**Backups.** The database holds only the public key and the sealed name. A restore needs the
same master key, and the KMS key still enabled.

**Trying it locally.** [local-kms](https://github.com/nsmithuk/local-kms) emulates the three
calls:

```sh
docker run -d -p 127.0.0.1:4599:8080 nsmithuk/local-kms:3
export AWS_ENDPOINT_URL_KMS=http://127.0.0.1:4599 AWS_ACCESS_KEY_ID=x AWS_SECRET_ACCESS_KEY=x AWS_REGION=eu-west-2
aws --endpoint-url "$AWS_ENDPOINT_URL_KMS" kms create-key --key-spec RSA_4096 --key-usage SIGN_VERIFY
```

`LAJSTROM_TEST_AWSKMS=http://127.0.0.1:4599 go test -tags integration ./internal/keys/awskms`
runs the client's integration test against it. Never point that test at AWS: it makes keys,
and a KMS key cannot be deleted at once.

#### The master key in a KMS

The master key itself can be a data key of a KMS (#1388,
[ADR 0036](adr/0036-the-master-key-in-a-kms.md)): 32 bytes that `lajstrom admin key wrap` makes
and has a symmetric key of AWS KMS or GCP Cloud KMS wrap, AES-256 in the KMS. The index keeps the
KMS's ciphertext only, a row of `wrapped_master_keys`: no file, Secret, database or backup holds
the key in clear, and a process holds it in memory once the KMS unwrapped it at its start. The
configuration names each data key by its id and its KMS key, `keys.masterKeyKMS`
([configuration.md](configuration.md#keys)), and a process holds a data key only when the KMS's
answer has that id: a row changed through the database is never held. A data key is one more
source of the held keys. The index names the one that seals, and every move below is the rollout
of [Replacing the master key](#replacing-the-master-key).

**Which key.** In AWS KMS, spec `SYMMETRIC_DEFAULT` with usage `ENCRYPT_DECRYPT`, made in the KMS
rather than imported, named in the configuration by its key ARN, never an alias. In Cloud KMS,
purpose `ENCRYPT_DECRYPT` with algorithm `GOOGLE_SYMMETRIC_ENCRYPTION`, named by the key without
a version. `lajstrom admin key wrap` refuses another key, naming its spec. Every wrap and unwrap
carries the encryption context `{"lajstrom": "master key <id>"}` (on GCP the additional data
`lajstrom master key <id>`), so that a ciphertext opens as its own id only and CloudTrail names the
id of each unwrap.

```sh
aws kms create-key --key-spec SYMMETRIC_DEFAULT --key-usage ENCRYPT_DECRYPT --description "Lajstrom master key"
aws kms create-alias --alias-name alias/lajstrom-master --target-key-id <the KeyId it printed>
aws kms enable-key-rotation --key-id <the KeyId>

gcloud kms keys create master --keyring lajstrom --location europe-west1 --purpose encryption \
  --protection-level hsm --rotation-period 365d --next-rotation-time 2027-01-01T00:00:00Z
```

**Permissions.** Every process that holds the master keys needs `kms:Decrypt` on the key: `serve`
on every replica, `lajstrom reindex` and the commands of `lajstrom admin` that read the master
keys. On GCP that is `cloudkms.cryptoKeyVersions.useToDecrypt`, in
`roles/cloudkms.cryptoKeyDecrypter`. `lajstrom admin key wrap`, which the operator runs, also
needs `kms:Encrypt` and `kms:DescribeKey` (on GCP `cloudkms.cryptoKeyVersions.useToEncrypt` and
`cloudkms.cryptoKeys.get`, in `roles/cloudkms.cryptoKeyEncrypterDecrypter` and
`roles/cloudkms.viewer`). Never give `serve` `Encrypt`: whoever may encrypt with the key and
write the database could plant a ciphertext of a key of their own, which the id of the
configuration still refuses. The role of `serve`, for IRSA or EKS Pod Identity:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": "kms:Decrypt",
    "Resource": "arn:aws:kms:eu-west-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
    "Condition": {"StringLike": {"kms:EncryptionContext:lajstrom": "master key *"}}
  }]
}
```

The operator's, for `lajstrom admin key wrap`:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": ["kms:Encrypt", "kms:Decrypt"],
     "Resource": "arn:aws:kms:eu-west-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
     "Condition": {"StringLike": {"kms:EncryptionContext:lajstrom": "master key *"}}},
    {"Effect": "Allow", "Action": "kms:DescribeKey",
     "Resource": "arn:aws:kms:eu-west-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"}
  ]
}
```

On GCP, bind the roles on the key:

```sh
gcloud kms keys add-iam-policy-binding master --keyring lajstrom --location europe-west1 \
  --member serviceAccount:<the workload's> --role roles/cloudkms.cryptoKeyDecrypter
```

Credentials, regions and endpoints are those of the signing keys above: AWS's default chain and
`AWS_ENDPOINT_URL_KMS`, GCP's metadata server. With the Helm chart, the service account's
annotation names the role (`serviceAccount.annotations`, [deploy/helm.md](deploy/helm.md)).

**Onto the KMS**, from a key of a file:

1. Make the data key; it prints its id and the entry of `keys.masterKeyKMS`, never the key:

   ```sh
   lajstrom admin key wrap --kms awskms:///alias/lajstrom-master --reason "CHG-1234: the master key into the KMS"
   ```

   ```text
   0123456789abcdef
   keys:
     masterKeyKMS:
       - {id: 0123456789abcdef, kms: "awskms:///arn:aws:kms:eu-west-1:111122223333:key/1234abcd-…"}
   ```

2. Add the entry to the configuration of every process, beside the key of the file: a rolling
   update of `serve` (with the chart, `masterKey.kms`), and the next run of each Job.
   `lajstrom admin key rewrap --dry-run` lists the keys of each live replica: every one must hold
   the id.
3. `lajstrom admin key rewrap --to <id>`, as in
   [Replacing the master key](#replacing-the-master-key).
4. Once a run again says nothing is left, remove the key of the file from the sources of every
   process, a rolling update, and archive it ([Archiving the old key](#archiving-the-old-key)).

**Off the KMS**: add a new key of a file to the sources of every process; `rewrap --to` its id;
remove the entry from `keys.masterKeyKMS` of every process; then
`lajstrom admin key drop --master <id>`, which refuses while the id seals or a live replica holds
it. **To a new data key**, under the same KMS key or another: `wrap --kms`, its entry added,
`rewrap --to` the new id, the old entry removed, then `drop --master <old id>`. A key of a file is
never wrapped: a data key's bytes have been in clear only in the memory of the processes that
hold it.

**A rotation of the KMS key** changes no id, seals no value again, and leaves the configuration as
it is. On AWS, automatic (`enable-key-rotation`) or on demand (`rotate-key-on-demand`), there is
nothing to do: the KMS keeps every key material it rotated out, and the ciphertext opens as before.
On GCP, after a new primary version, wrap the key again under it:

```sh
lajstrom admin key wrap --id 0123456789abcdef --reason "CHG-1240: the KMS key rotated"
```

Disable the older version only once no backup or snapshot that is kept holds a ciphertext under
it.

**When the KMS does not answer.** Running replicas are unaffected: an unwrapped key stays in
memory and is never fetched again. A replica that starts then (a rollout, a node drain, a crash)
listens without waiting, and while the key that seals is the data key it has not unwrapped, it
seals nothing (`503` with `Retry-After: 30` on what would seal), a value only that key opens is
`503` with `Retry-After: 5`, and `/-/readyz` is `503`; it asks the KMS again after 1, 2, 4, 8 and
16 seconds, then every 30 seconds, logging each failure (at error for the key that seals), and the
beat after the unwrap makes it ready. A rollout during an outage therefore takes the replicas out
one by one: pause it. A command (`reindex`, `admin`) exits `1` before it writes, naming the id, the
KMS key and whether the KMS refused or did not answer.

**A disabled KMS key** stops the next starts, not the running processes: stop them as well to cut
them off. **Never delete the KMS key** while a backup or a snapshot holds a key wrapped under it:
disable it at most. Deleting it loses the data key and what it sealed, as a [lost
key](#a-lost-key).

**Requests to the KMS.** One `Decrypt` per data key at each start of a process and each run of a
command; none per request. `wrap --kms` is one `DescribeKey`, one `Encrypt` and one `Decrypt`,
`wrap --id` one more `Decrypt`. An AWS key is about $1 a month.

**During the rolling update to the release with migration 0041**, a process of the release before
refuses `keys.masterKeyKMS` as an unknown key of the configuration, exit status `2`. Every process
runs the new release with its old sources first, and only then is the entry added. Until then the
replicas of the release before list no data key in their `replicas` row, so a rewrap `--to` one
refuses while they are live.

### Encryption at rest

A repo can keep its files encrypted in the registry, so that the registry's operator and a leaked
registry credential read none of their bytes ([ADR 0009](adr/0009-encryption-at-rest-in-the-registry.md)).
It is off by default, and turned on per repo, with the public key of at least one recovery
recipient (Recipients, below):

```sh
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:3072 -out recovery.pem
openssl pkey -in recovery.pem -pubout -out recovery.pub
jq -n --rawfile k recovery.pub '{policy: {encryption: {mode: "at-rest", recipients: [$k]}}}' |
  curl -s -X PATCH "$LAJSTROM/api/v1/repos/raw/secrets" -d @-
```

From then on every file stored in the repo, by a frontend's upload, an `oras push` or a proxy's
fetch, is encrypted on its way into the registry in the format of OCI encrypted layers
([manifest-profile.md](spec/manifest-profile.md) §11), and decrypted by Lajstrom on its way to
a client: `apt-get`, `pip`, `mvn`, `npm`, `curl` and `oras pull` see no difference. What stays in
the clear in the registry is what the manifests say: names, versions, variants, sizes, times,
tags and `lajstrom.*` annotations. The files the repo held before keep their form, and so do the
encrypted ones when the mode is turned off again; every one stays readable. An `oci` repo and a
group cannot turn it on.

**The repo's key.** Each data key (one per file) is wrapped for the repo's key, made on the repo's
first encrypted write: an RSA key of 3072 bits that Lajstrom makes and keeps sealed with the master
key, like the signing keys, or, with `policy.encryption.key`, a key of AWS KMS or GCP Cloud KMS
that never leaves it. A KMS key is an RSA key for decryption with OAEP and SHA-256:

- AWS KMS: key usage `ENCRYPT_DECRYPT`, spec `RSA_3072` (recommended), `RSA_4096` or `RSA_2048`.
  Lajstrom needs `kms:GetPublicKey` and `kms:DescribeKey` where a key is made (the repo's first
  encrypted write in `serve`, and `admin key rotate`), and `kms:Decrypt` in `serve` and
  `reindex`.
- GCP Cloud KMS: an enabled version of `RSA_DECRYPT_OAEP_3072_SHA256` (recommended), `…_4096_…`
  or `…_2048_…`, purpose `ASYMMETRIC_DECRYPT`. Lajstrom needs `cloudkms.cryptoKeyVersions.get`
  and `viewPublicKey` where a key is made, and `useToDecrypt`
  (`roles/cloudkms.cryptoKeyDecrypter`) in `serve` and `reindex`.

Lajstrom wraps with the public key, which it reads once, and asks the KMS to unwrap: one request
per file a replica reads, the data key then cached in the replica's memory for 15 minutes (4 096
data keys at most). A KMS that does not answer is `503` with `Retry-After: 5` on the reads that
need it, and a refusal is `500`; writes need no KMS request.

**The master key is required**, as for signing: without it `at-rest` is refused, and `serve`
refuses to start once the index holds an encryption key. **Losing Lajstrom's keys leaves only the
recipients**: the master key for a key Lajstrom made, the KMS key for one in a KMS. No reindex, no
snapshot and no support request brings a file back without them or a recipient's private key.
Keep the master key apart from the database backups (above), and schedule no deletion of a KMS
key that a repo uses or used.

**Recipients: the recovery, and decrypting outside Lajstrom.** `policy.encryption.recipients`
lists public keys for which every new data key is wrapped too, and an `at-rest` repo needs at
least one: creating a repo with `at-rest` and no recipient, changing a repo to it, or removing the
last recipient of one is `400` naming `policy.encryption.recipients`, and a repo of the
configuration's `repos` with it is an error of the configuration. The holder of a recipient's
private key reads the files from the registry with any client of OCI encrypted layers, without
Lajstrom; it is the recovery when Lajstrom's keys are lost. Keep that private key offline, apart
from the master key and the database backups:

```sh
# straight from the registry, with the registry's credentials
skopeo copy --decryption-key recovery.pem docker://registry.example/art/raw/secrets/<path>:<tag> dir:./out
```

A recipient applies to the files stored after it is added: the earlier ones are wrapped for the
recipients of their time.

**Rotation.**

```sh
lajstrom admin key rotate --repo raw/secrets --encryption
```

makes a new key from `policy.encryption.key` as it is now (a KMS key URI, or `""` for one Lajstrom
makes), retires the old one, and wraps the data key of every file again for the new key: one keys
referrer per manifest ([manifest-profile.md](spec/manifest-profile.md) §11.1), pushed by
Lajstrom. No file is uploaded again and no manifest or tag changes. It prints the new
fingerprint and the number of manifests it wrapped again; stopped half way, it continues when run
again. The retired key keeps decrypting meanwhile. Rotate to move a repo onto a KMS key (or off
one) and when a policy limits a key's age. A rotation does not protect files from a key that
leaked: the manifests keep the old wrapping, and only an upload of the files again would.
Re-encrypting a repo's blobs under a new key, so that a leaked old key opens nothing, is a
follow-up (#1244).

**Reindex needs the keys** of an encrypted repo: it opens each layer's wrapping to rebuild the
mapping of digests (`blob_map`) and decrypts each metadata layer. A run without them (no master
key, a seal that does not open, no client for its KMS) skips the repo and says why in the repo's
report (`skipped`), leaving its rows as they are; a KMS that refuses during the run fails the
manifests it was asked for. With a KMS key, a run sends one request per
encrypted layer.

**The costs**, paid by the encrypted repos only:

- no blob redirect: every byte of an encrypted file passes through Lajstrom, whatever
  `policy.blobRedirect` says;
- AES-256-CTR and HMAC-SHA256 over every byte read and written, in constant memory;
- no deduplication across repos or uploads: the same file in two repos, or uploaded twice, is two
  blobs; within one OCI repository `oras` and `docker` find a blob they pushed before;
- a `reindex` that needs the keys, and a KMS request per layer with a KMS key;
- a chunked upload of `/v2` that sends bytes in more than one request reads its blob back once.

The cipher streams in constant memory: 1 GiB up and 1 GiB down through `/v2` of an encrypted
repo took 4.6 s with 7 MiB of heap in use at the peak (`TestEncryptedStreamingMemory`, an
M-series Mac, the registry in process), so the cost per byte is a few hundred MB/s of a core
each way, small beside a network to the registry. What an encrypted repo does not do:

- a cosign signature under the legacy tag `sha256-<hex>.sig`, which names the subject by the
  digest the client knows: sign with `--registry-referrers-mode=oci-1-1`, the referrers API;
- verify the attachments of its versions: their layers are encrypted, and they are listed with
  `unsupported`;
- the render of an apt or rpm index from a row whose metadata the index left out (a metadata
  layer over 4 MiB, read from the registry): reindex, with the keys, writes the metadata of every
  row of an encrypted repo.

### The bearer-token key

The bearer tokens of `/v2` ([auth.md](auth.md#bearer-tokens-on-v2)) are signed with one server
key ([ADR 0010](adr/0010-bearer-token-signing-key.md)): a row of `keys` with the kind `jwt` and
no repo, its private key encrypted with the master key as the repo keys are, the lowercase
hexadecimal sha256 of its public key as its fingerprint and as the `kid` of every token. It is
the same on every replica because it lives in the database: a token one replica issues verifies
on the others, and nothing is mounted, generated per node or restarted to rotate it.

- **Made at startup**: `serve` loads it before it listens, or makes it when there is none (two
  replicas that start at once end up with one, as for a repo key), and logs its fingerprint and
  algorithm at info. `keys.tokenAlgorithm` (`ES256`, the default, or `EdDSA`) is the algorithm
  of the keys made from then on; a key keeps its own, so a change of algorithm is a rotation.
- **Without a master key**: `serve` signs with an ephemeral key in memory and warns that tokens
  do not survive a restart and are not shared between replicas. That is fine for one process;
  set `keys.masterKeyFile` or `keys.masterKeyEnv` for anything with replicas or restarts that
  clients should not notice.
- **A key that does not decrypt** (a database restored under another master key) stops `serve`
  with an error that names it. Start with the right master key, or retire it with
  `lajstrom admin key drop --token` and start again: a new key is made.
- **Rotation**: `lajstrom admin key rotate --token` makes a new key, which signs from then on on
  every replica, and retires the old one, which still verifies for 21 minutes, the token
  lifetime and the clock skew, so that no token issued before the rotation is refused before it
  expires. Retired rows stay in the table, ignored once retired longer than that ago. The
  replicas reload the keys at most once a second. A token of the new key verifies at once on
  the replica that issued it, which learns the key as it signs; for up to a second another
  replica may refuse it, and a client that asks for another token after that gets one that
  passes. A rotation is an audit row
  `key.rotate` without a repo, the new fingerprint as its subject, the retired one in its
  details. Rotate with the master key's rotation, when the algorithm changes, or at will:
  nothing else needs to happen.
- **Drop**: `lajstrom admin key rotate --token --drop` is the same with no grace: the old key,
  and a key that a rotation retired less than 21 minutes before, stop verifying within a second
  on every replica and every outstanding token dies, for a key that may have leaked or when
  every token must go now (a user who must lose access to `/v2` before their token expires).
  Clients get new tokens with their credentials at their next request. Its audit row says
  `"dropped": true`.
- **Export**: `lajstrom admin key export --token` prints the public key as PEM, for a verifier
  that is not Lajstrom, should one ever be needed.

The keys of the server can be listed with
`sqlite3 lajstrom.db "SELECT id, fingerprint, created_at, retired_at FROM keys WHERE kind = 'jwt'"`
(or the same query on Postgres). The active key has no `retired_at`; a dropped key's is 21
minutes before the drop, so that it verifies nothing.

### `lajstrom admin key`

Every subcommand needs the configuration and a migrated database; none goes through HTTP. Each but
`wrap` and `drop --master` needs the master keys (in the variable `keys.masterKeyEnv` names, the
file of `keys.masterKeyFile`, the directory of `keys.masterKeyDir`, or the data keys of
`keys.masterKeyKMS`, which it has the KMS unwrap at its start and exits `1` when one does not
open), and each of those but `rewrap` reads the key the index names to seal at its start and exits
`1` when it does not hold it.

| Command | What it does |
| --- | --- |
| `admin key export --repo apt/<repo>` | prints the repo's armored keyring, what `key.asc` serves; makes the key when there is none |
| `admin key rotate --repo apt/<repo>` | gives the repo a new key, retires the old one for `keys.retireGrace`, drops the repo's cached indexes; prints the new fingerprint. The new key is the KMS key of `keys.kms` when it is set, else one Lajstrom makes |
| `admin key rotate --repo apt/<repo> --kms <key URI>` | the same, the new key being that KMS key, e.g. `awskms:///alias/lajstrom-apt` ([Keys in a KMS](#keys-in-a-kms)) |
| `admin key rotate --repo apt/<repo> --local` | the same, the new key made by Lajstrom even when `keys.kms` is set |
| `admin key rotate --repo <format>/<repo> --encryption` | gives an encrypted repo a new key from `policy.encryption.key`, retires the old one, which keeps decrypting, and wraps every data key again for the new key with a keys referrer per manifest; prints the new fingerprint and the manifests wrapped again ([Encryption at rest](#encryption-at-rest)). Run again, it continues a rotation that stopped |
| `admin key export --token` | prints the public bearer-token key as PEM; makes the key when there is none |
| `admin key rotate --token` | a new bearer-token key; the old one verifies for 21 minutes; prints the new fingerprint |
| `admin key rotate --token --drop` | the same, and no old key verifies anything from then on, one still in its 21 minutes included |
| `admin key drop --token` | retires the bearer-token key without a successor, whether it decrypts or not (the next token a replica issues, or the next start of `serve`, makes one); prints its fingerprint |
| `admin key rewrap --dry-run [--to <id>]` | prints the key that seals, the keys of the command and of each live replica, the values under each key and under none, the open upload sessions under each key, and with `--to` what a run would refuse; writes nothing ([Replacing the master key](#replacing-the-master-key)) |
| `admin key rewrap --to <id>` | makes the master key of id the one that seals, waits a minute, seals every private key of the index and every webhook secret again under it, and counts again; its audit row is `key.rewrap`. It refuses while this command or a live replica does not hold the key, or a value is under no key it holds |
| `admin key rewrap --to <id> --allow-lost` | the same, leaving the values under no key it holds as they are ([A lost key](#a-lost-key)) |
| `admin key wrap --kms <key URI>` | makes a data key of the master key that the symmetric KMS key wraps, `awskms:///<key id, ARN or alias>` or `gcpkms://projects/…/cryptoKeys/<k>`, checks that the KMS unwraps it, writes its row of `wrapped_master_keys` and its audit row `key.wrap`, and prints its id and its entry of `keys.masterKeyKMS`, never the key ([The master key in a KMS](#the-master-key-in-a-kms)) |
| `admin key wrap --id <id>` | wraps the data key of `keys.masterKeyKMS` of that id again under its KMS key, after a rotation of a GCP key; `key.wrap` |
| `admin key drop --master <id>` | deletes the row of a data key, with `key.drop`; refuses while the index seals with it or a live replica holds it; prints the id |

`--repo` and `--token` exclude each other, and one of them is required. `--kms` and `--local` go
with `--repo` only, and exclude each other; `--encryption` goes with `--repo` only, and with
neither of them: the new key is what the repo's policy names. Without the master key
the token commands fail and say that `serve` signs with an ephemeral key then. `rewrap` takes
`--to` but with `--dry-run` (exit status `2` without it, or with an id that is not 16 lowercase
hexadecimal digits), and `--actor` and `--reason`, which `auth.requireReason` requires, as it does
for `wrap` and `drop --master`. `wrap` takes `--kms` or `--id`, and `drop` `--token` or
`--master`, one of them and not both.

## Readiness

`/-/readyz` answers `200 ok` while the index database answers a ping, no other replica serves on
it when it is SQLite, the replica holds the master key the index names to seal ([The master
key](#the-master-key)), the replica's clock is within 60 seconds of the database's
([Clocks](#clocks)), and every registry answered `GET /v2/`, with Lajstrom's credentials, within
the last minute; otherwise `503` with a line that names no host, user or registry (`index
database is unreachable`, `another replica serves on this SQLite database`, `this replica does not
hold the master key that seals: <id>`,
`this replica has not unwrapped the master key that seals: <id>` while the KMS has not unwrapped
that data key of `keys.masterKeyKMS` ([The master key in a KMS](#the-master-key-in-a-kms)),
`the clock of this
replica is 1m15s ahead of the database's`, `a registry has not answered for a minute`, or
`a registry has refused Lajstrom's credentials for a minute` when it answered `401` or `403`);
the log has the cause, a registry's once per outage, with the status it answered. `serve` pings
every registry at start and every 20 seconds after, each ping bounded by 10 seconds, so a
registry that stops answering takes the replicas out of the edge after about a minute, and they come
back at the first answer. `/-/healthz` is only "the process is up": point the liveness probe
there and the readiness probe at `/-/readyz`, so that an outage of the registry or the database
does not restart the pods.

While the database does not answer (Postgres stopped, restarting or refusing connections;
SQLite locked past its busy timeout), a request that needs the index, its authentication with
credentials included, is answered `503` with `Retry-After: 5` (on `/v2` and the API with the
code `UNAVAILABLE`, which docker retries), and logged with the cause. The replicas serve again at
the database's first answer, without a restart. Behind PgBouncer, its `server_login_retry` and
`query_wait_timeout` decide how long that takes ([deploy/databases.md](deploy/databases.md#restarts-and-a-forced-primary-switch)).

Where the check must run inside the container, as a Docker or Compose `healthcheck:` (the image
has no shell and no HTTP client), `lajstrom healthcheck` is the client: one `GET` of
`/-/readyz`, or of `/-/healthz` with `--live`, exit status 0 on `200` and 1 otherwise, one line
either way, 3 seconds at most (`--timeout`). `--url http://127.0.0.1:8080` names the server and
nothing else is read; an `https` URL is checked against the system's roots. Without it the
server is `server.listen` of the configuration on loopback, and only that key,
`LAJSTROM_SERVER_LISTEN` and `server.tls` are read, never a secret.

With `server.tls` set, serve speaks TLS only, and the check speaks `https` to it. The
certificate is pinned: the first certificate of `server.tls.certFile`, the file serve loaded,
is the only root the check trusts, and the server must present it, byte for byte. The check
goes to loopback while the certificate names the public host, so it verifies the name against
one that the certificate carries (its first DNS name, else its first address); the dates count
as for any client, so an expired certificate fails the check. The check reads that file and
never the key. A certificate renewed on disk fails the check until serve is restarted, which is
what loads it (`server.tls.certFile` in [configuration.md](configuration.md#server)), so the
orchestrator's restart picks it up. [deploy/compose.md](deploy/compose.md#the-health-check)
uses the check.

## Clocks

Claims on tags and fetches, reindex runs and bearer tokens compare times that other replicas
wrote: a claim is stale after `ingest.claimTTL`, a fetch claim or a run 2 minutes after its last
heartbeat, and a token is checked with 60 seconds of skew. So the clocks of the replicas must
agree with each other and with the database's within 60 seconds
([guarantees.md](spec/guarantees.md), clocks agree), and should agree within a second.

Run NTP on every host that runs `serve`, the database and the CLI: chrony (`chronyc tracking`
shows the offset, `chronyc sources` the servers), or systemd-timesyncd (`timedatectl
timesync-status`). A container has the clock of its host, so on Kubernetes and Compose it is the
nodes' that must be synchronised, and a managed database keeps its own.

`serve` compares its clock with the database's when it starts and at every heartbeat of its
row in `replicas`, every 30 seconds ([index-schema.md](spec/index-schema.md#coordination)).
Past 10 seconds it logs a warning at every comparison, past 60 seconds an error, and
[`/-/readyz`](#readiness) answers `503 the clock of this replica is 1m15s ahead of the
database's` (or `behind`) until the next comparison within the bound: the edge takes the
replica out, while its requests in flight and its background work (the reconcile loop) go on.
The comparison is the replica's time at the middle of a `SELECT clock_timestamp()` minus the
time it returns, so it is exact to half the round trip of the query.

`lajstrom reindex` and the `admin` commands that open the database compare the clock of their
host the same way before they run: past 10 seconds they log a warning, past 60 seconds they
write nothing and exit with status 1, `the clock of this host is 1m15s ahead of the database's;
the CLI and the replicas must agree within 60s: …`. Fix the clock of whichever host is off; if
it is the database's, every replica is not ready as well. `lajstrom migrate` does not compare.

The metric `lajstrom_clock_skew_seconds` is the last comparison: this replica's clock minus the
database's, in seconds, positive when the replica is ahead. Two replicas disagree by the
difference of their values. An alert that fires before readiness does:

```yaml
- alert: LajstromClockSkew
  expr: abs(lajstrom_clock_skew_seconds) > 10
  for: 5m
```

On SQLite the database runs in the process, its clock is the host's, and the skew is 0.

## Shutdown

On `SIGTERM`, `SIGINT` or `SIGHUP` (its terminal or SSH session closed; there is no reload),
`serve` drains. At once, `/-/readyz` answers `503 shutting down`, idle
keep-alive connections are closed, and every response from then on carries `Connection: close`;
the listener stays open for `server.shutdownDelay` (default `5s`), and the requests that arrive
meanwhile are served as usual. That is the time the edge needs to stop sending this replica new
requests: until it does, they would find the listener closed. Then the listener closes, so new
connections are refused. Requests in flight, uploads included, get `server.shutdownTimeout`
(default `30s`) to finish and are answered as usual; the process exits `0` once the last one is
done. At the deadline, the requests still running are aborted: their contexts are
cancelled, which stops their requests to the registry, and their connections closed; the
process waits up to 5 s for their handlers to return, closes the index and exits with an error
that says so. An upload aborted that way leaves nothing behind that another replica cannot
handle: an OCI upload session lives in the index and in the registry, so the client resumes it
or starts over on another replica; a publish cut off before its manifest is in the registry
published nothing, and one cut off after it is indexed by the next reconcile; a claim on a tag
expires after `ingest.claimTTL`. A reindex run in the background is cancelled at the
signal and finishes as failed; a proxy repo's fetch, when the listener closes. A second signal
stops the process at once, without the drain.

On SQLite, a `serve` that ends without the drain (`SIGKILL`, the OOM killer, a crash) leaves its
row of `replicas`, and the next start on the file finds it. When the next start runs on the same
host, boot and PID namespace and the kernel says that process is gone, it deletes the row and
starts. On Linux and macOS `serve` also holds, while it runs, the `flock(2)` lock of
`<file>-replica.lock`, a file it makes next to the SQLite file, as SQLite makes its `-journal`
and `-wal` files there; the kernel drops the lock when the process ends. A start of the same
boot that takes the lock deletes the row of the process that held it and starts, whatever its
host name and PID namespace: a container that its restart policy restarts in a new PID namespace
starts at once. Otherwise the start is refused with an error that names the row, until the row
is 2 minutes old; an orchestrator that restarts it on failure starts it then
([index-schema.md](spec/index-schema.md#coordination)). Leave the lock file where it is: it is
empty, and a start that finds it made again (another inode) waits as before.

Set `server.shutdownTimeout` from the longest upload a replica should finish,
`server.shutdownDelay` from how long the edge takes to stop sending to a stopping replica, and
the grace period of the orchestrator above the two together, or it kills the process before the
drain ends: `terminationGracePeriodSeconds` on Kubernetes (30 s by default), `stop_grace_period`
in Compose (10 s by default). Both defaults are below the 35 s of the defaults above:
`deploy/kubernetes` and `deploy/compose-production` set 40 s. On Kubernetes the endpoint of a
terminating pod is removed while the pod gets `SIGTERM`, not before, and the delay keeps the
listener open until the Service and the ingress have stopped sending to it; a rolling update on
a cluster needed 5 seconds ([deploy/kubernetes.md](deploy/kubernetes.md#upgrade)). A `preStop`
hook that sleeps does the same before `SIGTERM`; with one, the grace period counts the sleep
too. Behind nginx, which has no active check of `/-/readyz`, the delay must outlast the
`fail_timeout` of its upstream by more than a second ([reverse-proxy.md](reverse-proxy.md#restarts)).
A single replica gains nothing from the delay: set it to `0s`.

## Upgrades

A release may migrate the index database. Its migrations are expand or contract
([index-schema.md](spec/index-schema.md#upgrades)): after an expand migration the release
before still runs on the schema, so a rolling update and a rollback work; a contract migration
removes what the release before it stopped using, and its release notes say so
([release.md](release.md#migrations-in-the-notes)). Before every upgrade:

- **Back up the database** ([Backing up](#backing-up)). Past a contract migration, the backup is
  the only way back.
- **Read the notes of every release you skip.** Skipping releases is fine while their
  migrations are expand. A contract migration requires a release before it: from an older one,
  `serve` and `lajstrom migrate` refuse with `a pending migration would break the replicas
  serving on the schema`, apply nothing, and the old replicas keep serving. Upgrade through
  the release it requires, or stop every replica and run `lajstrom migrate --allow-breaking`.

A release that adds a configuration key or changes a default changes the configuration that
`serve` records: its first start writes a `config.change` row with that key and the `release`
([Changes of the configuration](configuration.md#changes-of-the-configuration)). During a rolling
update a replica of the release before that restarts writes another, the key removed: the
replicas did run two configurations then. Replicas that keep running with different files write a
row at each start that changes the record, which is how it shows.

### Several replicas

Run `lajstrom migrate` of the new release once, then roll the replicas. The replicas of the
release before keep serving on the migrated schema, and the new ones find nothing to apply.
`serve` still migrates on start, under the same lock, so a replica that starts before the
migration ran does it itself; a separate run is better for three reasons: a failing migration
stops the upgrade before any replica changes, a long one is not killed by the startup probe
(`deploy/kubernetes`: 30 tries, 2 s apart), and its output is in one place. On Kubernetes, the
Job [`deploy/kubernetes/migrate-job.yaml`](../deploy/kubernetes/migrate-job.yaml) is that run,
with the ConfigMap and the Secret of the Deployment. A Job's pod template cannot change, so each
upgrade deletes the one before:

```sh
kubectl delete job lajstrom-migrate --ignore-not-found
kubectl set image --local -f deploy/kubernetes/migrate-job.yaml \
  migrate=ghcr.io/lajstrom/lajstrom:v0.2.0 -o yaml | kubectl apply -f -
kubectl wait --for=condition=complete --timeout=30m job/lajstrom-migrate
kubectl logs job/lajstrom-migrate            # applied 0015
kubectl set image deployment/lajstrom lajstrom=ghcr.io/lajstrom/lajstrom:v0.2.0
kubectl rollout status deployment/lajstrom
```

A Job that fails (`kubectl wait --for=condition=failed`) applied nothing of the migration that
failed, and the replicas keep their image; its log says why. The run on a cluster, with the
outputs, is in [deploy/kubernetes.md](deploy/kubernetes.md#upgrade).

A Helm `pre-upgrade` hook or an Argo CD `PreSync` hook runs the same Job; the Helm chart does
([deploy/helm.md](deploy/helm.md#upgrades)). Without either, an
init container that runs `lajstrom migrate` before `serve` does the same in each new pod: the
first applies the migrations, the others find nothing.

During the update both releases serve. A request answered by the old release behaves as
before; where the two differ in a way that matters (a lock one of them does not take, as the
claims of #244 in [index-schema.md](spec/index-schema.md#coordination)), the notes say so.
Finish one rolling update before the next.

A rollback (`kubectl rollout undo`) runs the release before on the newer schema. After expand
migrations it starts and logs `the index schema is newer than this binary, and compatible with
it`; so does a rollback to the release a contract migration requires. To an older release it
refuses to start: `the schema is newer than this binary: schema version 0016 needs a binary
that knows migration 0015, and this one knows up to 0014`. Its pods crash-loop, the rollout
stalls, and the replicas of the newer release keep serving (`maxUnavailable: 0`). Roll forward,
or restore the backup of before the upgrade ([Restoring](#restoring)), which
loses the changes to users, tokens and bindings made since.

### One node

With SQLite there is one replica: stop it, back up the file, start the new release. `serve`
applies every migration on start, contract ones included, since nothing else serves on the
file; `lajstrom migrate` before it shows what is applied. Going back to the release before
follows the rollback above. The same holds for one replica on Postgres, such as the Compose
stack, except that `serve` on Postgres does not apply a contract migration that requires more
than the schema has: run `lajstrom migrate --allow-breaking` once it is stopped.

### A database user for serve

On a current schema `serve` changes nothing in it, so on Postgres it can run as a user with data
rights only, and `lajstrom migrate` as the owner of the schema: no replica can then drop or
alter a table, and a replica of a new release whose migrations nobody ran refuses to start
instead of migrating. As an administrator, make the user; then, as the owner (the user of the
migration's `database.dsn`, here `lajstrom`, which owns the database), grant it the data:

```sql
-- as an administrator
CREATE ROLE lajstrom_serve LOGIN PASSWORD '<a password>';
-- as the owner, connected to the database
GRANT USAGE ON SCHEMA public TO lajstrom_serve;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO lajstrom_serve;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO lajstrom_serve;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO lajstrom_serve;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO lajstrom_serve;
```

The first three cover the tables the migrations made so far, the last two the ones the owner's
later migrations make. Before Postgres 15 every user may create tables in `public`: also
`REVOKE CREATE ON SCHEMA public FROM PUBLIC`. Give `serve` (and `lajstrom admin`, `reindex`)
a `database.dsn` with `lajstrom_serve`, and the migration's run the owner's. With a migration
pending, `serve` exits with `permission denied for schema public (SQLSTATE 42501); this database
user may not change the schema: run lajstrom migrate as its owner first`.

## Limits

What bounds the work of one request, towards the registries and from the clients.

### Requests to the registries

Each request to a registry waits at most `registries[].timeout` (default `30s`) for the response
headers, connecting and the TLS handshake included (each at most 10 s); a blob then streams for
as long as its size needs.

A request that fails in a way another attempt may fix is sent again, at most
`registries[].retries` times (default `3`): a `429`, a `5xx` other than `501` and `505`, a
timeout, a connection refused, reset, or closed without an answer (a registry that restarts).
Never another `4xx`. Only idempotent requests are sent again: `GET`, `HEAD`, `DELETE` and the
`PUT` of a manifest, when their body can be sent again.
A `POST` that opens an upload session or mounts a blob, a `PATCH` that appends to one and the
`PUT` that closes it are sent once, and the error goes back to the client, which retries the
step. A blob that Lajstrom uploads itself (a file a frontend received, a metadata layer) is
uploaded again from the start, in a new session, when the upload failed that way: a blob is
content addressed, so uploading it twice is uploading it once. The wait before a retry doubles
from 250 ms, with up to half of it random, and is at most 3 s; a `Retry-After` of a `429` or a
`503` replaces it, and a registry that asks for more than 3 s gets no retry. A client that goes
away ends the wait. Each retry is a line at `debug` level, `registry request retried`, with the
method, the path, the attempt and the cause, never a header or the query; each attempt is its own
sample in `lajstrom_provider_request_duration_seconds`.

Each registry has a circuit breaker. Five requests in a row that the registry answers with a
`5xx` other than `501`, or does not answer, each after its retries, open it: for 30 s every
request to that registry fails at once instead of waiting for timeouts and retries. The client
gets `503` with `Retry-After`, the seconds until the trial below (on `/v2` with the code
`UNAVAILABLE`, which docker retries), and the log has `registry fails: circuit open` once, with
the registry's name. Then the breaker is half-open: up to three `GET` or `HEAD` requests go
through at once as trials, each of another repository, and the readiness ping of `serve`
besides; the others fail at once. The first answer to a trial closes the breaker (`registry
answers again: circuit closed`). Failed trials open it for another 30 s by the rule below for
five failures in a row: when they are of two repositories, or one of them is a failure no
request can cause, such as the ping's
([#1116](https://github.com/lajstrom/lajstrom/issues/1116)). So a client that keeps asking for
a repository the registry cannot serve does not keep a registry that came back unavailable:
that repository's trials fail, and the next trial of another repository, or the ping, closes
the breaker. A request with a body is never a trial, and fails at once until the breaker is
closed. A `4xx` is an answer; a `429`, a request whose client went away, an upload whose
client's body stalled or broke off as it streamed through to the registry, and one that the
registry dropped while Lajstrom had waited a second or more on the client's body
([below](#requests-from-clients)), count neither way, and a trial that counts neither way
frees its place.

The five failures in a row open the breaker only when they are of two repositories at least,
or one of them is a failure no request can cause
([#972](https://github.com/lajstrom/lajstrom/issues/972)). A request is held against the
repository it names (`/v2/<name>/manifests/…`, `blobs/…`, `blobs/uploads/…`, `tags/list`,
`referrers/…`; the instance prefix is part of the name), whatever its method, tag, digest or
upload: a repository that the registry cannot serve, damaged in its storage or a name the
registry mishandles, fails every request of it, and must not fail every other repository with
it. The others keep working, and that repository's own breaker caps its requests (below).
A request of no repository is held against its path (`/v2/_catalog`), or against its host when
that is not the registry's (a token realm, the storage a blob redirects to). The failures that
no request can cause are those of `GET /v2/`, the readiness ping, and of a request whose
connection to the registry's host could not be made: its name does not resolve, the connection
is refused, the host or network cannot be reached, the connect timed out. A timeout waiting for
the answer, and a connection closed or reset once the request was sent, may be the request's
doing, and are held against its repository.

Each repository has a breaker of its own under the registry's
([#1117](https://github.com/lajstrom/lajstrom/issues/1117)), as Envoy ejects one host of a
cluster and not the cluster. Five failures in a row of one repository, with no answer of it in
between (another repository's answer does not count), open it: for 30 s that repository's
requests fail at once and reach nothing. The client gets `503` with `Retry-After`, the seconds
until the repository's trial, and the status text alone, as the registry's `500` before it
said nothing more. Then one `GET` or `HEAD` of the repository is its trial: an answer closes its
breaker (`registry answers the repository again`), a failure opens it for another 30 s. The
refused requests do not count toward the registry's breaker, and when a repository's breaker
opens, the registry's failures in a row that were all that repository's are forgotten, so that a
failure of another repository starts from zero. The log has `registry fails the requests of one
repository: they fail at once for a while` at warn, with the repository, at most once in 30 s. A
failure no request can cause is not the repository's; the repositories' breakers count only while
the registry's is closed, and are forgotten when it opens. Each registry keeps the state of 1024
repositories at most, and forgets the one asked longest ago first.

Five failures in a row of one repository also make the registry's breaker send a request of its
own, the probe: one `GET /v2/`, without credentials and without retries, that waits at most
`registries[].timeout` ([#1119](https://github.com/lajstrom/lajstrom/issues/1119)). A probe
that gets no answer, or a `5xx` other than `501`, is a failure no request can cause, and opens
the breaker, unless the registry answered another request while it ran. Any other answer, a
`401` too, ends the run of failures, as any answer does. At most one probe is in flight, and at
most one is sent a second; each is a sample of `lajstrom_provider_request_duration_seconds` with
the operation `ping`, as the readiness ping is.

So a registry that is down or cannot be reached opens the breaker after five requests, whatever
they ask, and so does one that fails the requests of two repositories or more. One that answers
`5xx` or hangs while a single repository is asked opens it after five requests and the probe,
within `registries[].timeout` of the fifth. One that still answers `GET /v2/` while every request
of the one repository asked fails, its storage down, does not open it: from Lajstrom that looks
like a broken repository, and on Zot and distribution `GET /v2/` does not touch the storage.
Five failures in a row of one repository log `registry fails the requests of one repository
only: circuit kept closed` at warn, with the repository, at most once in 30 s: a line that
comes back names a repository to check in the registry. Every such run is counted in
`lajstrom_provider_circuit_held_total{registry}`, also those the log leaves out. The `circuit
open` line names up to five of the repositories (or paths, hosts) whose failures opened it,
`repositories`, and how many failures were of the kind no request can cause, `registryWide`.

`lajstrom_provider_circuit_open{registry}` is `1` while the breaker is open, and
`lajstrom_provider_circuit_opens_total{registry}` counts its openings from closed, not the
re-openings after a failed trial: a breaker that opens and closes between two scrapes shows
there, not in the gauge. No label names the repository; the log lines do. An alert on
`increase(lajstrom_provider_circuit_held_total[1h]) > 0` says that a repository is broken in
the registry, and the log line names it.

The ping that the open breaker refuses counts as unanswered, so a breaker that stays open for
a minute turns [`/-/readyz`](#readiness) to `503`, as a registry that does not answer does.

A registry whose host name does not resolve (its container stopped on a compose network, a
DNS outage), whose host or network cannot be reached (no route), or that after the retries
refuses or resets connections, closes them without an answer (it is stopped or restarting) or
does not answer within `registries[].timeout` (it hangs), is unavailable from the first request
on: the client gets `503` without `Retry-After` (on `/v2` with the code `UNAVAILABLE`), and each
such request counts as unanswered for the breaker, which opens after five as above. When the
name does not resolve, the connection is refused or the host cannot be reached, which no request
can cause, that is whatever the five asked; when the registry resets or closes the connections,
or hangs, once they are of two repositories, a readiness ping failed among them, or the probe
failed after them. A request that ends because its client went away, or because the client's
body stalled or broke off, is not one of them: that is the client's doing. Nor does an upload that the registry dropped
while Lajstrom waited on the client's body count ([below](#requests-from-clients)), though it
fails all the same.

### An eventually consistent registry

Some registries answer `201` to a push before every read sees it: ECR, by the reports of tool
maintainers for 100 ms to several seconds, and GHCR now and then for a fraction of a second
([registries/README.md](registries/README.md#consistency)). Lajstrom does not index a version
until the registry serves it. After the manifest's `PUT` every publish reads the manifest back
by digest; on a registry not classified `strong`, its tag and its blobs too. What it does not
see it reads again, after 100 to 200 ms, then twice as long each time, at most 5 s a wait, for
[`ingest.visibilityTimeout`](configuration.md#ingest) (30 s), or the registry's
`capabilities.consistencyBound` when that is longer. On a registry that serves at once this
costs one `HEAD` per publish on a `strong` one, and a `HEAD` per blob and the tag more on the
others.

What an operator of ECR sees:

- At startup, `registry capabilities … consistency=eventual`, and a warning that no bound of the
  lag is known until `registries[].capabilities.consistencyBound` is set. `lajstrom registry
  probe` measures the lag of a registry of type `generic`; for ECR, #19 does.
- A publish the registry served after more than a second: `ingest: the registry served a push
  late` at info, with the time it took.
- The first write to an upload session that the registry answers `BLOB_UPLOAD_UNKNOWN` within
  30 s (or `consistencyBound`) of the `POST` that opened it is sent again, with the same backoff,
  when Lajstrom holds the bytes: a frontend's upload, a config or a metadata layer. A client's
  own upload through `/v2` streams, so it is not sent twice: the client gets
  `BLOB_UPLOAD_UNKNOWN` and starts the blob again, as docker and oras do.
- A publish the registry did not serve in time: the client gets `503` with `Retry-After: 30`
  (on `/v2` the code `UNAVAILABLE`, which docker and oras retry, with a message and a `detail`
  that name what the registry does not serve yet: the manifest, the tag, the first 20 blobs and
  how many more; on the other frontends and the API, and in a prefetch's result, the message
  names the same after the status text, `Service Unavailable; the registry took
  raw/scratch/tool@sha256:… and does not serve the tag 1.0.0 yet; the same request again
  completes it`, #667), and the
  log has `ingest: the registry took a push and does not serve it yet` at warning, naming what
  was missing. The
  manifest stays in the registry and the index has no version. The claim on the tag stays as
  well, for `ingest.claimTTL`: another digest under the tag is `409`, and the same publish
  again completes it, also from a frontend that builds the manifest again with another
  `created` time: an upload of the same files takes the first manifest over. A client that
  never retries leaves the manifest for reindex to index.
- A referrer (a signature, an SBOM) waits twice as long, until the registry lists it among its
  subject's referrers too: Docker Hub's referrers list was seen a minute behind.
- An npm dist-tag or deprecation the registry did not serve in time is `503` the same way. Its
  journal entry stays claimed in the index; the next change of that package adopts it once the
  registry serves it, and answers `503` until then, or until the claim is stale.
- A manifest `PUT` that the registry answers `MANIFEST_BLOB_UNKNOWN`, from a publish or from a
  push to an `oci` repo, is sent again with the same backoff for the same time: every blob it
  names was read or uploaded a moment before. Past the time the client gets the registry's
  refusal; for a push to an `oci` repo the message also names the first blob of the manifest
  the registry does not have, which Lajstrom finds with one `HEAD` per blob (#850).

### A registry's limits and quotas

A registry may refuse a write because a limit or a quota of its own is reached. Lajstrom tells
that refusal from refused credentials (#357):

- The client gets `403`. On `/v2` the code is `DENIED`, which docker and oras show and do not
  retry; the management API gives `FORBIDDEN` (a prefetch). The message names the registry by
  its `registries[].name`, the status and the limit, `its quota` or `its size limit or its
  quota`, and nothing of the registry's own words.
- The log has `registry refused a write for a limit or a quota of its own; raise it or free
  room` at warn, with the registry and the operation. On ECR the line is `ECR refused to
  create a repository for a service quota of the account`.
- Nothing was published: the same upload fails until the limit is raised or room is freed.
  Retrying does not help, so Lajstrom does not retry.

What each registry answers, and where its limit is raised:

| Registry | Answer | Limit |
| --- | --- | --- |
| ECR | `LimitExceededException` from `CreateRepository` | the account's service quotas: 100,000 repositories a region, 100,000 images a repository, both adjustable in Service Quotas ([ecr.md](registries/ecr.md)) |
| Harbor | `403 DENIED` "… will exceed the configured upper limit of …" to a blob's closing `PUT` and to a manifest `PUT` (measured) | the project's storage quota ([harbor.md](registries/harbor.md#quotas)) |
| Gitea, Forgejo | `403` with an empty body to the closing `PUT` of a blob (measured) | `[packages] LIMIT_SIZE_CONTAINER`, or the owner's `LIMIT_TOTAL_OWNER_SIZE`: the empty answer does not tell which ([gitea.md](registries/gitea.md)) |
| Quay | `403 DENIED` "Quota has been exceeded on namespace" (from its source, not measured) | the namespace's quota |

Two kinds of answer count as a limit:
- a `403` or `DENIED` whose message speaks of a quota or of exceeding a limit, on any request;
- a `403` to a `PATCH`, or to the closing `PUT`, of an upload session the registry had opened
  for the same credentials. A `403` that says `UNAUTHORIZED`, or speaks of the token or the
  credentials (ECR's expired token), is not a limit.

Every other `401` and `403` is still refused credentials: the client gets `502`.

Some answers are not limits. A registry's `413`, a file too large for it, stays `413`. A `429`
(Docker Hub's pull limit, ECR's throttling) stays `503` with `Retry-After`: it passes with
time. An `oci` upstream's refusals keep their rule ([below](#upstreams-of-oci-proxy-repos)).

To refuse an oversized file before it streams instead of after:
- `registries[].capabilities.maxBlobSize` makes `/v2` answer `413 SIZE_INVALID` before the
  upload when its size is declared, or where its bytes pass the bound
  ([configuration.md](configuration.md#registries)). For Gitea, set it to
  `LIMIT_SIZE_CONTAINER`.
- On the frontends, a repo's `policy.maxFileSize` does the same.

### Upstreams of oci proxy repos

An `oci` proxy repo ([quickstart/oci-proxy.md](quickstart/oci-proxy.md),
[proxy-and-group.md](spec/proxy-and-group.md) §11) asks its upstream through the generic
provider's client, so its requests carry `upstreams[].timeout` and `upstreams[].retries` as a
registry's do, and its circuit breaker; they are counted in the `lajstrom_provider_*` series
under the upstream's name. Unlike a registry's, an upstream's open breaker answers `502` at once,
without `Retry-After`. An upstream is not pinged, and its repositories are its images: one that
refuses connections or cannot be reached opens the breaker after five requests as a registry
does; one that answers `5xx` or hangs while a single image is asked of it opens it after five
requests and the breaker's probe, which waits at most `upstreams[].timeout`
([#1119](https://github.com/lajstrom/lajstrom/issues/1119)). Until then each request waits its
timeout and retries. After five failures in a row of one image, that image's requests fail at
once for 30 s whatever the probe found, as a registry's repository's do
([#1117](https://github.com/lajstrom/lajstrom/issues/1117)). Its timeout bounds the wait for headers, not a blob whose bytes stop coming ([#883](https://github.com/lajstrom/lajstrom/issues/883)). The guide's
[§5](quickstart/oci-proxy.md#5-a-poor-link-to-the-upstream) has what a blocked, slow, dropping
or hanging upstream does, as measured, the hosts to allow, and what to do.

**Docker Hub's pull limit.** A pull is a manifest `GET`; a `HEAD` does not count, and a
multi-arch image counts once per platform pulled. Lajstrom revalidates tags with `HEAD` and never
asks for a manifest or a blob the backend or its cache holds, so a cold pull of a multi-arch
image costs two counted pulls (the index and the platform), and a warm one none. Without
credentials the budget is per egress address, shared by every replica and every other host
behind it; a personal access token in `upstreams[].auth` (`passwordEnv`) gives a budget of its
own, and a paid plan none.

- `lajstrom_proxy_upstream_ratelimit_remaining{upstream}`, `_limit` and `_window_seconds` are
  what the upstream said last, the window from `w=`; below 10 % left, `serve` logs a warning
  once until it rises again. Alert on `remaining / limit < 0.1`.
- Past the limit Docker Hub answers `429`: a tag whose row is cached is served from it however
  old, a manifest or a layer the backend holds is served from the backend, and anything else is
  `503 TOOMANYREQUESTS` with Docker Hub's `Retry-After`, at most 60 s.
- A larger `metadataTTL` on the repo (`1h`, `24h`) spends fewer `HEAD`s, which cost nothing on
  Docker Hub but are requests all the same, at the price of seeing a moved tag later.

**What the database holds.** The upstream's tags, the manifests and indexes it served and what
each lists are `proxy_meta` rows of the repo; the backend holds the blobs and the complete
manifests and indexes, under keep-tags. A lost database costs a `HEAD` per tag and a counted
`GET` per manifest or index the backend does not hold; on a backend whose tags do not move, the
tags themselves are in the database only.

### Requests from clients

| Bound | Value | What happens |
| --- | --- | --- |
| request headers | 10 s, fixed | a client that has not sent its headers in 10 s is disconnected |
| header size | 1 MiB, fixed | `431 Request Header Fields Too Large` |
| idle keep-alive connection | 120 s, fixed | the connection is closed |
| a body that stops moving | `server.stallTimeout`, `1m` | each read of a request body and each write of a response must move within it, or the connection is closed. An upload whose body stops is answered `408 Request Timeout` (`BLOB_UPLOAD_INVALID` or `MANIFEST_INVALID` on `/v2`) and logged at info, `request body stalled` with the bytes read: the client stopped, not Lajstrom |
| uploads at once | `server.maxConcurrentUploads`, 32 | `503` with `Retry-After: 5`, before the body is read |
| the bytes of the spooled `/v2` chunks of `uploads.spoolUnknownLength` | `server.spoolBudget`, no budget by default, per replica | `503 UNAVAILABLE` with `Retry-After: 5` for the chunk that would pass it, before a byte of it reaches the registry; the session keeps its offset |
| a manifest | `server.maxManifestSize`, 4 MiB | `413` |
| the layers of a manifest | 1 000, fixed | `400 MANIFEST_INVALID` naming the bound, on every repo, before Lajstrom asks the registry about any layer |
| a body of the management API | 64 KiB, fixed | `413` |
| a file a frontend receives | the repo's `policy.maxFileSize`; by default npm 512 MiB, pypi and maven 4 GiB, apt and raw 8 GiB | `413` |
| a blob of `/v2` | the repo's `policy.maxFileSize`, on an `oci` repo too (by default as for a file, 16 GiB for `oci`), or the registry's `capabilities.maxBlobSize` when it is smaller (GHCR's 10 GB from the vendor table); [below](#large-blobs-ml-models) | `413 SIZE_INVALID` naming the bound, before the blob streams when its size is declared (`Content-Length`, `Content-Range`), else where the bytes of the session pass the bound, counted across its `PATCH`es and the closing `PUT`; the session ends |
| live `/v2` upload sessions of a principal | `server.uploadSessions.perRepo`, 256 in one repo, and `server.uploadSessions.perPrincipal`, 1024 in all repos, on each replica | `429 TOOMANYREQUESTS` with `Retry-After` for a new session, naming the bound and its key. A session counts while a request on it runs and for 5 minutes after the last one; an idle one stays resumable until it expires, an hour after its last request. Its `DELETE`, its closing `PUT` and an error that ends it free the slot at once |
| the files of a Maven deploy | the repo's `policy.maven.maxSessionFiles`, 256 by default, in one publication session | `400` naming the bound and the key, before the file is stored; a file of the session sent again replaces it. Signatures and `.sigstore.json` count, checksum files and `maven-metadata.xml` do not; a deploy of a version that exists starts its own session |

There is no bound on the whole length of a request or a response: a blob streams for as long as
its size needs, which a fixed read or write timeout would cut off. `server.stallTimeout` bounds
what a slow or stuck client can hold instead (a connection, a goroutine, an upload slot, a
connection to the registry): only time in which no byte moves counts, and the time the server
waits for the registry or the index between two reads does not. A client behind a slow link
keeps sending and passes; one that stops sending, or opens a download and stops reading, is cut
off. The limit on uploads at once is per replica, 32 by default (#246): set it from what a replica
can hold at once: the memory of the frontend uploads (a chunk of 8 MiB each and the bounded
metadata of [Performance](#performance)), the disk for the `/v2` chunks that
`uploads.spoolUnknownLength` spools, which `server.spoolBudget` bounds on its own, and the
connections to the registry; `0` lifts it. A request refused for it is in the access log with status `503`. How many requests a
client may send is the edge's to limit.

A request whose client went away while it ran, and which the handler then answered with a `5xx`
or not at all, is in the access log and the HTTP metrics with status `499` (nginx's), its cause
logged at debug rather than as `request failed` at error; one whose client left after a lower
status was sent keeps it, with `aborted=true` when the body came short. Lajstrom's own timeouts
and the abort at the end of the [shutdown](#shutdown) stay `5xx`.

The registry, and any proxy in front of it, must wait longer for a request body than Lajstrom
does: their body timeout above `server.stallTimeout`. A `/v2` upload streams through to the
registry, so a client that pauses pauses the registry's request too. Within
`server.stallTimeout` Lajstrom keeps waiting; a registry that gives up first closes the
connection while no read of the client's body has failed, and the upload fails though the
client kept within Lajstrom's bound. nginx's `client_body_timeout` is 60 s between
two reads by default ([nginx](https://nginx.org/en/docs/http/ngx_http_core_module.html#client_body_timeout)),
the default `server.stallTimeout`, so the two race. Raise the registry's and its proxy's (600 s,
as [reverse-proxy.md](reverse-proxy.md) sets for the edge), or set `server.stallTimeout` below
them; with `0s` Lajstrom never cuts, and every pause the registry cuts fails the upload.

Such a failure does not count toward the [circuit breaker](#requests-to-the-registries) (#648):
when the registry drops a request while Lajstrom has waited a second or more on the client's
body, the request counts neither way, and the log has `registry dropped a request that waited
on its body` at info, with the method, the path and the wait. A line like it now and then is a
client that paused; many of them say that a body timeout is below `server.stallTimeout`. A
registry that drops a request while its body moves, or once the body came whole, still counts:
that registry is down, and a request that counts neither way does not reset the count, so its
readiness pings and the other requests that fail open the breaker as before.

The bounds on live upload sessions count per replica too: a replica counts the sessions it has
answered a request of, so behind N replicas a principal may hold up to N times as many, and one
replica may refuse a session while another has room. Raise `server.uploadSessions.perRepo` when
more CI runners than about 50 push new layers into one repo with one credential at once; a
refused session is in the access log with status `429`, and counted in
`lajstrom_upload_sessions_refused_total` by the bound it met, `limit="repo"` (`perRepo`) or
`limit="principal"` (`perPrincipal`). `lajstrom_upload_sessions_live` is how many sessions the
replica counts at the scrape, of all principals: a refusal count that keeps rising while that
gauge sits near a bound times the principals that push is the sign to raise the bound.

### Large blobs: ML models

The default bound of a file or a blob is its format's: npm 512 MiB, pypi and maven 4 GiB, apt and
raw 8 GiB, `oci` 16 GiB, above the largest of each that the package size survey of #439 found (an
image layer of 10.78 GiB, rocm/pytorch). Machine-learning models are larger: one blob of 131 GiB
for a 70B model in fp16 (Ollama, KitOps), shards of up to about 50 GB (Docker Model Runner). An
`oci` repo for models raises its own bound, 64 to 256 GiB, a mirror of Ollama's models
terabytes:

```sh
curl -s -X PATCH -u admin "$LAJSTROM/api/v1/repos/oci/models" \
  -H 'Content-Type: application/json' -d '{"policy": {"maxFileSize": 274877906944}}'   # 256 GiB
```

The registry's `capabilities.maxBlobSize`, when it is smaller, still wins (GHCR's 10 GB a layer
cannot be raised), and every hop must take such a blob too:

- **distribution and Zot on S3**: S3 takes at most 10 000 parts, so the storage driver's
  `chunksize` must be at least the blob's size / 10 000 (13.1 MiB for 131 GiB; 26 MiB for 256 GiB),
  and `multipartcopychunksize` large enough for the copy that commits the upload;
- **Harbor**: `BEEGO_MAX_UPLOAD_SIZE_BYTES` of its core;
- **Nexus** on S3: `nexus.s3.multipartupload.chunksize`;
- **the edge and any proxy** between the client, Lajstrom and the registry: no body limit
  (nginx `client_max_body_size 0`), no request buffering (`proxy_request_buffering off`), and
  timeouts that cut a stalled transfer, never a long one (Traefik's `readTimeout=0`; an edge
  whose timeout bounds the whole request cuts a blob of 100 GiB).
  [reverse-proxy.md](reverse-proxy.md) has the nginx, Caddy and Traefik settings.

Lajstrom itself streams a `/v2` blob and spools nothing of it, so its disk needs no room for one;
`server.stallTimeout` only cuts a transfer that stops moving.

## Performance

Lajstrom streams bodies and holds none in memory (#62), so its memory does not grow with the
size of a file or the number of transfers, and a transfer is as fast as the registry and the
network allow:

| Path | What happens to the body |
| --- | --- |
| a download: `GET /v2/…/blobs/<digest>`, `/raw/`, the apt pool, PyPI and Maven files | `format.ServeBlob`: one request to the registry, its body copied to the client through a fixed buffer, or a `307` to the registry's storage |
| a `/v2` blob upload: `POST`, `PATCH`, `PUT` of a session | the client's body is the body of the request to the registry's session (`facade.requestBody`, the provider's `repository.send`), or of several, one after the other, where the registry has a chunk bound (`uploads.chunkSize`, GHCR's 4 MiB, #697); with [`registries[].uploads.spoolUnknownLength`](configuration.md#uploads) on, a chunk of unknown length into a session that holds bytes is spooled first to one temporary file of the chunk's size in `$TMPDIR`, unlinked as soon as it is made and closed when the request ends |
| a raw `PUT`, an apt `PUT …/upload`, a Maven `PUT` of a file, a twine or uv upload, an npm publish, a proxy fetch | streamed into an upload session of the registry as it arrives (`ingest.Pipeline.UploadStream`, `ingest.Pipeline.Add`, [ADR 0014](adr/0014-uploads-stream-into-the-registry.md)): in chunks of 8 MiB (4 MiB on GHCR, which refuses a larger `PATCH`; [`registries[].uploads.chunkSize`](configuration.md#registries) sets another size), each a `PATCH`, one held in memory per upload, while sha256 is computed, and md5 and sha1 of a `.deb`, whose head, up to the end of its control member, is read first for the package name, or md5, sha1 and sha512 of a Maven file; the session is closed with that digest only once every check passed, and cancelled otherwise. No disk. A wheel's METADATA, or a `.zip` sdist's PKG-INFO, is read as it passes, from the end of the zip and the local entries that the inspector holds; one that it could not follow (something before the first entry, or a data descriptor without its signature, before it; a directory larger than the 4 MiB it holds) is read back from the registry by range requests once committed, and a refusal then leaves the blob to the registry's garbage collection; a directory of more than 262 144 headers that streamed after the local entries is refused before the commit, storing nothing. An npm tarball is read as its base64 is decoded, and its session closed only once the rest of the publish body is read and checked. A proxy fetch's body is the upstream's answer, hashed besides with the algorithm of the upstream's strongest checksum, which must match before the session is closed |
| what is read into memory | metadata only, each with a bound: a manifest (`server.maxManifestSize`, 4 MiB), a metadata layer (4 MiB), a POM (4 MiB), a deb's control archive (4 MiB unpacked) and the head of an apt upload up to it (4 MiB), `maven-metadata.xml` (1 MiB), a wheel's `METADATA` (4 MiB), the end of a wheel that streams (4 MiB) and its local entries that may be its `METADATA` (8 MiB), a zip's central directory, read a header at a time to find the core metadata, of which only a 64 KiB buffer and the one or two headers named like it are kept (about 140 KiB at the 2^18 headers it takes, whatever their number; `zip.NewReader`, before #696, held 70 MiB), the `package.json` of an npm tarball (2 MiB) and the paths of its entries (16 MiB), the rest of an npm publish body (4 MiB), the fields of a twine upload (8 MiB), and the blocks of a zip's directory that ingest reads at offsets (64 KiB each, at most 32 kept) |

No frontend upload takes disk: raw, apt, Maven, PyPI and npm uploads stream into the registry
(ADR 0014), so `server.maxConcurrentUploads` and the repos' `policy.maxFileSize` no longer bound
`$TMPDIR` for them.
A proxy repo's fetch streams the upstream's file into the registry the same way, checked
against the upstream's checksum before the session is closed, and takes no disk either
([proxy-and-group.md](spec/proxy-and-group.md) §5).
`/v2` uploads take no disk of Lajstrom's, but for the spooled chunks of a registry with
`uploads.spoolUnknownLength` on: that is the only temporary file left on a blob's path, and
`server.spoolBudget` bounds the bytes those chunks hold at once on a replica.

The streaming audit of #62 read every `io.ReadAll`, `bytes.Buffer` and temporary file of
`internal/` and `cmd/`: none is on a blob's path; each reads one of the bounded documents above,
renders an index, or is the opt-in spool of a `/v2` chunk. `TestStreamingMemory` (`internal/facade`) checks the
same in `make test`: 1 GiB up and down through `/v2` against an in-process registry with the
heap in use under 64 MiB. `TestEncryptedStreamingMemory` does it through the cipher of an
encrypted repo ([Encryption at rest](#encryption-at-rest)): AES-256-CTR, the HMAC and the two
sha256 of the upload, the HMAC and the digest of the download, 1 GiB each way in 4.6 s on an
M-series Mac with 7 MiB of heap in use at the peak.

### The load test

`make load` ([test/load/run.sh](../test/load/run.sh), [testing.md](testing.md#load)) serves
`bin/lajstrom` with a SQLite index against the dev stack's Zot, pushes one object of 1 GiB of
random bytes through a raw repo (`curl -T`) and through `/v2` (`oras push`), downloads it 8
times at once each way (`curl`, and `oras blob fetch --output -`), checks every sha256, and
every 0.2 s samples the server's resident set (`ps`), its Go heap in use
(`go_memstats_heap_inuse_bytes` of the metrics listener) and the temporary files it holds open
(`lsof`). It exits 1 when the resident set of a phase passes `LAJSTROM_LOAD_MAX_RSS_MIB`, by
default 256 MiB, the bound of #62, and 2 when a transfer fails or a digest differs. It checks
the free disk before it starts and deletes what it pushed when it ends.

```sh
make dev-up
make load                                   # 1 upload at a time, 8 downloads at once
LAJSTROM_LOAD_UPLOADS=8 make load           # 8 uploads at once too: 11 GiB of disk
LAJSTROM_LOAD_SUMMARY=load.md make load     # the table as Markdown in load.md, too
```

`LAJSTROM_LOAD_UPLOADS` is how many uploads run at once in each upload phase, 1 by default;
each goes to a file or image of its own (`big-<i>.bin`, `oci/<run>/big-<i>:v1`), a repository
of its own in the registry, so that no upload finds its blob there already and skips sending
it. The disk it needs at the peak, when
Docker's disk is on the same filesystem as `$TMPDIR`: during the raw `PUT`, the object and one
upload in Zot's upload area per upload, 1 + U times the object; during the `/v2` push, the
object, Zot's one copy (it deduplicates the same bytes) and U uploads, 2 + U times; plus 1 GiB.
At 1 GiB that is 4 GiB for one upload and 11 GiB for 8. Before raw streamed (ADR 0014), the raw
`PUT` also took one spool per upload, 1 + 2 × U times, 18 GiB for 8.

The [Load workflow](../.github/workflows/load.yml) runs it on a GitHub Linux runner every night,
on demand, and on a pull request that changes the script or the workflow, at 1 GiB with 8
uploads and 8 downloads at once, and puts the table in the job summary. It is not a required
check: a failed run is a regression to look into, not a gate on other pull requests.

#### On Linux, 8 uploads and 8 downloads at once

Measured before raw uploads streamed ([ADR 0014](adr/0014-uploads-stream-into-the-registry.md)):
a raw `PUT` then wrote its whole body to a spool in `$TMPDIR` before it sent it, which the
temporary files of its rows show. A raw `PUT` now holds no temporary file.

On 2026-11-10, the Load workflow on its own pull request (#287,
[run 42778572674](https://github.com/lajstrom/lajstrom/actions/runs/42778572674), three
attempts), Lajstrom built from `f45dffb`, the merge of #287 into #286 (the code of main at
`cd2391d`, the script of #286), on a GitHub `ubuntu-latest` runner (image
`ubuntu-26.04` 20261101.186.1): Ubuntu 26.04.1 LTS, kernel 7.0.0-1019-azure, 4 vCPUs of an AMD
EPYC (7763, 9V45 and 9V74 in the three attempts), 16 GiB, Docker 29.4.2, Zot v2.1.23 of the dev
stack, 86 GiB free on the root filesystem (no SDK had to go), client and server on the same
runner. The first attempt:

```text
$ LAJSTROM_LOAD_UPLOADS=8 make load
lajstrom f45dffb (f45dffb, 2026-11-10T07:54:49Z), Linux x86_64, 4 CPUs; object 1024 MiB, 8 uploads and 8 downloads at once; registry localhost:5000
phase           MiB        s    MiB/s  RSS MiB heap MiB  tmp MiB samples
idle              0     0.00        0       65       27        0     28
raw-put        8192    57.65      142       66       39     8192    221
raw-get        8192     6.83     1199       32        5        0     20
v2-push        8192    19.89      412       33        6        0     72
v2-get         8192     8.75      936       33        5        0     25
load: every digest matched; the peak resident set stayed within 256 MiB
```

The three attempts:

| Phase | Bytes | Time | Throughput | Peak resident set | Peak heap in use | Temporary files |
| --- | --- | --- | --- | --- | --- | --- |
| idle, before the first transfer | | | | 65 MiB | 26–27 MiB | |
| raw `PUT`, 8 at once | 8 GiB | 57.7–89.6 s | 91–142 MiB/s | 65–66 MiB | 39 MiB | 8 GiB, 8 whole bodies |
| raw `GET`, 8 at once | 8 GiB | 4.7–6.8 s | 1199–1747 MiB/s | 31–32 MiB | 4–5 MiB | none |
| `oras push` through `/v2`, 8 at once | 8 GiB | 19.9–33.2 s | 247–412 MiB/s | 33 MiB | 5–6 MiB | none |
| `oras blob fetch` through `/v2`, 8 at once | 8 GiB | 6.1–8.8 s | 936–1341 MiB/s | 32–33 MiB | 5 MiB | none |

So the bound of #62 holds with 8 transfers of 1 GiB at once in each direction, raw and `/v2`:
the peak resident set was 66 MiB, during the 8 raw `PUT`s, one MiB above the idle process,
and the heap in use peaked at 39 MiB there, with 8 GiB of bodies in flight. The raw `PUT`s were
the slowest phase: each body was written twice on the runner's one disk, to the spool of that
time and then to Zot's upload area, where a `/v2` push writes it once, and the 4 vCPUs are
shared by the 8 clients, Lajstrom and Zot. The times vary from one attempt to the next with the
runner's host.

#### On macOS, 1 upload at a time

Measured before raw uploads streamed (ADR 0014), like the run above: the temporary file of the
raw `PUT` is the spool of that time.

On 2026-11-09, Lajstrom at `129dc47`, an Apple M4 Pro with 14 cores and 24 GiB, macOS 27.0.1,
Zot v2.1.23 of the dev stack in OrbStack, client and server on the same machine:

```text
$ make load
lajstrom v0.0.1-180-g129dc47-dirty (129dc47, 2026-11-09T21:23:45Z), Darwin arm64, 14 CPUs; object 1024 MiB, 8 downloads at once; registry localhost:5000
phase           MiB        s    MiB/s  RSS MiB heap MiB  tmp MiB samples
idle              0     0.00        0       64       25        0     26
raw-put        1024     4.36      235       31       26     1024      5
raw-get        8192     6.00     1365       35       30        0      6
v2-push        1024     2.62      391       37       32        0      5
v2-get         8192     5.00     1638       33       35        0      7
load: every digest matched; the peak resident set stayed under 256 MiB
```

Four runs that day, the others with the same script while other jobs used the machine:

| Phase | Bytes | Time | Throughput | Peak resident set | Peak heap in use | Temporary file |
| --- | --- | --- | --- | --- | --- | --- |
| idle, before the first transfer | | | | 64–65 MiB | 23–26 MiB | |
| raw `PUT`, one | 1 GiB | 4.0–5.3 s | 192–256 MiB/s | 31–65 MiB | 26–29 MiB | 1 GiB, the whole body |
| raw `GET`, 8 at once | 8 GiB | 2.5–6.0 s | 1365–3287 MiB/s | 30–36 MiB | 28–32 MiB | none |
| `oras push` through `/v2`, one | 1 GiB | 1.9–3.3 s | 312–551 MiB/s | 32–38 MiB | 30–34 MiB | none |
| `oras blob fetch` through `/v2`, 8 at once | 8 GiB | 2.8–5.0 s | 1638–2895 MiB/s | 29–41 MiB | 32–37 MiB | none |

The resident set of a transfer never passed what the idle process held after its start, and
the heap grew by 10 MiB over 18 GiB moved: nothing scales with the size of a body or the number
of downloads. A raw `PUT` took longer than a `/v2` push of the same bytes because it wrote
the spool first (about 1 GiB/s here) and then streamed it to the registry. The download
throughput is the sum of 8 clients that each hash what they get, on the machine that also runs
Lajstrom and Zot: it is the throughput of the whole setup, not a bound of Lajstrom's.

The uploads ran one at a time there: 8 at once needed 18 GiB of free disk with the spool (11 GiB
now, [above](#the-load-test)) and the machine had 6.

Not measured: a registry behind object storage, where a download is a `307` and does not pass
through Lajstrom at all; a registry on another machine, where the network and not the disk
bounds a transfer.

## Metrics

Prometheus scrapes `GET /metrics` on the metrics listener, `server.metricsListen` (default
`127.0.0.1:9464`), a listener of its own that the edge never routes to; the main listener answers
`404` there. `server.pprof: true` adds Go's `/debug/pprof/` to it. Every series is named
`lajstrom_*` (plus the Go runtime's `go_*` and `process_*`), and no label carries a repo or
package name: the labels are route patterns, methods, statuses, registry names and operations,
so the number of series is fixed by the code and the configuration.

| Series | Labels | What |
| --- | --- | --- |
| `lajstrom_http_request_duration_seconds` | `method`, `route`, `status` | time to answer a request, by the route pattern it matched (`unmatched` for none); `status` is `499` when the client went away and the answer was a `5xx` or none, as in the access log ([Requests from clients](#requests-from-clients)) |
| `lajstrom_http_request_size_bytes`, `lajstrom_http_response_size_bytes` | the same | the declared request body, the bytes written back |
| `lajstrom_provider_request_duration_seconds` | `registry`, `operation`, `method`, `status` | a request to a backend registry, each retry its own, to its response headers; `operation` is `ping`, `catalog`, `manifest`, `blob`, `upload`, `tags`, `referrers` or `other` (a token realm, a redirect to the storage); `status` is `error` without an answer |
| `lajstrom_provider_circuit_open` | `registry` | `1` while the [circuit breaker](#requests-to-the-registries) of the registry is open, its requests failing at once; `0` otherwise |
| `lajstrom_provider_circuit_opens_total` | `registry` | times the circuit breaker of the registry opened from closed; a re-opening after a failed trial is not counted |
| `lajstrom_provider_circuit_held_total` | `registry` | runs of failures in a row that reached the circuit breaker's threshold from one repository only and left it closed: a repository the registry cannot serve, which the warn line `registry fails the requests of one repository only` names |
| `lajstrom_db_query_duration_seconds` | `method`, `result` | a statement of the index database, by the store method that ran it (`GetRepo`, `UpsertVersion`, …); a missing row is `ok`, a refused or failed statement `error` |
| `lajstrom_ingest_total` | `format`, `result` | publishes through the ingest pipeline: `published`, `existed` (an idempotent repeat), `invalid`, `conflict`, `error` |
| `lajstrom_attachments_indexed_total` | `kind`, `verification` | attachment rows ingest wrote for the referrers it stored (#89): `kind` is `signature`, `sbom`, `scan`, `provenance`, `attestation` or `other`; `verification` is `verified`, `untrusted`, `unsigned`, `invalid` or `unsupported` |
| `lajstrom_attachments_index_failures_total` | | referrers stored whose attachment rows were not written (a layer not read, the database): the push succeeded, and the next reindex of the repo writes them |
| `lajstrom_proxy_upstream_request_duration_seconds` | `upstream`, `operation`, `status` | requests of proxy repos to their upstreams ([proxy-and-group.md](spec/proxy-and-group.md)), to the response headers: `document`, `file` or `forward` (a client's request sent on: npm audit), the status or `error` |
| `lajstrom_proxy_documents_total` | `upstream`, `result` | reads of upstream documents: `fresh` (the cache), `revalidated` (`304`), `refreshed` (`200`), `absent` (`404`, `410`), `stale` (the upstream failed, the cache or the held versions served), `offline`, `shared` (a miss that waited for the request another miss on this replica sent) |
| `lajstrom_proxy_fetches_total` | `upstream`, `result` | file requests of proxy repos: `held` (a hit), `fetched` (a miss downloaded and published), `shared` (a miss another request or replica fetched), `mounted` (a blob of an `oci` proxy that the backend held at another path of the repo and mounted, with no request to the upstream), `completed` (a blob of an `oci` proxy that no client asked for at the path, fetched to complete a platform a client pulled: it asked for one of its layers), `transit` (a GET of an `oci` proxy's blob whose copy another request held, streamed to its client from a GET of its own, verified, stored nowhere), `missing`, `rejected` (checksum, size, `Validate`), `error` |
| `lajstrom_spool_bytes` | | the bytes the spooled `/v2` chunks of `uploads.spoolUnknownLength` hold in `$TMPDIR` now, which `server.spoolBudget` bounds |
| `lajstrom_spool_refusals_total` | | chunks answered `503` because they would pass `server.spoolBudget` |
| `lajstrom_proxy_upstream_ratelimit_limit`, `lajstrom_proxy_upstream_ratelimit_remaining`, `lajstrom_proxy_upstream_ratelimit_window_seconds` | `upstream` | gauges: what an `oci` upstream last said of its rate limit in `ratelimit-limit` and `ratelimit-remaining` (Docker Hub: `100;w=21600`), the window from `w=`; fewer than 10 % left is logged at warn ([proxy-and-group.md](spec/proxy-and-group.md) §11.7). An `oci` upstream's own requests are in the `lajstrom_provider_*` series under its name |
| `lajstrom_clock_skew_seconds` | | this replica's clock minus the index database's at the last comparison, at the start and every 30 seconds; positive when the replica is ahead ([Clocks](#clocks)) |
| `lajstrom_auth_throttled_total` | `throttle` | requests answered `429` by a throttle ([auth.md](auth.md#failed-logins)): `account` and `address` (failed logins), `token` (requests to `/v2/token`) |
| `lajstrom_upload_sessions_refused_total` | `limit` | new `/v2` upload sessions answered `429` at a bound of `server.uploadSessions` on this replica ([Requests from clients](#requests-from-clients)): `repo` (`perRepo`), `principal` (`perPrincipal`) |
| `lajstrom_upload_sessions_live` | | the live `/v2` upload sessions this replica counts toward `server.uploadSessions`, of all principals, at the scrape: a session counts while a request on it runs and for 5 minutes after the last one. Always `0` while both bounds are `0`, which count nothing |
| `lajstrom_download_digest_mismatches_total` | `registry` | downloads aborted because the bytes the registry sent do not have their digest ([guarantees.md](spec/guarantees.md), INV-40): a blob streamed to a frontend's or `/v2`'s client, a manifest of `/v2`; the log line `response aborted` names it. Anything but 0 is a registry that serves other bytes than it stored |
| `lajstrom_oidc_refreshes_total` | `outcome` | this replica's refreshes of OIDC logins at the IdP with `auth.oidc.refresh.interval` ([auth.md](auth.md#asking-the-idp-again), #1282): `ok` (the IdP confirmed the login), `refused` (it answered `invalid_grant`, and the login's token is revoked), `error` (any other answer, or none: nothing ends, and the login is asked again after a backoff) and `dropped` (a login whose token was revoked, expired or never minted, forgotten without a call) |
| `lajstrom_build_info` | `version`, `commit`, `goversion` | always 1 |

**What to watch of the refresh of OIDC logins.** `refused` is people the IdP no longer lets in,
one per login, each with its `token.revoke` row (`source: refresh`); a burst of them after a
change at the IdP (a new client secret, a policy that shortens sessions) is the IdP ending logins
it should not, and those people log in again. `error` that rises and stays is the IdP down or the
client misconfigured (`invalid_client`): the warn lines `a login's refresh failed` name the kind,
and while it lasts no login is confirmed, so a removal at the IdP ends nothing until it answers
again, and the window falls back to `auth.oidc.tokenLifetime`. `ok` is about the live logins
divided by the interval, summed over the replicas, which is the load on the IdP's token endpoint.
The callback's warn line `the IdP issued no refresh token` and `user.login` rows with
`refresh: false` are logins the refresh does not reach: add `offline_access` to `auth.oidc.scopes`
where the IdP needs it.

```yaml
# prometheus.yml
scrape_configs:
  - job_name: lajstrom
    static_configs:
      - targets: ["lajstrom-a:9464", "lajstrom-b:9464"]
```

On Kubernetes, with `server.metricsListen: "0.0.0.0:9464"`, a port `metrics` on the pod that no
Ingress names, and the Prometheus operator, the shape the Helm chart renders with
`metrics.serviceMonitor.enabled` ([deploy/helm.md](deploy/helm.md#metrics)):

```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: lajstrom
spec:
  selector:
    matchLabels: {app.kubernetes.io/name: lajstrom}
  endpoints:
    - port: metrics
      path: /metrics
      interval: 30s
```

## Audit

Every write and every change of the control plane is one row of the `audit` table of the index
([rbac.md](spec/rbac.md) §5):

| Actions | Written by |
| --- | --- |
| `push`, `delete` | the frontends and the facade, through the ingest pipeline and the delete paths; the facade itself for a push to an `oci` repo |
| `npm.dist-tag`, `npm.deprecate` | an entry of an npm package's journal: `npm dist-tag`, `npm deprecate`, the dist-tag of a publish ([ADR 0012](adr/0012-npm-profile-routes-and-dist-tags-journal.md)) |
| `pypi.yank` | an entry of a pypi package's journal: the yank and the unyank of a version through the API, `details.op` `yank` or `unyank` ([api.md](api.md#yank-a-pypi-version-put-and-delete-apiv1repospypinamepackagespackageversionsversionyank)) |
| `proxy.fetch` | a proxy repo that published a file it fetched from its upstream, as the principal whose request missed ([proxy-and-group.md](spec/proxy-and-group.md) §5) |
| `proxy.reject` | a proxy repo that refused a file of its upstream for its bytes: a checksum, `Validate`, a bound ([rbac.md](spec/rbac.md) §7) |
| `repo.create`, `repo.update`, `repo.delete`, `repo.reindex`, `repo.cache.purge` | the API, the CLI and the repos of the configuration; `repo.cache.purge` from `DELETE …/upstream-cache` |
| `user.create`, `user.rename`, `user.disable`, `user.enable`, `user.password`, `user.delete` | the API and `lajstrom admin user`; `user.create` also `POST /api/v1/bootstrap`, for the first admin; `user.disable` also `serve`, by `anonymous` with `source: inactivity` and `reason: inactive`, at the authentication of a user inactive beyond `auth.disableInactiveUsersAfter` ([auth.md](auth.md#inactive-users)) |
| `user.unlock` | `POST /api/v1/users/<name>/unlock`, `lajstrom admin user unlock`, and an admin's new password, beside its `user.password`: the end of a lock of the lockout that was in force, with its `lockedUntil` ([auth.md](auth.md#the-lockout)) |
| `user.password` by the user, `user.mustchange` | a user's own change of its password, `POST /api/v1/users/<name>/password` with `currentPassword` or `lajstrom change-password`, the row's principal its subject; an admin's `PATCH` of `mustChange`, with the new value as `mustChange` in its details. A `user.password` or `user.create` that left the password to be changed has `mustChange: true` ([auth.md](auth.md#password-rules-your-own-password-change-at-first-use)) |
| `binding.create`, `binding.delete` | the API and `lajstrom admin binding` |
| `token.create`, `token.revoke` | personal access tokens and deploy tokens, from the API and the CLI; a personal access token also from `npm login` and `npm logout`; the token of a web UI's sign-in revoked by the server as idle (`auth.login.idleTimeout`), by `anonymous` with `source` and `reason` `idle`; the token of an OIDC login whose refresh the IdP refused (`auth.oidc.refresh.interval`), by `anonymous` with `source: refresh`, `reason: refused` and `refreshedAt` ([auth.md](auth.md#asking-the-idp-again)) |
| `user.groups` | `serve`, by `anonymous` with `source: refresh`: a refresh of an OIDC login whose ID token changed the identity's groups, with `issuer`, `subject`, `groups`, `previous` and `token`, the login's token |
| `key.rotate`, `key.drop` | `lajstrom admin key` |
| `reconcile` | the [reconcile](#reconcile) loop of `serve`, one row per repo that a run changed |
| `webhook.create`, `webhook.update`, `webhook.delete`, `webhook.secret` | the API and `lajstrom admin webhook`, with the URL's host in `details.urlHost` and never the URL ([Webhooks](#webhooks)) |
| `ci.policy.create`, `ci.policy.update`, `ci.policy.renew`, `ci.policy.approve`, `ci.policy.delete` | the API and `lajstrom admin ci-policy`: a CI trust policy of the API, its issuer, claims, grants, state and expiry, the `previous` ones of a change, and the `signIn` of a web UI's request ([auth.md](auth.md#token-exchange-for-ci)) |
| `ci.policy.expire` | `serve`, by `anonymous` with `source: expiry`: a CI trust policy of the API whose expiry passed, marked once by one replica within a minute |
| `approval.request`, `approval.approve`, `approval.reject` | the API: a request for a second admin made in place of a change, by the requester, subject `approval:<id>`; its approval, beside the `binding.create` or `token.create` it makes, with `approval` and the request's `changeReason`; its rejection ([Approval of privileged changes](#approval-of-privileged-changes)). A request and an approval have `credential`, `password` or the sign-in's `token:<id>` (#1393); one made on a release before has none |
| `approval.expire` | `serve`, by `anonymous` with `source: expiry`: a request still pending 7 days after it was made, marked once by one replica within a minute, which writes its `approval.expired` event too (#1336) |
| `login.block` | `serve`, by `anonymous`: a throttle of failed logins or of wrong bootstrap tokens that tripped, the account or the address, at most 60 a minute per replica, with `suppressed`; and a lock of the lockout, `limit: lockout`, once per lock whatever the replicas, with its `until` ([Failed logins and the edge](#failed-logins-and-the-edge)) |
| `config.change` | `serve`, by `anonymous` with `source: config`, at a start whose configuration is not the one last recorded on the database: one row per change whatever the replicas, the keys that changed with their values before and after, secrets excluded ([configuration.md](configuration.md#changes-of-the-configuration)) |
| `token.exchange` | `POST /-/oidc/token`: a CI token minted (`outcome: minted`), or a refusal (`outcome: refused`), at most one a minute per project or client address and replica, with `suppressed` ([auth.md](auth.md#audit-1)) |
| `referrers.repair` | a reindex run of the reconcile loop or with verify (CLI or API) that pushed a subject's `sha256-<hex>` index again with the referrers it lacked, as the principal of the run ([Reindex](#what-a-run-does)) |
| `audit.prune` | `lajstrom admin audit prune`, by `anonymous` with `source: cli`: a prune of the oldest rows, `pending` with what it counted, then `ok` or `failed` with what it deleted ([Pruning the audit log](#pruning-the-audit-log)) |
| `access.review` | `POST /api/v1/access-reviews`, by the admin who reviewed an access report: subject `sha256:<hex>` of the report, its `generatedAt`, `scope` and the `note` in the details ([Reviewing access](#reviewing-access)); reading the report writes none |

A row has the time, the principal (`user:<uid>`, `token:<id>`, `anonymous`) and, for a user,
its name at the time (`principalName`, which stays when the user is renamed or deleted), the
action, the repo, the subject (a package and version, the user or binding acted upon), the
manifest digest, the client address and details: the change, the source of a change of the
control plane (`api`, `cli`, `config`, `bootstrap` for the first admin, `npm` for the token of
`npm login` and `npm logout`), the request id of a change made over HTTP, and for the command
line the `host`, the `osUser` and, when given, the `actor`, and the `changeReason` of the command
line or of the API, required with `auth.requireReason` ([A lost password](#a-lost-password),
[Approval of privileged changes](#approval-of-privileged-changes)); a write or a fetch that came through a group is its
member's row, with the group in `details.via` (`"via": "npm/all"`). The client address is the one of the access log
([ADR 0011](adr/0011-client-address-behind-a-proxy.md)): behind a proxy of
`server.trustedProxies`, the client that `X-Forwarded-For` names, not the proxy. The rows of the
ingest pipeline, a `push` through `/v2` or a frontend and a `delete`, read the address and the
request id from the request that made them.

**The row is written in the transaction of its change.** There is no change of the index
without its row and no row without its change; when the database is down, the change fails with
it, and nothing is buffered or dropped. #46 asked for an asynchronous queue that drops events
when the database is down; with the row in the change's transaction there is nothing left for
such a queue to save, so there is none.

**A write to the registry has its row before it.** No transaction spans the registry, so a
push, a delete, a journal entry or a proxied ingest writes its row `pending` before it asks the
registry, and no write is made without it. The row then says how the write ended, its `state`:
`ok`, written in the transaction that records the write in the index; `failed`, with the
`error` the client was answered (the registry refused, or the index failed after the registry
had the write, which reindex repairs); `unknown`, when the row is still pending after
`ingest.claimTTL`: the process stopped, or the database failed, between the registry and the
index, and the registry may or may not have the write. Reindex and the reconcile loop mark those
rows `unknown` and bring the index to what the registry has
([index-schema.md](spec/index-schema.md#the-audit-row-of-a-registry-write),
[guarantees.md](spec/guarantees.md) INV-14). Every other row is `ok`.

**Not audited:** reads (`pull`, `GET`), and the bearer tokens of `/v2/token`, which a docker
or oras client gets for every pull and push: a row each would be noise, and what a token then
allows is audited itself. Every request, with its principal, is in the access log.

**Reading it:** `GET /api/v1/audit` as admin, newest first, by repo, principal, action, state
and time, a page at a time ([api.md](api.md#audit)), here with `LAJSTROM` the server's URL:

```sh
curl -fsS -u admin "$LAJSTROM/api/v1/audit?repo=raw/scratch&since=2026-11-09T00:00:00Z&limit=50" | jq -c '.events[]'
# the writes whose outcome only the registry knows
curl -fsS -u admin "$LAJSTROM/api/v1/audit?state=unknown" | jq -c '.events[] | {at, action, repo, subject, digest}'
```

or SQL on the index. The table is part of the backup of the index; with `audit.log` every row
also leaves it as a log line (below), and `lajstrom admin audit prune` deletes the oldest.

### Exporting the audit log

With `audit.log` (on by default, [configuration.md](configuration.md#audit)) every row is also a
log line on standard error once its change commits, written by the process that committed it,
`serve` or a command against the database ([rbac.md](spec/rbac.md) §5, #1278). The line is `msg`
`audit` at info whatever `log.level` says, in the format of `log.format`, with the row's fields as
`GET /api/v1/audit` answers them and `details` whole, so one parser reads the log store and the
API:

```json
{"time":"2026-11-17T09:30:01.204Z","level":"INFO","msg":"audit","id":4181,"at":"2026-11-17T09:30:01.198112Z","principal":"user:01a1c136-5180-7b5e-95ce-428e99e68887","principalName":"admin","action":"binding.create","subject":"user:01a1c136-51a6-7883-a350-b1cf6000a23f","ip":"10.0.4.17","state":"ok","details":{"id":2,"role":"writer","repoMask":"raw/*","source":"api","requestId":"…"}}
```

- **A line per committed state.** A registry write has two: `pending`, then `ok` or `failed`;
  a row marked `unknown` by a reindex has that line too, and its outcome's when its writer ends
  after it. A transaction rolled back writes none, nor does a commit whose result is unknown.
- **No secret.** The line holds the committed row and nothing else, and no row holds a password,
  a token, a hash of either, or a webhook's URL or secret.
- **What loses a line.** A process that stops between its commit and its line, or a line that
  standard error cannot take: the change stands, and the feed has the row (below). A restore of a
  snapshot writes the line of its own row, not of the rows it brings back; a prune writes none for
  the rows it deletes.
- **Long lines.** A `config.change` line can reach 64 KiB, which a container runtime splits
  (containerd at 16 KiB) and the collector's CRI parser joins again.
- **Turning it off.** `audit.log: false` writes no line; the rows and the feed stay. It is a key
  of the configuration and not of `log`, so the start that turns it off writes `config.change`.

**A collector's recipe.** The platform's pipeline that collects standard error (Fluent Bit,
Vector, the cloud's agent) sends the lines with `msg` `audit` to a store of their own: a SIEM, or
a bucket with object lock, whose admins are not the database's. That copy is what the database's
credentials do not reach. With `log.format: json`, in Vector:

```yaml
sources:
  lajstrom:
    type: kubernetes_logs          # joins the lines that containerd split
    extra_label_selector: app.kubernetes.io/name=lajstrom
transforms:
  parsed:
    type: remap
    inputs: [lajstrom]
    source: . = parse_json!(.message)
  audit:
    type: filter
    inputs: [parsed]
    condition: .msg == "audit"
sinks:
  audit-store:
    type: aws_s3                   # a bucket with object lock: a write-once store
    inputs: [audit]
    bucket: lajstrom-audit
    region: eu-central-1
    key_prefix: "audit/%Y/%m/%d/"
    encoding: {codec: json}
```

### Reconciling the log store with the feed

`GET /api/v1/audit?after=<id>` answers the rows whose id is above `<id>` by id ascending, with the
list's filters, `limit` up to 1000 and no `next` ([api.md](api.md#feed-get-apiv1auditafterid)).
It finds what the log store lacks and what changed in the database since the line was written:

- **A line lost.** A row of the feed that the log store does not have: its process stopped
  between the commit and the line. Add it from the feed.
- **A row changed or deleted in the database.** A line of the log store whose row the feed
  answers otherwise, in another final state, with other fields, or not at all while no prune
  took it: whoever holds the database's credentials changed it. Alert; the log store's line is
  the row as it committed (PCI DSS 10.3.4).
- **A row still pending.** The feed answers a row in its state at the time: ask again from an id
  below a `pending` one for its outcome.

The ids are unique and never used again, a prune's deletions included, but on PostgreSQL and
CockroachDB a row whose transaction commits after another's can show with a lower id after it. A
collector of the feed resumes from the newest id it held 10 minutes before, and drops the ids it
already has. After a restore from a backup or a snapshot, the database takes again the ids of the
rows written after its copy: keep the rows held that the database lost, and take the ids above the
newest the database has for new ones. A job with the admin role, here for the ids of one page:

```sh
from=4180   # the newest id the job held 10 minutes ago
curl -fsS -u admin "$LAJSTROM/api/v1/audit?after=$from&limit=1000" | jq -cS '.events[]' >feed.jsonl
# the log store's lines of the same ids, the last line of each id, without the line's own fields
jq -cS --argjson from "$from" 'select(.msg == "audit" and .id > $from) | del(.time, .level, .msg)' lines.jsonl |
	jq -scS 'group_by(.id) | map(last) | .[]' >lines-last.jsonl
diff lines-last.jsonl feed.jsonl   # a line lost, a row changed or deleted, or one still pending
```

### Pruning the audit log

The table grows by a row per write and per change. `lajstrom admin audit prune` deletes the rows
before a cut-off, against the database, with the configuration and the credentials of `serve`;
no route of the API deletes a row, so that no credential of the admin role can erase the trail of
what it did ([rbac.md](spec/rbac.md) §5):

```sh
# what it would delete: the count, and the first and the last of the ids and times
lajstrom admin audit prune --before 400d --dry-run
lajstrom admin audit prune --before 400d --actor ops@example.com --reason CHG-2211
lajstrom admin audit prune --before 2025-09-01T00:00:00Z --force --reason "the log store keeps 7 years"
```

- **The floors.** `--before` takes an RFC 3339 time or an age in days. A cut-off less than 365
  days before the database's time is refused, exit status `2`, before anything is written, unless
  `--force`, which goes down to 90 days and no further: PCI DSS 10.5.1 asks for 12 months of
  history, the last three immediately available, and with `--force` the log store keeps the year.
  The age, the cut-off and the floors are counted on the database's clock, and, as every command
  against the database, the prune writes nothing while this host's clock is more than 60 seconds
  off it ([Clocks](#clocks)).
- **What it keeps.** A row still `pending`, and a `push` whose subject is a digest, a referrer's,
  which a reindex reads to repair a subject's referrers index on a registry without the referrers
  API.
- **How it deletes.** It counts first, then writes its row `audit.prune` (`subject` `audit`,
  `details` `{"before", "rows", "firstId", "lastId", "firstAt", "lastAt", "force"}` with the
  origin of the command line), `pending`, in a transaction of its own, and deletes up to the last
  id it counted, 10,000 rows at a time, the oldest first, each batch a transaction of its own, so
  that `serve` writes on. Its row ends `ok` with `deleted`, or `failed` with `deleted` and the
  error. One that stops leaves what it deleted deleted, its row `pending` (`unknown` after a
  reindex) and the rest to a next run. It prints what it counted and deleted as one line of JSON.
- **A reason.** It takes `--actor` and `--reason`, and with `auth.requireReason` it needs a
  reason ([Approval of privileged changes](#approval-of-privileged-changes)).
- **Snapshots** are not touched: a snapshot made before keeps the rows of its window, and its
  restore brings them back. A deleted row is otherwise only in the log store and in the backups
  made before.
- **The space.** PostgreSQL reuses the space of the deleted rows after a vacuum, which autovacuum
  runs. SQLite keeps it in its free pages for its own reuse; `VACUUM` gives it back to the file
  system, with `serve` stopped, since it rewrites the file.

**A CronJob**, with the Deployment's configuration and the database's Secret, as `serve` has them:

```yaml
apiVersion: batch/v1
kind: CronJob
metadata:
  name: lajstrom-audit-prune
spec:
  schedule: "41 2 * * 0"
  concurrencyPolicy: Forbid
  jobTemplate:
    spec:
      backoffLimit: 0
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: prune
              image: ghcr.io/lajstrom/lajstrom:v0.1.0
              args: [admin, audit, prune, --before, 400d, --config, /etc/lajstrom/lajstrom.yaml]
              env:
                - {name: LAJSTROM_ACTOR, value: cronjob/lajstrom-audit-prune}
                - {name: LAJSTROM_REASON, value: "retention: 400 days in the table, the log store keeps the rest"}
                - name: LAJSTROM_DATABASE_DSN
                  valueFrom: {secretKeyRef: {name: lajstrom-database, key: dsn}}
              volumeMounts:
                - {name: config, mountPath: /etc/lajstrom, readOnly: true}
          volumes:
            - name: config
              configMap: {name: lajstrom}
```

Run it once with `--dry-run` before you schedule it. Its `audit.prune` rows, a week apart, are the
record that the retention runs.

## Webhooks

A webhook is a URL that Lajstrom sends a signed `POST` to when a version is published or
deleted, or a repo is created or deleted ([webhooks.md](spec/webhooks.md)): to start a CI job,
refresh a mirror, post to a chat. The request is a CloudEvent (`application/cloudevents+json`)
with the Standard Webhooks headers, so a receiver verifies it with any Standard Webhooks library.

**What it needs.** The master key (`keys.masterKeyEnv` or `keys.masterKeyFile`): every webhook's
secret is encrypted with it, and without it no webhook is created and no replica delivers. Every
replica delivers, `webhooks.workers` at a time ([configuration.md](configuration.md#webhooks));
the events wait in the index database, so a replica that stops loses none, and `0` on a replica
leaves its share to the others.

**Making one.** A repo's maintainer (`manage`) makes the webhooks of that repo; the admin role
makes those of a mask (`apt/*`, `*/*`), which also get the events of repos created later
([api.md](api.md#webhooks)):

```sh
# the events of raw/scratch to a CI job; the answer holds the secret, the one time it is shown
curl -fsS -u alice -X POST "$LAJSTROM/api/v1/repos/raw/scratch/webhooks" \
  -d '{"url": "https://ci.example.com/hooks/lajstrom", "events": ["version.published"]}' | jq .
# every repo of every format, as admin
lajstrom admin webhook create --mask '*/*' --url https://audit.example.com/lajstrom
# the requests for a second admin, to the admins' chat (auth.md, Telling the second admin)
lajstrom admin webhook create --mask '*/*' --url https://chat.example.com/hooks/admins \
  --events approval.requested,approval.approved,approval.rejected,approval.expired
```

The events of the admin, those of a CI trust policy (`ci.policy.*`) and of a request for a second
admin (`approval.*`), go only to a webhook of a mask with a `*` that covers theirs, never to a
repo's: a request of an `admin` binding or of a binding on `*/*` only to a webhook of `*/*`.

Keep the secret where the receiver reads it; `POST …/webhooks/<id>/secret` (or `lajstrom admin
webhook rotate <id>`) makes a new one, which signs every request from then on.

**Testing it.** `POST …/webhooks/<id>/test` (`lajstrom admin webhook test <id>`) sends a
`webhook.ping` from the replica that took the request, once, and answers what happened: the
status, or why there was none. `GET …/webhooks/<id>/deliveries` is its delivery log, newest
first.

**What it reaches.** A webhook reaches a host of `webhooks.allowedHosts` as it is; any other host
only over `https` and only at public addresses, after every redirect too: never loopback, a
private network, or the metadata service at `169.254.169.254` ([guarantees.md](spec/guarantees.md)
INV-44). A receiver inside your network goes into `webhooks.allowedHosts`. Behind an egress proxy
(`HTTPS_PROXY`), Lajstrom refuses an address of a private range in the URL and leaves the rest to
the proxy. A refused target reads `refused: the host has no public address` in the delivery log,
whether the address was private or the name did not resolve; the log of `serve` at `debug` says
which, by the webhook's id and host.

**When a receiver is down.** Each delivery is tried again after 30 s, then twice as long each
time up to an hour, `webhooks.maxAttempts` times in all (8 by default, about 4 hours), then it is
`failed`, logged at warn with the webhook's id, host, the event and the last status or error.
Answer `2xx` once the event is stored, and do the work after: a receiver slower than
`webhooks.timeout` (10 s) is a failed attempt. Events come at least once and in any order: keep
the `id` of the events you processed (the `webhook-id` header), and order by `time`.

**Rows and backups.** The webhooks and their delivery logs are tables of the index
(`webhooks`, `webhook_deliveries`), part of the control plane: backed up with the database,
never rebuilt by reindex. Delivery-log rows older than `webhooks.retention` (7 days) are deleted.
A database restored from a backup sends again the deliveries that were pending at the backup.

**Not sent.** Reindex and the reconcile loop send no event for what they add or remove: a push
straight to the registry is no write through Lajstrom. Neither do pushes to `oci` repos,
referrers, npm dist-tags and deprecations: later types, which receivers ignore until they know
them.

## Retention

Lajstrom keeps every version until someone deletes it: no rule inside the server deletes
versions (decided on [#72](https://github.com/lajstrom/lajstrom/issues/72)). A retention policy is
a job that the operator's scheduler runs, a Kubernetes CronJob, a CI schedule or cron, with
`lajstrom admin retention`, a client of the management API: it lists the packages and versions
of a repo (`GET …/packages`, `GET …/packages/<package>/versions`), decides, and deletes through
`POST …/versions:delete` ([api.md](api.md#delete-versions-in-a-batch-post-apiv1reposformatnameversionsdelete)).
Every deletion has an audit row with the job's id and its token (`details.job`,
`details.token`).

```sh
export LAJSTROM_URL=https://art.example.com LAJSTROM_TOKEN_FILE=/run/secrets/retention-token
lajstrom admin retention --repo npm/internal --keep-last 10 --max-age 90d            # a dry run
lajstrom admin retention --repo npm/internal --keep-last 10 --max-age 90d --apply    # deletes
lajstrom admin retention --repo raw/builds --package 'nightly/*' --max-age 14d --output json
lajstrom admin retention --repo maven/snapshots --keep-builds 3 --max-age 14d --apply  # SNAPSHOT builds, below
```

**The rules.** A version is kept when any rule keeps it: it is one of the `--keep-last N` newest of
its package, by the publish time of its first variant; it is younger than `--max-age` (`90d`,
`36h`), by its newest variant; a pointer names it, an npm dist-tag, `latest` included; or it is
the newest version of its package, unless `--delete-newest`. At least one of `--keep-last` and
`--max-age` is required. `--package` limits the run to the packages whose name matches the glob
(`path.Match`, where `*` does not match `/`: `@acme/*`, `nightly/*`); give it again for more.
Without it the run covers every package of the repo. The time is the server's, from the `Date`
of its first answer, and the publish time that of the manifest (`org.opencontainers.image.created`), which the frontends
write from the server's clock and a client pushing on `/v2` from its own, within
`server.maxCreatedAhead` and `server.maxCreatedBehind` of the server's
([configuration.md](configuration.md)).

**SNAPSHOT builds.** In a maven repo, the builds of a SNAPSHOT version (`1.0-20261114.101112-3`
of `1.0-SNAPSHOT`, one per deploy: [manifest-profile.md](spec/manifest-profile.md) §4.2) are not
counted among the versions of their package. `--keep-last` and `--max-age` decide the releases,
ranked among the releases, and delete no build. `--keep-builds N` decides the builds, each
SNAPSHOT version's ranked among themselves by publish time: it keeps the N newest, and a build
younger than `--max-age`; the newest build of each SNAPSHOT version stays unless
`--delete-newest`. A run without `--keep-builds` deletes no build, and a run with it alone deletes
no release, so one job cleans a repo of builds (`policy.maven.versionPolicy` `snapshot`,
[api.md](api.md#policy)) and another a release repo, with rules of their own. The run above keeps,
of each SNAPSHOT version, its three newest builds and those of the last 14 days. A SNAPSHOT version
nobody builds any more keeps its newest build; `--keep-builds 0 --max-age 90d --delete-newest`
deletes every build older than 90 days, the newest ones included. Server-side cleanup of builds
on each deploy is not built: deletion stays a job of the operator's (#72).

**Attachments.** A version's delete takes its attachments with it (signatures, SBOMs, scan
reports). `lajstrom admin retention` prunes no attachment of a version it keeps: a job that
prunes old scan reports, keeping the first and the last N per predicate type (#89), deletes them
through `DELETE /v2/<ociRepository>/manifests/<digest>` with `delete` on the repo. An SBOM that a
report of the same version names as its input is `409` there, naming the reports, so such a job
keeps every SBOM a report it keeps names and deletes it after the last report that names it
([http-routing.md](spec/http-routing.md) §2, [guides/sbom-and-scans.md](guides/sbom-and-scans.md)).

**Dry run first.** Without `--apply` the job prints the versions it would delete and why, the
rule, the age and the rank, and changes nothing; `--output json` prints the same as one JSON
document. With `--apply` it sends them in batches of one job, with the digests it read, the
cut-off it decided on (now less `--max-age`, else now) and its rank rules (`--keep-last`,
`--keep-builds`, and the newest unless `--delete-newest`), and prints what the server did with
each as the answer to its batch arrives: `deleted`, or `changed` (published again, or a variant
added, since the list), `protected` (a dist-tag moved onto it), `young`, `kept` (a version newer
than it was deleted since the list, and the rules keep it now), `gone`, `error`. The server
checks each version under the locks that a publish of its tag, a move of a dist-tag and every
delete of a version of its package take, so a version that changed after the list, or that the
rules keep among the versions its package has when it is deleted, is reported, never deleted
([guarantees.md](spec/guarantees.md), INV-42). A run that races a publish or another delete
deletes fewer versions, never more; the next run picks up the rest. The job of a release sends
the rank rules, which a server of an earlier release refuses (`400` naming `keepLast` or
`keepNewest`): run the job with the server's image.

A batch is at most 10 versions, fewer when their digests take more than 48 KiB of the request's
64 KiB. The server deletes a batch's versions one after another, with about 7 registry
requests for each variant, so the job waits up to 2 minutes for each version of a batch (a
request that lists, 2 minutes). A batch that the server fails, or that has no answer by then,
stops the run, as `SIGINT`, `SIGTERM` or `SIGHUP` (its terminal closed) does. The job then prints the results it has, with
their counts (with `--output json`, the document with them and `error`), names the batch and
how many versions after it it did not send, and exits 1. The server may have deleted versions
of that batch; the next run lists what is left.

| Exit status | Meaning |
| --- | --- |
| 0 | nothing to delete, or `--apply` deleted or reported every version |
| 2 | a dry run found versions to delete |
| 1 | an error: the server unreachable, a credential refused, a batch without an answer, an item the server failed to delete |

**The credential.** A user for the job with the `maintainer` role on the repos it cleans, and a
personal access token of that user without scopes: a token with scopes never deletes, and a
deploy token never does ([auth.md](auth.md#what-a-token-may-do)). The token is read from
`--token-file` or `LAJSTROM_TOKEN_FILE`, else from `LAJSTROM_TOKEN`; the server from `--url` or
`LAJSTROM_URL`. The job reads no configuration and needs no database.

```sh
lajstrom admin user create --name retention
lajstrom admin binding create --principal user:retention --role maintainer --mask npm/internal
lajstrom admin token create --user retention --name "retention $(date -u +%Y-%m)" --expires 365d
```

**A CronJob.** The image is Lajstrom's own; the token is a Secret mounted as a file.

```yaml
apiVersion: batch/v1
kind: CronJob
metadata:
  name: lajstrom-retention-npm-internal
spec:
  schedule: "17 3 * * *"
  concurrencyPolicy: Forbid
  jobTemplate:
    spec:
      backoffLimit: 0
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: retention
              image: ghcr.io/lajstrom/lajstrom:v0.1.0
              args: [admin, retention, --repo, npm/internal, --keep-last, "10", --max-age, 90d, --apply]
              env:
                - {name: LAJSTROM_URL, value: "http://lajstrom.lajstrom.svc:8080"}
                - {name: LAJSTROM_TOKEN_FILE, value: /run/secrets/retention/token}
              volumeMounts:
                - {name: token, mountPath: /run/secrets/retention, readOnly: true}
          volumes:
            - name: token
              secret: {secretName: lajstrom-retention-token}
```

Run it once without `--apply` and read the list before you schedule it. The blobs of what it
deletes go when the registry's garbage collection runs, as for every delete.

### The registry's own rules

A registry's own rules (ECR lifecycle policies, Harbor tag retention, GitLab cleanup policies,
Nexus cleanup policies, Zot retention) delete under Lajstrom, by tag, count and age, and know
nothing of versions, dist-tags or signatures. Prefer `lajstrom admin retention`, and keep the
registry's rules off the repositories under Lajstrom's prefix. Lajstrom needs, in each of them
([manifest-profile.md](spec/manifest-profile.md)):

- every tag: a version's, `Escape(version)[__Escape(variant)]` or `_h` and 40 hex digits (§4.2),
  and an npm package's journal, `_j` and eight digits or more (§8). The journal is the history
  of the package's dist-tags and deprecations, and a journal with a gap stops the package's next
  dist-tag change;
- the referrers, the signatures, attestations and SBOMs of versions (§6): untagged manifests
  with a `subject` on a registry with the referrers API; without it, the indexes tagged
  `sha256-<hex>` and the untagged manifests they list. cosign's own tags, `sha256-<hex>.sig`,
  `.att` and `.sbom`, are referrers too.

Lajstrom writes no other untagged manifest into a managed repo: every manifest ingest writes is
tagged, and an untagged manifest without a `subject` is at most a `sha256-<hex>` index that a
newer one replaced. So a collector of untagged manifests that spares the referrers is safe. (An
`oci` repo holds what its clients push, as any registry does.) What deletes what Lajstrom needs:

- **a rule by count**: it counts a package's versions, its journal entries and its
  `sha256-<hex>` indexes together;
- **a rule by age or by last pull**: no client downloads a journal entry, and a version nobody
  downloaded for a while is still a version;
- **a rule by tag pattern** written for versions: it catches the journal and `sha256-` tags as
  well, or, as a list of tags to keep, deletes them;
- **a collector of untagged manifests that ignores `subject`**: it takes the referrers;
- and after any of them, the next collection: a manifest whose tag went, and the referrers that
  only a deleted `sha256-<hex>` index listed.

Per registry (measured where the registry's page says so; otherwise from the vendor's
documentation):

| Registry | What deletes what Lajstrom needs | Safe configuration |
| --- | --- | --- |
| ECR | A lifecycle rule with `tagStatus` `tagged` or `any` (`imageCountMoreThan`, `sinceImagePushed`, `sinceImagePulled`) expires versions and journal entries "within 24 hours"; an image one archives must be restored before it is used again, which takes up to 20 minutes ([lifecycle](https://docs.aws.amazon.com/AmazonECR/latest/userguide/LifecyclePolicies.html), [archive](https://docs.aws.amazon.com/AmazonECR/latest/userguide/archive_restore_image.html)). A referrer is spared while its subject exists ([blog](https://aws.amazon.com/blogs/opensource/diving-into-oci-image-and-distribution-1-1-support-in-amazon-ecr/)) and expires within 24 hours of its subject's deletion ([lifecycle](https://docs.aws.amazon.com/AmazonECR/latest/userguide/LifecyclePolicies.html#lp_evaluation_rules)) | No lifecycle policy on the repositories under the prefix, or rules with `tagStatus: untagged` only. The lifecycle policy of a repository creation template applies to the repositories ECR creates on push, not to those Lajstrom creates with `CreateRepository` ([templates](https://docs.aws.amazon.com/AmazonECR/latest/userguide/repository-creation-templates.html)) |
| Harbor | Tag retention keeps what its rules match and deletes every other tag of a repository a rule matches; with "untagged artifacts" unticked it deletes the untagged artifacts too ([retention](https://goharbor.io/docs/main/working-with-projects/working-with-images/create-tag-retention-rules/)). Whether retention counts a referrer, which Harbor shows as an accessory of its subject, as untagged is not documented: unverified. GC with `delete_untagged` keeps the referrers (measured, [harbor.md](registries/harbor.md#garbage-collection)) | No retention rule that matches Lajstrom's repositories. In a project shared with other images, a rule "retain always" for them, tags `**`, untagged artifacts ticked: rules are OR'ed |
| GitLab | A cleanup policy deletes the tags its `name_regex` matches (`.*` is the default value), beyond `keep_n` and older than `older_than`; it spares `latest`, `name_regex_keep`, protected and immutable tags, and anchors both regexes ([cleanup](https://docs.gitlab.com/user/packages/container_registry/reduce_container_registry_storage/#how-the-cleanup-policy-works)). The online collector then deletes an untagged manifest a day after the event that left it untagged, so a version's manifest, and a referrer once no `sha256-` index lists it (measured, [gitlab.md](registries/gitlab.md#garbage-collection)) | No cleanup policy on the project. If one is needed for other images: `name_regex_keep: '(_j[0-9]+\|sha256-.*)'`, and versions deleted through Lajstrom |
| Nexus, `docker` format | A cleanup policy deletes tags by age or last download ("Cleanup only evaluates tagged manifests for Docker"); the task "Docker - Delete unused manifests and images" then deletes the manifests no tag references ([cleanup](https://help.sonatype.com/en/cleanup-policies.html)). Lajstrom writes the tag schema there, and a referrer listed by a tagged index survives that task (measured, [nexus.md](registries/nexus.md#garbage-collection)) | No cleanup policy on the Nexus repository Lajstrom writes to. The unused-manifests task is then safe for Lajstrom |
| GHCR | No retention of its own. A cleanup through the REST API or [`actions/delete-package-versions`](https://github.com/actions/delete-package-versions) (`delete-only-untagged-versions`, `min-versions-to-keep`) deletes package versions, and on GHCR every manifest is one: a referrer listed by a `sha256-` index is an untagged version (measured, [ghcr.md](registries/ghcr.md#delete); a deleted version can be restored for 30 days) | Run neither on Lajstrom's packages |
| Zot | A retention policy whose `repositories` match removes every tag no `keepTags` entry keeps; `patterns` are regexes; `deleteUntagged` is on by default; a repository no policy matches keeps everything ([retention](https://zotregistry.dev/v2.1.23/articles/retention/)). Referrers survive the collector, also of a deleted subject unless `deleteReferrers: true` (measured, [zot.md](registries/zot.md#garbage-collection)) | No policy whose `repositories` match the prefix, or one with `keepTags: [{patterns: [".*"]}]` |
| distribution | `registry garbage-collect --delete-untagged` deletes the untagged manifests no tagged index lists; Lajstrom's referrers are listed (measured, [distribution.md](registries/distribution.md#garbage-collection)) | Safe with and without `--delete-untagged` |
| Gitea | The owner's cleanup rules (keep N, keep and remove regexes, anchored, case-insensitive) delete versions, that is tags ([storage](https://docs.gitea.com/usage/packages/storage)); the daily cleanup keeps untagged manifests (measured, [gitea.md](registries/gitea.md#cleanup)) | No rule on the owner Lajstrom writes to, or a keep regex `(_j[0-9]+\|sha256-.*)` |

Google Artifact Registry's `keepCount` and ACR's `acr purge`, whose tag regex is not anchored,
are in [quirks.md](registries/quirks.md#garbage-collection-and-rules-that-read-tags).

Without the referrers API (distribution among them), a referrer survives a collector of untagged
manifests only while its subject's `sha256-<hex>` index lists it. The delete of one referrer
pushes that index again without it before it deletes the referrer; when the registry does not
take that push, the index is pushed back as it was, nothing is deleted, and the delete answers
`503`. Only when the push back fails too does no index list the subject's referrers: the log
then has the error "the referrers index of a subject was not pushed back", with the subject and
the referrers (`unlisted`). The next run of the [reconcile](#reconcile) loop pushes the subject's
index again with every referrer that the audit log has as pushed and the registry still has
(so does `lajstrom reindex --verify`, and so does a retry of the `DELETE`, which then deletes);
the report lists it under `repairedReferrers`. The same repair covers the index that a failed
delete of an earlier Lajstrom left, which deleted the referrer before the index was back, and a
referrer that a lost referrers lock left out. So let a reconcile run finish between such an
error and the next collection (distribution's `registry garbage-collect --delete-untagged`), or
run `lajstrom reindex --verify` before it: `GET …/reindex` shows the latest run of a repo and
whether it listed the subject.

When a registry's rule deletes a version anyway, prune removes its rows once the registry has
answered `MANIFEST_UNKNOWN` for it twice, 10 minutes apart, and the row is `reconcile.graceAge`
old: with the defaults, one to two hours after the delete ([Reconcile](#reconcile),
[On an eventually consistent registry](#on-an-eventually-consistent-registry)). Until then a
client sees a version that is gone (`404` on its download), and the delete has no audit row of
Lajstrom's.

## Reindex

The index database holds two kinds of tables ([index-schema.md](spec/index-schema.md)): the
control plane (repos, users, tokens, bindings, keys, audit), which only the database has and
which is backed up, and the derived tables (packages, versions, files, index caches, OCI
repositories), which `lajstrom reindex` rebuilds from the manifests in the registries. Reindex
is how a lost or damaged index comes back, how an existing registry prefix is attached, and how
writes that went past Lajstrom (an `oras push` straight to the backend, a manifest deleted
there) reach the index.

### What a run does

For each repo, or the one of `--repo`: the OCI repositories under the repo's path (the
registry's catalog; the `oci_repos` rows of a backend without one), their tags, and per tag the
digest of its manifest.

- A tag whose manifest has the digest of its row in the index is only marked seen: the same
  digest is the same bytes, checked when they were written. A second run therefore costs one
  `HEAD` per tag. `--verify` reads and checks every manifest again, for instance after a fix in
  a format plugin.
- A new digest is read once and sorted. A profile manifest goes through the checks of a publish
  (the profile, the format plugin, the blobs) and its rows are written. A manifest whose
  metadata layer is missing or unreadable is indexed from its annotations and flagged
  `degraded`; the next run reads it again. A manifest with a `subject`, or under a
  `sha256-<hex>` tag (the referrers tag schema, cosign's `.sig`, `.att`, `.sbom`), is a referrer:
  counted, and listed as an orphan when no version has its subject's digest. On a registry
  without the referrers API, a run of the reconcile loop or with `--verify` then compares each
  subject's `sha256-<hex>` index with the referrers that the audit log has as pushed to the repo:
  an index that lacks some the registry still has, or that is missing, is pushed again with them
  by the ingest pipeline, under the subject's referrers lock, with an audit row
  `referrers.repair`, and listed under `repairedReferrers` (#628). This is the only write a run
  makes to the registry. Anything else under
  a repo's path, a Helm chart for instance, is foreign: recorded in `oci_repos`, listed, never
  indexed, never served.
- A tag that names another digest than its row is drift: the index keeps its digest and the
  report lists both. Lajstrom never re-points a tag; whoever re-pointed it in the backend
  decides which one is right.
- A package stored at two forms of its OCI name (ADR 0017: a stand that took a publish in the
  newest form before a reindex saw the earlier one) is a split. The package keeps one form, the
  one the index has or else the newest, where every new version goes; the versions at the other
  form are indexed with that form (`versions.oci_repo`, #642) and download, delete and list in
  `/v2` from there. A version at both forms is served from the indexed one. The report lists both
  forms and the tags at each, and every run warns. To make the package one OCI repository again,
  copy each tag of the other form into the indexed one (`oras cp`, through `/v2` or straight to
  the backend), then delete the other form in the backend; the next run finds each copied version
  at the indexed form and moves its row there. A tag at
  both forms with other bytes is yours to settle: the indexed form's is the one served.
- With `--prune` (the default for a run of every repo, off with `--repo` unless given), every row
  the run did not see is looked up in the registry by its tag once more, and, when the tag does
  not resolve, by its manifest's digest. A row goes only when the registry answered `404
  MANIFEST_UNKNOWN` for that digest twice, at least 10 minutes apart, and the row is
  `reconcile.graceAge` old ([On an eventually consistent
  registry](#on-an-eventually-consistent-registry)); until then it is counted as `pending`. A
  package left without versions goes with it. Any other answer removes nothing, and a run that
  cannot list a repo's repositories sweeps nothing in that repo.
- At the end the repo's cached indexes are dropped (the next `GET` renders them again), and tag
  claims older than `ingest.claimTTL` are deleted.

A repo whose format has no plugin in this binary is listed with one error and left alone; a
binary built from this repository has all five (raw, apt, pypi, maven, npm). The manifests of an `oci` repo, which has
no plugin by design, are listed as foreign and recorded in `oci_repos`.

### Running it

```sh
lajstrom reindex --config /etc/lajstrom/lajstrom.yaml             # every repo, with prune
lajstrom reindex --repo apt/ubuntu-internal --report              # one repo, the lists too
lajstrom reindex --verify --json > reindex-report.json            # every manifest read again
lajstrom reindex --repo raw/assets --attach raw-assets.txt        # a registry without a catalog (below)
```

The output is one line of counts per repo (manifests, added, updated, unchanged, removed,
pending, deleted pending, degraded, referrers, repaired referrers indexes, foreign, orphan referrers, drift, split, versions of OCI
repositories the registry does not know, errors); `--report` adds the lists, at most
1 000 entries each, and `--json` prints the report as JSON, with the same lists, also at most
1 000 entries each (the counts stay exact). The exit status is not zero when the
run itself failed (the database or the context) or another run holds the lock; manifests that
could not be read or checked are errors in the report and do not change it. `--concurrency`
(default 8) is how many manifests are read at once per registry. Progress is logged every 1 000
manifests with the rate.

How long it takes, measured with `TestScale` (`LAJSTROM_TEST_REINDEX_MANIFESTS=10000 make
test-integration`) on the Zot of the dev stack, SQLite as the index, an Apple M4 Pro, 2026-11-09:
10 000 raw manifests in 100 packages rebuild from an empty index in 6.1 s (about 1 650 a second),
and a second run over the same digests takes 1.4 s (about 7 000 a second). A registry across a
network is slower by its round trips: a rebuild costs a `HEAD`, a `GET` of the manifest and the
blob reads of the format per manifest, a run over known digests one `HEAD`. Postgres has not
been measured yet.

A run takes the lock of its scope in the table `reindex_runs`: a second run of the same repo, or
any run while every repo is being reindexed, is refused on every replica and in the CLI, with
the replica and the time of the run that holds it. A run beats every 30 seconds; one whose
heartbeat is two minutes old (a killed process) is closed as `abandoned` by the next start. The
ten newest finished runs of each scope are kept, with their reports:
`sqlite3 lajstrom.db "SELECT id, repo_id, state, started_at, finished_at, error FROM reindex_runs ORDER BY id DESC LIMIT 10"`.
Every start is an audit row `repo.reindex` (`anonymous` with the source `cli` from the CLI).

### Reconcile

`serve` runs a reindex of every repo with prune every `reconcile.interval` (default `1h`, `0`
turns it off), so that a push straight to the backend or a delete in the registry's console
reaches the index without an operator. Each replica has the loop; the first run comes after a
random part of the interval, and a tick while another run holds the lock (another replica's
loop, the CLI, the API) is skipped, so with several replicas one of them runs about once an
interval. The next tick is counted from the end of a run. Its runs are `reindex_runs` rows with
the source `reconcile` and show in `GET …/reindex`; they write no audit row when they change
nothing and one row `reconcile` per repo they changed (its details have the counts). A run over
known digests costs one `HEAD` per tag ([On a cloud registry](#on-a-cloud-registry)), so the
default interval is cheap; drift is reported, never repaired by re-pointing a tag. On a registry
without the referrers API it also pushes again a `sha256-<hex>` index that lacks referrers
([What a run does](#what-a-run-does)): it reads the repo's `push` audit rows once per run, and
per subject with referrers in them, the index and each referrer that the index does not list
(one more `HEAD` per run for a referrer deleted since). A manifest
deleted in the registry leaves the index at the first run that comes both 10 minutes after the
first run that found it gone and `reconcile.graceAge` after the version was last seen: with the
defaults, one to two hours after the delete.

### On an eventually consistent registry

Some registries answer a write before every read sees it: ECR can answer `404` for an image
shortly after its push, Quay's tag lists lag up to two minutes, ACR's geo-replicas and ECR's
replication and pull-through caches lag minutes to a day
([#446](https://github.com/lajstrom/lajstrom/issues/446)). A run inside that lag would see a
version just published as gone. Prune therefore removes a row only when all of these hold:

- the registry answered `404` with the error code `MANIFEST_UNKNOWN` to the manifest of the row
  by its digest (a `HEAD`, then a `GET` for the code). A tag that does not resolve, a tag list or
  a catalog without it, `NAME_UNKNOWN`, a `404` without a code, a `5xx`, `401`, `403` or a timeout
  never count;
- it answered so twice, at least 10 minutes apart, with no run in between that found the
  manifest or could not ask. The first answer is kept in the table `prune_sightings`, so the
  runs of every replica count, and two replicas' runs a minute apart are one answer, not two;
- the row is at least `reconcile.graceAge` old: ingest wrote it, or a run last saw its manifest,
  that long ago (`versions.indexed_at`).

What an operator sees: a version deleted in the registry's console, or by its lifecycle rules,
stays listed for one to two hours with the defaults, its downloads `404`, and the reports count
it as `pending`. Any other answer keeps it too, as an error of the report (`look up the manifest
before removing its rows`). To remove a version at once, delete it through Lajstrom's API, which
deletes the rows in the same request. For a whole OCI repository deleted in the registry, Zot
answers `NAME_UNKNOWN` to its manifests and to its tag list: its rows stay, and every run lists
each of its versions under `repositoryUnknown` (the `NOREPO` column; a `--report` line `repository
unknown <path>:<tag> <digest>, delete with: DELETE /api/v1/repos/…`) and warns once per
repository. Prune never removes them, by the rule above: a repository that comes back, restored
from a backup or replicated late, would have lost its versions. Send the `DELETE` each line
names, or restore the repository; the `DELETE` removes the rows also on a registry that cannot
delete manifests (`capabilities.deleteManifest: false`), since there is nothing left in it to
delete: it checks first that the manifest and the tag list still answer `404` without
`MANIFEST_UNKNOWN`, and writes nothing to the registry. distribution answers `MANIFEST_UNKNOWN` there, and its rows go
as above, counted as `pending` first (both measured by `TestIntegration` of
`internal/provider/generic` and `TestIntegrationRepositoryUnknown`).

A delete lags as a push does: such a registry may still list and serve a version for a while
after Lajstrom deleted it, and a run would index it again. On a registry not classified `strong`
a run therefore reads the audit log first: a tag whose manifest the index does not have, and that
was deleted through Lajstrom (an audit row `delete`, state `ok`) less than `reconcile.graceAge`
before the run, is not indexed again, and the report counts it as `deletedPending` (the
`DELETED` column; [guarantees.md](spec/guarantees.md) INV-13). On an `oci` repo the same digest
under a tag of another OCI repository, one the delete did not name, is read as any other tag. A
manifest the registry still lists past the grace age is indexed, as one pushed straight to the
registry is. On a `strong` registry a run does not read the audit log.

Set `reconcile.graceAge` ([configuration](configuration.md#reconcile)) to more than the
registry's lag at the endpoint Lajstrom reads: the default `1h` when it reads the endpoint it
writes to, `24h` or more when reads go through a replica or a cache.

### Without a catalog

Some registries do not list their repositories to Lajstrom: Harbor's `_catalog` is for system
administrators with Basic auth, GHCR's lists all of GHCR ([registries](registries/README.md)).
The probe or the vendor table then sets `catalog` false, as `capabilities.catalog: false` in the
registry's configuration does. (ECR is not one of them: the type `ecr` lists with
`DescribeRepositories`, [ecr.md](registries/ecr.md); nor is Harbor of type `harbor`, which lists
a project's repositories with Harbor's REST API when its robot account has `repository:list`,
[harbor.md](registries/harbor.md#type-harbor).) A run reads the OCI
repositories that the index records in `oci_repos` instead: ingest records each one it writes
to, and a run each one it reads. Each is checked by its tag list: one the registry no longer
knows loses its row once no run has seen it for `reconcile.graceAge`, and its versions go only
as every prune removes them ([On an eventually consistent
registry](#on-an-eventually-consistent-registry)); one whose tag list fails keeps its row and is
an error of the report. A run that finds a version by its tag records its repository again.

What the index does not record, a run does not see: a push straight to the backend into a new
OCI repository, and every repository once the derived tables are lost (a database lost without
a backup; what was pushed after the backup of one that was restored). Name those once with
`--attach` and `--repo`: a file of OCI repositories of the repo, one per line, as `oci_repos`
holds them, under the repo's `<format>/<name>/` and without the registry's `prefix`. Blank lines
and lines that start with `#` are skipped, and a name outside the repo refuses the run. A
repository the registry does not know is skipped; the others are recorded, so that the next
runs and the reconcile loop find them without the file.

```sh
cat > raw-assets.txt <<'EOF'
# raw/assets, from the registry's own listing (Harbor: GET /api/v2.0/projects/<project>/repositories)
raw/assets/docs/readme.md
raw/assets/bin/tool
EOF
lajstrom reindex --repo raw/assets --attach raw-assets.txt --report
```

### On a cloud registry

ECR bills storage and data transfer, not requests; within a region the transfer is free. A run
over known digests reads the manifests' headers only. A full rebuild reads, per manifest, the
manifest, the metadata layer and what the format plugin checks: for apt the head of the `.deb`
up to its control member (for pypi, the zip's directory and its `METADATA` with range requests:
a few kilobytes per wheel; an sdist until its `PKG-INFO`). The connection of a `.deb` is closed
early, but the bytes already in flight are transferred, so for apt count the size of the packages: 10 000 packages of 2 MB are about 20 GB once.
In the region that is free; through a NAT gateway it is the gateway's processing price (about
$0.045 per GB, depending on the region), which the S3 gateway endpoint of the VPC avoids
because ECR serves layers from S3; across regions or to the internet it is the transfer price
(about $0.09 per GB, on both sides between regions). Prices as of November 2026.

### Disaster recovery

- **The derived tables are damaged or missing, the control plane is intact**: `lajstrom
  reindex`. Frontends keep serving while it runs; what it has not reached yet is missing until
  it does.
- **The database is lost and there is a backup**: restore the backup, `lajstrom migrate`, then
  `lajstrom reindex` ([Backup and restore](#backup-and-restore) has the steps and a rehearsal).
  Everything published after the backup is in the registry and comes back;
  users, tokens and bindings come back as they were at the backup. The keys decrypt only with
  the master key of the backup ([The master key](#the-master-key)).
- **The database is lost without a backup, and there is a snapshot of the control plane**:
  `lajstrom migrate` on an empty database, `lajstrom admin snapshot restore latest`, then
  `lajstrom reindex` ([Snapshots of the control plane](#snapshots-of-the-control-plane)).
  Users, tokens, bindings, keys and webhooks come back as they were at the snapshot, every
  published artifact with reindex. A sealed snapshot opens only with its master key.
- **The database is lost without a backup or a snapshot**: the control plane is gone. Create the repos again
  with `lajstrom admin repo create` (or the `repos` of the configuration) under the same format,
  name and registry, with the registry's `prefix` unchanged, then
  `lajstrom reindex` brings back every package. Users and tokens are created again; apt repos
  get new keys, and their clients need the new `key.asc`.
- **The registry was restored from its own backup or a replica**: `lajstrom reindex` with prune,
  and once more after 10 minutes; rows of manifests the restored registry does not have are
  removed once they are `reconcile.graceAge` old, drift is reported.

On a registry without a catalog a run finds only the OCI repositories that `oci_repos` holds:
in the first three cases, name the others per repo with `--attach` ([Without a
catalog](#without-a-catalog)).

## Backup and restore

Lajstrom keeps no artifact: the registry has every byte and every manifest, and its own backup,
or none if its storage is replicated. What Lajstrom adds is the index database and the master
key, and only part of the database can be rebuilt from the registry.

### What is where

| Data | Lives in | In a database backup | Rebuilt by `reindex` |
| --- | --- | --- | --- |
| artifacts: blobs and manifests | the registry | no | they are the source |
| repos | `repos` | yes | no: `reindex` walks the repos the database has; the `repos` of the configuration are created again at the next start |
| users, bindings, personal access tokens, deploy tokens | `users`, `bindings`, `tokens` | yes | no |
| apt signing keys, the bearer-token key | `keys`, the private keys encrypted with the master key | yes, as ciphertext | no |
| audit log | `audit` | yes | no |
| open maven publications, `/v2` upload sessions | `sessions` | yes, as they were | no: clients start them again |
| packages, versions, files, cached indexes, OCI repositories | the derived tables | yes | yes |
| tag claims, reindex runs | the coordination tables | yes | not needed: they live for one publish or one run |
| the master key | the environment of `serve` and `admin key`, or the file of `keys.masterKeyFile`, from your secret store | **no** | no: without it the keys in the database are useless |
| a data key of the master key in a KMS | `wrapped_master_keys`, the KMS's ciphertext only; its KMS key in the KMS | yes, as ciphertext, which only the KMS key opens | no: keep the KMS key as long as the backup |
| the configuration file, the registry passwords, the DSN | your configuration management | no | no |

A snapshot of the control plane ([below](#snapshots-of-the-control-plane)) holds the repos,
users, bindings, tokens, keys and webhooks, and the audit rows of a window, in the registry; it
does not hold the sessions, the webhooks' deliveries, the derived or the coordination rows, nor
the master key.

`reindex` writes the derived rows from manifest annotations and metadata layers (through
`ingest.WriteRows`), `oci_repos`, its own `reindex_runs` row and one audit row; it reads the
repos from the database and nothing else of the control plane. The manifests of apt, pypi and
maven carry `lajstrom.uploaded-by`, the principal that published (`user:<uid>`), as information;
no user, token, binding or key is in the registry ([manifest-profile.md](spec/manifest-profile.md)).

### Backing up

- **Postgres**: `pg_dump --format=custom`, which reads one consistent snapshot while the
  replicas keep serving; or the snapshots and point-in-time recovery of a managed Postgres.
  The control plane changes rarely: daily, and before every upgrade, is plenty.
- **SQLite**: the online backup of the `sqlite3` shell, consistent while `serve` writes:
  `sqlite3 /var/lib/lajstrom/lajstrom.db ".backup /backup/lajstrom.db"`. A `cp` of the file
  while `serve` runs misses what is still in `lajstrom.db-wal`.
- **The master key**: once, when it is made, kept apart from the database backups (a password
  manager, a vault, a printed copy in a safe). Without it the keys of a restored database do
  not decrypt, and `serve` refuses to start until they are replaced
  ([The master key](#the-master-key)). A data key of `keys.masterKeyKMS` is in the backup, wrapped:
  what is kept apart is its KMS key, disabled at most, never deleted while a backup or a snapshot
  holds a key wrapped under it ([The master key in a KMS](#the-master-key-in-a-kms)).

What a restore loses is what changed in the control plane after the backup: users, tokens,
bindings and repos created since are gone, and **what was revoked, disabled or deleted since
comes back**, since the dump has the rows as they were: revoke those tokens and disable those
users again ([below](#a-rehearsal), a revoked deploy token works again after the restore). A key rotation since is
undone: rotate again and distribute `key.asc` again. Artifacts are not lost: `reindex` adds what
was published after the backup, and prune removes what was deleted by its usual rule
([On an eventually consistent registry](#on-an-eventually-consistent-registry)): the first run
lists such a version as pending, and a run at least 10 minutes later removes it, once its row is
`reconcile.graceAge` old.

### Snapshots of the control plane

A snapshot is the control plane written into the registry by Lajstrom itself (#76;
[manifest-profile.md](spec/manifest-profile.md) §9): repos, group members, users, OIDC
identities, tokens (the deploy tokens over a mask too), bindings, keys and webhooks (not their
delivery logs), every row with its id, and the audit rows of a window when asked. It is the copy of the control plane that lives where the artifacts live. It does not
replace the database's backup, which keeps the whole audit log.

```sh
lajstrom admin snapshot create                # sealed with the master key; prints the snapshot as JSON
lajstrom admin snapshot create --audit 90d    # with the audit rows of the last 90 days; --audit all: every row
lajstrom admin snapshot list                  # TAG CREATED SCHEMA SEALED SIZE DIGEST, the newest first
```

- **Where.** `lajstrom/control-plane` below the instance prefix of one registry of the
  configuration: the only one, or the one `--registry` names. One manifest per snapshot, under a
  tag of its time and digest, `20261114T103000Z-3f2a9c0d1e4b`, never moved. Old snapshots stay
  until the registry's own retention rules remove them ([below](#the-registrys-own-rules)): keep
  the newest few dozen. No repo's reindex lists the repository, and `/v2` does not serve it.
- **Sealed.** By default the layer is encrypted, AES-256-GCM under a key derived from the master
  key, so that a reader of the registry does not get the password hashes, the user names and the
  audit trail. A sealed snapshot is read only with the master key it was written under. Without a
  master key `create` refuses, unless `--unsealed`. An unsealed snapshot holds what a dump of
  these tables holds: the hashes of passwords and tokens, the private keys and the webhooks'
  secrets encrypted with the master key, and no secret in clear.
- **What it needs.** The configuration, the database (`lajstrom migrate` ran), the registry's
  credentials and, for a sealed snapshot, the master key: the secrets of `serve`. The command
  talks to them itself, without HTTP.
- **When.** On demand, before an upgrade, and daily from the scheduler that runs retention: a
  Kubernetes CronJob with the Deployment's configuration and Secrets. The rows are read in one
  transaction, so a snapshot taken while replicas serve is of one moment.
- **Audit.** `create` appends `snapshot.create` after the read, with the subject
  `lajstrom/control-plane:<tag>` and the manifest's digest. A snapshot never holds its own row.
  `restore` appends `snapshot.restore` in the transaction of the restore.

**Restoring a snapshot**, the database lost and the registry and the master key kept:

1. Stop every replica. The restore refuses while a replica's row in the database has a heartbeat
   younger than 2 minutes, naming it.
2. `lajstrom migrate` on an empty database: a new SQLite file, or an empty Postgres database or
   schema. The restore writes into an empty control plane only. A database that `serve` started
   on once holds the configured repos and the bearer-token key, and is refused, naming the tables
   that have rows; `--force` empties it first, every table but the schema's version, and the
   derived rows come back with reindex.
3. `lajstrom admin snapshot restore latest`, or a tag of `list`, or a manifest's digest, with the
   master key of the snapshot in `keys.masterKeyEnv` or `keys.masterKeyFile`, or its entry in
   `keys.masterKeyKMS` when it is a data key of a KMS: a sealed snapshot under a data key carries
   the key's row in its manifest (`lajstrom.snapshot.wrappedKey`), which the restore has the KMS
   unwrap when the empty database has no row of it. It prints what it
   restored as JSON. A snapshot of a newer schema than the binary's is refused: restore it with a
   binary at least as new. One of an older schema is restored, and the database keeps the
   binary's schema. Of two snapshots of the same second, `latest` is either.
4. `lajstrom reindex`: every repo, with prune.
5. Start the replicas, and check as after a restore of a backup ([Restoring](#restoring)).

What a restore brings back is what a restore of a backup of that moment brings back ([Backing
up](#backing-up)): users, tokens, bindings, keys and webhooks as they were, **what was revoked,
disabled or deleted since comes back** (revoke and disable them again), a key rotation since is
undone, no audit row beyond the window the snapshot was made with, and no open session. Unlike a
backup's restore, it sends no delivery that was pending at the snapshot: a snapshot holds the
webhooks, not their delivery logs. Everything published after the snapshot is in the registry and
comes back with reindex. A snapshot is rows, not a dump of one engine: the snapshot of a SQLite
index restores into Postgres, a way from one to the other.

`test/e2e/snapshot.sh` rehearses this path at every run of the end-to-end tests
([testing.md](testing.md)): a sealed snapshot of a SQLite index; a file published, a deploy token
revoked and a user made after it; the index removed, a new one migrated, the snapshot restored and
reindexed: the three files are served, the password, the PAT and the revoked deploy token work,
the later user does not, the apt key's fingerprint is the one before; and the same snapshot
restored into a new Postgres schema serves the same.

### Restoring

1. Stop every replica (`kubectl scale --replicas=0`, `docker compose stop lajstrom`), so that
   none writes into the database while it is restored.
2. Restore into an empty database: `pg_restore --no-owner --exit-on-error -d lajstrom
   lajstrom.dump`; for SQLite, copy the backup in place of `lajstrom.db` with no
   `lajstrom.db-wal` or `lajstrom.db-shm` beside it.
3. Give the processes the master key of the backup, through the same `keys.masterKeyEnv` or
   `keys.masterKeyFile`, or the same `keys.masterKeyKMS`: the backup holds the rows of its data
   keys, and the KMS key unwraps them.
4. `lajstrom migrate`: the binary may be newer than the backup.
5. `lajstrom reindex`: every repo, with prune.
6. Start the replicas, and check: `whoami` of an admin, a package published before and one
   after the backup, the fingerprint of an apt repo's `key.asc`, the bearer-token key's
   fingerprint in the start log.

A database restored on **another server**, a staging copy of production with the same master
key, has production's bearer-token key: a token one of them issues verifies on the other
wherever the service, `server.externalURL`'s host, is the same, with the access of the issuer's
bindings. Before it serves, give it a key of its own there, ending every token of the old one
([The bearer-token key](#the-bearer-token-key)):

```sh
lajstrom admin key rotate --token --drop
```

### A rehearsal

Run on 2026-11-09 against a Postgres 17.11 that was then thrown away, in the Compose stack of
#58 (Lajstrom of the release snapshot, distribution 3.1.2), with `lj` for
`docker compose exec -T lajstrom /lajstrom --config /etc/lajstrom/lajstrom.yaml`. Before the
backup: a user `alice` with a `reader` binding on `raw/*`, a deploy token of `raw/assets`, the
apt repo `apt/debs` with its key, and the files `before.txt` and `gone.txt`:

```sh
docker compose exec -T postgres pg_dump -U lajstrom -d lajstrom --format=custom > lajstrom.dump
```

After it: `after.txt` published, `gone.txt` deleted, a user `bob` created. Then the database
was lost (the container and its volume removed), and restored into a new one:

```sh
docker compose stop lajstrom
docker compose rm -f -s postgres && docker volume rm lajstrom-docs-compose_postgres-data
docker compose up -d --wait postgres
docker compose exec -T postgres pg_restore -U lajstrom -d lajstrom --no-owner --exit-on-error < lajstrom.dump
docker compose run --rm -T lajstrom migrate --config /etc/lajstrom/lajstrom.yaml
docker compose run --rm -T lajstrom reindex --config /etc/lajstrom/lajstrom.yaml --report
docker compose up -d --wait lajstrom
```

```text
schema is current at version 0009
REPO        MANIFESTS  ADDED  UPDATED  UNCHANGED  REMOVED  DEGRADED  REFERRERS  FOREIGN  ORPHANS  DRIFT  ERRORS
apt/debs    0          0      0        0          0        0         0          0        0        0      0
oci/images  1          0      0        0          0        0         0          1        0        0      0
raw/assets  3          1      0        2          1        0         0          0        0        0      0
oci/images: foreign hello:1 sha256:9054279e24be9b8e39ede5221cfe7a7a6e9b8f7d5fac4af0c98c43d5e2acabb2 application/vnd.oci.image.manifest.v1+json
```

That is the output of that snapshot: it had no PENDING, DELETED, REPAIRED, SPLIT and NOREPO columns, and
its prune removed a deleted version at the first run. Today this run would list `gone.txt` as
pending, and a later run, of the reconcile loop or the CLI, would remove it
([On an eventually consistent registry](#on-an-eventually-consistent-registry)).

`after.txt` was added and `gone.txt` removed. The checks:

| Check | Result |
| --- | --- |
| `admin`, `alice` (her binding), the deploy token | `200` |
| `bob`, created after the backup | `401`: gone |
| `before.txt`, `after.txt` | served |
| `gone.txt` | `404` |
| sha256 of `lj admin key export --repo apt/debs` | `9a63088a41d7e9aa…` before and after: the same key |
| bearer-token key in the start log | `4e28d5adaf672aa2…`, the fingerprint made at the first start: no new key |

A second run on the same stack revoked a deploy token after the backup: `401` before the
restore, `200` again after it.

The same on SQLite 3.54.0 of macOS, with `bin/lajstrom` and a registry of its own: a `.backup`
while `serve` ran, a file published after it, the database removed, the backup copied in its
place, `migrate` and `reindex` (`raw/assets  2  1  0  1  0 …`: one added, one unchanged), and
both files served.
