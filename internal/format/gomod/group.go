package gomod

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/opencontainers/go-digest"
	"golang.org/x/mod/semver"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
)

// MergeGroup merges the documents of kind of the module name of the members of a group that take
// part, in member order (docs/spec/http-routing.md, go, Group): a list is the versions of all,
// lowest first; @latest the one of the version that the go command takes among them; a .info or a
// .mod the first member's, whose zip the group serves too.
func (Plugin) MergeGroup(_ context.Context, _ index.Repo, name, kind string, docs []format.MemberDocument, _ string) (format.Document, error) {
	switch kind {
	case kindList:
		var versions []string
		for _, d := range docs {
			versions = append(versions, strings.Fields(string(d.Content))...)
		}
		semver.Sort(versions)
		return document(name, kind, lines(slices.Compact(versions))), nil
	case kindLatest:
		versions := make([]string, len(docs))
		for i, d := range docs {
			in, err := parseInfo(name, "", d.Content)
			if err != nil {
				return format.Document{}, fmt.Errorf("go: the @latest of %s in %s/%s: %w", name, d.Repo.Format, d.Repo.Name, err)
			}
			versions[i] = in.Version
		}
		return document(name, kind, docs[slices.Index(versions, latest(versions))].Content), nil
	}
	return document(name, kind, docs[0].Content), nil
}

// HostedDocument implements format.HostedDocumenter: the .info and the .mod of a version of a
// hosted repo, which come from the version's row and not from index_cache. They are answered of a
// version that the policy refuses too: the go command reads them first, and the reason comes with
// the zip's 403.
func (Plugin) HostedDocument(ctx context.Context, repo index.Repo, name, kind string, st index.Reader) (*index.Cache, bool, error) {
	_, version, ok := strings.Cut(kind, ":")
	if !ok {
		return nil, false, nil
	}
	_, v, err := versionOf(ctx, st, repo, name, version)
	if err != nil {
		return nil, true, err
	}
	d, err := versionDocument(name, kind, *v)
	if err != nil {
		return nil, true, err
	}
	return &index.Cache{Content: d.Content, SHA256: digest.FromBytes(d.Content).Encoded(), RenderedAt: v.CreatedAt}, true, nil
}

// versionOf returns the version of the module mod that the repo holds; index.ErrNotFound when it
// does not hold it.
func versionOf(ctx context.Context, st index.Reader, repo index.Repo, mod, version string) (*index.Package, *index.Version, error) {
	notFound := fmt.Errorf("%w: go/%s has no %s@%s", index.ErrNotFound, repo.Name, mod, version)
	pkg, err := index.PackageAt(ctx, st, repo.ID, packagePath(mod))
	if errors.Is(err, index.ErrNotFound) {
		return nil, nil, notFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("go: the module %s: %w", mod, err)
	}
	v, err := st.GetVersion(ctx, pkg.ID, version, "")
	if errors.Is(err, index.ErrNotFound) {
		return nil, nil, notFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("go: %s@%s: %w", mod, version, err)
	}
	return pkg, v, nil
}
