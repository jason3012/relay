package main_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jason3012/relay/internal/store"
)

func (r *relay) endpointStatus(i int) store.Endpoint {
	r.t.Helper()
	endpoints, err := r.store.ListEndpoints(r.t.Context(), "acme")
	if err != nil {
		r.t.Fatal(err)
	}
	return endpoints[i]
}

func (r *relay) eventually(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("gave up waiting for: %s", what)
		}
	}
}

// One worker with few slots, one endpoint that never answers in time and has a
// large backlog, and one healthy endpoint.
func TestSlowEndpointDoesNotDelayAHealthyOne(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CONCURRENCY": "8", "RELAY_ENDPOINT_LIMIT": "4", "RELAY_QUEUE_CAP": "20"})
	var now, most atomic.Int32
	slow := newReceiver(t, func(_ int, _ http.ResponseWriter, r *http.Request) {
		if n := now.Add(1); n > most.Load() {
			most.Store(n)
		}
		sleep(r.Context(), 1500*time.Millisecond)
		now.Add(-1)
	})
	r.endpoint(slow.URL)
	r.send(300)
	r.start("scheduler")
	r.start("worker")
	r.eventually("the slow endpoint to be busy", func() bool { return now.Load() == 4 })

	healthy := newReceiver(t, nil)
	if _, err := r.store.PutCustomer(t.Context(), "globex", "Globex"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.store.CreateEndpoint(t.Context(), "globex", healthy.URL, []string{"*"}); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	for i := range 40 {
		if _, _, err := r.store.AcceptEvent(t.Context(), "globex", fmt.Sprint(i), "a", []byte("1")); err != nil {
			t.Fatal(err)
		}
	}
	r.eventually("the healthy endpoint to get everything", func() bool { return len(healthy.all()) == 40 })
	// 40 deliveries, 4 at a time, one scheduler round each, take about a second.
	// Behind the backlog they would take nearly two minutes.
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("the healthy endpoint waited %v", took)
	}
	if most.Load() > 4 {
		t.Errorf("the slow endpoint got %d requests at once, want at most 4", most.Load())
	}
}

func TestPausedEndpointIsTestedThenResumes(t *testing.T) {
	// A pause of 1 minute lasts 600ms.
	r := newRelay(t, map[string]string{"RELAY_CLOCK_SPEED": "100"})
	var healthy atomic.Bool
	rec := newReceiver(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(500)
		}
	})
	r.endpoint(rec.URL)
	ids := r.send(40)
	r.start("scheduler")
	r.start("worker")
	r.eventually("a pause", func() bool { return r.endpointStatus(0).Status == "paused" })
	r.eventually("two failed tests", func() bool {
		tests := 0
		for _, id := range ids {
			for _, a := range r.delivery(id).Attempts {
				if a.Test && a.Outcome == store.Failed {
					tests++
				}
			}
		}
		return tests >= 2
	})
	// At most 10 in a row plus those already in progress, then one per pause.
	if n := len(rec.all()); n > 25 {
		t.Errorf("a broken endpoint got %d requests, want about 20", n)
	}
	healthy.Store(true)
	r.waitForState(ids, "succeeded")
	if got := r.endpointStatus(0).Status; got != "enabled" {
		t.Errorf("status is %s after recovering", got)
	}
	for _, id := range ids {
		d, counted := r.delivery(id), 0
		for _, a := range d.Attempts {
			if !a.Test || a.Outcome == store.Succeeded {
				counted++
			}
		}
		if d.AttemptsUsed != counted {
			t.Errorf("used %d attempts, want %d: failed tests must not count: %+v", d.AttemptsUsed, counted, d)
		}
	}
}

func TestRetryLaterHoldsTheWholeEndpoint(t *testing.T) {
	// The endpoint asks for 100 seconds, which last one.
	r := newRelay(t, map[string]string{"RELAY_CLOCK_SPEED": "100", "RELAY_ENDPOINT_LIMIT": "1"})
	var asked atomic.Int64
	rec := newReceiver(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			asked.Store(time.Now().UnixMilli())
			w.Header().Set("Retry-After", "100")
			w.WriteHeader(429)
		} else if waited := time.Now().UnixMilli() - asked.Load(); waited < 950 {
			t.Errorf("request %d came after %dms, want 1s", n, waited)
		}
	})
	r.endpoint(rec.URL)
	ids := r.send(5)
	r.start("scheduler")
	r.start("worker")
	r.waitForState(ids, "succeeded")
	first := r.delivery(ids[0])
	if len(first.Attempts) != 2 || first.Attempts[0].Outcome != store.RetryLater || first.AttemptsUsed != 2 {
		t.Errorf("got %+v, want one retry-later attempt that counts", first)
	}
	for _, id := range ids[1:] {
		if d := r.delivery(id); d.AttemptsUsed != 1 {
			t.Errorf("waiting used up attempts: %+v", d)
		}
	}
}

func TestDisabledAfterFiveDaysThenEnabledAndReplayed(t *testing.T) {
	// Five days last 4.3 seconds.
	r := newRelay(t, map[string]string{"RELAY_CLOCK_SPEED": "100000"})
	var healthy atomic.Bool
	rec := newReceiver(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(500)
		}
	})
	r.endpoint(rec.URL)
	began := time.Now()
	ids := r.send(30)
	r.start("scheduler")
	r.start("worker")
	// Enough of a backlog that the endpoint is still failing after five days.
	stop := make(chan struct{})
	go func() {
		defer close(stop)
		for range 60 {
			if r.endpointStatus(0).Status == "disabled" {
				return
			}
			ids = append(ids, r.send(2)...)
			time.Sleep(200 * time.Millisecond)
		}
	}()
	<-stop
	if e := r.endpointStatus(0); e.Status != "disabled" || e.DisabledReason != "no successful delivery for 5 days" {
		t.Fatalf("got %+v, want it disabled", e)
	}
	if took := time.Since(began); took < 4300*time.Millisecond {
		t.Errorf("disabled after %v, want at least 4.3s", took)
	}
	r.waitForState(ids, "failed")
	late := r.send(1)
	if d := r.delivery(late[0]); d.State != "failed" || d.FailureReason != "endpoint disabled" || len(d.Attempts) != 0 {
		t.Errorf("an event for a disabled endpoint got %+v", d)
	}
	ids = append(ids, late...)

	endpoint, sent := r.endpointStatus(0).ID, len(rec.all())
	if _, err := r.store.ReplayRange(t.Context(), "acme", endpoint, began, time.Now().Add(time.Hour)); err != store.ErrDisabled {
		t.Errorf("replaying to a disabled endpoint gave %v", err)
	}
	healthy.Store(true)
	if _, err := r.store.EnableEndpoint(t.Context(), "acme", endpoint); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := len(rec.all()); n != sent {
		t.Errorf("enabling sent %d deliveries by itself", n-sent)
	}
	n, err := r.store.ReplayRange(t.Context(), "acme", endpoint, began.Add(-time.Second), time.Now().Add(time.Hour))
	if err != nil || int(n) != len(ids) {
		t.Errorf("replayed %d, error %v, want %d", n, err, len(ids))
	}
	r.waitForState(ids, "succeeded")
	counts := rec.counts()
	for _, id := range ids {
		if counts[id] == 0 {
			t.Errorf("event %s never arrived under its own ID", id)
		}
	}
	if d := r.delivery(late[0]); d.AttemptsUsed != 1 {
		t.Errorf("a replay should start with fresh attempts: %+v", d)
	}
}

func TestDisableEnableAndReplayThroughTheAPI(t *testing.T) {
	r := newRelay(t, nil)
	rec := newReceiver(t, nil)
	r.endpoint(rec.URL)
	if _, err := r.store.PutCustomer(t.Context(), "globex", "Globex"); err != nil {
		t.Fatal(err)
	}
	api := r.start("api")
	r.start("scheduler")
	r.start("worker")
	endpoint := "/v1/customers/acme/endpoints/" + r.endpointStatus(0).ID
	call := func(want int, method, path, body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(method, "http://"+api.addr+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != want {
			t.Fatalf("%s %s: got %d %v, want %d", method, path, res.StatusCode, out, want)
		}
		return out
	}
	if got := call(200, "POST", endpoint+"/disable", ""); got["status"] != "disabled" {
		t.Errorf("got %v", got)
	}
	id := r.send(1)[0]
	failed := call(200, "GET", endpoint+"/failed", "")["deliveries"].([]any)
	if len(failed) != 1 || failed[0].(map[string]any)["event_id"] != id {
		t.Fatalf("got failed deliveries %v, want event %s", failed, id)
	}
	replay := fmt.Sprintf("/deliveries/%v/replay", failed[0].(map[string]any)["id"])
	call(409, "POST", "/v1/customers/acme"+replay, "")
	call(200, "POST", endpoint+"/enable", "")
	call(404, "POST", "/v1/customers/globex"+replay, "")
	call(202, "POST", "/v1/customers/acme"+replay, "")
	r.waitForState([]string{id}, "succeeded")
	call(409, "POST", "/v1/customers/acme"+replay, "")

	other := "/v1/customers/globex/endpoints/" + r.endpointStatus(0).ID
	everything := `{"from":"2000-01-01T00:00:00Z","to":"2100-01-01T00:00:00Z"}`
	call(404, "POST", other+"/disable", "")
	call(404, "GET", other+"/failed", "")
	call(404, "POST", other+"/replay", everything)
	call(400, "POST", endpoint+"/replay", `{}`)
	call(400, "GET", endpoint+"/failed?before=x", "")
	if got := call(202, "POST", endpoint+"/replay", everything); got["replayed"] != 0.0 {
		t.Errorf("replayed %v, want none", got)
	}
}
