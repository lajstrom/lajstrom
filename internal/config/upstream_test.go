package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestLoadUpstreams: upstreams[] with the defaults of the keys they leave out, and proxy repos
// that name them (docs/spec/proxy-and-group.md §2.1).
func TestLoadUpstreams(t *testing.T) {
	file := minimal + `
registries:
  - {name: local, url: "http://zot:5000"}
upstreams:
  - {name: npmjs, format: npm, url: "https://registry.npmjs.org/"}
  - name: internal
    format: npm
    url: http://npm.internal:4873/registry/
    auth: {username: lajstrom, passwordFile: /run/secrets/npm-password}
    timeout: 5s
    retries: -1
    maxMetadataSize: 1048576
  - {name: token, format: npm, url: "https://npm.example", auth: {tokenFile: /run/secrets/npm-token}}
repos:
  - {name: internal, format: npm, registry: local}
  - {name: npmjs, format: npm, registry: local, kind: proxy, upstream: {name: npmjs, deny: ["@acme/*"]}}
`
	c, err := Load(writeConfig(t, file), nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []Upstream{
		{Name: "npmjs", Format: "npm", URL: "https://registry.npmjs.org/", Timeout: 30 * time.Second, Retries: 2, MaxMetadataSize: 64 << 20},
		{Name: "internal", Format: "npm", URL: "http://npm.internal:4873/registry/",
			Auth:    UpstreamAuth{Username: "lajstrom", PasswordFile: "/run/secrets/npm-password"}, //nolint:gosec // file names, not credentials
			Timeout: 5 * time.Second, Retries: -1, MaxMetadataSize: 1 << 20},
		{Name: "token", Format: "npm", URL: "https://npm.example", Auth: UpstreamAuth{TokenFile: "/run/secrets/npm-token"}, //nolint:gosec // a file name, not a credential
			Timeout: 30 * time.Second, Retries: 2, MaxMetadataSize: 64 << 20},
	}
	if !reflect.DeepEqual(c.Upstreams, want) {
		t.Errorf("upstreams =\n%+v\nwant\n%+v", c.Upstreams, want)
	}
	for i, insecure := range []bool{false, true, false} {
		if got := c.Upstreams[i].Insecure(); got != insecure {
			t.Errorf("upstreams[%d].Insecure() = %t, want %t", i, got, insecure)
		}
	}
	if r := c.Repos[1]; r.Kind != KindProxy || r.Upstream["name"] != "npmjs" {
		t.Errorf("repos[1] = %+v, want a proxy of npmjs", r)
	}
}

// TestLoadOCIUpstreams: an oci upstream, its password from the environment, its realm hosts, and
// the Docker Hub rule by host or by the key (docs/spec/proxy-and-group.md §11).
func TestLoadOCIUpstreams(t *testing.T) {
	file := minimal + `
upstreams:
  - name: dockerhub
    format: oci
    url: "https://registry-1.docker.io/"
    auth: {username: acme, passwordEnv: HUB_TOKEN}
  - {name: mirror, format: oci, url: "https://mirror.internal", tokenRealmHosts: [auth.internal], dockerHub: true}
  - {name: ghcr, format: oci, url: "https://ghcr.io", revalidateTimeout: 2s}
  - {name: off, format: oci, url: "https://docker.io", dockerHub: false, maxConcurrentTransits: 0}
`
	env := func(k string) (string, bool) { //nolint:gosec // a fake token, which the test checks is never shown
		return map[string]string{"HUB_TOKEN": "dckr_pat_x"}[k], k == "HUB_TOKEN"
	}
	c, err := Load(writeConfig(t, file), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if a := c.Upstreams[0].Auth; a.Password != "dckr_pat_x" || strings.Contains(fmt.Sprint(a), "dckr") || strings.Contains(fmt.Sprintf("%#v", a), "dckr") {
		t.Errorf("auth = %v: the password is not resolved, or it is shown", a)
	}
	if got := c.Upstreams[1].TokenRealmHosts; !reflect.DeepEqual(got, []string{"auth.internal"}) {
		t.Errorf("tokenRealmHosts = %q", got)
	}
	for i, want := range []bool{true, true, false, false} {
		if got := c.Upstreams[i].IsDockerHub(); got != want {
			t.Errorf("upstreams[%d].IsDockerHub() = %t, want %t", i, got, want)
		}
	}
	for i, want := range []time.Duration{DefaultUpstreamRevalidateTimeout, DefaultUpstreamRevalidateTimeout, 2 * time.Second, DefaultUpstreamRevalidateTimeout} {
		if got := c.Upstreams[i].RevalidateTimeout; got != want {
			t.Errorf("upstreams[%d].revalidateTimeout = %s, want %s", i, got, want)
		}
	}
	if n := c.Upstreams[3].MaxConcurrentTransits; n == nil || *n != 0 || c.Upstreams[2].MaxConcurrentTransits != nil {
		t.Errorf("maxConcurrentTransits = %v and %v, want 0 and unset", n, c.Upstreams[2].MaxConcurrentTransits)
	}
}

// TestChecksumDB: the checksum database of a go upstream is the one it names, sum.golang.org for
// proxy.golang.org, and none for any other (docs/spec/http-routing.md, go).
func TestChecksumDB(t *testing.T) {
	for _, tt := range []struct {
		u    Upstream
		want string
	}{
		{Upstream{Format: FormatGo, URL: "https://proxy.golang.org/"}, "https://sum.golang.org"},
		{Upstream{Format: FormatGo, URL: "https://PROXY.golang.org."}, "https://sum.golang.org"},
		{Upstream{Format: FormatGo, URL: "https://proxy.golang.org/", SumDB: "https://sums.example/db"}, "https://sums.example/db"},
		{Upstream{Format: FormatGo, URL: "https://goproxy.example/"}, ""},
		{Upstream{Format: "npm", URL: "https://proxy.golang.org/"}, ""},
	} {
		if got := tt.u.ChecksumDB(); got != tt.want {
			t.Errorf("ChecksumDB of %+v = %q, want %q", tt.u, got, tt.want)
		}
	}
}

// TestLoadUpstreamCloud: the cloud credentials of oci upstreams (docs/spec/proxy-and-group.md
// §11.1), as they print.
func TestLoadUpstreamCloud(t *testing.T) {
	file := minimal + `
upstreams:
  - {name: ecr, format: oci, url: "https://123456789012.dkr.ecr.eu-west-1.amazonaws.com", auth: {ecr: {}}}
  - {name: moto, format: oci, url: "http://localhost:5011", auth: {ecr: {region: us-east-1, endpoint: "http://localhost:5010"}}}
  - {name: gar, format: oci, url: "https://europe-west8-docker.pkg.dev", auth: {gcp: {}}}
`
	c, err := Load(writeConfig(t, file), nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for i, want := range []string{`ecr: {region: "", endpoint: ""}, gcp: <nil>`, `ecr: {region: "us-east-1", endpoint: "http://localhost:5010"}`,
		`ecr: <nil>, gcp: {}`} {
		if a := c.Upstreams[i].Auth; (a.ECR == nil) == (a.GCP == nil) || !strings.Contains(fmt.Sprint(a), want) {
			t.Errorf("upstreams[%d].auth = %v, want %s", i, a, want)
		}
	}
}

func TestLoadUpstreamErrors(t *testing.T) {
	const registries = "registries:\n  - {name: local, url: \"http://zot:5000\"}\n"
	tests := []struct {
		name string
		file string
		want []string // substrings of the error, one problem each
	}{
		{ //nolint:gosec // a fake password, which the error must not show
			name: "upstream keys",
			file: `upstreams:
  - {name: "", format: "", url: "registry.npmjs.org", timeout: -1s, maxMetadataSize: -1}
  - {name: npmjs, format: npm, url: "https://u:secret@registry.npmjs.org/"}
  - {name: npmjs, format: npm, url: "https://registry.npmjs.org/?x=1"}
  - {name: frag, format: npm, url: "https://registry.npmjs.org/#top"}
`,
			want: []string{
				"upstreams[0].name: must not be empty", "upstreams[0].format: must not be empty",
				"upstreams[0].url: must be an absolute http(s) URL", "upstreams[0].timeout: must not be negative",
				"upstreams[0].maxMetadataSize: must not be negative",
				"upstreams[1].url: must not contain credentials", `upstreams[2].name: "npmjs" is already used by upstreams[1]`,
				"upstreams[2].url: must not have a query or a fragment", "upstreams[3].url: must not have a query or a fragment",
			},
		},
		{
			name: "credentials",
			file: `upstreams:
  - {name: a, format: npm, url: "https://a.example", auth: {username: u}}
  - {name: b, format: npm, url: "https://b.example", auth: {passwordFile: /p}}
  - {name: c, format: npm, url: "https://c.example", auth: {username: u, passwordFile: /p, tokenFile: /t}}
  - {name: d, format: npm, url: "https://d.example", auth: {username: u, passwordFile: /p, passwordEnv: P}}
  - {name: e, format: npm, url: "https://e.example", auth: {username: u, passwordEnv: UNSET_PASSWORD}}
`,
			want: []string{
				"upstreams[0].auth: username and passwordFile or passwordEnv must be set together",
				"upstreams[1].auth: username and passwordFile or passwordEnv must be set together",
				"upstreams[2].auth: tokenFile is a bearer token: not with username, passwordFile or passwordEnv",
				"upstreams[3].auth: passwordFile and passwordEnv are two places for one password",
				`upstreams[4].auth.passwordEnv: environment variable "UNSET_PASSWORD" is not set or empty`,
			},
		},
		{
			name: "oci upstreams",
			file: `upstreams:
  - {name: a, format: oci, url: "https://ghcr.io/owner"}
  - {name: b, format: oci, url: "https://ghcr.io", tokenRealmHosts: ["https://auth.example", "*.example"]}
  - {name: c, format: npm, url: "https://c.example", tokenRealmHosts: [auth.example], dockerHub: true, revalidateTimeout: 2s, maxConcurrentTransits: 2}
  - {name: d, format: oci, url: "https://quay.io", revalidateTimeout: -1s, maxConcurrentTransits: -2}
`,
			want: []string{
				"upstreams[0].url: an upstream of format oci is the registry's root, without a path",
				`upstreams[1].tokenRealmHosts[0]: "https://auth.example" is not a host name`,
				`upstreams[1].tokenRealmHosts[1]: "*.example" is not a host name`,
				"upstreams[2].tokenRealmHosts: only an upstream of format oci has them",
				"upstreams[2].dockerHub: only an upstream of format oci has it",
				"upstreams[2].revalidateTimeout: only an upstream of format oci has it",
				"upstreams[2].maxConcurrentTransits: only an upstream of format oci has it",
				"upstreams[3].revalidateTimeout: must not be negative",
				"upstreams[3].maxConcurrentTransits: must be -1 (no cap), 0 (no transit) or more",
			},
		},
		{
			name: "checksum databases",
			file: `upstreams:
  - {name: a, format: go, url: "https://proxy.golang.org", sumdb: "https://sum.golang.org"}
  - {name: b, format: go, url: "https://b.example", sumdb: sum.golang.org}
  - {name: c, format: go, url: "https://c.example", sumdb: "https://user@sum.example"}
  - {name: d, format: npm, url: "https://d.example", sumdb: "https://sum.golang.org"}
`,
			want: []string{
				"upstreams[1].sumdb: must be an absolute http(s) URL without credentials",
				"upstreams[2].sumdb: must be an absolute http(s) URL without credentials",
				"upstreams[3].sumdb: only an upstream of format go has it",
			},
		},
		{
			name: "cloud credentials",
			file: `upstreams:
  - {name: a, format: npm, url: "https://a.example", auth: {ecr: {}}}
  - {name: b, format: oci, url: "https://123456789012.dkr.ecr.eu-west-1.amazonaws.com", auth: {ecr: {}, username: u, passwordFile: /p}}
  - {name: c, format: oci, url: "https://123456789012.dkr.ecr.eu-west-1.amazonaws.com", auth: {ecr: {}, tokenFile: /t}}
  - {name: d, format: oci, url: "https://123456789012.dkr.ecr.eu-west-1.amazonaws.com", auth: {ecr: {endpoint: "vpce.example"}}}
  - {name: e, format: npm, url: "https://e.example", auth: {gcp: {}}}
  - {name: f, format: oci, url: "https://gcr.io", auth: {gcp: {}, username: _json_key, passwordFile: /k}}
  - {name: g, format: oci, url: "https://gcr.io", auth: {gcp: {}, ecr: {}}}
`,
			want: []string{
				"upstreams[0].auth.ecr: only an upstream of format oci has it",
				"upstreams[1].auth.ecr: is the upstream's credential: not with username, passwordFile, passwordEnv or tokenFile",
				"upstreams[2].auth.ecr: is the upstream's credential",
				"upstreams[3].auth.ecr.endpoint: must be an absolute http(s) URL without credentials",
				"upstreams[4].auth.gcp: only an upstream of format oci has it",
				"upstreams[5].auth.gcp: is the upstream's credential: not with username, passwordFile, passwordEnv or tokenFile",
				"upstreams[6].auth: ecr and gcp are two cloud credentials: set one",
			},
		},
		{
			name: "proxy repos",
			file: registries + `upstreams:
  - {name: npmjs, format: npm, url: "https://registry.npmjs.org/"}
repos:
  - {name: a, format: npm, registry: local, kind: mirror}
  - {name: b, format: npm, registry: local, kind: proxy}
  - {name: c, format: npm, registry: local, kind: proxy, upstream: {deny: ["@acme/*"]}}
  - {name: d, format: npm, registry: local, kind: proxy, upstream: {name: pypi}}
  - {name: e, format: pypi, registry: local, kind: proxy, upstream: {name: npmjs}}
  - {name: f, format: npm, registry: local, upstream: {name: npmjs}}
  - {name: g, format: npm, registry: local, kind: hosted, upstream: {name: npmjs}}
`,
			want: []string{
				`repos[0].kind: "mirror" is not hosted, proxy or group`,
				"repos[1].upstream: a proxy repo must name one of upstreams[].name",
				"repos[2].upstream.name: must be one of upstreams[].name",
				`repos[3].upstream.name: "pypi" is not a configured upstream`,
				`repos[4].upstream.name: "npmjs" serves npm, not pypi`,
				"repos[5].upstream: only a proxy repo has one, not a hosted repo",
				"repos[6].upstream: only a proxy repo has one, not a hosted repo",
			},
		},
		{
			name: "group repos",
			file: registries + `repos:
  - {name: all, format: npm, kind: group, group: {members: [internal, nested, internal, private, npmjs]}}
  - {name: internal, format: npm, registry: local}
  - {name: nested, format: npm, kind: group, group: {members: [all]}}
  - {name: private, format: npm, registry: local, kind: hosted}
  - {name: empty, format: npm, kind: group, group: {members: []}}
  - {name: none, format: npm, kind: group}
  - {name: stored, format: npm, kind: group, registry: local, group: {members: [internal]}}
  - {name: rules, format: npm, kind: group, policy: {maxFileSize: 1}, group: {members: [internal]}}
  - {name: hosted, format: npm, registry: local, group: {members: [internal]}}
  - {name: up, format: npm, kind: group, upstream: {name: npmjs}, group: {members: [internal]}}
  - {name: internal, format: oci, registry: local}
  - {name: team, format: oci, registry: local}
  - {name: images, format: oci, kind: group, group: {members: [internal, team], paths: {internal: ["acme/*"], team: ["*"]}}}
  - {name: jammy, format: apt, registry: local}
  - {name: noble, format: apt, registry: local}
  - {name: all, format: apt, kind: group, group: {members: [jammy, noble]}}
`,
			want: []string{
				`repos[0].group.members[1]: "nested" is a group`,
				`repos[0].group.members[2]: "internal" is already group.members[0]`,
				`repos[0].group.members[3]: "private" is a second hosted member, after group.members[0]`,
				`repos[2].group.members[0]: "all" is a group`,
				"repos[4].group.members: must name 1 to 16 repos of format npm",
				"repos[5].group.members: must name 1 to 16 repos of format npm",
				"repos[6].registry: a group has none",
				"repos[7].policy: a group has none",
				"repos[8].group: only a group repo has one, not a hosted repo",
				"repos[9].upstream: only a proxy repo has one, not a group repo",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, minimal+tt.file), nil)
			if err == nil {
				t.Fatal("Load: no error")
			}
			msg := err.Error()
			for _, w := range tt.want {
				if !strings.Contains(msg, w) {
					t.Errorf("error does not contain %q:\n%s", w, msg)
				}
			}
			if lines := strings.Count(msg, "\n"); lines != len(tt.want) {
				t.Errorf("error has %d problems, want %d:\n%s", lines, len(tt.want), msg)
			}
			if strings.Contains(msg, "secret") {
				t.Errorf("error contains a credential:\n%s", msg)
			}
		})
	}
}
