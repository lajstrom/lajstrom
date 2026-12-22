#!/usr/bin/env bash
# End-to-end test of a conan repo with the real Conan 2 client against a running Lajstrom (#1444,
# ADR 0040; docs/quickstart/conan.md):
#
#   - a hosted repo conan/<repo>, a user with the maintainer role on it and a personal access token
#     of the user, which conan remote login takes as the password;
#   - in python:3.13 with Conan $CONAN_E2E_VERSION from PyPI: a header-only recipe hello/1.0 and its
#     binary package made with conan export-pkg, uploaded, uploaded again with --force (the same
#     bytes), listed with their recipe and package revisions;
#   - the API lists the package hello/_/_ with its version 1.0 and two variants, the recipe
#     revision and the binary revision;
#   - an upload without credentials is 401, and reads nothing;
#   - the local cache emptied of hello, conan install --requires=hello/1.0 takes it from the remote;
#   - conan remove of the remote revision; conan list then finds none.
#
#   test/e2e/conan.sh [<base url> [<repo>]]     default: http://localhost:8080 e2e-conan-<run>
#
# Where the registry deletes no manifests, LAJSTROM_E2E_DELETE_MANIFEST=false (run.sh reads it from
# the server's log, #800), conan remove of the remote revision fails (501) and the revision stays.
# It needs curl, jq and docker: $CONAN_E2E_IMAGE (default python:3.13, whose gcc conan profile
# detect finds) with --network host, which reaches the base URL on Linux and under OrbStack. It
# prints one line per step and exits non-zero at the first failure. make e2e runs it
# (test/e2e/run.sh).
set -euo pipefail
umask 077
. "$(dirname "$0")/lib.sh"

base="${1:-http://localhost:8080}"
base="${base%/}"
run="$(date -u +%Y%m%d%H%M%S)$RANDOM"
repo="${2:-e2e-conan-$run}"
for tool in curl jq docker; do
	command -v "$tool" >/dev/null || { echo "conan.sh: $tool is required" >&2; exit 2; }
done
export LAJSTROM_CONFIG="${LAJSTROM_CONFIG:-deploy/compose/lajstrom.example.yaml}"
if [ -n "${LAJSTROM_BIN:-}" ]; then
	lajstrom=("$LAJSTROM_BIN")
elif [ -x bin/lajstrom ]; then
	lajstrom=(bin/lajstrom)
else
	lajstrom=(go run ./cmd/lajstrom)
fi
image="${CONAN_E2E_IMAGE:-python:3.13}"
version="${CONAN_E2E_VERSION:-2.35.0}"
deletes="${LAJSTROM_E2E_DELETE_MANIFEST:-true}"

work="$(mktemp -d)"
user="e2e-conan-$run"
created=""
cleanup() {
	"${lajstrom[@]}" admin user disable "$user" >/dev/null 2>&1 || true
	if [ -n "$created" ]; then
		curl -sS -o /dev/null -K "$E2E_CURLRC" -X DELETE "$base/api/v1/repos/conan/$repo?force=true" || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT
e2e_credentials "$work"
mkdir -p "$work/in" "$work/out"
chmod 755 "$work/in"
chmod 777 "$work/out"

assert_status 201 -K "$E2E_CURLRC" -X POST "$base/api/v1/repos" -d "{\"format\": \"conan\", \"name\": \"$repo\", \"registry\": \"local\"}"
created=1
head -c 24 /dev/urandom | base64 | tr -d '+/=\n' | "${lajstrom[@]}" admin user create --name "$user" --password-stdin >/dev/null
"${lajstrom[@]}" admin binding create --principal "user:$user" --role maintainer --mask "conan/$repo" >/dev/null
"${lajstrom[@]}" admin token create --user "$user" --name "conan $run" | jq -r .secret >"$work/in/token"
chmod 644 "$work/in/token"
step "POST /api/v1/repos conan/$repo; admin user create $user, binding maintainer conan/$repo, token create"

# The client side, in two phases with one Conan home and one virtualenv in /out, as the user of the
# host so that the files are its own: publish (login, export-pkg, upload twice, list, install from
# an emptied cache), then, after the checks of the server here, remove. Every command prints its
# output; the first failure exits non-zero.
cat >"$work/in/client.sh" <<'CLIENT'
set -euo pipefail
export HOME=/out/home CONAN_HOME=/out/conan-home CONAN_NON_INTERACTIVE=1
mkdir -p "$HOME"
if [ ! -x /out/venv/bin/conan ]; then
	python -m venv /out/venv
	/out/venv/bin/pip install -q "conan==$CONAN_VERSION" >/dev/null 2>&1
fi
conan() { /out/venv/bin/conan "$@"; }
case "$1" in
publish)
	mkdir -p /out/hello && cd /out/hello
	cat >conanfile.py <<'RECIPE'
from conan import ConanFile
from conan.tools.files import copy
import os


class Hello(ConanFile):
    name = "hello"
    version = "1.0"
    package_type = "header-library"
    exports_sources = "hello.h"

    def package(self):
        copy(self, "hello.h", self.source_folder, os.path.join(self.package_folder, "include"))
RECIPE
	printf '#define HELLO 42\n' >hello.h
	conan profile detect >/dev/null 2>&1
	conan remote disable conancenter >/dev/null
	conan remote add lajstrom "$BASE/conan/$REPO"
	CONAN_PASSWORD="$(cat /w/token)" conan remote login lajstrom "$CONAN_USER"
	conan export-pkg . >/dev/null 2>&1
	conan upload hello/1.0 -r lajstrom --confirm
	conan upload hello/1.0 -r lajstrom --confirm --force
	conan list 'hello/1.0#*:*#*' -r lajstrom --format=json >/out/listed.json
	conan remove 'hello/*' --confirm >/dev/null
	conan install --requires=hello/1.0 -r lajstrom
	;;
remove)
	if conan remove hello/1.0 -r lajstrom --confirm; then echo removed >/out/removed; fi
	conan list 'hello/1.0#*' -r lajstrom --format=json >/out/after.json 2>/dev/null || true
	;;
esac
CLIENT
chmod 644 "$work/in/client.sh"

# client PHASE runs the client side's PHASE in $image; its output goes to client-PHASE.log.
client() {
	docker run --rm --network host --user "$(id -u):$(id -g)" -e BASE="$base" -e REPO="$repo" -e CONAN_USER="$user" \
		-e CONAN_VERSION="$version" -v "$work/in:/w:ro" -v "$work/out:/out" "$image" bash /w/client.sh "$1" >"$work/client-$1.log" 2>&1
}
client publish || { cat "$work/client-publish.log" >&2; fail "the Conan client"; }
step "conan $version: profile, remote add, login with the token, export-pkg, upload, upload --force, list, install from an empty cache"

recipes="$(jq -r '[.lajstrom["hello/1.0"].revisions // {} | keys[]] | length' "$work/out/listed.json")"
binaries="$(jq -r '[.lajstrom["hello/1.0"].revisions // {} | .[].packages // {} | .[].revisions // {} | keys[]] | length' "$work/out/listed.json")"
[ "$recipes" = 1 ] && [ "$binaries" = 1 ] || fail "conan list: $recipes recipe and $binaries package revisions, want 1 and 1: $(cat "$work/out/listed.json")"
step "conan list -r: one recipe revision, one package revision"

assert_status 200 -K "$E2E_CURLRC" "$base/api/v1/repos/conan/$repo/packages/hello%2F_%2F_/versions"
variants="$(jq '[.versions[] | select(.version == "1.0") | .variants[]] | length' <<<"$E2E_BODY")"
[ "$variants" = 2 ] || fail "the API: 1.0 has $variants variants, want 2 (the recipe and the binary revision): ${E2E_BODY:0:300}"
step "GET /api/v1/repos/conan/$repo/packages/hello%2F_%2F_/versions: 1.0, its recipe and its binary revision"

rev="$(jq -r '.lajstrom["hello/1.0"].revisions | keys[0]' "$work/out/listed.json")"
status="$(curl -sS -o /dev/null -w '%{http_code}' -X PUT --data-binary 'x' "$base/conan/$repo/v2/conans/hello/1.0/_/_/revisions/$rev/files/conanfile.py")"
[ "$status" = 401 ] || fail "an upload without credentials: $status, want 401"
step "PUT of a recipe file without credentials: 401"

client remove || { cat "$work/client-remove.log" >&2; fail "the Conan client's remove"; }
if [ "$deletes" = false ]; then
	[ ! -e "$work/out/removed" ] || fail "conan remove -r succeeded on a registry that deletes no manifests"
	step "conan remove -r: refused, the registry deletes no manifests"
else
	[ -e "$work/out/removed" ] || { cat "$work/client-remove.log" >&2; fail "conan remove -r"; }
	left="$(jq -r '[.lajstrom["hello/1.0"].revisions // {} | keys[]] | length' "$work/out/after.json" 2>/dev/null || echo 0)"
	[ "$left" = 0 ] || fail "after conan remove -r: $left recipe revisions left"
	step "conan remove -r of hello/1.0: conan list finds no revision"
fi
