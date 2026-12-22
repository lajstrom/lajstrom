package ingest_test

// A publish whose claim on its tag another publish takes over, or releases, while it is still on
// its way to its PUT: the PUT goes under the lock of the tag, which resolves the tag again, so
// that the publish is refused (409) before it pushes, and the tag keeps the winner's manifest
// (INV-6, INV-7, INV-9). The interleavings were found with a TLA+ model of the claims.

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/lajstrom/lajstrom/internal/auth"
	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/index"
	"github.com/lajstrom/lajstrom/internal/ingest"
	"github.com/lajstrom/lajstrom/internal/provider"
)

var carol = auth.Principal{Kind: auth.KindUser, Name: "carol"}

// fakeClock is a clock the test moves.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *fakeClock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// gates are what the gated provider asks before a streamed blob's Commit and before a
// manifest's PushReference, and the gated store before WithReferrersLock; nil passes.
type gates struct {
	beforeCommit func(d digest.Digest)
	beforePut    func(d digest.Digest) error
	beforeLock   func()
	afterPut     func(tag string) // a PUT the registry took
}

// hold stops the first caller of fire that comes while it is armed, until release.
type hold struct {
	mu               sync.Mutex
	armed            bool
	reached, release chan struct{}
}

func newHold() *hold {
	return &hold{armed: true, reached: make(chan struct{}), release: make(chan struct{})}
}

func (h *hold) fire() {
	h.mu.Lock()
	armed := h.armed
	h.armed = false
	h.mu.Unlock()
	if armed {
		close(h.reached)
		<-h.release
	}
}

// gatedStore is the index with beforeLock asked before each WithReferrersLock: a raw publish
// takes the tag's before its PUT.
type gatedStore struct {
	index.Store
	g *gates
}

func (s gatedStore) WithReferrersLock(ctx context.Context, name string, subject digest.Digest, fn func(context.Context) error) error {
	if s.g.beforeLock != nil {
		s.g.beforeLock()
	}
	return s.Store.WithReferrersLock(ctx, name, subject, fn)
}

type gatedProvider struct {
	provider.Provider
	g *gates
}

func (p gatedProvider) Repository(ctx context.Context, name string) (provider.Repository, error) {
	rr, err := p.Provider.Repository(ctx, name)
	if err != nil {
		return nil, err
	}
	return gatedRepo{Repository: rr, g: p.g}, nil
}

type gatedRepo struct {
	provider.Repository
	g *gates
}

func (r gatedRepo) PushReference(ctx context.Context, desc ocispec.Descriptor, content io.Reader, ref string) error {
	if r.g.beforePut != nil {
		if err := r.g.beforePut(desc.Digest); err != nil {
			return err
		}
	}
	err := r.Repository.PushReference(ctx, desc, content, ref)
	if err == nil && r.g.afterPut != nil {
		r.g.afterPut(ref)
	}
	return err
}

func (r gatedRepo) OpenBlobWriter(ctx context.Context) (provider.BlobWriter, error) {
	w, err := r.Repository.OpenBlobWriter(ctx)
	if err != nil {
		return nil, err
	}
	return gatedWriter{BlobWriter: w, g: r.g}, nil
}

type gatedWriter struct {
	provider.BlobWriter
	g *gates
}

func (w gatedWriter) Commit(ctx context.Context, d digest.Digest) (ocispec.Descriptor, error) {
	if w.g.beforeCommit != nil {
		w.g.beforeCommit(d)
	}
	return w.BlobWriter.Commit(ctx, d)
}

// gatedEnv is the env of plugin with its pipeline on the gated provider and the clock.
func gatedEnv(t *testing.T, e *env, plugin format.Plugin) (*fakeClock, *gates) {
	t.Helper()
	clk, g := &fakeClock{t: now}, &gates{}
	o := e.options(gatedProvider{Provider: e.prov, g: g})
	o.Index = gatedStore{Store: e.st, g: g}
	o.Now = clk.now
	o.Plugins = func(name string) (format.Plugin, bool) { return plugin, name == "raw" }
	e.pipe = ingest.New(o)
	return clk, g
}

// tagAndRow returns what the registry's tag names and the digest of the index's version of it.
func tagAndRow(t *testing.T, e *env, name, tag string) (registry, indexed digest.Digest) {
	t.Helper()
	rr, err := e.prov.Repository(t.Context(), name)
	must(t, err)
	desc, err := rr.Resolve(t.Context(), tag)
	must(t, err)
	for _, v := range e.rows(t).Versions {
		if v.Tag == tag {
			indexed = v.Digest
		}
	}
	return desc.Digest, indexed
}

// wantOneWinner checks that one manifest was pushed under tag, the winner's, which the registry's
// tag and the index both name, and that the other publish was refused with a 409.
func wantOneWinner(t *testing.T, e *env, name, tag string, refused error, refusedDigest, won digest.Digest) {
	t.Helper()
	registry, indexed := tagAndRow(t, e, name, tag)
	pushes := 0
	for _, p := range e.prov.PushReferences() {
		if p.Tag == tag {
			pushes++
		}
	}
	if registry != won || indexed != won || pushes != 1 {
		t.Errorf("%d manifests pushed under %s; the registry names %s (the refused publish's: %v), the index %s (the 201's: %v)",
			pushes, tag, registry, registry == refusedDigest, indexed, indexed == won)
	}
	if format.StatusOf(refused) != 409 {
		t.Errorf("the publish whose claim was lost: %v (status %d), want a 409", refused, format.StatusOf(refused))
	}
}

type result struct {
	pub *format.Published
	res *ingest.Result
	err error
}

// TestPushClaimTakenOverWhileCommitting: an upload holds the claim on its tag while the registry
// closes its streamed file's session (pushManifest, commitFile: after the claim, before the
// PUT), and the close takes longer than ingest.claimTTL (a large file on a registry that re-reads
// it on commit). Another upload of other bytes of the version takes the stale claim over, pushes
// and confirms: 201. The first then finds that manifest under the tag and is refused, 409,
// without a PUT.
func TestPushClaimTakenOverWhileCommitting(t *testing.T) {
	ctx := context.Background()
	e, sp := newStreamEnv(t)
	clk, g := gatedEnv(t, e, sp)
	first, second := "the first build of notes", "another build of notes"
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	g.beforeCommit = func(d digest.Digest) {
		if d == digest.FromString(first) {
			once.Do(func() { close(reached); <-release })
		}
	}
	done := make(chan result, 1)
	go func() {
		pub, err := e.pipe.UploadStream(ctx, e.repo, streamUpload("1.0.0", first), alice)
		done <- result{pub: pub, err: err}
	}()
	<-reached
	clk.add(11 * time.Minute)
	won, err := e.pipe.UploadStream(ctx, e.repo, streamUpload("1.0.0", second), bob)
	if err != nil {
		close(release)
		t.Fatalf("the second upload, after the first's claim went stale: %v", err)
	}
	close(release)
	a := <-done
	if a.err == nil {
		t.Fatalf("the first upload succeeded too: %+v", a.pub)
	}
	wantOneWinner(t, e, "raw/scratch/docs/notes.txt", "1.0.0", a.err, firstDigest(t, e, won.Digest), won.Digest)
}

// firstDigest returns the digest of the manifest under 1.0.0 that is not won, from the pushes.
func firstDigest(t *testing.T, e *env, won digest.Digest) digest.Digest {
	t.Helper()
	for _, p := range e.prov.PushReferences() {
		if p.Digest != won {
			return p.Digest
		}
	}
	return ""
}

// TestPushSharedClaimReleased: two publishes of the same manifest share one claim; one is on
// its way to its PUT when the other fails at its own PUT and releases the claim, which is the
// first's too (release, by the claim's id). A publish of other bytes then finds the tag free in
// the index and in the registry, pushes and confirms: 201. The first then finds that manifest
// under the tag and is refused, 409, without a PUT. No clock moves.
func TestPushSharedClaimReleased(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	_, g := gatedEnv(t, e, e.plugin)
	builtA, rawA, pkgPath := e.prepare(t, upload("tool", "1.0.0", file{"tool", "build one"}))
	builtC, rawC, _ := e.prepare(t, upload("tool", "1.0.0", file{"tool", "build two"}))
	dA, dC := digest.FromBytes(rawA), digest.FromBytes(rawC)
	h := newHold()
	var mu sync.Mutex
	failNext := false
	g.beforeLock = h.fire
	g.beforePut = func(d digest.Digest) error {
		h.fire()
		mu.Lock()
		defer mu.Unlock()
		if d == dA && failNext {
			failNext = false
			return fmt.Errorf("generic: push manifest: %w", provider.ErrUnavailable)
		}
		return nil
	}
	done := make(chan result, 1)
	go func() {
		res, err := e.pipe.Ingest(ctx, e.repo, pkgPath, builtA.Tag, builtA.Manifest, rawA, alice)
		done <- result{res: res, err: err}
	}()
	<-h.reached
	mu.Lock()
	failNext = true
	mu.Unlock()
	if _, err := e.pipe.Ingest(ctx, e.repo, pkgPath, builtA.Tag, builtA.Manifest, rawA, bob); err == nil {
		close(h.release)
		t.Fatal("the second push of the same manifest did not fail")
	}
	res, err := e.pipe.Ingest(ctx, e.repo, pkgPath, builtC.Tag, builtC.Manifest, rawC, carol)
	if err != nil {
		close(h.release)
		t.Fatalf("the push of other bytes: %v", err)
	}
	close(h.release)
	a := <-done
	if a.err == nil {
		t.Fatalf("the first push succeeded too: %+v", a.res)
	}
	if res.Digest != dC {
		t.Fatalf("the push of other bytes: digest %s, want %s", res.Digest, dC)
	}
	wantOneWinner(t, e, "raw/scratch/"+pkgPath, builtA.Tag, a.err, dA, dC)
}

// TestPushSharedStaleClaim: a publish that died after its claim left it; the same manifest
// again shares it as it is, claimed_at 9m59s ago (a shared claim keeps its claimed_at),
// and is on its way to its PUT when the claim goes stale; a publish of other bytes takes it
// over, pushes and confirms: 201. The publish that shared the claim then finds that manifest
// under the tag and is refused, 409, without a PUT.
func TestPushSharedStaleClaim(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	clk, g := gatedEnv(t, e, e.plugin)
	builtA, rawA, pkgPath := e.prepare(t, upload("tool", "1.0.0", file{"tool", "build one"}))
	builtC, rawC, _ := e.prepare(t, upload("tool", "1.0.0", file{"tool", "build two"}))
	dA, dC := digest.FromBytes(rawA), digest.FromBytes(rawC)
	dead := index.TagClaim{RepoID: e.repo.ID, Package: pkgPath, Tag: builtA.Tag, Digest: dA, Principal: "user:alice",
		ClaimedAt: now.Add(-10*time.Minute + time.Second)}
	must(t, e.st.ClaimTag(ctx, &dead, now.Add(-time.Hour)))
	h := newHold()
	g.beforeLock = h.fire
	g.beforePut = func(digest.Digest) error { h.fire(); return nil }
	done := make(chan result, 1)
	go func() {
		res, err := e.pipe.Ingest(ctx, e.repo, pkgPath, builtA.Tag, builtA.Manifest, rawA, bob)
		done <- result{res: res, err: err}
	}()
	<-h.reached
	clk.add(2 * time.Second)
	res, err := e.pipe.Ingest(ctx, e.repo, pkgPath, builtC.Tag, builtC.Manifest, rawC, carol)
	if err != nil {
		close(h.release)
		t.Fatalf("the push of other bytes, 1 s after the shared claim went stale: %v", err)
	}
	close(h.release)
	a := <-done
	if a.err == nil {
		t.Fatalf("the push that shared the claim succeeded too: %+v", a.res)
	}
	if res.Digest != dC {
		t.Fatalf("the push of other bytes: digest %s, want %s", res.Digest, dC)
	}
	wantOneWinner(t, e, "raw/scratch/"+pkgPath, builtA.Tag, a.err, dA, dC)
}
