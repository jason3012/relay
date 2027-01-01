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
	"syscall"
	"time"

	"github.com/jason3012/relay/internal/api"
	"github.com/jason3012/relay/internal/store"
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
		"migrate": func(ctx context.Context, _ *slog.Logger, s *store.Store) error { return s.Migrate(ctx) },
		"api":     runAPI,
	}
	if len(args) != 1 || commands[args[0]] == nil {
		return errors.New("usage: relay migrate|api")
	}
	databaseURL := os.Getenv("RELAY_DATABASE_URL")
	if databaseURL == "" {
		return errors.New("RELAY_DATABASE_URL is not set")
	}
	s, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer s.Close()
	return commands[args[0]](ctx, log, s)
}

func runAPI(ctx context.Context, log *slog.Logger, s *store.Store) error {
	key := os.Getenv("RELAY_API_KEY")
	if len(key) < 16 {
		return errors.New("RELAY_API_KEY must be at least 16 characters")
	}
	addr := os.Getenv("RELAY_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	server := &http.Server{
		Handler:           api.New(s, key, log),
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
