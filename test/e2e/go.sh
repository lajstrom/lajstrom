#!/usr/bin/env bash
# End-to-end test of a go repo with the real go command against a running Lajstrom (#1497;
# docs/spec/http-routing.md, go):
#
#   - the modules example.test/greet v1.0.0, v1.1.0 and v1.2.0-rc.1 and example.test/Words v0.1.0,
#     whose path has a capital, each a zip that git archive makes of a tag, less its entries for directories,
#     published with curl, PUT /go/<repo>/<module>/@v/<version>.zip; the same bytes again are the
#     repeat, other bytes under a version 409, the zip of another version, a version that is not
#     canonical and a zip with entries for directories 400;
#   - the protocol by hand: @v/list, @latest, .info, .mod and the zip;
#   - go get and go run of a program that imports both modules, in a container whose GOPROXY is
#     the repo alone, on a TLS edge in front of the base URL (nginx with a certificate made for the
#     run), the credentials a deploy token of the repo with read in .netrc: @latest is v1.1.0, and
#     the program says both versions; without .netrc the go command prints a 401;
#   - v1.1.0 deleted through DELETE /api/v1/repos/go/<repo>/packages/example.test%2Fgreet/versions/v1.1.0:
#     @v/list and go list -m example.test/greet@latest then have v1.0.0;
#   - reindex: the repo deleted with ?force=true (the registry keeps the manifests), made again
#     empty, POST …/reindex: @v/list, the .mod and the zip are the same bytes as before;
#   - a proxy repo golang-<run> of the upstream $GO_E2E_UPSTREAM of the server's configuration
#     (golang; run.sh configures it as https://proxy.golang.org/): go get, go run and go mod verify
#     of rsc.io/quote and github.com/BurntSushi/toml with the proxy as the only GOPROXY, and again
#     from another empty module cache, with no zip fetched (audit rows proxy.fetch); the hashes are
#     from sum.golang.org, which the go command reads through the proxy;
#   - a group all-<run> of the repo and the proxy: a program of a private and a public module, and
#     rsc.io/sampler published through the group, which hides the upstream's versions; a private
#     module that GONOSUMDB does not name is not looked up, and the go command prints why;
#   - a quarantine of a year on the proxy: golang.org/x/text@latest is an older version, and the go
#     command prints until when the newest is quarantined.
#
# GO_E2E_UPSTREAM= (empty) leaves the last three out, for a server without a go upstream.
#
#   test/e2e/go.sh [<base url> [<repo>]]     default: http://localhost:8080 e2e-<run>
#
# The script creates the go repo through POST /api/v1/repos on the registry $GO_E2E_REGISTRY
# (default local), and deletes it at the end; the user of LAJSTROM_E2E_USER and
# LAJSTROM_E2E_PASSWORD must be an admin (run.sh makes one; lib.sh, e2e_credentials). It needs
# curl, jq, git, zip, openssl and docker: the image $GO_E2E_IMAGE (default golang 1.27.5 of Docker Hub,
# pinned by digest) and $GO_E2E_NGINX_IMAGE (default the nginx of the dev stack, pinned by digest),
# the TLS edge: the go command sends no credentials over http. The edge is two containers with a
# socket between them: one on --network host, which reaches the base URL on Linux and under
# OrbStack, and a door without a network, whose loopback the clients share: they reach the server
# and nothing else. It prints one line per step and exits
# non-zero at the first failure, naming the assertion or the command (lib.sh). make e2e runs it
# (test/e2e/run.sh).
#
# Where the registry deletes no manifests, LAJSTROM_E2E_DELETE_MANIFEST=false (run.sh reads it
# from the server's log, #800), the delete of v1.1.0 is 501 UNAVAILABLE naming the registry, and
# @v/list keeps it.
set -euo pipefail
. "$(dirname "$0")/lib.sh"

base="${1:-http://localhost:8080}"
base="${base%/}"
run="$(date -u +%Y%m%d%H%M%S)-$RANDOM"
repo="${2:-e2e-$run}"
for tool in curl jq git zip openssl docker; do
	command -v "$tool" >/dev/null || { echo "go.sh: $tool is required" >&2; exit 2; }
done
image="${GO_E2E_IMAGE:-golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a}"
nginx_image="${GO_E2E_NGINX_IMAGE:-nginx:1.30.6-alpine@sha256:583b7f2fce1cdb8da5ad5c39ebd3c33b98b87d493190e548bdee1fa8c619c311}"
backend="${GO_E2E_REGISTRY:-local}"
upstream="${GO_E2E_UPSTREAM-golang}"
server="${base#*://}" # host:port of the base URL, which the edge proxies to

work="$(mktemp -d)"
proxy="golang-$run"
group="all-$run"
edge="lajstrom-e2e-go-edge-$run"
door="lajstrom-e2e-go-door-$run"
created=() # the repos created, the last first, for the cleanup
cleanup() {
	docker rm -f "$door" "$edge" >/dev/null 2>&1 || true
	docker volume rm -f "$edge" >/dev/null 2>&1 || true
	for r in ${created[@]+"${created[@]}"}; do
		curl -sS -o /dev/null -K "$E2E_CURLRC" -X DELETE "$base/api/v1/repos/go/$r?force=true" || true
	done
	rm -rf "$work"
}
trap cleanup EXIT
e2e_credentials "$work"
mkdir -p "$work/client/app" "$work/client/home" "$work/client/bare" "$work/edge"
status="" # status of the last request

# hdr NAME prints the value of the response header NAME (lower case) of the last request.
hdr() {
	tr -d '\r' <"$work/headers" | awk -v n="$1" 'index(tolower($0), n ": ") == 1 { sub(/^[^:]*: /, ""); v = $0 } END { print v }'
}

# get PATH OUT: GET /go/<repo>/PATH as $E2E_USER into OUT, which must answer 200.
get() {
	status="$(curl -sS -K "$E2E_CURLRC" -o "$2" -D "$work/headers" -w '%{http_code}' "$base/go/$repo/$1")"
	expect "GET $1 ($(head -c 200 "$2"))" 200 "$status"
}

# api METHOD PATH [BODY]: a request of $E2E_USER to /api/v1/PATH; the body goes to $work/body.
api() {
	local data=()
	[ -z "${3:-}" ] || data=(-H 'Content-Type: application/json' -d "$3")
	status="$(curl -sS -K "$E2E_CURLRC" -o "$work/body" -w '%{http_code}' -X "$1" ${data[@]+"${data[@]}"} "$base/api/v1/$2")"
}

# put PATH FILE: PUT FILE to /go/<repo>/PATH; the status goes to $status, the headers to
# $work/headers, the body to $work/body.
put() {
	status="$(curl -sS -K "$E2E_CURLRC" -o "$work/body" -D "$work/headers" -w '%{http_code}' -T "$2" "$base/go/$repo/$1")"
}

# module DIR PATH PACKAGE VERSION: commit VERSION of the module PATH in $work/src/DIR, whose
# package's Hello says it, tag it, and write the module zip to $work/DIR-VERSION.zip.
module() {
	local src="$work/src/$1"
	mkdir -p "$src/internal/word"
	printf 'module %s\n\ngo 1.25\n' "$2" >"$src/go.mod"
	printf 'package word\n\nconst Hello = "hello"\n' >"$src/internal/word/word.go"
	printf 'package %s\n\nimport "%s/internal/word"\n\nfunc Hello() string { return word.Hello + " from %s %s" }\n' "$3" "$2" "$1" "$4" >"$src/greet.go"
	[ -d "$src/.git" ] || git -c init.defaultBranch=main init -q "$src"
	git -C "$src" add -A
	git -C "$src" -c user.name=e2e -c user.email=e2e@example.test -c commit.gpgsign=false commit -q -m "$4"
	git -C "$src" -c tag.gpgsign=false tag "$4"
	archive "$1" "$2@$4" "$4" "$work/$1-$4.zip"
}

# archive DIR PREFIX TAG ZIP: write the files of TAG of $work/src/DIR below PREFIX/ to ZIP, without
# the entries for directories that git archive adds: go mod verify fails on a zip that has them.
archive() {
	git -C "$work/src/$1" archive --format=zip --prefix="$2/" -o "$4" "$3"
	zip -q -d "$4" '*/' >/dev/null
}

# gocmd REPO HOME LOG ARGS...: go ARGS in $work/client/app in a container without a network but
# the door, whose GOPROXY is REPO and nothing else; its home is $work/client/HOME.
gocmd() {
	local goproxy="https://lajstrom.test/go/$1" home="$2" log="$3"
	shift 3
	docker run --rm --network "container:$door" --user "$(id -u):$(id -g)" \
		-e HOME="/w/$home" -e GOPATH="/w/$home/go" -e GOCACHE=/w/cache -e SSL_CERT_FILE=/w/edge.pem \
		-e GOPROXY="$goproxy" -e GONOSUMDB="$nosumdb" -e GOTOOLCHAIN=local -e GOFLAGS=-modcacherw \
		-v "$work/client:/w" -w /w/app "$image" go "$@" >"$work/$log" 2>&1
}
nosumdb='example.test/*'

# want LOG WHAT ARGS...: gocmd ARGS, which must pass; its output is $work/LOG.
want() {
	local log="$1" what="$2"
	shift 2
	gocmd "$1" "$2" "$log" "${@:3}" || { cat "$work/$log" >&2; fail "$what"; }
}

# app IMPORT EXPRESSION...: $work/client/app is a program of those imports that prints the
# expressions on a line, with nothing in its go.mod.
app() {
	rm -f "$work/client/app/go.sum"
	printf 'module example.test/app\n\ngo 1.25\n' >"$work/client/app/go.mod"
	{
		printf 'package main\n\nimport (\n\t"fmt"\n\n'
		while [ "$1" != -- ]; do printf '\t"%s"\n' "$1"; shift; done
		shift
		printf ')\n\nfunc main() { fmt.Println(%s) }\n' "$1"
	} >"$work/client/app/main.go"
}

# G-01: the repo and the modules.
api POST repos "{\"format\":\"go\",\"name\":\"$repo\",\"registry\":\"$backend\"}"
expect "POST /api/v1/repos go/$repo ($(cat "$work/body"))" 201 "$status"
created=("$repo")
for v in v1.0.0 v1.1.0 v1.2.0-rc.1; do
	module greet example.test/greet greet "$v"
	put "example.test/greet/@v/$v.zip" "$work/greet-$v.zip"
	expect "PUT example.test/greet $v ($(cat "$work/body"))" 201 "$status"
	expect "PUT example.test/greet $v Location" "/go/$repo/example.test/greet/@v/$v.zip" "$(hdr location)"
	expect "PUT example.test/greet $v body" "example.test/greet $v $v" "$(jq -r '[.module, .version, .tag] | join(" ")' "$work/body")"
done
digest="$(jq -r .digest "$work/body")"
module words example.test/Words words v0.1.0
put 'example.test/!words/@v/v0.1.0.zip' "$work/words-v0.1.0.zip"
expect "PUT example.test/Words v0.1.0 ($(cat "$work/body"))" 201 "$status"
put example.test/greet/@v/v1.2.0-rc.1.zip "$work/greet-v1.2.0-rc.1.zip"
expect "PUT example.test/greet v1.2.0-rc.1 again" 201 "$status"
expect "the digest of the repeat" "$digest" "$(hdr docker-content-digest)"
archive greet example.test/greet@v1.0.0 v1.1.0 "$work/other.zip"
put example.test/greet/@v/v1.0.0.zip "$work/other.zip"
expect "PUT other bytes under v1.0.0 ($(cat "$work/body"))" 409 "$status"
put example.test/greet/@v/v1.3.0.zip "$work/greet-v1.0.0.zip"
expect "PUT the zip of v1.0.0 as v1.3.0 ($(cat "$work/body"))" 400 "$status"
put example.test/greet/@v/v1.3.zip "$work/greet-v1.0.0.zip"
expect "PUT as v1.3 ($(cat "$work/body"))" 400 "$status"
git -C "$work/src/greet" archive --format=zip --prefix=example.test/greet@v1.0.1/ -o "$work/dirs.zip" v1.0.0
put example.test/greet/@v/v1.0.1.zip "$work/dirs.zip"
expect "PUT a zip with entries for directories ($(cat "$work/body"))" 400 "$status"
ok "POST /api/v1/repos go/$repo: 201; PUT of four versions of example.test/greet and example.test/Words: 201, the repeat the same digest, other bytes 409, another version's zip, v1.3 and a zip with entries for directories 400"

# G-02: the protocol, as the go command reads it, by hand.
get example.test/greet/@v/list "$work/list.before"
expect "the list of example.test/greet" "v1.0.0 v1.1.0 v1.2.0-rc.1" "$(paste -sd' ' "$work/list.before")"
get 'example.test/!words/@v/list' "$work/list.capital"
expect "the list of example.test/Words" v0.1.0 "$(cat "$work/list.capital")"
get example.test/greet/@latest "$work/latest"
expect "the @latest of example.test/greet" v1.1.0 "$(jq -r .Version "$work/latest")"
get example.test/greet/@v/v1.0.0.info "$work/info"
jq -e '.Version == "v1.0.0" and (.Time | fromdateiso8601? // (sub("\\.[0-9]+"; "") | fromdateiso8601)) > 0' "$work/info" >/dev/null ||
	fail "the .info of v1.0.0: $(cat "$work/info")"
get example.test/greet/@v/v1.1.0.mod "$work/mod.before"
cmp "$work/src/greet/go.mod" "$work/mod.before" || fail "the .mod of v1.1.0 is not the go.mod: $(cat "$work/mod.before")"
get example.test/greet/@v/v1.1.0.zip "$work/zip.before"
cmp "$work/greet-v1.1.0.zip" "$work/zip.before" || fail "the zip of v1.1.0 is not the one published"
ok "GET @v/list, @latest (v1.1.0), .info, .mod and the zip of example.test/greet, and @v/list of example.test/Words, !words in a URL"

# G-03: the TLS door, and a deploy token of the repo with read in the client's .netrc.
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=lajstrom.test -addext subjectAltName=DNS:lajstrom.test \
	-keyout "$work/edge/key.pem" -out "$work/edge/cert.pem" >/dev/null 2>&1 || fail "openssl: the certificate of the door"
cp "$work/edge/cert.pem" "$work/client/edge.pem"
cat >"$work/edge/edge.conf" <<CONF
events {}
http {
  server {
    listen unix:/run/edge/edge.sock;
    client_max_body_size 0;
    location / {
      proxy_pass http://$server;
      proxy_set_header Host \$http_host;
      proxy_http_version 1.1;
      proxy_buffering off;
      proxy_read_timeout 300s;
    }
  }
}
CONF
cat >"$work/edge/door.conf" <<CONF
events {}
http {
  server {
    listen 127.0.0.1:443 ssl;
    ssl_certificate /etc/nginx/edge/cert.pem;
    ssl_certificate_key /etc/nginx/edge/key.pem;
    location / {
      proxy_pass http://unix:/run/edge/edge.sock:;
      proxy_set_header Host \$http_host;
      proxy_http_version 1.1;
      proxy_buffering off;
      proxy_read_timeout 300s;
    }
  }
}
CONF
docker volume create "$edge" >/dev/null
docker run -d --name "$edge" --network host -v "$work/edge:/etc/nginx/edge:ro" -v "$edge:/run/edge" "$nginx_image" \
	nginx -c /etc/nginx/edge/edge.conf -g 'daemon off;' >/dev/null
docker run -d --name "$door" --network none --add-host lajstrom.test:127.0.0.1 -v "$work/edge:/etc/nginx/edge:ro" -v "$edge:/run/edge" \
	"$nginx_image" nginx -c /etc/nginx/edge/door.conf -g 'daemon off;' >/dev/null
for _ in $(seq 1 50); do
	docker exec "$door" wget -q --no-check-certificate -O /dev/null https://lajstrom.test/-/healthz 2>/dev/null && break
	sleep 0.2
done
# netrc REPO HOME: a deploy token of REPO with read is what $work/client/HOME/.netrc has.
netrc() {
	mkdir -p "$work/client/$2"
	api POST "repos/go/$1/deploy-tokens" '{"name": "go clients", "scopes": ["read"]}'
	expect "POST deploy-tokens of go/$1 ($(jq -c 'del(.secret)' "$work/body"))" 201 "$status"
	(umask 077 && printf 'machine lajstrom.test login deploy password %s\n' "$(jq -r .secret "$work/body")" >"$work/client/$2/.netrc")
	rm -f "$work/body"
}
netrc "$repo" home
ok "the TLS door at lajstrom.test in a container without another network, a deploy token of go/$repo with read in .netrc"

# G-04: the go command builds a program from the repo and nothing else.
app example.test/Words example.test/greet -- 'greet.Hello() + ", " + words.Hello()'
want get.log "go get" "$repo" home get example.test/greet@latest example.test/Words@latest
want run.log "go run" "$repo" home run .
expect "go run" "hello from greet v1.1.0, hello from words v0.1.0" "$(tail -n 1 "$work/run.log")"
want verify.log "go mod verify" "$repo" home mod verify
want versions.log "go list -m -versions" "$repo" home list -m -versions example.test/greet
expect "go list -m -versions example.test/greet" "example.test/greet v1.0.0 v1.1.0 v1.2.0-rc.1" "$(tail -n 1 "$work/versions.log")"
! gocmd "$repo" bare denied.log list -m -versions example.test/greet || fail "go list without credentials passed: $(cat "$work/denied.log")"
grep -q '401 Unauthorized' "$work/denied.log" || fail "go list without credentials: $(cat "$work/denied.log")"
ok "go get @latest, go run, go mod verify and go list -m -versions through https://lajstrom.test/go/$repo alone: v1.1.0 and v0.1.0; without .netrc a 401"

# G-05: v1.1.0 deleted through the API.
api DELETE "repos/go/$repo/packages/example.test%2Fgreet/versions/v1.1.0"
if [ "${LAJSTROM_E2E_DELETE_MANIFEST:-}" = false ]; then
	expect "DELETE of v1.1.0 where the registry deletes no manifests ($(cat "$work/body"))" 501 "$status"
	get example.test/greet/@v/list "$work/list.deleted"
	expect "the list after the refused delete" "$(cat "$work/list.before")" "$(cat "$work/list.deleted")"
	ok "DELETE of v1.1.0 where the registry deletes no manifests: 501; the list is the same"
else
	expect "DELETE of v1.1.0 ($(cat "$work/body"))" 204 "$status"
	get example.test/greet/@v/list "$work/list.deleted"
	expect "the list after the delete" "v1.0.0 v1.2.0-rc.1" "$(paste -sd' ' "$work/list.deleted")"
	want latest.log "go list -m @latest" "$repo" home list -m example.test/greet@latest
	expect "go list -m example.test/greet@latest" "example.test/greet v1.0.0" "$(tail -n 1 "$work/latest.log")"
	ok "DELETE of v1.1.0: 204; the list and go list -m example.test/greet@latest have v1.0.0"
fi

# G-06: reindex rebuilds the repo from the registry: the same documents and the same zip.
get example.test/greet/@v/v1.0.0.mod "$work/mod.before"
api DELETE "repos/go/$repo?force=true"
expect "DELETE /api/v1/repos/go/$repo?force=true ($(cat "$work/body"))" 204 "$status"
api POST repos "{\"format\":\"go\",\"name\":\"$repo\",\"registry\":\"$backend\"}"
expect "POST /api/v1/repos go/$repo again ($(cat "$work/body"))" 201 "$status"
status="$(curl -sS -K "$E2E_CURLRC" -o /dev/null -w '%{http_code}' "$base/go/$repo/example.test/greet/@v/list")"
expect "GET the list in the repo made again" 404 "$status"
api POST "repos/go/$repo/reindex"
expect "POST /api/v1/repos/go/$repo/reindex ($(cat "$work/body"))" 202 "$status"
for _ in $(seq 1 120); do
	api GET "repos/go/$repo/reindex"
	[ "$(jq -r .state "$work/body")" = running ] || break
	sleep 0.5
done
expect "the state of the reindex of go/$repo ($(head -c 300 "$work/body"))" "done" "$(jq -r .state "$work/body")"
jq -e '.report | .errors == [] and .foreign == []' "$work/body" >/dev/null || fail "the report of the reindex: $(jq -c .report "$work/body")"
get example.test/greet/@v/list "$work/list.after"
expect "the list after the reindex" "$(cat "$work/list.deleted")" "$(cat "$work/list.after")"
get example.test/greet/@v/v1.0.0.mod "$work/mod.after"
cmp "$work/mod.before" "$work/mod.after" || fail "the .mod of v1.0.0 after the reindex"
get 'example.test/!words/@v/v0.1.0.zip' "$work/zip.after"
cmp "$work/words-v0.1.0.zip" "$work/zip.after" || fail "the zip of example.test/Words v0.1.0 after the reindex"
ok "reindex of go/$repo made again: the same list, .mod and zip"

[ -n "$upstream" ] || { step "without the proxy of an upstream and the group: GO_E2E_UPSTREAM is empty"; exit 0; }

# G-07: a proxy repo of the public upstream: a build of public modules from an empty module cache,
# and again from another empty one with nothing fetched. The hashes come from the checksum database
# through the proxy: the containers have no other way to it.
api POST repos "{\"format\":\"go\",\"name\":\"$proxy\",\"registry\":\"$backend\",\"kind\":\"proxy\",\"upstream\":{\"name\":\"$upstream\"}}"
expect "POST /api/v1/repos go/$proxy, a proxy of the upstream $upstream, which the server's configuration must name in upstreams[] (run.sh does; GO_E2E_UPSTREAM= leaves the proxy out) ($(head -c 300 "$work/body"))" 201 "$status"
created=("$proxy" "${created[@]}")
# fetches prints how many zips go/$proxy fetched, from the audit log.
fetches() {
	api GET "audit?repo=go/$proxy&action=proxy.fetch&limit=1000"
	jq 'if type == "array" then length else (.items // .events // .entries) | length end' "$work/body"
}
nosumdb=""
netrc "$proxy" public
app rsc.io/quote github.com/BurntSushi/toml -- 'quote.Go(), toml.Key{"a"}'
want pget.log "go get through the proxy" "$proxy" public get rsc.io/quote@latest github.com/BurntSushi/toml@v1.5.0
want prun.log "go run through the proxy" "$proxy" public run .
grep -q "Don't communicate by sharing memory" "$work/prun.log" || fail "go run through the proxy: $(cat "$work/prun.log")"
[ -s "$work/client/public/go/pkg/sumdb/sum.golang.org/latest" ] || fail "go get did not read the checksum database through the proxy"
want pverify.log "go mod verify through the proxy" "$proxy" public mod verify
want pversions.log "go list -m -versions through the proxy" "$proxy" public list -m -versions rsc.io/quote
grep -q '^rsc.io/quote .*v1.5.0 v1.5.1 v1.5.2' "$work/pversions.log" || fail "go list -m -versions rsc.io/quote: $(cat "$work/pversions.log")"
fetched="$(fetches)"
[ "$fetched" -gt 0 ] || fail "the audit log has no proxy.fetch of go/$proxy"
mkdir "$work/client/again" && cp "$work/client/public/.netrc" "$work/client/again/"
want pagain.log "go mod download through the proxy again" "$proxy" again mod download
want pagain.log "go run through the proxy again" "$proxy" again run .
expect "the proxy.fetch rows after the second build" "$fetched" "$(fetches)"
! gocmd "$proxy" public pmissing.log get rsc.io/quote@v1.99.0 || fail "go get of a version that does not exist passed"
ok "go get, go run and go mod verify of rsc.io/quote and github.com/BurntSushi/toml through the proxy go/$proxy of $upstream alone: $fetched zips fetched, their hashes from sum.golang.org through it, and none for a second, empty module cache"

# G-08: a group of the hosted repo and the proxy is the one GOPROXY of a build of both; a module
# the hosted repo holds hides the upstream's.
api POST repos "{\"format\":\"go\",\"name\":\"$group\",\"kind\":\"group\",\"group\":{\"members\":[\"$repo\",\"$proxy\"]}}"
expect "POST /api/v1/repos go/$group ($(head -c 300 "$work/body"))" 201 "$status"
created=("$group" "${created[@]}")
module sampler rsc.io/sampler sampler v1.0.0
status="$(curl -sS -K "$E2E_CURLRC" -o "$work/body" -D "$work/headers" -w '%{http_code}' -T "$work/sampler-v1.0.0.zip" "$base/go/$group/rsc.io/sampler/@v/v1.0.0.zip")"
expect "PUT rsc.io/sampler v1.0.0 through the group ($(cat "$work/body"))" 201 "$status"
netrc "$group" both
nosumdb='example.test/*,rsc.io/sampler'
app example.test/greet github.com/BurntSushi/toml -- 'greet.Hello(), toml.Key{"a"}'
want gget.log "go get through the group" "$group" both get example.test/greet@latest github.com/BurntSushi/toml@v1.5.0
want grun.log "go run through the group" "$group" both run .
expect "go run through the group" "hello from greet v1.0.0 a" "$(tail -n 1 "$work/grun.log")"
want ghidden.log "go list of a module that the hosted repo holds" "$group" both list -m -versions rsc.io/sampler
expect "the versions of rsc.io/sampler through the group" "rsc.io/sampler v1.0.0" "$(tail -n 1 "$work/ghidden.log")"
ok "go get and go run of example.test/greet and github.com/BurntSushi/toml through the group go/$group; rsc.io/sampler, published through it, hides the upstream's"
nosumdb=""
mkdir "$work/client/forgot" && cp "$work/client/both/.netrc" "$work/client/forgot/"
app example.test/greet -- 'greet.Hello()'
! gocmd "$group" forgot gforgot.log get example.test/greet@latest || fail "go get of a private module that GONOSUMDB does not name passed"
grep -q "go/$repo holds .*GONOSUMDB" "$work/gforgot.log" || fail "go get of a private module that GONOSUMDB does not name: $(cat "$work/gforgot.log")"
ok "go get of example.test/greet without GONOSUMDB through go/$group: refused by the group, which names GONOSUMDB"

# G-09: with a quarantine of a year the proxy lists and serves what is older, and the go command
# prints why it does not get the newest version.
want qnow.log "go list -m golang.org/x/text@latest" "$proxy" public list -m golang.org/x/text@latest
newest="$(awk 'END { print $2 }' "$work/qnow.log")"
api PATCH "repos/go/$proxy" '{"policy": {"quarantineNewVersions": "8760h"}}'
expect "PATCH go/$proxy with a quarantine ($(head -c 300 "$work/body"))" 200 "$status"
want qthen.log "go list -m golang.org/x/text@latest under a quarantine" "$proxy" public list -m golang.org/x/text@latest
older="$(awk 'END { print $2 }' "$work/qthen.log")"
[ -n "$older" ] && [ "$older" != "$newest" ] || fail "golang.org/x/text@latest is $older under a quarantine of a year, and $newest without one"
! gocmd "$proxy" public qdenied.log mod download "golang.org/x/text@$newest" || fail "go mod download of $newest under a quarantine passed"
grep -q "golang.org/x/text $newest is quarantined until" "$work/qdenied.log" || fail "go mod download of $newest under a quarantine: $(cat "$work/qdenied.log")"
want qolder.log "go mod download of $older" "$proxy" public mod download "golang.org/x/text@$older"
ok "a quarantine of a year on go/$proxy: golang.org/x/text@latest is $older and not $newest, whose download prints until when it is quarantined"
