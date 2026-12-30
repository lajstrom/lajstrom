package gomod

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/opencontainers/go-digest"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
)

// The proxy hooks of go (ADR 0013, ADR 0041, docs/spec/http-routing.md, go, Proxy): the upstream
// is a GOPROXY itself, whose documents a proxy repo keeps in proxy_meta, each under its kind, and
// whose zips it fetches on their first request. The document that lists a zip is the .mod of its
// version: a GOPROXY gives no checksum of a zip, so the file is taken unchecked, and Build holds
// the go.mod in it against that .mod.
var (
	_ format.Proxier          = Plugin{}
	_ format.Trimmer          = Plugin{}
	_ format.Dater            = Plugin{}
	_ format.Unchanging       = Plugin{}
	_ format.Grouper          = Plugin{}
	_ format.HostedDocumenter = Plugin{}
)

// paramUpstreamMod is, of a zip that a proxy fetches, the sha256 of the .mod the upstream serves
// of the version, in hexadecimal.
const paramUpstreamMod = "upstream-mod"

// Key returns the module path as it is spelt, which the patterns of the allow and deny lists see
// ignoring case. A name that is no module path wraps format.ErrInvalid.
func (Plugin) Key(name string) (string, error) {
	if err := CheckPath(name); err != nil {
		return "", err
	}
	return name, nil
}

// MetadataRequest is the GET of the document kind of the module name below the upstream's URL.
func (Plugin) MetadataRequest(name, kind string) (format.UpstreamRequest, error) {
	p := documentPath(name, kind)
	if p == "" {
		return format.UpstreamRequest{}, fmt.Errorf("%w: go has no document %s of %q", format.ErrInvalid, kind, name)
	}
	return format.UpstreamRequest{Path: escapeURL(p)}, nil
}

// escapeURL returns the path p as the go command writes it in a URL: the revision of a .info may
// have a % or a #.
func escapeURL(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// ParseMetadata reads an upstream's document of kind of the module name: a list, which is kept as
// the versions one per line, lowest first; a .info or @latest, kept as sent, whose version is one
// of the module, and the one asked for where that is canonical; or a .mod, kept as sent, a go.mod
// of at most maxGoMod bytes, which lists the zip of its version. The entries of a list and of
// @latest are their versions, without files. A body that is none of these wraps
// format.ErrInvalid.
func (Plugin) ParseMetadata(name, kind string, body []byte) (*format.UpstreamIndex, error) {
	out := &format.UpstreamIndex{Keep: body, ContentType: contentType(kind)}
	what, version, _ := strings.Cut(kind, ":")
	switch {
	case kind == kindList:
		versions, err := parseList(name, body)
		if err != nil {
			return nil, err
		}
		out.Keep = lines(versions)
		for _, v := range versions {
			out.Entries = append(out.Entries, format.UpstreamEntry{Version: v})
		}
		return out, nil
	case kind == kindLatest:
		in, err := parseInfo(name, "", body)
		out.Entries = []format.UpstreamEntry{{Version: in.Version}}
		return out, err
	case what+":" == kindInfo:
		_, err := parseInfo(name, version, body)
		return out, err
	case what+":" == kindMod:
		e, err := modEntry(module.Version{Path: name, Version: version}, body)
		out.Entries = []format.UpstreamEntry{e}
		return out, err
	}
	return nil, fmt.Errorf("%w: go has no document of kind %q", format.ErrInvalid, kind)
}

// parseList returns the versions of a list document of the module path, lowest first and each
// once. Each line begins with one, and a line that does not is passed over, as the go command
// does; a document with no version in any of its lines is no list. A pseudo-version stays: a
// GOPROXY without @latest names the newest commit so.
func parseList(path string, body []byte) ([]string, error) {
	var versions []string
	other := ""
	for line := range strings.Lines(string(body)) {
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case CheckVersion(path, f[0]) == nil:
			versions = append(versions, f[0])
		case !semver.IsValid(f[0]):
			other = cmp.Or(other, f[0])
		}
	}
	if len(versions) == 0 && other != "" {
		return nil, fmt.Errorf("%w: the list of %s begins with %.40q, which is no version", format.ErrInvalid, path, other)
	}
	semver.Sort(versions)
	return slices.Compact(versions), nil
}

// parseInfo reads a .info of the module path, asked for as the revision rev, "" for @latest.
func parseInfo(path, rev string, body []byte) (info, error) {
	var in info
	if err := json.Unmarshal(body, &in); err != nil {
		return info{}, fmt.Errorf("%w: a .info of %s: %w", format.ErrInvalid, path, err)
	}
	if err := CheckVersion(path, in.Version); err != nil {
		return info{}, err
	}
	if rev != in.Version && CheckVersion(path, rev) == nil {
		return info{}, fmt.Errorf("%w: the .info of %s@%s is of %s", format.ErrInvalid, path, rev, in.Version)
	}
	return in, nil
}

// modEntry reads the .mod of m, and returns the entry of its zip.
func modEntry(m module.Version, body []byte) (format.UpstreamEntry, error) {
	if err := CheckVersion(m.Path, m.Version); err != nil {
		return format.UpstreamEntry{}, err
	}
	if len(body) > maxGoMod {
		return format.UpstreamEntry{}, fmt.Errorf("%w: the go.mod of %s is %d bytes, at most %d", format.ErrInvalid, m, len(body), maxGoMod)
	}
	if err := checkGoMod(body); err != nil {
		return format.UpstreamEntry{}, fmt.Errorf("the .mod of %s: %w", m, err)
	}
	return format.UpstreamEntry{Version: m.Version,
		Params: map[string]string{ParamName: m.Path, ParamVersion: m.Version, paramUpstreamMod: digest.FromBytes(body).Encoded()},
		Files:  []format.UpstreamFile{{Name: zipName(m.Version), URL: escapeURL(documentPath(m.Path, kindZip+m.Version)), Unchecked: true}},
	}, nil
}

// checkUpstreamMod refuses a zip that a proxy fetched whose go.mod is not the .mod that the
// upstream serves of the version, want its sha256: the go command would build with the one and
// have resolved with the other.
func checkUpstreamMod(m module.Version, goMod []byte, want string) error {
	if got := digest.FromBytes(goMod).Encoded(); want != "" && got != want {
		return fmt.Errorf("%w: the go.mod in the zip of %s is not the .mod of the upstream (sha256 %s, want %s)", format.ErrInvalid, m, got, want)
	}
	return nil
}

// FileRequest maps the path of a zip to its version, which the document of its .mod lists. Any
// other path wraps index.ErrNotFound.
func (Plugin) FileRequest(path string) (format.ArtifactRef, error) {
	q, err := parsePath(path)
	if err != nil {
		return format.ArtifactRef{}, err
	}
	version, ok := q.zipVersion()
	if !ok {
		return format.ArtifactRef{}, fmt.Errorf("%w: %s is no module zip", index.ErrNotFound, path)
	}
	return format.ArtifactRef{Name: q.module, Version: version, File: zipName(version), Kind: kindMod + version}, nil
}

// RenderProxy returns the document of kind of the module name for a proxy repo: kept, the
// upstream's; without it, what the repo holds, as a hosted repo answers it. The documents of a
// GOPROXY have no links, so base is not used.
func (Plugin) RenderProxy(ctx context.Context, repo index.Repo, name, kind string, kept []byte, st index.Reader, _ string) (format.Document, error) {
	if kept != nil {
		return document(name, kind, kept), nil
	}
	if _, version, ok := strings.Cut(kind, ":"); ok {
		_, v, err := versionOf(ctx, st, repo, name, version)
		if err != nil {
			return format.Document{}, err
		}
		return versionDocument(name, kind, *v)
	}
	docs, err := Plugin{}.RenderIndex(ctx, repo, format.IndexScope(name), st)
	if err != nil {
		return format.Document{}, err
	}
	for _, d := range docs {
		if d.Kind == kind {
			return d, nil
		}
	}
	return format.Document{}, fmt.Errorf("%w: go has no document of kind %q", format.ErrInvalid, kind)
}

// Trim implements format.Trimmer: a list without the versions for which drop is true. An @latest
// of such a version wraps format.ErrForbidden: the document is that version alone, and a 404 would
// send the go command to the next GOPROXY for it. A .info and a .mod stay as they are: the go
// command reads them before the zip, whose refusal has the reason.
func (Plugin) Trim(name, kind string, kept []byte, drop func(version, variant string) bool) ([]byte, error) {
	switch kind {
	case kindList:
		return lines(slices.DeleteFunc(strings.Fields(string(kept)), func(v string) bool { return drop(v, "") })), nil
	case kindLatest:
		in, err := parseInfo(name, "", kept)
		if err != nil {
			return nil, err
		}
		if drop(in.Version, "") {
			return nil, fmt.Errorf("%w: %s@%s is refused", format.ErrForbidden, name, in.Version)
		}
	}
	return kept, nil
}

// DateKind implements format.Dater: the .mod of the version. proxy.golang.org says in its
// Last-Modified when it first had the version. The Time of the .info is that of the commit, which
// the author of a module sets.
func (Plugin) DateKind(version, _ string) string { return kindMod + version }

// Unchanged implements format.Unchanging: the .info and the .mod of a version. A version of a
// GOPROXY does not change; a branch that a .info was asked for does.
func (Plugin) Unchanged(kind string) bool {
	what, version, _ := strings.Cut(kind, ":")
	return (what+":" == kindInfo || what+":" == kindMod) && version != "" && module.CanonicalVersion(version) == version
}
