package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/policy"
)

// The clock of a quarantine where the upstream dates a version in a header (format.Dater,
// docs/spec/policy.md §4): the document that lists the versions has no times, and the
// Last-Modified of a document of each version is when the upstream first had it.

const (
	// dateRequests is how many versions of one document a replica asks the upstream for at once.
	dateRequests = 16
	// dateDrain is what is read of the body of an answer whose header alone counts, so that the
	// connection serves the next request.
	dateDrain = 64 << 10
)

// undated is a version that a document lists without a publish time.
type undated struct{ version, variant string }

// date writes the policy_seen row of each version that the document of kind of name lists and the
// clock of whose quarantine nothing says yet: when the upstream first had it, or now where the
// upstream does not say. It does so before the document is rendered, whose transaction asks no
// upstream. A document that is rendered already, a repo without a quarantine, an offline one, and
// a format whose plugin is no Dater need nothing. An upstream that fails is the error: a version
// first seen now would be under quarantine for the whole of its duration.
func (c *Core) date(ctx context.Context, p *proxied, name, key, kind string) error {
	d, ok := p.hooks.(format.Dater)
	if !ok || p.up == nil || c.o.Policy == nil || policy.Quarantine(p.repo) <= 0 {
		return nil
	}
	if done, err := c.rendered(ctx, p, key, kind); done || err != nil {
		return err
	}
	fl, _ := c.flights.join(fmt.Sprintf("date:%d:%s:%s", p.repo.ID, kind, key), func() (bool, error) {
		fctx, cancel := c.detach(ctx)
		defer cancel()
		// Read here and not before: a flight that ended meanwhile has dated them.
		todo, err := c.undated(fctx, p, d, name, key, kind)
		if err != nil {
			return false, err
		}
		return false, c.dateAll(fctx, p, d, name, key, todo)
	})
	select {
	case <-fl.done:
		return fl.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// undated returns the versions of the kept document of kind of name that have neither a publish
// time nor a policy_seen row and that the repo does not hold, whose created_at is their clock. The
// document that dates a version dates itself (dateOf).
func (c *Core) undated(ctx context.Context, p *proxied, d format.Dater, name, key, kind string) ([]undated, error) {
	row, err := metaRow(ctx, c.o.Index, p.repo.ID, key, kind)
	if err != nil || row == nil || row.State != index.ProxyMetaPresent {
		return nil, err
	}
	parsed, err := p.hooks.ParseMetadata(name, kind, row.Content)
	if err != nil {
		return nil, nil //nolint:nilerr // the render of the document reports it
	}
	held, err := heldVersions(ctx, c.o.Index, p, name)
	if err != nil {
		return nil, err
	}
	var todo []undated
	for _, e := range parsed.Entries {
		if _, ok := held[[2]string{e.Version, e.Variant}]; ok || !e.Published.IsZero() || d.DateKind(e.Version, e.Variant) == kind {
			continue
		}
		_, err := c.o.Index.GetPolicySeen(ctx, p.repo.ID, key, e.Version, e.Variant)
		switch {
		case errors.Is(err, index.ErrNotFound):
			todo = append(todo, undated{version: e.Version, variant: e.Variant})
		case err != nil:
			return nil, err
		}
	}
	return todo, nil
}

// rendered reports whether index_cache has the document, which it serves as it is.
func (c *Core) rendered(ctx context.Context, p *proxied, key, kind string) (bool, error) {
	cached, err := c.o.Index.GetIndexCache(ctx, p.repo.ID, key, kind)
	if errors.Is(err, index.ErrNotFound) {
		return false, nil
	}
	return err == nil && !cached.Expired(c.o.Now()), err
}

// dateAll dates the versions todo of name, dateRequests at a time, and ends at the first failure.
func (c *Core) dateAll(ctx context.Context, p *proxied, d format.Dater, name, key string, todo []undated) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	next := make(chan undated)
	var wg sync.WaitGroup
	for range min(dateRequests, len(todo)) {
		wg.Go(func() {
			for v := range next {
				if err := c.dateOne(ctx, p, d, name, key, v); err != nil {
					cancel(err)
				}
			}
		})
	}
	for _, v := range todo {
		if ctx.Err() != nil {
			break
		}
		next <- v
	}
	close(next)
	wg.Wait()
	return context.Cause(ctx)
}

// dateOne writes the policy_seen row of the version v of name.
func (c *Core) dateOne(ctx context.Context, p *proxied, d format.Dater, name, key string, v undated) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	at, err := c.askDate(ctx, p, name, key, d.DateKind(v.version, v.variant))
	if err != nil {
		return err
	}
	c.seen(ctx, c.o.Index, p, key, v.version, v.variant, at)
	return nil
}

// askDate returns the Last-Modified of the document of kind of name, from its row when it is kept,
// else from the upstream, whose answer is not kept: a list may have thousands of versions. Zero
// when the upstream does not say, or does not have the document.
func (c *Core) askDate(ctx context.Context, p *proxied, name, key, kind string) (time.Time, error) {
	row, err := metaRow(ctx, c.o.Index, p.repo.ID, key, kind)
	if err != nil {
		return time.Time{}, err
	}
	if row != nil && row.State == index.ProxyMetaPresent {
		return c.lastModified(row.LastModified), nil
	}
	req, err := p.hooks.MetadataRequest(name, kind)
	if err != nil {
		return time.Time{}, err
	}
	target, err := p.up.Resolve(req.Path)
	if err != nil {
		return time.Time{}, err
	}
	resp, err := p.up.Get(ctx, "document", target, req.Accept, "", "")
	if errors.Is(err, errMissing) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	if resp.Body != nil {
		_, _ = io.CopyN(io.Discard, resp.Body, dateDrain)
		_ = resp.Body.Close()
	}
	return c.lastModified(resp.Header.Get("Last-Modified")), nil
}

// dateOf returns the publish time that the row of the document of kind says of the version it
// dates (format.Dater); zero when it dates none, or does not say.
func (c *Core) dateOf(p *proxied, row *index.ProxyMeta, version, variant string) time.Time {
	d, ok := p.hooks.(format.Dater)
	if !ok || row == nil || row.State != index.ProxyMetaPresent || d.DateKind(version, variant) != row.Kind {
		return time.Time{}
	}
	return c.lastModified(row.LastModified)
}

// lastModified reads a Last-Modified header: zero for none, for one that does not parse, and for
// one in the future.
func (c *Core) lastModified(v string) time.Time {
	at, err := http.ParseTime(v)
	if err != nil || at.After(c.o.Now()) {
		return time.Time{}
	}
	return at.UTC()
}
