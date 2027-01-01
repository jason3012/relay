package main_test

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// proxy forwards connections until told to freeze the open ones. Frozen
// connections stay open and carry nothing. New ones work.
type proxy struct {
	addr string
	mu   sync.Mutex
	// frozen is closed to freeze the connections opened so far.
	frozen chan struct{}
}

func newProxy(t *testing.T, target string) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{addr: listener.Addr().String(), frozen: make(chan struct{})}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				client.Close()
				continue
			}
			p.mu.Lock()
			frozen := p.frozen
			p.mu.Unlock()
			pipe := func(to, from net.Conn) {
				buffer := make([]byte, 32<<10)
				for {
					n, err := from.Read(buffer)
					select {
					case <-frozen:
						<-done
					default:
					}
					if _, writeErr := to.Write(buffer[:n]); err != nil || writeErr != nil {
						break
					}
				}
				to.Close()
				from.Close()
			}
			go pipe(client, server)
			go pipe(server, client)
		}
	}()
	return p
}

func (p *proxy) freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	close(p.frozen)
	p.frozen = make(chan struct{})
}

func TestRecoversFromFrozenConnections(t *testing.T) {
	r := newRelay(t, nil)
	db, err := url.Parse(r.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	toDB := newProxy(t, db.Host)
	db.Host = toDB.addr
	sqsURL, _ := url.Parse(os.Getenv("AWS_ENDPOINT_URL_SQS"))
	toSQS := newProxy(t, sqsURL.Host)
	r.env = append(r.env, "RELAY_DATABASE_URL="+db.String(), "AWS_ENDPOINT_URL_SQS=http://"+toSQS.addr)

	rec := newReceiver(t, nil)
	r.endpoint(rec.URL)
	r.start("scheduler")
	r.start("worker")
	r.waitForState(r.send(5), "succeeded")
	toDB.freeze()
	toSQS.freeze()
	r.waitForState(r.send(5), "succeeded")
}

// A 101 answer turns the connection into a raw stream that no timeout covers.
func TestSwitchingProtocolsCannotJamAWorker(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_CONCURRENCY": "2", "RELAY_TIMEOUT": "500ms"})
	hostile := newReceiver(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		t.Cleanup(func() { conn.Close() })
		io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
	})
	r.endpoint(hostile.URL)
	ids := r.send(6)
	r.start("scheduler")
	worker := r.start("worker")
	for _, id := range ids {
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			d := r.delivery(id)
			if len(d.Attempts) > 0 && d.Attempts[0].StatusCode == 101 && d.Attempts[0].Outcome == "failed" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the worker is jammed: %+v", d)
			}
		}
	}
	worker.terminate()
}

// The lease is the only limit on recording a result. This outage is longer than
// the lease minus the request timeout.
func TestResultSurvivesAnOutageShorterThanTheLease(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_TIMEOUT": "4s", "RELAY_LEASE": "6s"})
	conn, err := pgx.Connect(t.Context(), r.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	defer func() { <-released; conn.Close(t.Context()) }()
	rec := newReceiver(t, func(n int, _ http.ResponseWriter, _ *http.Request) {
		if n > 1 {
			return
		}
		tx, err := conn.Begin(t.Context())
		if err == nil {
			_, err = tx.Exec(t.Context(), `SELECT FROM deliveries FOR UPDATE`)
		}
		if err != nil {
			t.Error(err)
			close(released)
			return
		}
		time.AfterFunc(3*time.Second, func() {
			defer close(released)
			// Without this, Postgres would still finish a statement whose
			// client gave up, and the test would pass for the wrong reason.
			if _, err := tx.Exec(t.Context(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'`); err != nil {
				t.Error(err)
			}
			tx.Rollback(t.Context())
		})
	})
	r.endpoint(rec.URL)
	r.start("scheduler")
	r.start("worker")
	ids := r.send(1)
	r.waitForState(ids, "succeeded")
	if d := r.delivery(ids[0]); len(d.Attempts) != 1 || d.Attempts[0].Outcome != "succeeded" {
		t.Errorf("the successful attempt was lost: %+v", d)
	}
}
