package main_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Kills the API in the middle of a burst, several times. Every event it
// confirmed must be saved with its delivery.
func TestKilledAPILosesNoConfirmedEvent(t *testing.T) {
	r := newRelay(t, nil)
	r.endpoint("https://example.com")

	var mu sync.Mutex
	var confirmed []string
	unconfirmed := 0
	for round := range 3 {
		api := r.start("api")
		var senders sync.WaitGroup
		for sender := range 20 {
			senders.Go(func() {
				for n := 0; ; n++ {
					body := fmt.Sprintf(`{"key":"%d-%d-%d","type":"a","data":%d}`, round, sender, n, n)
					req, _ := http.NewRequest("POST", "http://"+api.addr+"/v1/customers/acme/events", strings.NewReader(body))
					req.Header.Set("Authorization", "Bearer "+apiKey)
					res, err := http.DefaultClient.Do(req)
					var event struct{ ID string }
					if err == nil {
						err = json.NewDecoder(res.Body).Decode(&event)
						res.Body.Close()
					}
					mu.Lock()
					if err != nil || res.StatusCode != http.StatusCreated {
						unconfirmed++
						mu.Unlock()
						return
					}
					confirmed = append(confirmed, event.ID)
					mu.Unlock()
				}
			})
		}
		time.Sleep(300 * time.Millisecond)
		api.kill()
		senders.Wait()
	}
	if len(confirmed) < 100 {
		t.Fatalf("only %d events confirmed, too few to prove anything", len(confirmed))
	}
	t.Logf("%d events confirmed, %d requests cut off by a kill", len(confirmed), unconfirmed)

	lost := 0
	for _, id := range confirmed {
		_, deliveries, err := r.store.GetEvent(t.Context(), "acme", id)
		if err != nil || len(deliveries) != 1 {
			lost++
		}
	}
	if lost > 0 {
		t.Errorf("%d of %d confirmed events are missing or have no delivery", lost, len(confirmed))
	}

	// An unconfirmed event may be saved, but never without its delivery. The
	// application would resend it, be told it is a duplicate, and nobody would
	// ever deliver it.
	conn, err := pgx.Connect(t.Context(), r.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var halfSaved int
	err = conn.QueryRow(t.Context(), `SELECT count(*) FROM events WHERE id NOT IN (SELECT event_id FROM deliveries)`).Scan(&halfSaved)
	if err != nil {
		t.Fatal(err)
	}
	if halfSaved > 0 {
		t.Errorf("%d events were saved without their delivery", halfSaved)
	}
}
