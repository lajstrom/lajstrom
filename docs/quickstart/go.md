# Quick start: a go repo

A go repo serves Go modules to `go get` and `go build`: it is a GOPROXY, the protocol that the go
command speaks to proxy.golang.org. You put a version of a module in with `curl -T`, a module zip,
and the go command finds it by its path. Every version is an OCI artifact in the registry behind
Lajstrom; Lajstrom keeps the index, so `lajstrom reindex` can rebuild it from the registry.

The endpoints are specified in [http-routing.md](../spec/http-routing.md) §3 (go), the choices in
[ADR 0041](../adr/0041-go-modules-a-repo-is-a-goproxy.md), and what lands in the registry is the
[manifest profile](../spec/manifest-profile.md).

**About the outputs on this page.** The commands are those that
[test/e2e/go.sh](../../test/e2e/go.sh) runs. The outputs show the shape of each answer, not a
captured run: your digests, tokens and times are your own.

## 1. Start the dev stack

You need Go, Docker, `git`, `curl`, `jq`, `zip` and `openssl`.

```sh
make dev-up      # Zot, distribution and Postgres: docs/dev-stack.md
make run         # serves deploy/compose/lajstrom.example.yaml on 127.0.0.1:8080
```

In another terminal, once `make run` has logged `listening`, make the repo `go/team` on the Zot of
the stack, and the first user, an admin:

```sh
cfg=deploy/compose/lajstrom.example.yaml
bin/lajstrom admin repo create go/team --registry local --config $cfg
pw='a password of your own'
printf '%s' "$pw" | bin/lajstrom admin user create --name admin --admin --password-stdin --config $cfg
u="admin:$pw"
```

A request without credentials is `401` unless the repo has `anonymousRead`.

## 2. Make a module zip

A module with a version, in Git, as every module is:

```sh
mkdir greet && cd greet && git init -q
cat > go.mod <<'EOT'
module example.test/greet

go 1.25
EOT
cat > greet.go <<'EOT'
package greet

func Hello() string { return "hello from v1.0.0" }
EOT
git add . && git commit -qm v1.0.0 && git tag v1.0.0
```

A module zip has every file below `<module>@<version>/`. `git archive` writes that, and with it an
entry for each directory, which must go: the hash that `go.sum` has of a zip counts them, and
`go mod verify` then fails for everyone who uses the version.

```sh
git archive --format=zip --prefix=example.test/greet@v1.0.0/ -o ../greet-v1.0.0.zip v1.0.0
zip -d ../greet-v1.0.0.zip '*/'      # "zip error: Nothing to do!" when the module has no directory
```

Two cases need more than that:

- **A module in a directory of the repository** (`example.test/mono/greet`, tagged
  `greet/v1.0.0`): `git archive … greet/v1.0.0:greet`.
- **Other modules below it, or a `vendor` directory**: the go command leaves both out of a module
  zip. Leave them out too, `git archive … v1.0.0 . ':(exclude)tools'`; a `go.mod` below the root is
  `400`.

Where the machine that publishes can read the repository by the module's path, the go command makes
the zip itself, with all of its rules. That is the one to take for a module that `go.sum` files
have already, since the hash must stay the same:

```sh
GOPROXY=direct GONOSUMDB='example.com/*' go mod download -json example.com/lib@v1.2.0 | jq -r .Zip
```

## 3. Publish it

```sh
cd ..
curl -sS -u "$u" -i -T greet-v1.0.0.zip http://localhost:8080/go/team/example.test/greet/@v/v1.0.0.zip
```

```text
HTTP/1.1 201 Created
Content-Type: application/json
Docker-Content-Digest: sha256:…
Location: /go/team/example.test/greet/@v/v1.0.0.zip

{"module":"example.test/greet","version":"v1.0.0","digest":"sha256:…","tag":"v1.0.0"}
```

The path is the one the go command then reads: the module path, `/@v/`, the version and `.zip`. In
both, a capital is written as `!` and its lowercase letter, `github.com/!azure/x` for
`github.com/Azure/x`; quote it, since `!` means something to a shell. The version has its `v`:
`v1.2.0`, `v2.0.0-rc.1`, or a pseudo-version. A module of major version 2 and above has it in its
path, `example.test/greet/v2`.

A version is immutable: the same bytes again are `201` with the same digest, other bytes `409`. A
zip that the go command would not take is `400`, and says why:

```sh
curl -sS -u "$u" -T greet-v1.0.0.zip http://localhost:8080/go/team/example.test/greet/@v/v1.0.1.zip
```

```text
format: invalid: the entry "example.test/greet@v1.0.0/go.mod" is not below example.test/greet@v1.0.1/
```

## 4. What the go command asks

```sh
curl -s -u "$u" http://localhost:8080/go/team/example.test/greet/@v/list          # v1.0.0
curl -s -u "$u" http://localhost:8080/go/team/example.test/greet/@latest          # {"Version":"v1.0.0","Time":"…"}
curl -s -u "$u" http://localhost:8080/go/team/example.test/greet/@v/v1.0.0.mod    # the go.mod
```

## 5. `go get`

The go command sends credentials over https only. On the dev stack, put a TLS edge in front of
`make run`: a certificate for the name `lajstrom.test`, and nginx on the host's network, where
`localhost:8080` is Lajstrom (Linux and OrbStack):

```sh
mkdir -p edge client/app
openssl req -x509 -newkey rsa:2048 -nodes -days 7 -subj /CN=lajstrom.test \
  -addext subjectAltName=DNS:lajstrom.test -keyout edge/key.pem -out edge/cert.pem
cat > edge/nginx.conf <<'EOT'
events {}
http {
  server {
    listen 127.0.0.1:8443 ssl;
    ssl_certificate /etc/nginx/edge/cert.pem;
    ssl_certificate_key /etc/nginx/edge/key.pem;
    client_max_body_size 0;
    location / {
      proxy_pass http://127.0.0.1:8080;
      proxy_set_header Host $http_host;
    }
  }
}
EOT
docker run -d --name lajstrom-edge --network host -v "$PWD/edge:/etc/nginx/edge:ro" nginx:1.30.6-alpine \
  nginx -c /etc/nginx/edge/nginx.conf -g 'daemon off;'
```

A deploy token of the repo with `read` reaches this repo only and never writes. It goes in
`.netrc`, the port with the host when it is not 443:

```sh
token=$(curl -s -u "$u" -H 'Content-Type: application/json' -d '{"name": "go", "scopes": ["read"]}' \
  http://localhost:8080/api/v1/repos/go/team/deploy-tokens | jq -r .secret)
(umask 077 && printf 'machine lajstrom.test:8443 login deploy password %s\n' "$token" > client/.netrc)
cp edge/cert.pem client/
printf 'module example.test/app\n\ngo 1.25\n' > client/app/go.mod
printf 'package main\n\nimport "example.test/greet"\n\nfunc main() { println(greet.Hello()) }\n' > client/app/main.go
```

Run the go command with the repo as its only proxy, so that it reaches nothing else:

```sh
g() {
  docker run --rm --network host --add-host lajstrom.test:127.0.0.1 --user "$(id -u):$(id -g)" \
    -e HOME=/w -e SSL_CERT_FILE=/w/cert.pem -e GOFLAGS=-modcacherw \
    -e GOPROXY=https://lajstrom.test:8443/go/team -e GONOSUMDB='example.test/*' \
    -v "$PWD/client:/w" -w /w/app golang:1.27.5 go "$@"
}
g get example.test/greet@latest
g run .              # hello from v1.0.0
g mod verify         # all modules verified
```

## 6. On your machines

```sh
go env -w GOPROXY=https://art.example.com/go/team,https://proxy.golang.org,direct
go env -w GONOSUMDB='example.com/*'
```

- **`GOPROXY`** is a list. The go command asks the next one when a proxy answers `404`, which
  Lajstrom does for a module it does not have. On a `403` or a `401` it stops, so a version that a
  policy refuses is not fetched from elsewhere.
- **`GONOSUMDB`** names the private modules. For any other, the go command asks sum.golang.org for
  the hash of a version that `go.sum` does not have yet, and tells it the module's name (section 9).
- **Not `GOPRIVATE`**: it sets `GONOPROXY` too, and the go command then goes to the Git server past
  Lajstrom.
- **Credentials**: a line of `~/.netrc`, `machine art.example.com login deploy password <token>`; or
  your user name and a personal access token. In CI, write the file from a secret, or have
  `GOAUTH` name a command that prints them (`go help goauth`).

With `server.fqdn.domain` ([http-routing.md](../spec/http-routing.md) §1.1) the repo has a host of
its own, and `GOPROXY` is `https://team.art.example.com`.

## 7. Delete a version

A version is deleted through the management API, each `/` of the module path written `%2F`:

```sh
curl -s -u "$u" -o /dev/null -w '%{http_code}\n' -X DELETE \
  http://localhost:8080/api/v1/repos/go/team/packages/example.test%2Fgreet/versions/v1.0.0   # 204
```

It is gone from the list and from `@latest`. Those who have it in their module cache keep it. To
tell people to leave a version that is out, publish a newer one whose `go.mod` has a
[`retract` directive](https://go.dev/ref/mod#go-mod-file-retract): the go command reads it.

## 8. Public modules: a proxy, and one URL for both

A proxy repo fetches public modules on their first request and keeps them in the registry. Its
upstream is the operator's, in the [configuration](../configuration.md#upstreams) of the server:

```yaml
upstreams:
  - name: golang
    format: go
    url: https://proxy.golang.org/
```

A group is one URL for the private repo and the proxy:

```sh
curl -s -u "$u" -H 'Content-Type: application/json' http://localhost:8080/api/v1/repos \
  -d '{"format": "go", "name": "golang", "registry": "local", "kind": "proxy", "upstream": {"name": "golang"}}'
curl -s -u "$u" -H 'Content-Type: application/json' http://localhost:8080/api/v1/repos \
  -d '{"format": "go", "name": "all", "kind": "group", "group": {"members": ["team", "golang"]}}'
```

The machines then have one proxy and no `direct`, and need no way to the internet or to Git for the
modules:

```sh
go env -w GOPROXY=https://art.example.com/go/all
```

A module that `go/team` has hides the public one of the same path, so nobody can publish a newer
version of yours elsewhere and have it taken. A `PUT` to the group goes to `go/team`.

A quarantine keeps new versions of public modules out of builds for a while:

```sh
curl -s -u "$u" -H 'Content-Type: application/json' -X PATCH http://localhost:8080/api/v1/repos/go/golang \
  -d '{"policy": {"quarantineNewVersions": "72h"}}'
```

A version is new for 72 hours from when proxy.golang.org first had it, whatever date its commit
has. `go get …@latest` takes the newest version that is older, and one that is asked for by name is
refused with the reason: `golang.org/x/text v0.45.0 is quarantined until …`.

## 9. The checksum database

For a version that `go.sum` does not have yet, the go command looks its hash up in sum.golang.org. With
the proxy or the group as its GOPROXY it does so through Lajstrom, which passes the signed answers on, so
the machine needs no way there either. Leave `GOSUMDB` as it is and name your own modules in
`GONOSUMDB`, which the public database does not have:

```sh
go env -w GONOSUMDB='example.com/*'
```

A module that `go/team` holds and `GONOSUMDB` does not name is refused, and its name is not sent
on:

```text
index: not found: go/team holds "example.test/greet", and go/all sends nothing of it to an upstream (a private module belongs in GONOSUMDB)
```

An upstream other than proxy.golang.org is asked for the database itself; set `upstreams[].sumdb` for
one that does not answer for it ([configuration.md](../configuration.md#upstreams)).
