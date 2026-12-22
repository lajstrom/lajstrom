//go:build integration

package ingest_test

// The publishes of claimlock_test.go against a real registry (LAJSTROM_TEST_REGISTRY, the dev
// stack's distribution or Zot), through the generic provider: the late publish is refused
// without a PUT, and the tag keeps the winner's manifest.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/lajstrom/lajstrom/internal/format"
	"github.com/lajstrom/lajstrom/internal/ingest"
	"github.com/lajstrom/lajstrom/internal/oci/profile"
	"github.com/lajstrom/lajstrom/internal/provider"
)

// gatedIntegration is integrationEnv with the pipeline on the gated provider and store, the
// clock and plugin; puts counts the PUTs of manifests that the registry took, by tag.
func gatedIntegration(t *testing.T, plugin func(*env) format.Plugin) (*env, provider.Provider, *fakeClock, *gates, *putCounter) {
	t.Helper()
	addr := os.Getenv("LAJSTROM_TEST_REGISTRY")
	if addr == "" {
		t.Skip("set LAJSTROM_TEST_REGISTRY=host:port to run against a registry")
	}
	e, prov := integrationEnv(t, addr)
	clk, g, puts := &fakeClock{t: time.Now()}, &gates{}, &putCounter{n: map[string]int{}}
	g.afterPut = puts.add
	o := e.options(gatedProvider{Provider: prov, g: g})
	o.Index = gatedStore{Store: e.st, g: g}
	o.Now = clk.now
	if plugin != nil {
		p := plugin(e)
		o.Plugins = func(name string) (format.Plugin, bool) { return p, name == "raw" }
	}
	e.pipe = ingest.New(o)
	return e, prov, clk, g, puts
}

type putCounter struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *putCounter) add(tag string) { c.mu.Lock(); c.n[tag]++; c.mu.Unlock() }

func (c *putCounter) get(tag string) int { c.mu.Lock(); defer c.mu.Unlock(); return c.n[tag] }

// preparePushed builds up and pushes its blobs to the registry, as a client does before its PUT.
func preparePushed(t *testing.T, e *env, prov provider.Provider, up format.Upload) (*format.Built, []byte, string) {
	t.Helper()
	ctx := t.Context()
	built, err := e.plugin.Build(ctx, e.repo, up)
	must(t, err)
	raw, _, err := profile.Encode(built.Manifest)
	must(t, err)
	must(t, prov.EnsureRepository(ctx, built.RepoPath))
	rr, err := prov.Repository(ctx, built.RepoPath)
	must(t, err)
	for _, b := range built.Blobs {
		rc, err := b.Open(ctx)
		must(t, err)
		must(t, rr.Push(ctx, b.Descriptor, rc))
		_ = rc.Close()
	}
	return built, raw, strings.TrimPrefix(built.RepoPath, "raw/"+e.repo.Name+"/")
}

// outcome checks the registry's tag, the index's row and the PUTs, as wantOneWinner does.
func outcome(t *testing.T, e *env, prov provider.Provider, name, tag string, puts *putCounter, refused error, refusedDigest, won digest.Digest) {
	t.Helper()
	rr, err := prov.Repository(t.Context(), name)
	must(t, err)
	desc, err := rr.Resolve(t.Context(), tag)
	must(t, err)
	var indexed digest.Digest
	for _, v := range e.rows(t).Versions {
		if v.Tag == tag {
			indexed = v.Digest
		}
	}
	if desc.Digest != won || indexed != won || puts.get(tag) != 1 {
		t.Errorf("%d PUTs under %s; the tag names %s (the refused publish's: %v), the index %s, the 201 %s",
			puts.get(tag), tag, desc.Digest, desc.Digest == refusedDigest, indexed, won)
	}
	if format.StatusOf(refused) != 409 {
		t.Errorf("the publish whose claim was lost: %v (status %d), want a 409", refused, format.StatusOf(refused))
	}
}

// TestIntegrationPushSharedClaimReleased is TestPushSharedClaimReleased on a registry.
func TestIntegrationPushSharedClaimReleased(t *testing.T) {
	ctx := context.Background()
	e, prov, _, g, puts := gatedIntegration(t, nil)
	builtA, rawA, pkgPath := preparePushed(t, e, prov, upload("tool", "1.0.0", file{"tool", "build one " + e.repo.Name}))
	builtC, rawC, _ := preparePushed(t, e, prov, upload("tool", "1.0.0", file{"tool", "build two " + e.repo.Name}))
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
	close(h.release)
	a := <-done
	if err != nil || a.err == nil {
		t.Fatalf("the push of other bytes: %v; the first push: %v", err, a.err)
	}
	if res.Digest != dC {
		t.Fatalf("the push of other bytes: %s, want %s", res.Digest, dC)
	}
	outcome(t, e, prov, "raw/"+e.repo.Name+"/"+pkgPath, builtA.Tag, puts, a.err, dA, dC)
}

// TestIntegrationPushCommitPastClaimTTL is TestPushClaimTakenOverWhileCommitting on a registry:
// the streamed file's session is closed (PUT ?digest=) after the claim has gone stale.
func TestIntegrationPushCommitPastClaimTTL(t *testing.T) {
	ctx := context.Background()
	var sp *streamPlugin
	e, prov, clk, g, puts := gatedIntegration(t, func(e *env) format.Plugin {
		sp = &streamPlugin{rawPlugin: e.plugin}
		return sp
	})
	first, second := "the first build of notes "+e.repo.Name, "another build of notes "+e.repo.Name
	h := newHold()
	g.beforeCommit = func(d digest.Digest) {
		if d == digest.FromString(first) {
			h.fire()
		}
	}
	done := make(chan result, 1)
	go func() {
		pub, err := e.pipe.UploadStream(ctx, e.repo, streamUpload("1.0.0", first), alice)
		done <- result{pub: pub, err: err}
	}()
	<-h.reached
	clk.add(11 * time.Minute)
	won, err := e.pipe.UploadStream(ctx, e.repo, streamUpload("1.0.0", second), bob)
	close(h.release)
	a := <-done
	if err != nil || a.err == nil {
		t.Fatalf("the second upload: %v; the first: %v", err, a.err)
	}
	refused := digest.Digest("")
	if a.pub != nil {
		refused = a.pub.Digest
	}
	outcome(t, e, prov, "raw/"+e.repo.Name+"/docs/notes.txt", "1.0.0", puts, a.err, refused, won.Digest)
}
