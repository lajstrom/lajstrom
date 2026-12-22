package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// wantBuilding checks that rr is 202 {"state": "building"} with Retry-After.
func wantBuilding(t *testing.T, what string, code int, body, retry string) {
	t.Helper()
	if code != http.StatusAccepted || !strings.Contains(body, `"state":"building"`) || retry == "" {
		t.Errorf("%s: %d %s, Retry-After %q; want 202 building", what, code, body, retry)
	}
}

// TestBrowseInBackground: a layer over browse.syncSize without a table of contents answers 202
// while a pass in the background builds it, and the next request reads the table: entries, a
// file, the merged view; an encrypted layer's table goes to memory the same way.
func TestBrowseInBackground(t *testing.T) {
	for _, route := range []string{"/layers/{sdist}/entries", "/layers/{sdist}/file?path=requests-2.0/.env", "/tree", "/hidden"} {
		builds := newTOCBuilds(2, nil)
		f := newBrowseFixture(t, Options{BrowseSyncSize: 100, builds: builds})
		if len(f.sdist) <= 100 {
			t.Fatalf("the sdist is %d bytes, not over the sync size", len(f.sdist))
		}
		url := versionPath + strings.Replace(route, "{sdist}", f.sdistD.String(), 1)
		url += map[bool]string{true: "&", false: "?"}[strings.Contains(url, "?")] + "variant=sdist"
		rr := f.do(http.MethodGet, url, "", admin)
		wantBuilding(t, route, rr.Code, rr.Body.String(), rr.Header().Get("Retry-After"))
		builds.wait()
		if rr := f.do(http.MethodGet, url, "", admin); rr.Code != http.StatusOK {
			t.Errorf("%s after the pass: %d %s", route, rr.Code, rr.Body)
		}
		if _, err := f.st.GetLayerTOC(context.Background(), f.sdistD); err != nil {
			t.Errorf("%s: the table is not in layer_tocs: %v", route, err)
		}
	}

	builds := newTOCBuilds(2, nil)
	c := newCryptFixture(t, true, false, func(o *Options) { o.BrowseSyncSize, o.builds = 100, builds })
	url := vaultPath + "/layers/" + c.sdistD.String() + "/entries"
	rr := c.do(http.MethodGet, url, "", admin)
	wantBuilding(t, "an encrypted layer", rr.Code, rr.Body.String(), rr.Header().Get("Retry-After"))
	builds.wait()
	var all EntryList
	decodeJSON(t, c.do(http.MethodGet, url, "", admin), http.StatusOK, &all)
	if len(all.Entries) != len(sdistEntries) {
		t.Errorf("an encrypted layer after the pass: %d entries", len(all.Entries))
	}
}

// TestBrowseInBackgroundMerged: the merged view starts a pass for every layer it lacks at once, so
// the request after them all is answered.
func TestBrowseInBackgroundMerged(t *testing.T) {
	builds := newTOCBuilds(4, nil)
	f := newImageFixture(t, func(o *Options) { o.BrowseSyncSize, o.builds = 10, builds })
	rr := f.do(http.MethodGet, imagePath+"1.4.0/tree", "", admin)
	wantBuilding(t, "the tree", rr.Code, rr.Body.String(), rr.Header().Get("Retry-After"))
	builds.wait()
	if rr := f.do(http.MethodGet, imagePath+"1.4.0/tree", "", admin); rr.Code != http.StatusOK {
		t.Errorf("the tree after one request's passes: %d %s, want 200", rr.Code, rr.Body)
	}
}

// TestBrowseInBackgroundFails: the error of a pass in the background is the answer for its layer
// for a while, without a pass at every poll.
func TestBrowseInBackgroundFails(t *testing.T) {
	builds := newTOCBuilds(2, nil)
	f := newBrowseFixture(t, Options{BrowseSyncSize: 1, builds: builds})
	url := versionPath + "/layers/" + ocispec.DescriptorEmptyJSON.Digest.String() + "/entries?variant=sdist"
	rr := f.do(http.MethodGet, url, "", admin)
	wantBuilding(t, "the config", rr.Code, rr.Body.String(), rr.Header().Get("Retry-After"))
	builds.wait()
	reads := len(f.fake.OpenBlobs())
	wantError(t, f.do(http.MethodGet, url, "", admin), http.StatusConflict, codeConflict, "not an archive")
	if n := len(f.fake.OpenBlobs()); n != reads {
		t.Errorf("the failed layer was read again: %d reads", n-reads)
	}
}

// TestTOCBuilds: one pass per layer; at most max at once, a layer beyond them started by a later
// request; a failed pass's error answered until it is old; Retry-After grows with the size.
func TestTOCBuilds(t *testing.T) {
	b := newTOCBuilds(1, nil)
	release := make(chan struct{})
	var runs atomic.Int32
	block := func(context.Context) error { runs.Add(1); <-release; return nil }
	var be *buildingError
	for _, key := range []string{"a", "a", "b"} {
		if err := b.start(key, 0, block); !errors.As(err, &be) {
			t.Fatalf("start %s: %v, want building", key, err)
		}
	}
	b.mu.Lock()
	running := len(b.running)
	b.mu.Unlock()
	if running != 1 {
		t.Fatalf("%d passes running, want 1", running)
	}
	close(release)
	b.wait()
	if err := b.start("b", 0, block); !errors.As(err, &be) {
		t.Fatalf("b later: %v", err)
	}
	b.wait()
	if n := runs.Load(); n != 2 {
		t.Errorf("%d passes, want 2 (a once, b later)", n)
	}

	two := newTOCBuilds(2, nil)
	again := make(chan struct{})
	runs.Store(0)
	hold := func(context.Context) error { runs.Add(1); <-again; return nil }
	_, _ = two.start("a", 0, hold), two.start("a", 0, hold)
	close(again)
	two.wait()
	if n := runs.Load(); n != 1 {
		t.Errorf("a started twice while it ran: %d passes", n)
	}

	boom := errors.New("boom")
	_ = b.start("c", 0, func(context.Context) error { return boom })
	b.wait()
	if err := b.start("c", 0, block); !errors.Is(err, boom) {
		t.Errorf("c after its failure: %v, want boom", err)
	}
	b.mu.Lock()
	b.failed["c"] = failedBuild{err: boom, until: time.Now().Add(-time.Second)}
	b.mu.Unlock()
	if err := b.start("c", 0, func(context.Context) error { return nil }); !errors.As(err, &be) {
		t.Errorf("c once its failure is old: %v, want building", err)
	}
	b.wait()
	b.mu.Lock()
	stale := len(b.failed)
	b.mu.Unlock()
	if stale != 0 {
		t.Errorf("%d failures kept after c's pass succeeded", stale)
	}

	for size, want := range map[int64]time.Duration{0: 5 * time.Second, 1 << 30: 21 * time.Second, 1 << 40: 5 * time.Minute} {
		if got := retryAfter(size); got != want {
			t.Errorf("retryAfter(%d) = %v, want %v", size, got, want)
		}
	}
}
