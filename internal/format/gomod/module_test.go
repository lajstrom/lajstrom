package gomod

import (
	"errors"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
)

func TestEscapeName(t *testing.T) {
	for name, want := range map[string]string{
		"github.com/acme/lib":             "github.com/acme/lib",
		"github.com/Azure/go-autorest":    "github.com/azure_u1/go-autorest",
		"github.com/BurntSushi/toml":      "github.com/burntsushi_u21/toml",
		"github.com/burntsushi/toml":      "github.com/burntsushi/toml",
		"gopkg.in/yaml.v3":                "gopkg.in/yaml.v3",
		"example.com/lib/v2":              "example.com/lib/v2",
		"example.com/a~b":                 "example.com/a_7eb",
		"example.com/A~B":                 "example.com/a_7eb_u5",
		"example.com/" + "ABCDEFGH" + "x": "example.com/abcdefghx_uff",
	} {
		if got, err := (Plugin{}).EscapeName(name); err != nil || got != want {
			t.Errorf("EscapeName(%s) = %q, %v, want %q", name, got, err, want)
		}
	}
	for _, name := range []string{"", "lib", "example/lib", "Example.com/lib", "example.com/", "example.com//lib", "/example.com/lib",
		"example.com/../lib", "example.com/lib/v1", "example.com/li b", "example.com/lib@v1.0.0", "example.com/библиотека"} {
		if got, err := (Plugin{}).EscapeName(name); !errors.Is(err, format.ErrInvalid) {
			t.Errorf("EscapeName(%q) = %q, %v, want ErrInvalid", name, got, err)
		}
	}
}

// TestEscapeElementInjective: two elements of a module path have two components, each a path
// component that a registry takes, whatever their case and whatever they look like.
func TestEscapeElementInjective(t *testing.T) {
	const alphabet = "aAbBuU_~-.0159"
	component := regexp.MustCompile(`^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*$`) // the OCI distribution grammar
	r := rand.New(rand.NewPCG(1, 2))                                       //nolint:gosec // a fixed sequence for a test
	seen := map[string]string{}
	for range 200_000 {
		b := make([]byte, 1+r.IntN(6))
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		e := string(b)
		if CheckPath("example.com/"+e) != nil {
			continue
		}
		c := escapeElement(e)
		if was, ok := seen[c]; ok && was != e {
			t.Fatalf("%q and %q are both %q", was, e, c)
		}
		seen[c] = e
		if !component.MatchString(c) {
			t.Fatalf("escapeElement(%q) = %q is no path component", e, c)
		}
	}
	if len(seen) < 10_000 {
		t.Errorf("%d elements tried, too few", len(seen))
	}
}

func TestCheckVersion(t *testing.T) {
	for _, m := range [][2]string{
		{"example.com/lib", "v1.0.0"}, {"example.com/lib", "v0.0.0-20260102030405-abcdef123456"}, {"example.com/lib", "v2.0.0+incompatible"},
		{"example.com/lib/v2", "v2.0.0-rc.1"}, {"gopkg.in/yaml.v3", "v3.0.1"},
	} {
		if err := CheckVersion(m[0], m[1]); err != nil {
			t.Errorf("CheckVersion(%s, %s) = %v", m[0], m[1], err)
		}
	}
	for _, m := range [][2]string{
		{"example.com/lib", "1.0.0"}, {"example.com/lib", "v1.0"}, {"example.com/lib", "v1.0.0+build"}, {"example.com/lib", "v2.0.0"},
		{"example.com/lib/v2", "v1.0.0"}, {"example.com/lib", "master"}, {"example.com/lib", ""},
	} {
		if err := CheckVersion(m[0], m[1]); !errors.Is(err, format.ErrInvalid) {
			t.Errorf("CheckVersion(%s, %s) = %v, want ErrInvalid", m[0], m[1], err)
		}
	}
}

func TestLatest(t *testing.T) {
	const pseudo, pseudo2 = "v0.0.0-20260102030405-abcdef123456", "v1.10.1-0.20260102030405-abcdef123456"
	for _, c := range []struct {
		versions []string
		want     string
	}{
		{nil, ""},
		{[]string{"v1.9.0", "v1.10.0", "v1.2.0"}, "v1.10.0"},
		{[]string{"v1.9.0", "v2.0.0-rc.1", pseudo2}, "v1.9.0"},
		{[]string{"v1.0.0-rc.2", "v1.0.0-rc.10", pseudo2}, "v1.0.0-rc.10"},
		{[]string{pseudo, pseudo2}, pseudo2},
		{[]string{"v1.9.0", "v2.0.0+incompatible"}, "v2.0.0+incompatible"},
	} {
		if got := latest(c.versions); got != c.want {
			t.Errorf("latest(%v) = %q, want %q", c.versions, got, c.want)
		}
		slices.Reverse(c.versions)
		if got := latest(c.versions); got != c.want {
			t.Errorf("latest(%v) = %q, want %q", c.versions, got, c.want)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	if n, err := (Plugin{}).CompareVersions("v1.9.0", "v1.10.0"); err != nil || n >= 0 {
		t.Errorf("v1.9.0 and v1.10.0: %d, %v", n, err)
	}
	if n, err := (Plugin{}).CompareVersions("v1.10.0", "v1.10.0-rc.1"); err != nil || n <= 0 {
		t.Errorf("v1.10.0 and v1.10.0-rc.1: %d, %v", n, err)
	}
	if _, err := (Plugin{}).CompareVersions("1.9.0", "v1.10.0"); !errors.Is(err, format.ErrInvalid) {
		t.Errorf("1.9.0: %v, want ErrInvalid", err)
	}
}

func TestDownloadPrefix(t *testing.T) {
	repo := index.Repo{Format: Name, Name: "team"}
	got, ok := Plugin{}.DownloadPrefix(repo, "github.com/Azure/x", "v1.0.0-RC1")
	if want := "/go/team/github.com/!azure/x/@v/v1.0.0-!r!c1.zip"; !ok || got != want {
		t.Errorf("DownloadPrefix = %q, %v, want %q", got, ok, want)
	}
	if got, ok := (Plugin{}).DownloadPrefix(repo, "github.com/Azure/x", "1"); ok {
		t.Errorf("DownloadPrefix of no version = %q", got)
	}
}

func TestParsePath(t *testing.T) {
	for path, want := range map[string]request{
		"example.com/lib/@v/list":                    {"example.com/lib", "list"},
		"example.com/lib/@latest":                    {"example.com/lib", "latest"},
		"github.com/!azure/x/@v/v1.0.0.info":         {"github.com/Azure/x", "info:v1.0.0"},
		"github.com/!azure/x/@v/v1.0.0-!r!c1.mod":    {"github.com/Azure/x", "mod:v1.0.0-RC1"},
		"example.com/lib/@v/v2.0.0+incompatible.zip": {"example.com/lib", "zip:v2.0.0+incompatible"},
		"example.com/lib/@v/main.info":               {"example.com/lib", "info:main"},
	} {
		if got, err := parsePath(path); err != nil || got != want {
			t.Errorf("parsePath(%s) = %+v, %v, want %+v", path, got, err, want)
		}
		if p := documentPath(want.module, want.kind); p != path {
			t.Errorf("documentPath(%+v) = %q, want %q", want, p, path)
		}
	}
	for _, path := range []string{"", "example.com/lib", "example.com/lib/@v/", "example.com/lib/@v/v1.0.0", "example.com/lib/@v/v1.0.0.zip/x",
		"example.com/lib/@v/v1.0.0.sum", "example.com/lib/@v/main.zip", "example.com/lib/@v/v2.0.0.mod", "github.com/Azure/x/@v/list",
		"example.com/../lib/@v/list", "lib/@v/list", "example.com/lib/@latest/x", "example.com/lib/@v/a!!b.info",
		"example.com/lib/@v/" + strings.Repeat("!", 3) + ".info"} {
		if got, err := parsePath(path); !errors.Is(err, index.ErrNotFound) {
			t.Errorf("parsePath(%q) = %+v, %v, want ErrNotFound", path, got, err)
		}
	}
}
