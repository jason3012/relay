package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jason3012/relay/internal/store"
)

func (i isolation) quickNeeded() (n int) {
	i.t.Helper()
	if err := i.conn.QueryRow(context.Background(), `SELECT quick_needed FROM endpoints`).Scan(&n); err != nil {
		i.t.Fatal(err)
	}
	return n
}

func (i isolation) finish(c store.Claim, took time.Duration) {
	i.t.Helper()
	recorded, err := i.Finish(context.Background(), c, store.Result{Outcome: store.Succeeded, Took: took}, retryNow)
	if err != nil || !recorded {
		i.t.Fatalf("recorded %v, error %v", recorded, err)
	}
}

func TestAnEndpointIsMarkedWhileItsRequestStillRuns(t *testing.T) {
	i := newIsolation(t, 1)
	c := i.claim(i.queue())[0]
	for _, before := range []string{"0", "3"} {
		i.exec(`UPDATE endpoints SET quick_needed = ` + before)
		if err := i.MarkSlow(context.Background(), c.EndpointID); err != nil {
			t.Fatal(err)
		}
		if n := i.quickNeeded(); n != 10 {
			t.Errorf("owed %s quick answers, and %d once marked, want 10", before, n)
		}
	}
}

func TestFinishKeepsTrackOfSlowness(t *testing.T) {
	i := newIsolation(t, 12)
	claims := i.claim(i.queue())
	i.finish(claims[0], time.Millisecond)
	if n := i.quickNeeded(); n != 0 {
		t.Fatalf("a quick answer left the endpoint owing %d", n)
	}
	i.finish(claims[1], time.Second)
	if n := i.quickNeeded(); n != 10 {
		t.Fatalf("a slow answer left the endpoint owing %d quick ones, want 10", n)
	}
	var turn *time.Time
	if err := i.conn.QueryRow(context.Background(), `SELECT slow_turn_at FROM endpoints`).Scan(&turn); err != nil {
		t.Fatal(err)
	}
	if turn == nil {
		t.Error("its turn was not recorded")
	}
	for _, c := range append(claims[2:], i.claim(i.queue())...) {
		i.finish(c, time.Millisecond)
	}
	if n := i.quickNeeded(); n != 0 {
		t.Errorf("still owes %d after 10 quick answers", n)
	}
	if i.count(`state = 'succeeded'`) != 12 {
		t.Error("not every delivery succeeded")
	}
}

func TestNoRecoveryWhileAnotherRequestRunsLong(t *testing.T) {
	i := newIsolation(t, 3)
	claims := i.claim(i.queue())
	i.exec(`UPDATE endpoints SET quick_needed = 1`)
	i.exec(`UPDATE attempts SET started_at = now() - interval '2 seconds' WHERE id = $1`, claims[0].AttemptID)
	i.finish(claims[1], time.Millisecond)
	if n := i.quickNeeded(); n != 1 {
		t.Errorf("owes %d, want 1 while a request has run for 2 seconds", n)
	}
	i.exec(`UPDATE deliveries SET state = 'succeeded' WHERE id = $1`, claims[0].DeliveryID)
	i.finish(claims[2], time.Millisecond)
	if n := i.quickNeeded(); n != 0 {
		t.Errorf("owes %d, want 0 once the long request has ended", n)
	}
}

// Every request of a dead worker looks as if it runs for a long time. Taking
// that for slowness would mark healthy endpoints after every crash.
func TestADeadWorkerDoesNotMakeItsEndpointsSlow(t *testing.T) {
	i := newIsolation(t, 5)
	if _, err := i.Claim(context.Background(), i.queue(), 1000, 0); err != nil {
		t.Fatal(err)
	}
	i.exec(`UPDATE attempts SET started_at = now() - interval '30 seconds'`)
	if n, err := i.RecoverCrashed(context.Background(), retryNow); n != 5 || err != nil {
		t.Fatalf("recovered %d, error %v", n, err)
	}
	if n := i.quickNeeded(); n != 0 {
		t.Errorf("owes %d quick answers, want 0", n)
	}
}

func TestEnablingDoesNotMakeASlowEndpointQuick(t *testing.T) {
	i := newIsolation(t, 1)
	id := i.endpoint().ID
	i.exec(`UPDATE endpoints SET quick_needed = 7, disabled_at = now(), disabled_reason = 'x'`)
	if _, err := i.EnableEndpoint(context.Background(), "acme", id); err != nil {
		t.Fatal(err)
	}
	if n := i.quickNeeded(); n != 7 {
		t.Errorf("owes %d quick answers after being enabled, want 7", n)
	}
}

// addSlow adds n slow endpoints with deliveries that have been due for an hour.
func (i isolation) addSlow(n, each int) {
	i.t.Helper()
	i.exec(`
		INSERT INTO endpoints (id, customer_id, url, secret, event_types, quick_needed)
		SELECT 'slow-' || e, 'acme', 'https://example.com', '', '{none}', 10 FROM generate_series(1, $1::int) e`, n)
	i.exec(`
		INSERT INTO events (id, customer_id, key, type, data)
		SELECT 'old-' || v, 'acme', 'old-' || v, 'none', '1' FROM generate_series(1, $1::int) v`, each)
	i.exec(`
		INSERT INTO deliveries (event_id, endpoint_id, due_at)
		SELECT 'old-' || v, 'slow-' || e, now() - interval '1 hour'
		FROM generate_series(1, $1::int) e, generate_series(1, $2::int) v`, n, each)
}

const (
	ofSlow  = ` AND endpoint_id IN (SELECT id FROM endpoints WHERE quick_needed > 0)`
	ofQuick = ` AND endpoint_id IN (SELECT id FROM endpoints WHERE quick_needed = 0)`
)

func (i isolation) queueWithin(l store.Limits) []int64 {
	i.t.Helper()
	ids, err := i.QueueDue(context.Background(), l, minute)
	if err != nil {
		i.t.Fatal(err)
	}
	return ids
}

func TestSlowEndpointsShareOneCap(t *testing.T) {
	i := newIsolation(t, 20) // one quick endpoint
	i.addSlow(30, 10)
	limits := store.Limits{Queue: 1000, Endpoint: 10, Slow: 25}
	if n := len(i.queueWithin(store.Limits{Queue: 12, Endpoint: 10, Slow: 25})); n != 12 {
		t.Errorf("queued %d, want no more than the whole queue may hold", n)
	}
	i.queueWithin(limits)
	check := func(when string) {
		t.Helper()
		if slow, quick := i.count(`state IN ('queued', 'sending')`+ofSlow), i.count(`state IN ('queued', 'sending')`+ofQuick); slow != 25 || quick != 10 {
			t.Errorf("%s: %d for slow endpoints and %d for the quick one, want 25 and 10", when, slow, quick)
		}
	}
	check("queued")
	i.claim(i.queuedIDs())
	i.queueWithin(limits)
	check("sending")
	// Their requests still run while they are paused or disabled.
	i.exec(`UPDATE endpoints SET pauses = 1, resume_at = now() + interval '1 hour' WHERE id IN ('slow-1', 'slow-2')`)
	i.exec(`UPDATE endpoints SET disabled_at = now(), disabled_reason = 'x' WHERE id IN ('slow-3', 'slow-4')`)
	i.queueWithin(limits)
	check("some paused and disabled")
}

func (i isolation) queuedIDs() (ids []int64) {
	i.t.Helper()
	rows, err := i.conn.Query(context.Background(), `SELECT id FROM deliveries WHERE state = 'queued'`)
	if err == nil {
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	}
	if err != nil {
		i.t.Fatal(err)
	}
	return ids
}

// As in TestLimitsHoldWhenStatisticsAreStale, and with many schedulers at once.
func TestTheSlowCapHoldsWithStaleStatisticsAndManySchedulers(t *testing.T) {
	i := newIsolation(t, 0)
	i.exec(`ALTER TABLE deliveries SET (autovacuum_enabled = false)`)
	i.exec(`ANALYZE deliveries`)
	i.addSlow(200, 3)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				if _, err := i.QueueDue(context.Background(), store.Limits{Queue: 1000, Endpoint: 10, Slow: 25}, minute); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if n := i.count(`state = 'queued'`); n != 25 {
		t.Errorf("%d queued, want 25", n)
	}
}

// More slow endpoints than the cap, all with old backlogs. A single new delivery
// must not wait for those backlogs, and neither must a test after a pause.
func TestEverySlowEndpointGetsItsTurn(t *testing.T) {
	i := newIsolation(t, 1)
	i.addSlow(40, 20)
	// Different times, so that serving one endpoint's whole backlog first shows.
	i.exec(`UPDATE endpoints SET slow_turn_at = now() - interval '1 hour' + random() * interval '1 minute'`)
	i.exec(`UPDATE endpoints SET quick_needed = 10, slow_turn_at = now() WHERE id NOT LIKE 'slow-%'`)
	i.exec(`UPDATE endpoints SET slow_turn_at = now(), pauses = 1, resume_at = now() WHERE id = 'slow-40'`)
	served := map[string]int{}
	for range 5 { // 41 endpoints, 10 at a time
		for _, c := range i.claim(i.queueWithin(store.Limits{Queue: 1000, Endpoint: 10, Slow: 10})) {
			served[c.EndpointID]++
			if c.EndpointID == "slow-40" && served[c.EndpointID] == 1 && !c.Test {
				t.Error("the paused endpoint did not get a test first")
			}
			i.finish(c, time.Second)
		}
	}
	if len(served) != 41 {
		t.Errorf("%d of 41 slow endpoints were served in one rotation", len(served))
	}
}

func TestClaimReturnsWhatIsOverTheSlowCap(t *testing.T) {
	i := newIsolation(t, 20) // one quick endpoint
	claim := func(ids []int64) int {
		t.Helper()
		claims, err := i.Claim(context.Background(), ids, 10, minute)
		if err != nil {
			t.Fatal(err)
		}
		return len(claims)
	}
	limits := store.Limits{Queue: 1000, Endpoint: 10, Slow: 10}
	if n := claim(i.queueWithin(limits)); n != 10 {
		t.Fatalf("claimed %d for the quick endpoint, want 10", n)
	}
	i.addSlow(30, 1)
	i.exec(`UPDATE endpoints SET quick_needed = 0`)
	ids := i.queueWithin(limits)
	if len(ids) != 30 {
		t.Fatalf("queued %d, want 30 while nobody is known to be slow", len(ids))
	}
	i.exec(`UPDATE endpoints SET quick_needed = 10 WHERE id LIKE 'slow-%'`)
	// The quick endpoint's 10 requests don't count toward the cap of 10.
	if n := claim(ids[:10]); n != 10 {
		t.Errorf("claimed %d below the cap, want 10", n)
	}
	if n := claim(ids[10:]); n != 0 {
		t.Errorf("claimed %d at the cap, want none", n)
	}
	if n := i.count(`state = 'waiting' AND attempts_used = 0` + ofSlow); n != 20 {
		t.Errorf("%d went back to waiting, want 20", n)
	}
	// None of this holds the quick endpoint back.
	i.exec(`UPDATE deliveries SET state = 'succeeded' WHERE state = 'sending'` + ofQuick)
	i.exec(`UPDATE deliveries SET state = 'queued' WHERE state = 'waiting'` + ofQuick)
	if n := claim(i.queuedIDs()); n != 10 {
		t.Errorf("claimed %d for the quick endpoint, want 10", n)
	}
}

func TestADeadWorkersShareOfTheSlowCapComesBack(t *testing.T) {
	i := newIsolation(t, 0)
	i.addSlow(20, 2)
	limits := store.Limits{Queue: 1000, Endpoint: 10, Slow: 10}
	if _, err := i.Claim(context.Background(), i.queueWithin(limits), 10, 0); err != nil {
		t.Fatal(err)
	}
	if n := len(i.queueWithin(limits)); n != 0 {
		t.Fatalf("queued %d while the cap was used up", n)
	}
	if _, err := i.RecoverCrashed(context.Background(), retryNow); err != nil {
		t.Fatal(err)
	}
	if n := len(i.queueWithin(limits)); n != 10 {
		t.Errorf("queued %d after the crash was noticed, want 10", n)
	}
}
