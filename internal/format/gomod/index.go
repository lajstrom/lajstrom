package gomod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
)

// The index_cache kinds of the documents of a module, whose scope is its path: the list of its
// versions, @latest, and the .info and the .mod of each version, the kind being the prefix and
// the version.
const (
	kindList   = "list"
	kindLatest = "latest"
	kindInfo   = "info:"
	kindMod    = "mod:"
	// kindZip is what a request for a zip asks for, which is no document.
	kindZip = "zip:"
)

// The Content-Types of the documents, those of proxy.golang.org.
const (
	contentTypeText = "text/plain; charset=UTF-8"
	contentTypeJSON = "application/json"
	contentTypeZip  = "application/zip"
)

// contentType is the Content-Type of a document of kind.
func contentType(kind string) string {
	if kind == kindLatest || strings.HasPrefix(kind, kindInfo) {
		return contentTypeJSON
	}
	return contentTypeText
}

// info is a .info and @latest: the version, and its time.
type info struct {
	Version string
	Time    time.Time
}

// RenderIndex renders the list and the @latest of the module path scope from the versions the repo
// holds (docs/spec/http-routing.md §3, go). A scope that names no module of the repo is
// index.ErrNotFound and renders nothing, so that requests for modules that do not exist add no
// index_cache rows. The .info and the .mod of a version are not cached: each is one row of the
// index (versionDocument), and a module may have a version for every commit.
func (Plugin) RenderIndex(ctx context.Context, repo index.Repo, scope format.IndexScope, st index.Reader) ([]format.Document, error) {
	path := string(scope)
	versions, err := held(ctx, repo, path, st)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(versions))
	for i, v := range versions {
		names[i] = v.Version
	}
	last, err := versionDocument(path, kindLatest, versions[slices.Index(names, latest(names))])
	if err != nil {
		return nil, err
	}
	return []format.Document{document(path, kindList, listOf(names)), last}, nil
}

// held returns the versions of the module path that the repo holds, at least one, else
// index.ErrNotFound.
func held(ctx context.Context, repo index.Repo, path string, st index.Reader) ([]index.Version, error) {
	notFound := fmt.Errorf("%w: go/%s has no module %s", index.ErrNotFound, repo.Name, path)
	pkgPath, err := Plugin{}.EscapeName(path)
	if err != nil {
		return nil, notFound
	}
	pkg, err := index.PackageAt(ctx, st, repo.ID, pkgPath)
	if errors.Is(err, index.ErrNotFound) {
		return nil, notFound
	}
	if err != nil {
		return nil, fmt.Errorf("go: the module %s: %w", path, err)
	}
	versions, err := st.ListVersions(ctx, pkg.ID)
	if err != nil {
		return nil, fmt.Errorf("go: the versions of %s: %w", path, err)
	}
	if len(versions) == 0 {
		return nil, notFound
	}
	return versions, nil
}

// versionDocument renders the document kind, a .info, a .mod or @latest, from the version v of the
// module path. The time of a .info is that of the publish: the zip says nothing of a commit.
func versionDocument(path, kind string, v index.Version) (format.Document, error) {
	if strings.HasPrefix(kind, kindMod) {
		var md metadata
		if err := json.Unmarshal(v.Metadata, &md); err != nil {
			return format.Document{}, fmt.Errorf("go: the metadata of %s@%s in the index: %w", path, v.Version, err)
		}
		return document(path, kind, []byte(md.GoMod)), nil
	}
	b, err := json.Marshal(info{Version: v.Version, Time: v.CreatedAt.UTC()})
	if err != nil {
		return format.Document{}, fmt.Errorf("go: the .info of %s@%s: %w", path, v.Version, err)
	}
	return document(path, kind, b), nil
}

// document is the document kind of the module path with its content.
func document(path, kind string, content []byte) format.Document {
	return format.Document{Kind: kind, Path: documentPath(path, kind), ContentType: contentType(kind), Content: content}
}

// documentPath is the path of a document or a zip below the repo, as the go command asks for it: the
// module path and the version with each capital escaped. "" for one that cannot be escaped, which
// no route names.
func documentPath(path, kind string) string {
	p, err := module.EscapePath(path)
	if err != nil {
		return ""
	}
	prefix, version, ok := strings.Cut(kind, ":")
	switch {
	case kind == kindLatest:
		return p + "/@latest"
	case !ok:
		return p + "/@v/list"
	}
	v, err := module.EscapeVersion(version)
	if err != nil {
		return ""
	}
	return p + "/@v/" + v + "." + prefix
}

// listOf is the list document of a hosted repo: the versions one per line, lowest first, each once
// and without the pseudo-versions, which the protocol leaves out.
func listOf(versions []string) []byte {
	names := slices.DeleteFunc(slices.Clone(versions), module.IsPseudoVersion)
	semver.Sort(names)
	return lines(slices.Compact(names))
}

// lines returns the versions one per line, never nil.
func lines(versions []string) []byte {
	var b strings.Builder
	for _, v := range versions {
		b.WriteString(v)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}
