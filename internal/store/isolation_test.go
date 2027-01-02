package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jason3012/relay/internal/store"
)

type isolation struct {
	*store.Store
	t    *testing.T
	conn *pgx.Conn
}

// newIsolation has one endpoint with n waiting deliveries.
func newIsolation(t *testing.T, n int) isolation {
	t.Helper()
	s, url := openURL(t)
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	addDeliveries(t, s, n)
	return isolation{s, t, conn}
}

func (i isolation) exec(sql string, args ...any) {
	i.t.Helper()
	if _, err := i.conn.Exec(context.Background(), sql, args...); err != nil {
		i.t.Fatal(err)
	}
}

func (i isolation) count(where string) int {
	i.t.Helper()
	var n int
	if err := i.conn.QueryRow(context.Background(), `SELECT count(*) FROM deliveries WHERE `+where).Scan(&n); err != nil {
		i.t.Fatal(err)
	}
	return n
}

func (i isolation) queue() []int64 {
	i.t.Helper()
	ids, err := i.QueueDue(context.Background(), store.Limits{Queue: 100, Endpoint: 10, Slow: 1000}, minute)
	if err != nil {
		i.t.Fatal(err)
	}
	return ids
}

func (i isolation) claim(ids []int64) []store.Claim {
	i.t.Helper()
	claims, err := i.Claim(context.Background(), ids, 1000, minute)
	if err != nil {
		i.t.Fatal(err)
	}
	return claims
}

func (i isolation) endpoint() store.Endpoint {
	i.t.Helper()
	all, err := i.ListEndpoints(context.Background(), "acme")
	if err != nil {
		i.t.Fatal(err)
	}
	return all[0]
}

func TestHowManyAreQueuedForEachEndpointState(t *testing.T) {
	for _, tc := range []struct {
		name, set string
		want      int
	}{
		{"healthy", `pauses = 0`, 10},
		{"resuming", `allowance = 3`, 3},
		{"pause over, needs a test", `pauses = 1, resume_at = now() - interval '1 second'`, 1},
		{"paused", `pauses = 1, resume_at = now() + interval '1 minute'`, 0},
		{"asked to retry later", `allowance = 1, resume_at = now() + interval '1 minute'`, 0},
		{"disabled", `disabled_at = now(), disabled_reason = 'x'`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := newIsolation(t, 20)
			i.exec(`UPDATE endpoints SET ` + tc.set)
			if got := len(i.queue()); got != tc.want {
				t.Errorf("queued %d, want %d", got, tc.want)
			}
		})
	}
}

func TestClaimChecksTheEndpointAgain(t *testing.T) {
	for _, tc := range []struct {
		name, set string
		want      int
	}{
		{"paused", `pauses = 1, resume_at = now() + interval '1 minute'`, 0},
		{"asked to retry later", `resume_at = now() + interval '1 minute'`, 0},
		{"disabled", `disabled_at = now(), disabled_reason = 'x'`, 0},
		{"pause over, needs a test", `pauses = 1, resume_at = now() - interval '1 second'`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := newIsolation(t, 10)
			ids := i.queue()
			i.exec(`UPDATE endpoints SET ` + tc.set)
			claims := i.claim(ids)
			if len(claims) != tc.want {
				t.Errorf("claimed %d, want %d", len(claims), tc.want)
			}
			for _, c := range claims {
				if !c.Test {
					t.Error("the claim is not marked as a test")
				}
			}
			if got := i.count(`state = 'waiting' AND attempts_used = 0`); got != 10-tc.want {
				t.Errorf("%d went back to waiting, want %d", got, 10-tc.want)
			}
		})
	}
}

func TestWorkersNeverSendTwoTestsAtOnce(t *testing.T) {
	i := newIsolation(t, 10)
	for range 15 {
		i.exec(`UPDATE endpoints SET pauses = 0, resume_at = NULL`)
		i.exec(`UPDATE deliveries SET state = 'waiting', due_at = now(), attempt_id = NULL`)
		ids := i.queue()
		i.exec(`UPDATE endpoints SET pauses = 1, resume_at = now()`)
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Go(func() { i.Claim(context.Background(), []int64{id}, 1000, minute) })
		}
		wg.Wait()
		if n := i.count(`state = 'sending'`); n != 1 {
			t.Fatalf("%d tests at once, want 1", n)
		}
	}
}

// whileChanging starts do while another transaction has changed the endpoint
// but not committed yet, then commits.
func (i isolation) whileChanging(set string, do func()) {
	i.t.Helper()
	ctx := context.Background()
	tx, err := i.conn.Begin(ctx)
	if err != nil {
		i.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE endpoints SET `+set); err != nil {
		i.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); do() }()
	select {
	case <-done:
		i.t.Error("it did not wait for the change to the endpoint")
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		i.t.Fatal(err)
	}
	<-done
}

func TestClaimSeesAPauseThatIsBeingSaved(t *testing.T) {
	i := newIsolation(t, 10)
	ids := i.queue()
	var claims []store.Claim
	var err error
	i.whileChanging(`pauses = 1, resume_at = now() + interval '1 minute'`, func() {
		claims, err = i.Claim(context.Background(), ids, 1000, minute)
	})
	if err != nil || len(claims) != 0 {
		t.Errorf("claimed %d, error %v, want none during the pause", len(claims), err)
	}
}

func TestReplaySeesADisableThatIsBeingSaved(t *testing.T) {
	i := newIsolation(t, 1)
	i.exec(`UPDATE deliveries SET state = 'failed', failure_reason = 'x', failed_at = now()`)
	id := i.endpoint().ID
	var err error
	i.whileChanging(`disabled_at = now(), disabled_reason = 'x'`, func() {
		_, err = i.ReplayRange(context.Background(), "acme", id, time.Time{}, time.Now().Add(time.Hour))
	})
	if !errors.Is(err, store.ErrDisabled) {
		t.Errorf("error is %v, want ErrDisabled", err)
	}
}

func TestDeliveryWaitsAsLongAsTheEndpointAsked(t *testing.T) {
	i := newIsolation(t, 1)
	c := i.claim(i.queue())[0]
	r := store.Result{Outcome: store.RetryLater, StatusCode: 429, Wait: time.Hour}
	if _, err := i.Finish(context.Background(), c, r, retryNow); err != nil {
		t.Fatal(err)
	}
	if i.count(`state = 'waiting' AND due_at > now() + interval '59 minutes'`) != 1 {
		t.Error("the delivery is due before the hour it was asked to wait")
	}
}

func TestEnablingStartsFreshAndSendsNothing(t *testing.T) {
	i := newIsolation(t, 20)
	ctx := context.Background()
	i.queue()
	id := i.endpoint().ID
	i.exec(`UPDATE endpoints SET disabled_at = now(), disabled_reason = 'x', pauses = 3, failures_in_a_row = 9,
		unsuccessful = 9, first_failure_at = now() - interval '9 days', resume_at = now() + interval '1 hour'`)
	// Enabled again before the scheduler has failed any of the deliveries.
	if e, err := i.EnableEndpoint(ctx, "acme", id); err != nil || e.Status != "enabled" || e.ResumeAt != nil {
		t.Fatalf("got %+v, error %v", e, err)
	}
	if n := i.count(`state = 'failed' AND failure_reason = 'endpoint disabled'`); n != 20 {
		t.Errorf("%d deliveries failed, want all 20", n)
	}
	// One more failure must not disable or pause it.
	addDeliveries(t, i.Store, 1)
	if _, err := i.Finish(ctx, i.claim(i.queue())[0], store.Result{Outcome: store.Failed}, retryNow); err != nil {
		t.Fatal(err)
	}
	if e := i.endpoint(); e.Status != "enabled" {
		t.Errorf("status is %s after one failure", e.Status)
	}
	var unsuccessful int
	if err := i.conn.QueryRow(ctx, `SELECT unsuccessful FROM endpoints`).Scan(&unsuccessful); err != nil || unsuccessful != 1 {
		t.Errorf("%d unsuccessful responses on record, error %v, want only the new one", unsuccessful, err)
	}
}

func TestEnablingCannotSkipAPause(t *testing.T) {
	i := newIsolation(t, 1)
	i.exec(`UPDATE endpoints SET pauses = 2, resume_at = now() + interval '1 minute'`)
	if e, err := i.EnableEndpoint(context.Background(), "acme", i.endpoint().ID); err != nil || e.Status != "paused" {
		t.Errorf("got %+v, error %v, want it still paused", e, err)
	}
}

func TestReplayRangeReplaysOnlyThatRange(t *testing.T) {
	i := newIsolation(t, 4)
	base := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	i.exec(`UPDATE deliveries SET state = 'failed', failure_reason = 'x', attempts_used = 8,
		failed_at = $1::timestamptz + (id - (SELECT min(id) FROM deliveries)) * interval '1 hour'`, base)
	n, err := i.ReplayRange(context.Background(), "acme", i.endpoint().ID, base.Add(time.Hour), base.Add(3*time.Hour))
	if err != nil || n != 2 {
		t.Errorf("replayed %d, error %v, want the 2 in the range", n, err)
	}
	if got := i.count(`state = 'waiting' AND attempts_used = 0`); got != 2 {
		t.Errorf("%d have fresh attempts, want 2", got)
	}
}

// Both take locks on the same endpoint. Neither should make the other fail.
func TestIntakeAndDeliveryDoNotDeadlock(t *testing.T) {
	i := newIsolation(t, 50)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	check := func(err error) {
		if err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	}
	for range 4 {
		wg.Go(func() {
			for ctx.Err() == nil {
				_, _, err := i.AcceptEvent(ctx, "acme", uuid.NewString(), "a", []byte("1"))
				check(err)
			}
		})
		wg.Go(func() {
			for ctx.Err() == nil {
				ids, err := i.QueueDue(ctx, store.Limits{Queue: 100, Endpoint: 50, Slow: 1000}, minute)
				check(err)
				check(i.FailDisabled(ctx))
				claims, err := i.Claim(ctx, ids[:min(len(ids), 10)], 1000, minute)
				check(err)
				for n, c := range claims {
					outcome := store.Succeeded
					if n%3 == 0 {
						outcome = store.Failed
					}
					_, err := i.Finish(ctx, c, store.Result{Outcome: outcome}, retryNow)
					check(err)
				}
				check(i.Unqueue(ctx, ids[min(len(ids), 10):]))
			}
		})
	}
	wg.Wait()
}
