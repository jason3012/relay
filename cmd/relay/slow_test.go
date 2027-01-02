package main_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// customer adds a customer with one endpoint, and returns what sends it events.
func (r *relay) customer(name, url string) (send func()) {
	r.t.Helper()
	if _, err := r.store.PutCustomer(r.t.Context(), name, name); err != nil {
		r.t.Fatal(err)
	}
	if _, _, err := r.store.CreateEndpoint(r.t.Context(), name, url, []string{"*"}); err != nil {
		r.t.Fatal(err)
	}
	n := 0
	return func() {
		r.t.Helper()
		n++
		if _, _, err := r.store.AcceptEvent(r.t.Context(), name, fmt.Sprint(n), "a", []byte("1")); err != nil {
			r.t.Fatal(err)
		}
	}
}

// answersAfter is an endpoint that answers correctly, but late.
func answersAfter(t *testing.T, d time.Duration) *receiver {
	return newReceiver(t, func(_ int, _ http.ResponseWriter, r *http.Request) { sleep(r.Context(), d) })
}

// waitFor is eventually with a limit that matters to the test. It returns how
// long it took since began.
func waitFor(t *testing.T, what string, began time.Time, limit time.Duration, done func() bool) time.Duration {
	t.Helper()
	for !done() {
		if time.Since(began) > limit {
			t.Fatalf("%s took longer than %v", what, limit)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Since(began)
}

// Eight endpoints that nobody knows to be slow take one slot each, which is every
// slot, and more of their deliveries are queued behind them. Healthy deliveries
// must get through then, and for as long as the slow traffic lasts.
//
// This is as much as the design promises. Endpoints that are first seen once the
// long slots are full can hold the quick ones until somebody answers.
func TestManySlowEndpointsDoNotDelayAHealthyOne(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CONCURRENCY": "8", "RELAY_SLOW_LIMIT": "4",
		"RELAY_TIMEOUT": "6s", "RELAY_LEASE": "8s", "RELAY_QUEUE_TIMEOUT": "5s"})
	var running atomic.Int32
	slow := newReceiver(t, func(_ int, _ http.ResponseWriter, r *http.Request) {
		running.Add(1)
		sleep(r.Context(), 5*time.Second)
		running.Add(-1)
	})
	var sendSlow []func()
	for i := range 8 {
		sendSlow = append(sendSlow, r.customer(fmt.Sprint("slow-", i), slow.URL))
	}
	healthy := newReceiver(t, nil)
	send := r.customer("healthy", healthy.URL)
	r.start("scheduler")
	r.start("worker")
	for _, send := range sendSlow {
		send()
	}
	r.eventually("slow requests to fill every slot", func() bool { return running.Load() == 8 })
	for range 9 {
		for _, send := range sendSlow {
			send()
		}
	}

	for sent := 1; sent <= 40; sent++ {
		began := time.Now()
		send()
		waitFor(t, fmt.Sprintf("healthy delivery %d", sent), began, 2*time.Second, func() bool { return len(healthy.all()) == sent })
		time.Sleep(time.Until(began.Add(200 * time.Millisecond)))
	}
	if len(slow.all()) <= 8 {
		t.Error("the slow endpoints got no further deliveries")
	}
}

// One slot. The slow endpoint's row stays locked, so its mark can't be saved. If
// the slot were freed first, another of its deliveries could start unnoticed. If
// the worker kept trying, the slot would never be freed.
func TestTheMarkComesBeforeTheSlotIsFreedAndMayFail(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CONCURRENCY": "1", "RELAY_TIMEOUT": "6s", "RELAY_LEASE": "8s"})
	slow, healthy := answersAfter(t, 5*time.Second), newReceiver(t, nil)
	r.customer("slow", slow.URL)()
	send := r.customer("healthy", healthy.URL)
	r.start("scheduler")
	r.start("worker")
	r.eventually("the slow request to start", func() bool { return len(slow.all()) == 1 })
	began := time.Now()

	conn, err := pgx.Connect(t.Context(), r.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `SELECT FROM endpoints WHERE customer_id = 'slow' FOR NO KEY UPDATE`); err != nil {
		t.Fatal(err)
	}
	send()
	took := waitFor(t, "the healthy delivery", began, 4*time.Second, func() bool { return len(healthy.all()) == 1 })
	if took < 1800*time.Millisecond {
		t.Errorf("the slot was free after %v, before the mark was saved or had failed", took)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Finish records what the mark could not.
	r.eventually("the endpoint to be marked", func() bool {
		var needed int
		err := conn.QueryRow(t.Context(), `SELECT quick_needed FROM endpoints WHERE customer_id = 'slow'`).Scan(&needed)
		return err == nil && needed == 10
	})
}

// One slot of each kind. The second long request finds no place, and must take
// the first one's as soon as it ends. The worker is then told to stop.
func TestALongRequestWaitsForAPlaceAndSurvivesAStop(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CONCURRENCY": "1", "RELAY_TIMEOUT": "9s", "RELAY_LEASE": "12s"})
	first, second, healthy := answersAfter(t, 3*time.Second), answersAfter(t, 8*time.Second), newReceiver(t, nil)
	sendFirst, sendSecond, sendHealthy := r.customer("first", first.URL), r.customer("second", second.URL), r.customer("healthy", healthy.URL)
	r.start("scheduler")
	worker := r.start("worker")
	sendFirst()
	r.eventually("the first request to start", func() bool { return len(first.all()) == 1 })
	began := time.Now()
	sendSecond()
	waitFor(t, "the second request", began, 2*time.Second, func() bool { return len(second.all()) == 1 })
	sendHealthy()
	took := waitFor(t, "the healthy delivery", began, 4500*time.Millisecond, func() bool { return len(healthy.all()) == 1 })
	if took < 2900*time.Millisecond {
		t.Errorf("the healthy delivery started after %v, while both slots were taken", took)
	}

	worker.terminate()
	conn, err := pgx.Connect(t.Context(), r.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var succeeded, attempts int
	if err := conn.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM deliveries WHERE state = 'succeeded'), (SELECT count(*) FROM attempts)`).Scan(&succeeded, &attempts); err != nil {
		t.Fatal(err)
	}
	if succeeded != 3 || attempts != 3 {
		t.Errorf("%d succeeded with %d attempts, want 3 and 3", succeeded, attempts)
	}
}
