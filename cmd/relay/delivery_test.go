package main_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jason3012/relay/internal/signing"
	"github.com/jason3012/relay/internal/store"
)

func TestDeliversSignedEvent(t *testing.T) {
	r := newRelay(t, nil)
	rec := newReceiver(t, nil)
	secret := r.endpoint(rec.URL)
	r.start("scheduler")
	r.start("worker")
	ids := r.send(1)
	r.waitForState(ids, "succeeded")

	got := rec.all()
	if len(got) != 1 || got[0].id != ids[0] {
		t.Fatalf("got %d requests, want one for event %s", len(got), ids[0])
	}
	if !strings.HasPrefix(got[0].body, `{"type":"invoice.paid","timestamp":"`) || !strings.HasSuffix(got[0].body, `"data":{"n": 0}}`) {
		t.Errorf("unexpected body %s", got[0].body)
	}
	seconds, _ := strconv.ParseInt(got[0].header.Get("webhook-timestamp"), 10, 64)
	if age := time.Since(time.Unix(seconds, 0)); age < 0 || age > time.Minute {
		t.Errorf("timestamp is %v old", age)
	}
	want := http.Header{}
	if err := signing.SetHeaders(want, secret, ids[0], time.Unix(seconds, 0), []byte(got[0].body)); err != nil {
		t.Fatal(err)
	}
	if got[0].header.Get("webhook-signature") != want.Get("webhook-signature") {
		t.Error("the signature does not match the body")
	}
	d := r.delivery(ids[0])
	if len(d.Attempts) != 1 || d.Attempts[0].Outcome != store.Succeeded || d.Attempts[0].StatusCode != 200 {
		t.Errorf("unexpected record %+v", d)
	}
}

func TestRetriesWithSameIDAndBodyUntilSuccess(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CLOCK_SPEED": "2000"})
	rec := newReceiver(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n < 4 {
			w.WriteHeader(500)
		}
	})
	r.endpoint(rec.URL)
	r.start("scheduler")
	r.start("worker")
	ids := r.send(1)
	r.waitForState(ids, "succeeded")
	got := rec.all()
	if len(got) != 4 {
		t.Fatalf("got %d requests, want 4", len(got))
	}
	for _, req := range got {
		if req.id != ids[0] || req.body != got[0].body {
			t.Errorf("a retry changed the ID or body: %+v", req)
		}
	}
}

func TestStopsAfterEightAttemptsAndKeepsTheDelivery(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CLOCK_SPEED": "50000"})
	rec := newReceiver(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	r.endpoint(rec.URL)
	r.start("scheduler")
	r.start("worker")
	ids := r.send(1)
	r.waitForState(ids, "failed")
	time.Sleep(500 * time.Millisecond)
	d := r.delivery(ids[0])
	if n := len(rec.all()); n != 8 || len(d.Attempts) != 8 || d.FailureReason != "attempts ran out" {
		t.Errorf("got %d requests and %+v, want 8 attempts", n, d)
	}
}

func TestRedirectsTimeoutsAndRefusedConnectionsAreFailures(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_TIMEOUT": "300ms"})
	target := newReceiver(t, nil)
	redirect := newReceiver(t, func(_ int, w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) })
	slow := newReceiver(t, func(_ int, _ http.ResponseWriter, r *http.Request) { sleep(r.Context(), 5*time.Second) })
	closed := newReceiver(t, nil)
	closed.Close()
	for _, url := range []string{redirect.URL, slow.URL, closed.URL} {
		r.endpoint(url)
	}
	r.start("scheduler")
	r.start("worker")
	id := r.send(1)[0]

	deadline := time.Now().Add(15 * time.Second)
	for {
		_, deliveries, err := r.store.GetEvent(t.Context(), "acme", id)
		if err != nil {
			t.Fatal(err)
		}
		failed := 0
		for _, d := range deliveries {
			if d.State == "waiting" && len(d.Attempts) == 1 && d.Attempts[0].Outcome == store.Failed && d.Attempts[0].Error != "" {
				failed++
			}
		}
		if failed == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("want 3 failed first attempts, got %+v", deliveries)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := len(target.all()); n != 0 {
		t.Errorf("followed a redirect %d times", n)
	}
}

// The worst moment to crash: the endpoint answered 200, and the worker dies
// before it can record that. The event must arrive again with the same ID.
func TestWorkerKilledAfterSendingBeforeRecording(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CLOCK_SPEED": "50"})
	conn, err := pgx.Connect(t.Context(), r.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())

	// Locking the delivery before answering holds the worker at exactly the
	// point between receiving the 200 and recording it.
	var lock pgx.Tx
	rec := newReceiver(t, func(n int, _ http.ResponseWriter, _ *http.Request) {
		if n > 1 {
			return
		}
		if lock, err = conn.Begin(t.Context()); err != nil {
			t.Error(err)
			return
		}
		if _, err := lock.Exec(t.Context(), `SELECT FROM deliveries FOR UPDATE`); err != nil {
			t.Error(err)
		}
	})
	r.endpoint(rec.URL)
	r.start("scheduler")
	worker := r.start("worker")
	ids := r.send(1)

	admin, err := pgx.Connect(t.Context(), r.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context())
	const recording = `FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%UPDATE attempts%'`
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var blocked int
		if err := admin.QueryRow(t.Context(), `SELECT count(*) `+recording).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker never tried to record its result")
		}
	}
	worker.kill()
	// Postgres would still finish the dead worker's blocked statement.
	if _, err := admin.Exec(t.Context(), `SELECT pg_terminate_backend(pid) `+recording); err != nil {
		t.Fatal(err)
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if d := r.delivery(ids[0]); d.State != "sending" || d.Attempts[0].Outcome != "" {
		t.Fatalf("the result was recorded after all: %+v", d)
	}

	r.start("worker")
	r.waitForState(ids, "succeeded")
	if got := rec.counts()[ids[0]]; got != 2 {
		t.Errorf("the endpoint received the event %d times, want 2 with the same ID", got)
	}
	d := r.delivery(ids[0])
	if len(d.Attempts) != 2 || d.Attempts[0].Outcome != store.Unknown || d.Attempts[1].Outcome != store.Succeeded || d.AttemptsUsed != 2 {
		t.Errorf("want an unknown attempt then a successful one, got %+v", d)
	}
}

func TestNothingIsLostWhenProcessesAreKilledRepeatedly(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CLOCK_SPEED": "50", "RELAY_ENDPOINT_LIMIT": "50", "RELAY_TIMEOUT": "500ms", "RELAY_LEASE": "1s"})
	rec := newReceiver(t, func(_ int, _ http.ResponseWriter, r *http.Request) { sleep(r.Context(), 20*time.Millisecond) })
	r.endpoint(rec.URL)
	ids := r.send(1500)
	for range 5 {
		scheduler, worker := r.start("scheduler"), r.start("worker")
		time.Sleep(300 * time.Millisecond)
		worker.kill()
		scheduler.kill()
	}
	r.start("scheduler")
	r.start("worker")
	r.waitForState(ids, "succeeded")
	counts, duplicates := rec.counts(), 0
	for _, id := range ids {
		if counts[id] == 0 {
			t.Errorf("event %s never arrived", id)
		}
		duplicates += counts[id] - 1
	}
	t.Logf("%d events delivered, %d duplicates", len(ids), duplicates)
}

func TestStoppedWorkerFinishesWhatItStarted(t *testing.T) {
	r := newRelay(t, nil)
	started := make(chan struct{}, 1)
	rec := newReceiver(t, func(_ int, _ http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		sleep(r.Context(), 500*time.Millisecond)
	})
	r.endpoint(rec.URL)
	r.start("scheduler")
	worker := r.start("worker")
	ids := r.send(1)
	<-started
	worker.terminate()
	if d := r.delivery(ids[0]); d.State != "succeeded" || len(d.Attempts) != 1 {
		t.Errorf("got %+v, want the attempt finished and recorded", d)
	}
}

// With no workers the backlog stays in Postgres, and waiting longer than the
// queue timeout does not add messages for deliveries that already have one.
func TestBacklogStaysCappedWithoutRepeatQueuing(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_QUEUE_CAP": "20", "RELAY_ENDPOINT_LIMIT": "100", "RELAY_QUEUE_TIMEOUT": "300ms"})
	rec := newReceiver(t, nil)
	r.endpoint(rec.URL)
	ids := r.send(60)
	r.start("scheduler")
	time.Sleep(2 * time.Second)
	depth, err := r.queue().Depth(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if depth != 20 {
		t.Errorf("queue holds %d messages, want the cap of 20", depth)
	}
	r.start("worker")
	r.waitForState(ids, "succeeded")
	if n := len(rec.all()); n != 60 {
		t.Errorf("got %d requests for 60 events", n)
	}
}

func TestLosingTheWholeQueueLosesNothing(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_ENDPOINT_LIMIT": "100"})
	rec := newReceiver(t, nil)
	r.endpoint(rec.URL)
	ids := r.send(50)
	r.start("scheduler")
	q := r.queue()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if depth, _ := q.Depth(t.Context()); depth == 50 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the deliveries were never queued")
		}
	}
	r.deleteQueue()
	r.start("worker")
	r.waitForState(ids, "succeeded")
	if got := fmt.Sprint(len(rec.counts())); got != "50" {
		t.Errorf("%s of 50 events arrived", got)
	}
}
