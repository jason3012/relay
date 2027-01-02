// Command relay runs one of Relay's components.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jason3012/relay/internal/api"
	"github.com/jason3012/relay/internal/health"
	"github.com/jason3012/relay/internal/metrics"
	"github.com/jason3012/relay/internal/netguard"
	"github.com/jason3012/relay/internal/queue"
	"github.com/jason3012/relay/internal/retry"
	"github.com/jason3012/relay/internal/scheduler"
	"github.com/jason3012/relay/internal/store"
	"github.com/jason3012/relay/internal/worker"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log, os.Args[1:]); err != nil {
		log.Error("relay stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, args []string) error {
	commands := map[string]func(context.Context, *slog.Logger, *store.Store) error{
		"migrate":   func(ctx context.Context, _ *slog.Logger, s *store.Store) error { return s.Migrate(ctx) },
		"api":       runAPI,
		"scheduler": runScheduler,
		"worker":    runWorker,
	}
	if len(args) != 1 || commands[args[0]] == nil {
		return errors.New("usage: relay migrate|api|scheduler|worker")
	}
	databaseURL := os.Getenv("RELAY_DATABASE_URL")
	if databaseURL == "" {
		return errors.New("RELAY_DATABASE_URL is not set")
	}
	open := store.Open
	if args[0] == "scheduler" || args[0] == "worker" {
		open = store.OpenForDelivery
	}
	s, err := open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer s.Close()
	if addr := os.Getenv("RELAY_METRICS_ADDR"); addr != "" {
		go metrics.Serve(ctx, addr, log)
	}
	return commands[args[0]](ctx, log, s)
}

func runAPI(ctx context.Context, log *slog.Logger, s *store.Store) error {
	key := os.Getenv("RELAY_API_KEY")
	if len(key) < 16 {
		return errors.New("RELAY_API_KEY must be at least 16 characters")
	}
	guard, err := newGuard(log)
	if err != nil {
		return err
	}
	addr := os.Getenv("RELAY_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	server := &http.Server{
		Handler:           api.New(s, key, guard, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Info("api listening", "addr", listener.Addr().String())

	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return server.Shutdown(shutdown)
}

func runScheduler(ctx context.Context, log *slog.Logger, s *store.Store) error {
	var e env
	clock, limit := e.clock(), e.endpointLimit()
	sched := &scheduler.Scheduler{
		Store: s,
		Log:   log,
		Rules: rules(clock, limit),
		Limits: store.Limits{
			Queue:    e.positiveInt("RELAY_QUEUE_CAP", 1000),
			Endpoint: limit,
			Slow:     e.slowLimit(),
		},
		QueueTimeout: e.duration("RELAY_QUEUE_TIMEOUT", 30*time.Second),
	}
	if e.err != nil {
		return e.err
	}
	var err error
	if sched.Queue, err = openQueue(ctx); err != nil {
		return err
	}
	log.Info("scheduler running", "clock_speed", float64(clock))
	sched.Run(ctx)
	return nil
}

func runWorker(ctx context.Context, log *slog.Logger, s *store.Store) error {
	var e env
	clock := e.clock()
	w := &worker.Worker{
		Store:       s,
		Log:         log,
		Clock:       clock,
		Rules:       rules(clock, e.endpointLimit()),
		Concurrency: e.positiveInt("RELAY_CONCURRENCY", 200),
		SlowLimit:   e.slowLimit(),
		Timeout:     e.duration("RELAY_TIMEOUT", 15*time.Second),
		Lease:       e.duration("RELAY_LEASE", 30*time.Second),
	}
	if e.err != nil {
		return e.err
	}
	if w.Lease <= w.Timeout {
		return errors.New("RELAY_LEASE must be longer than RELAY_TIMEOUT")
	}
	var err error
	if w.Guard, err = newGuard(log); err != nil {
		return err
	}
	if w.Queue, err = openQueue(ctx); err != nil {
		return err
	}
	log.Info("worker running", "clock_speed", float64(w.Clock))
	w.Run(ctx)
	return nil
}

func rules(clock retry.Clock, endpointLimit int) store.Rules {
	return store.Rules{
		RetryWait: clock.Wait,
		Health:    health.Policy{Limit: endpointLimit, Shorten: clock.Shorten},
	}
}

func newGuard(log *slog.Logger) (netguard.Guard, error) {
	const name = "RELAY_ALLOW_PRIVATE_ADDRESSES"
	guard, err := netguard.New(os.Getenv(name))
	if err != nil {
		return guard, fmt.Errorf("%s: %w", name, err)
	}
	if guard.HasExceptions() {
		log.Warn("private addresses are allowed, which is unsafe outside tests and demos", "ranges", os.Getenv(name))
	}
	return guard, nil
}

func openQueue(ctx context.Context) (*queue.Queue, error) {
	name := os.Getenv("RELAY_QUEUE_NAME")
	if name == "" {
		name = "relay-deliveries"
	}
	q, err := queue.Open(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("open queue: %w", err)
	}
	return q, nil
}

// env reads settings and keeps the first problem it finds.
type env struct{ err error }

func (e *env) fail(name, want string) {
	if e.err == nil {
		e.err = fmt.Errorf("%s must be %s", name, want)
	}
}

func (e *env) positiveInt(name string, fallback int) int {
	v := os.Getenv(name)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		e.fail(name, "a whole number above 0")
	}
	return n
}

func (e *env) duration(name string, fallback time.Duration) time.Duration {
	v := os.Getenv(name)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		e.fail(name, "a length of time such as 30s")
	}
	return d
}

func (e *env) endpointLimit() int { return e.positiveInt("RELAY_ENDPOINT_LIMIT", 10) }

func (e *env) slowLimit() int { return e.positiveInt("RELAY_SLOW_LIMIT", 100) }

func (e *env) clock() retry.Clock {
	v := os.Getenv("RELAY_CLOCK_SPEED")
	if v == "" {
		return 1
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || !(n >= 1 && n <= 1e6) {
		e.fail("RELAY_CLOCK_SPEED", "a number from 1 to 1000000")
	}
	return retry.Clock(n)
}
