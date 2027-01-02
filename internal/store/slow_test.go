package store_test

import (
	"context"
	"testing"
	"time"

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
	if _, err := i.Claim(context.Background(), i.queue(), 0); err != nil {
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
