package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// A layer over browse.syncSize without a table of contents is indexed in the background (ADR
// 0039, #1446): the request that finds it missing starts the pass and is answered 202 with
// Retry-After, and a later one finds the table. At most browse.passes such passes run at once on
// a replica; a layer beyond them waits for a later request to start it, answered 202 all the same.

// buildTimeout bounds a pass in the background, which no request waits for.
const buildTimeout = 2 * time.Hour

// failedFor is how long the error of a pass in the background is the answer for its layer before
// a request tries again: a layer that is no archive is not read again at every poll.
const failedFor = time.Minute

// buildingError is the answer to a request for a table of contents being built: 202
// {"state": "building"} with Retry-After.
type buildingError struct{ retryAfter time.Duration }

func (e *buildingError) Error() string { return "api: the layer's table of contents is being built" }

// writeBuilding answers 202 when err is a *buildingError, and reports whether it did.
func (h *handler) writeBuilding(w http.ResponseWriter, r *http.Request, err error) bool {
	var be *buildingError
	if !errors.As(err, &be) {
		return false
	}
	w.Header().Set("Retry-After", strconv.FormatInt(max(int64(be.retryAfter/time.Second), 1), 10))
	h.writeJSON(w, r, http.StatusAccepted, map[string]string{"state": "building"})
	return true
}

// retryAfter is how long a pass over size bytes may take: 5 s, and a second per 64 MiB, at most
// five minutes.
func retryAfter(size int64) time.Duration {
	return min(5*time.Second+time.Duration(size>>26)*time.Second, 5*time.Minute)
}

// tocBuilds are the passes in the background of one replica, by layer.
type tocBuilds struct {
	mu      sync.Mutex
	max     int
	running map[string]bool
	failed  map[string]failedBuild
	wg      sync.WaitGroup
	log     *slog.Logger
}

type failedBuild struct {
	err   error
	until time.Time
}

// newTOCBuilds makes the passes in the background, at most limit at once; a nil log is the
// default logger, as the handler's is.
func newTOCBuilds(limit int, log *slog.Logger) *tocBuilds {
	if log == nil {
		log = slog.Default()
	}
	return &tocBuilds{max: limit, running: map[string]bool{}, failed: map[string]failedBuild{}, log: log}
}

// start runs build in the background for the layer key of size bytes, unless it runs already or
// browse.passes run: a *buildingError either way. The error of a pass that failed in the last
// minute is answered instead.
func (t *tocBuilds) start(key string, size int64, build func(context.Context) error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if f, ok := t.failed[key]; ok && time.Now().Before(f.until) {
		return f.err
	}
	delete(t.failed, key)
	if !t.running[key] && len(t.running) < t.max {
		t.running[key] = true
		t.wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
			defer cancel()
			err := build(ctx)
			if err != nil {
				t.log.Warn("api: a layer's table of contents was not built in the background", "layer", key, "error", err)
			}
			t.mu.Lock()
			defer t.mu.Unlock()
			delete(t.running, key)
			if err != nil {
				t.failed[key] = failedBuild{err: fmt.Errorf("the last pass over the layer failed: %w", err), until: time.Now().Add(failedFor)}
			}
		})
	}
	return &buildingError{retryAfter: retryAfter(size)}
}

// wait waits for the passes running, for the tests.
func (t *tocBuilds) wait() { t.wg.Wait() }
