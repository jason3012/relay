package store_test

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jason3012/relay/internal/health"
	"github.com/jason3012/relay/internal/store"
)

const minute = time.Minute

var retryNow = store.Rules{
	RetryWait: func(int) (time.Duration, bool) { return 0, true },
	Health:    health.Policy{Limit: 1000, Shorten: func(d time.Duration) time.Duration { return d }},
}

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
	ids, err := s.QueueDue(context.Background(), store.Limits{Queue: limit, Endpoint: 1000, Slow: 1000}, minute)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestAStaleMessageClaimsNothing(t *testing.T) {
	s, ctx := open(t), context.Background()
	addDeliveries(t, s, 1)
	ids := queueDue(t, s, 10)
	first, err := s.Claim(ctx, ids, 1000, minute)
	if err != nil || len(first) != 1 {
		t.Fatalf("got %d claims, error %v", len(first), err)
	}
	for _, when := range []string{"while sending", "after success"} {
		again, err := s.Claim(ctx, ids, 1000, minute)
		if err != nil || len(again) != 0 {
			t.Errorf("%s: a stale message got %d claims, error %v", when, len(again), err)
		}
		if _, err := s.Finish(ctx, first[0], store.Result{Outcome: store.Succeeded}, retryNow); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAResultAfterTheLeaseChangesNothing(t *testing.T) {
	s, ctx := open(t), context.Background()
	event := addDeliveries(t, s, 1)[0]
	late, err := s.Claim(ctx, queueDue(t, s, 10), 1000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.RecoverCrashed(ctx, retryNow); n != 1 || err != nil {
		t.Fatalf("recovered %d, error %v", n, err)
	}
	current, err := s.Claim(ctx, queueDue(t, s, 10), 1000, minute)
	if err != nil || len(current) != 1 {
		t.Fatalf("got %d claims, error %v", len(current), err)
	}
	if recorded, err := s.Finish(ctx, late[0], store.Result{Outcome: store.Failed}, retryNow); recorded || err != nil {
		t.Fatalf("recorded %v, error %v", recorded, err)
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

// When Postgres crashes it can forget a claim and the attempt ID it used. The
// next claim then gets the same ID, while the first worker is still sending.
func TestAForgottenAttemptCannotRecordOnTheNextOne(t *testing.T) {
	i := newIsolation(t, 1)
	ctx := context.Background()
	forgotten := i.claim(i.queue())[0]
	i.exec(`UPDATE deliveries SET state = 'waiting', due_at = now(), attempts_used = 7, attempt_id = NULL`)
	i.exec(`DELETE FROM attempts`)
	i.exec(`ALTER TABLE attempts ALTER COLUMN id RESTART WITH ` + strconv.FormatInt(forgotten.AttemptID, 10))
	current := i.claim(i.queue())[0]
	if current.AttemptID != forgotten.AttemptID {
		t.Fatal("the ID was not reused, so this proves nothing")
	}
	if recorded, err := i.Finish(ctx, forgotten, store.Result{Outcome: store.Failed}, retryNow); recorded || err != nil {
		t.Errorf("the forgotten attempt: recorded %v, error %v", recorded, err)
	}
	if recorded, err := i.Finish(ctx, current, store.Result{Outcome: store.Succeeded}, retryNow); !recorded || err != nil {
		t.Errorf("the current attempt: recorded %v, error %v", recorded, err)
	}
	if i.count(`state = 'succeeded'`) != 1 {
		t.Error("the delivery did not succeed")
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
				if _, err := s.QueueDue(ctx, store.Limits{Queue: 20, Endpoint: 1000, Slow: 1000}, minute); err != nil {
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

func TestNoEndpointGetsMoreThanItsLimitOrTheWholeQueue(t *testing.T) {
	s, ctx := open(t), context.Background()
	addDeliveries(t, s, 100)
	for i := range 5 {
		id := fmt.Sprint("quiet-", i)
		if _, err := s.PutCustomer(ctx, id, id); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CreateEndpoint(ctx, id, "https://example.com", []string{"*"}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AcceptEvent(ctx, id, "k", "a", []byte("1")); err != nil {
			t.Fatal(err)
		}
	}
	// Six slots for six endpoints, and one has 100 older deliveries waiting.
	first, err := s.QueueDue(ctx, store.Limits{Queue: 6, Endpoint: 4, Slow: 1000}, minute)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := s.Claim(ctx, first, 1000, minute)
	if err != nil {
		t.Fatal(err)
	}
	endpoints := map[string]bool{}
	for _, c := range claims {
		endpoints[c.EndpointID] = true
	}
	if len(endpoints) != 6 {
		t.Errorf("six slots went to %d endpoints, want 6", len(endpoints))
	}
	// One is being sent, so the busy endpoint may have three more.
	for _, want := range []int{3, 0} {
		ids, err := s.QueueDue(ctx, store.Limits{Queue: 100, Endpoint: 4, Slow: 1000}, minute)
		if err != nil || len(ids) != want {
			t.Errorf("queued %d, error %v, want %d", len(ids), err, want)
		}
	}
}

// After a large replay every delivery is due at the same moment. A plan that
// has to sort them, or read the table once per endpoint, takes seconds, and
// then nobody's deliveries are queued.
func TestQueuingStaysFastBesideAHugeReplay(t *testing.T) {
	s, url := openURL(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, sql := range []string{`
		INSERT INTO customers (id, name) VALUES ('c', 'c');
		INSERT INTO endpoints (id, customer_id, url, secret, event_types)
			SELECT 'ep_' || i, 'c', 'https://example.com', '', '{*}' FROM generate_series(1, 2000) i;
		INSERT INTO events (id, customer_id, key, type, data)
			SELECT 'evt_' || i, 'c', i, 'a', '1' FROM generate_series(1, 100000) i;
		INSERT INTO deliveries (event_id, endpoint_id) SELECT id, 'ep_1' FROM events;
		INSERT INTO deliveries (event_id, endpoint_id) VALUES ('evt_1', 'ep_2')`,
		`VACUUM ANALYZE`} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	began := time.Now()
	ids, err := s.QueueDue(ctx, store.Limits{Queue: 1000, Endpoint: 10, Slow: 1000}, minute)
	took := time.Since(began)
	if err != nil || len(ids) != 11 {
		t.Errorf("queued %d, error %v, want 10 and 1", len(ids), err)
	}
	t.Logf("took %v", took)
	if took > time.Second {
		t.Errorf("took %v", took)
	}
}
