package main_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/google/uuid"
	"github.com/jason3012/relay/internal/queue"
	"github.com/jason3012/relay/internal/store"
	"github.com/jason3012/relay/internal/testdb"
)

const apiKey = "test-key-0123456789"

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "relay")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "relay")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		fmt.Printf("build: %v\n%s", err, out)
		os.Exit(1)
	}
	for name, fallback := range map[string]string{
		"AWS_ENDPOINT_URL_SQS":  "http://localhost:9324",
		"AWS_REGION":            "us-east-1",
		"AWS_ACCESS_KEY_ID":     "test",
		"AWS_SECRET_ACCESS_KEY": "test",
	} {
		if os.Getenv(name) == "" {
			os.Setenv(name, fallback)
		}
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// relay runs Relay's real processes against their own database and queue.
type relay struct {
	t           *testing.T
	store       *store.Store
	databaseURL string
	queueName   string
	env         []string
}

func newRelay(t *testing.T, env map[string]string) *relay {
	t.Helper()
	t.Parallel()
	r := &relay{t: t, databaseURL: testdb.New(t), queueName: "test-" + uuid.NewString()}
	var err error
	if r.store, err = store.Open(t.Context(), r.databaseURL); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.store.Close)
	if err := r.store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.PutCustomer(t.Context(), "acme", "Acme"); err != nil {
		t.Fatal(err)
	}
	r.env = append(os.Environ(),
		"RELAY_DATABASE_URL="+r.databaseURL,
		"RELAY_API_KEY="+apiKey,
		"RELAY_ADDR=127.0.0.1:0",
		"RELAY_QUEUE_NAME="+r.queueName,
		"RELAY_ALLOW_PRIVATE_ADDRESSES=127.0.0.0/8",
		"RELAY_TIMEOUT=2s", "RELAY_LEASE=3s", "RELAY_QUEUE_TIMEOUT=1s")
	for k, v := range env {
		r.env = append(r.env, k+"="+v)
	}
	return r
}

func (r *relay) queue() *queue.Queue {
	r.t.Helper()
	q, err := queue.Open(r.t.Context(), r.queueName)
	if err != nil {
		r.t.Fatalf("SQS emulator is not reachable, run `make deps`: %v", err)
	}
	return q
}

type process struct {
	cmd    *exec.Cmd
	addr   string
	exited chan struct{}
}

func (p *process) kill()      { p.cmd.Process.Kill(); <-p.exited }
func (p *process) terminate() { p.cmd.Process.Signal(syscall.SIGTERM); <-p.exited }

// start runs a component and returns once it is ready.
func (r *relay) start(component string) *process {
	r.t.Helper()
	p := &process{cmd: exec.Command(binary, component), exited: make(chan struct{})}
	p.cmd.Env = r.env
	stderr, err := p.cmd.StderrPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	ready := make(chan string, 1)
	var output strings.Builder
	go func() {
		defer close(p.exited)
		for lines := bufio.NewScanner(stderr); lines.Scan(); {
			output.WriteString(lines.Text() + "\n")
			var line struct{ Msg, Addr string }
			json.Unmarshal(lines.Bytes(), &line)
			if strings.HasSuffix(line.Msg, "listening") || strings.HasSuffix(line.Msg, "running") {
				ready <- line.Addr
			}
		}
		p.cmd.Wait()
	}()
	r.t.Cleanup(func() {
		p.kill()
		if r.t.Failed() {
			r.t.Logf("%s output:\n%.4000s", component, output.String())
		}
	})
	select {
	case p.addr = <-ready:
	case <-p.exited:
		r.t.Fatalf("%s exited before it was ready:\n%s", component, output.String())
	}
	return p
}

func (r *relay) endpoint(url string) (secret string) {
	r.t.Helper()
	_, secret, err := r.store.CreateEndpoint(r.t.Context(), "acme", url, []string{"*"})
	if err != nil {
		r.t.Fatal(err)
	}
	return secret
}

func (r *relay) send(n int) (ids []string) {
	r.t.Helper()
	for i := range n {
		e, _, err := r.store.AcceptEvent(r.t.Context(), "acme", uuid.NewString(), "invoice.paid", fmt.Appendf(nil, `{"n": %d}`, i))
		if err != nil {
			r.t.Fatal(err)
		}
		ids = append(ids, e.ID)
	}
	return ids
}

func (r *relay) delivery(eventID string) store.Delivery {
	r.t.Helper()
	_, deliveries, err := r.store.GetEvent(r.t.Context(), "acme", eventID)
	if err != nil || len(deliveries) != 1 {
		r.t.Fatalf("event %s: got %d deliveries, error %v", eventID, len(deliveries), err)
	}
	return deliveries[0]
}

func (r *relay) waitForState(ids []string, state string) {
	r.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for _, id := range ids {
		for {
			d := r.delivery(id)
			if d.State == state {
				break
			}
			if time.Now().After(deadline) {
				r.t.Fatalf("event %s is %+v after 30s, want %s", id, d, state)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

type request struct {
	id     string
	header http.Header
	body   string
}

// receiver is a customer's endpoint that remembers what it was sent.
type receiver struct {
	*httptest.Server
	mu       sync.Mutex
	requests []request
}

func newReceiver(t *testing.T, answer func(n int, w http.ResponseWriter, r *http.Request)) *receiver {
	t.Helper()
	rec := &receiver{}
	rec.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.requests = append(rec.requests, request{r.Header.Get("webhook-id"), r.Header, string(body)})
		n := len(rec.requests)
		rec.mu.Unlock()
		if answer != nil {
			answer(n, w, r)
		}
	}))
	t.Cleanup(rec.Close)
	return rec
}

func (r *receiver) all() []request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]request(nil), r.requests...)
}

// counts returns how many times each event arrived.
func (r *receiver) counts() map[string]int {
	counts := map[string]int{}
	for _, req := range r.all() {
		counts[req.id]++
	}
	return counts
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// deleteQueue removes the queue and every message, as an emulator restart does.
func (r *relay) deleteQueue() {
	r.t.Helper()
	cfg, err := config.LoadDefaultConfig(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	client := sqs.NewFromConfig(cfg)
	out, err := client.GetQueueUrl(r.t.Context(), &sqs.GetQueueUrlInput{QueueName: &r.queueName})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := client.DeleteQueue(r.t.Context(), &sqs.DeleteQueueInput{QueueUrl: out.QueueUrl}); err != nil {
		r.t.Fatal(err)
	}
}
