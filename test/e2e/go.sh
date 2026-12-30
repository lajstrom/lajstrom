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
#     empty, POST …/reindex: @v/list, the .mod and the zip are the same bytes as before.
#
#   test/e2e/go.sh [<base url> [<repo>]]     default: http://localhost:8080 e2e-<run>
#
# The script creates the go repo through POST /api/v1/repos on the registry $GO_E2E_REGISTRY
# (default local), and deletes it at the end; the user of LAJSTROM_E2E_USER and
# LAJSTROM_E2E_PASSWORD must be an admin (run.sh makes one; lib.sh, e2e_credentials). It needs
# curl, jq, git, zip, openssl and docker: the image $GO_E2E_IMAGE (default golang 1.27.5 of Docker Hub,
# pinned by digest) and $GO_E2E_NGINX_IMAGE (default the nginx of the dev stack, pinned by digest),
# the TLS edge: the go command sends no credentials over http. The containers use --network host,
# which reaches the base URL on Linux and under OrbStack, and the edge listens on a free port of
# 127.0.0.1 there, lajstrom.test in the clients' /etc/hosts. It prints one line per step and exits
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
upstream="${base#*://}" # host:port of the base URL, which the edge proxies to

work="$(mktemp -d)"
edge="lajstrom-e2e-go-edge-$run"
created="" # set once the repo is created, for the cleanup
cleanup() {
	docker rm -f "$edge" >/dev/null 2>&1 || true
	if [ -n "$created" ]; then
		curl -sS -o /dev/null -K "$E2E_CURLRC" -X DELETE "$base/api/v1/repos/go/$repo?force=true" || true
	fi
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

# gocmd HOME LOG ARGS...: go ARGS in $work/client/app in a container whose GOPROXY is the repo
# behind the edge and nothing else; its home is $work/client/HOME.
gocmd() {
	local home="$1" log="$2"
	shift 2
	docker run --rm --network host --add-host lajstrom.test:127.0.0.1 --user "$(id -u):$(id -g)" \
		-e HOME="/w/$home" -e GOPATH="/w/$home/go" -e GOCACHE=/w/cache -e SSL_CERT_FILE=/w/edge.pem \
		-e GOPROXY="https://lajstrom.test:$tls/go/$repo" -e GONOSUMDB='example.test/*' -e GOTOOLCHAIN=local -e GOFLAGS=-modcacherw \
		-v "$work/client:/w" -w /w/app "$image" go "$@" >"$work/$log" 2>&1
}

# G-01: the repo and the modules.
api POST repos "{\"format\":\"go\",\"name\":\"$repo\",\"registry\":\"$backend\"}"
expect "POST /api/v1/repos go/$repo ($(cat "$work/body"))" 201 "$status"
created=1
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

# G-03: the TLS edge, and a deploy token of the repo with read in the client's .netrc.
tls="$(free_port)" || fail "no free port for the TLS edge"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=lajstrom.test -addext subjectAltName=DNS:lajstrom.test \
	-keyout "$work/edge/key.pem" -out "$work/edge/cert.pem" >/dev/null 2>&1 || fail "openssl: the certificate of the edge"
cp "$work/edge/cert.pem" "$work/client/edge.pem"
cat >"$work/edge/nginx.conf" <<CONF
events {}
http {
  server {
    listen 127.0.0.1:$tls ssl;
    ssl_certificate /etc/nginx/edge/cert.pem;
    ssl_certificate_key /etc/nginx/edge/key.pem;
    client_max_body_size 0;
    location / {
      proxy_pass http://$upstream;
      proxy_set_header Host \$http_host;
      proxy_http_version 1.1;
      proxy_buffering off;
    }
  }
}
CONF
docker run -d --name "$edge" --network host -v "$work/edge:/etc/nginx/edge:ro" "$nginx_image" \
	nginx -c /etc/nginx/edge/nginx.conf -g 'daemon off;' >/dev/null
for _ in $(seq 1 50); do
	curl -sS -o /dev/null --cacert "$work/edge/cert.pem" --resolve "lajstrom.test:$tls:127.0.0.1" "https://lajstrom.test:$tls/-/healthz" 2>/dev/null && break
	sleep 0.2
done
api POST "repos/go/$repo/deploy-tokens" '{"name": "go clients", "scopes": ["read"]}'
expect "POST deploy-tokens ($(jq -c 'del(.secret)' "$work/body"))" 201 "$status"
(umask 077 && printf 'machine lajstrom.test:%s login deploy password %s\n' "$tls" "$(jq -r .secret "$work/body")" >"$work/client/home/.netrc")
rm -f "$work/body"
ok "the TLS edge at lajstrom.test:$tls, a deploy token of go/$repo with read in .netrc"

# G-04: the go command builds a program from the repo and nothing else.
printf 'module example.test/app\n\ngo 1.25\n' >"$work/client/app/go.mod"
printf 'package main\n\nimport (\n\t"fmt"\n\n\t"example.test/Words"\n\t"example.test/greet"\n)\n\nfunc main() { fmt.Println(greet.Hello() + ", " + words.Hello()) }\n' \
	>"$work/client/app/main.go"
gocmd home get.log get example.test/greet@latest example.test/Words@latest || { cat "$work/get.log" >&2; fail "go get"; }
gocmd home run.log run . || { cat "$work/run.log" >&2; fail "go run"; }
expect "go run" "hello from greet v1.1.0, hello from words v0.1.0" "$(tail -n 1 "$work/run.log")"
gocmd home verify.log mod verify || { cat "$work/verify.log" >&2; fail "go mod verify"; }
! gocmd bare denied.log list -m -versions example.test/greet || fail "go list without credentials passed: $(cat "$work/denied.log")"
grep -q '401 Unauthorized' "$work/denied.log" || fail "go list without credentials: $(cat "$work/denied.log")"
ok "go get @latest, go run and go mod verify through https://lajstrom.test:$tls/go/$repo alone: v1.1.0 and v0.1.0; without .netrc a 401"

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
	gocmd home latest.log list -m example.test/greet@latest || { cat "$work/latest.log" >&2; fail "go list -m @latest"; }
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
