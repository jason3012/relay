package main_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jason3012/relay/internal/store"
	"github.com/jason3012/relay/internal/testdb"
)

const apiKey = "test-key-0123456789"

// startAPI runs the real binary and returns its process and address.
func startAPI(t *testing.T, binary, databaseURL string) (*exec.Cmd, string) {
	t.Helper()
	cmd := exec.Command(binary, "api")
	cmd.Env = append(os.Environ(), "RELAY_DATABASE_URL="+databaseURL, "RELAY_API_KEY="+apiKey, "RELAY_ADDR=127.0.0.1:0")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	lines := bufio.NewScanner(stderr)
	for lines.Scan() {
		var line struct{ Msg, Addr string }
		if json.Unmarshal(lines.Bytes(), &line) == nil && line.Msg == "api listening" {
			go func() {
				for lines.Scan() {
				}
			}()
			return cmd, "http://" + line.Addr
		}
	}
	t.Fatal("the API exited before it started listening")
	return nil, ""
}

// Kills the API in the middle of a burst, several times. Every event it
// confirmed must be saved with its delivery.
func TestKilledAPILosesNoConfirmedEvent(t *testing.T) {
	ctx := context.Background()
	binary := filepath.Join(t.TempDir(), "relay")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	databaseURL := testdb.New(t)
	s, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutCustomer(ctx, "acme", "Acme"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateEndpoint(ctx, "acme", "https://example.com", []string{"*"}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var confirmed []string
	unconfirmed := 0
	for round := range 3 {
		cmd, url := startAPI(t, binary, databaseURL)
		var senders sync.WaitGroup
		for sender := range 20 {
			senders.Go(func() {
				for n := 0; ; n++ {
					body := fmt.Sprintf(`{"key":"%d-%d-%d","type":"a","data":%d}`, round, sender, n, n)
					req, _ := http.NewRequest("POST", url+"/v1/customers/acme/events", strings.NewReader(body))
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
		cmd.Process.Kill()
		senders.Wait()
	}
	if len(confirmed) < 100 {
		t.Fatalf("only %d events confirmed, too few to prove anything", len(confirmed))
	}
	t.Logf("%d events confirmed, %d requests cut off by a kill", len(confirmed), unconfirmed)

	lost := 0
	for _, id := range confirmed {
		_, deliveries, err := s.GetEvent(ctx, "acme", id)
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
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var halfSaved int
	err = conn.QueryRow(ctx, `SELECT count(*) FROM events WHERE id NOT IN (SELECT event_id FROM deliveries)`).Scan(&halfSaved)
	if err != nil {
		t.Fatal(err)
	}
	if halfSaved > 0 {
		t.Errorf("%d events were saved without their delivery", halfSaved)
	}
}
