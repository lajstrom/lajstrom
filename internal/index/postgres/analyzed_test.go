package postgres

import (
	"strconv"
	"testing"
	"time"

	"github.com/lajstrom/lajstrom/internal/index"
)

// TestWebhookClaimAnalyzed claims webhook deliveries on tables that the database has statistics
// of, as a server that has run for a while does. Every other test runs on tables made a moment
// ago, which no ANALYZE has seen, so the planner guesses there and may never choose the plan
// that production gets. pgrust 0.4-beta, with migration 0034 rewritten for it, passed them all and
// refused this claim (0A000) once the tables were analyzed with no delivery pending, the usual
// state of the outbox: no new delivery would leave (malisper/pgrust#246).
//
// The steps run in order on one schema: the outbox is idle, a delivery arrives while the
// statistics still say that none is pending, the statistics catch up, and a backlog builds up.
func TestWebhookClaimAnalyzed(t *testing.T) {
	const hooks, history, backlog, limit = 5, 300, 60, 8
	ctx := t.Context()
	dsn := isolatedDSN(t, testDSN(t))
	s, db := openMigrated(t, dsn), openDB(t, dsn)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start.Add(24 * time.Hour)

	hookIDs := make([]int64, hooks)
	for i := range hookIDs {
		h := index.Webhook{Mask: "*/*", URL: "https://hooks.example.com/" + strconv.Itoa(i), SecretEnc: []byte("sealed"),
			Active: true, CreatedBy: "user:alice", CreatedAt: start}
		if err := s.CreateWebhook(ctx, &h); err != nil {
			t.Fatal(err)
		}
		hookIDs[i] = h.ID
	}
	// deliveries writes n rows in state, a second apart from first on, and returns their ids.
	deliveries := func(t *testing.T, n int, state string, first time.Time) []int64 {
		t.Helper()
		ds := make([]index.WebhookDelivery, n)
		for i := range ds {
			ds[i] = index.WebhookDelivery{WebhookID: hookIDs[i%hooks], EventID: state + strconv.Itoa(i), EventType: "version.published",
				Payload: []byte("{}"), State: state, CreatedAt: first.Add(time.Duration(i) * time.Second)}
		}
		if err := s.CreateWebhookDeliveries(ctx, ds); err != nil {
			t.Fatal(err)
		}
		ids := make([]int64, n)
		for i := range ds {
			ids[i] = ds[i].ID
		}
		return ids
	}
	analyze := func(t *testing.T) {
		t.Helper()
		for _, table := range []string{"webhooks", "webhook_deliveries"} {
			if _, err := db.ExecContext(ctx, "ANALYZE "+table); err != nil {
				t.Fatal(err)
			}
		}
	}
	deliveries(t, history, index.DeliveryDelivered, start)

	for _, step := range []struct {
		name    string
		pending int  // the deliveries that arrive before the claim
		analyze bool // whether the database gathers statistics after they arrived
	}{
		{"idle", 0, true},
		{"a delivery after the statistics", 1, false},
		{"a delivery in the statistics", 1, true},
		{"a backlog", backlog, true},
	} {
		ok := t.Run(step.name, func(t *testing.T) {
			want := deliveries(t, step.pending, index.DeliveryPending, now.Add(-time.Hour))
			if step.analyze {
				analyze(t)
			}
			claimAll(t, s, now, limit, want)
		})
		if !ok {
			return // the next step counts on the rows of this one
		}
	}
}

// claimAll claims the deliveries due at now, at most limit at once, and records each as delivered,
// as the worker does, until a claim finds none. It fails the test unless they are want, in order.
func claimAll(t *testing.T, s *Store, now time.Time, limit int, want []int64) {
	t.Helper()
	ctx := t.Context()
	for {
		claims, err := s.ClaimWebhookDeliveries(ctx, "r1", now, now.Add(-2*time.Minute), limit)
		if err != nil {
			t.Fatalf("ClaimWebhookDeliveries with %d due: %v", len(want), err)
		}
		if n := min(limit, len(want)); len(claims) != n {
			t.Fatalf("ClaimWebhookDeliveries with %d due claimed %d, want %d", len(want), len(claims), n)
		}
		if len(claims) == 0 {
			return
		}
		for i, c := range claims {
			d := c.Delivery
			if d.ID != want[i] {
				t.Fatalf("claim %d is delivery %d, want %d", i, d.ID, want[i])
			}
			d.State, d.Attempts, d.LastAt, d.LastStatus, d.DeliveredAt = index.DeliveryDelivered, 1, &now, 204, &now
			if err := s.FinishWebhookDelivery(ctx, &d); err != nil {
				t.Fatal(err)
			}
		}
		want = want[len(claims):]
	}
}
