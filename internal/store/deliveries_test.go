package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jason3012/relay/internal/store"
)

const minute = time.Minute

func retryNow(int) (time.Duration, bool) { return 0, true }

func addDeliveries(t *testing.T, s *store.Store, n int) (eventIDs []string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.PutCustomer(ctx, "acme", "Acme"); err != nil {
		t.Fatal(err)
	}
	if existing, _ := s.ListEndpoints(ctx, "acme"); len(existing) == 0 {
		if _, _, err := s.CreateEndpoint(ctx, "acme", "https://example.com", []string{"*"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range n {
		e, _, err := s.AcceptEvent(ctx, "acme", fmt.Sprint(time.Now().UnixNano(), "-", i), "a", []byte("1"))
		if err != nil {
			t.Fatal(err)
		}
		eventIDs = append(eventIDs, e.ID)
	}
	return eventIDs
}

func queueDue(t *testing.T, s *store.Store, limit int) []int64 {
	t.Helper()
	ids, err := s.QueueDue(context.Background(), limit, minute)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestAStaleMessageClaimsNothing(t *testing.T) {
	s, ctx := open(t), context.Background()
	addDeliveries(t, s, 1)
	ids := queueDue(t, s, 10)
	first, err := s.Claim(ctx, ids, minute)
	if err != nil || len(first) != 1 {
		t.Fatalf("got %d claims, error %v", len(first), err)
	}
	for _, when := range []string{"while sending", "after success"} {
		again, err := s.Claim(ctx, ids, minute)
		if err != nil || len(again) != 0 {
			t.Errorf("%s: a stale message got %d claims, error %v", when, len(again), err)
		}
		if err := s.Finish(ctx, first[0], store.Result{Outcome: store.Succeeded}, retryNow); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAResultAfterTheLeaseChangesNothing(t *testing.T) {
	s, ctx := open(t), context.Background()
	event := addDeliveries(t, s, 1)[0]
	late, err := s.Claim(ctx, queueDue(t, s, 10), 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.RecoverCrashed(ctx, retryNow); n != 1 || err != nil {
		t.Fatalf("recovered %d, error %v", n, err)
	}
	current, err := s.Claim(ctx, queueDue(t, s, 10), minute)
	if err != nil || len(current) != 1 {
		t.Fatalf("got %d claims, error %v", len(current), err)
	}
	if err := s.Finish(ctx, late[0], store.Result{Outcome: store.Failed}, retryNow); err != nil {
		t.Fatal(err)
	}
	_, deliveries, err := s.GetEvent(ctx, "acme", event)
	if err != nil {
		t.Fatal(err)
	}
	d := deliveries[0]
	if d.State != "sending" || d.Attempts[0].Outcome != store.Unknown || d.Attempts[1].Outcome != "" {
		t.Errorf("a late result changed the record: %+v", d)
	}
}

// Postgres picks a different plan for a table it believes is nearly empty. That
// plan once let a single call queue everything.
func TestLimitsHoldWhenStatisticsAreStale(t *testing.T) {
	s, url := openURL(t)
	ctx := context.Background()
	addDeliveries(t, s, 1)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `ALTER TABLE deliveries SET (autovacuum_enabled = false); ANALYZE deliveries`); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		queueDue(t, s, 0)
		if _, err := s.Requeue(ctx, 0, minute); err != nil {
			t.Fatal(err)
		}
	}
	addDeliveries(t, s, 300)
	if n := len(queueDue(t, s, 20)); n != 20 {
		t.Errorf("queued %d, want 20", n)
	}
	if _, err := conn.Exec(ctx, `UPDATE deliveries SET state = 'queued', due_at = now()`); err != nil {
		t.Fatal(err)
	}
	again, err := s.Requeue(ctx, 5, minute)
	if err != nil || len(again) != 5 {
		t.Errorf("requeued %d, error %v, want 5", len(again), err)
	}
}

func TestSchedulersRunningTogetherShareOneCap(t *testing.T) {
	s, ctx := open(t), context.Background()
	addDeliveries(t, s, 200)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				if _, err := s.QueueDue(ctx, 20, minute); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if queued, _, err := s.CountOverdue(ctx); err != nil || queued != 20 {
		t.Errorf("%d queued, error %v, want 20", queued, err)
	}
}
