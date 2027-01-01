// Package store keeps Relay's official record in Postgres.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("not found")

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	pool *pgxpool.Pool
}

// Open connects with commits that survive a Postgres crash.
func Open(ctx context.Context, url string) (*Store, error) { return open(ctx, url, "on") }

// OpenForDelivery connects without waiting for each commit to reach the disk,
// which makes recording results much faster. If Postgres crashes, it can forget
// the last moment of claims and results. Those deliveries are then tried again,
// or kept as failed after the last attempt, and no event is lost. Anything that confirms something to a person or an
// application must use Open.
func OpenForDelivery(ctx context.Context, url string) (*Store, error) { return open(ctx, url, "off") }

func open(ctx context.Context, url, synchronousCommit string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	// Set it every time, so that the server's default never decides.
	cfg.ConnConfig.RuntimeParams["synchronous_commit"] = synchronousCommit
	// Compiling queries pays off for long reports. Here it only adds delays.
	cfg.ConnConfig.RuntimeParams["jit"] = "off"
	// A process that vanishes in the middle of a transaction would otherwise
	// keep its locks, including the scheduler's, until the network gives up.
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "10s"
	// The default depends on the computer, and could use up what Postgres
	// allows once there are many workers.
	if !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns = 10
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

// DropIfFrozen closes every connection if err is a timeout. When one has frozen,
// the others usually have too, and each would cost its own timeout.
func (s *Store) DropIfFrozen(err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		s.pool.Reset()
	}
}

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Migrate applies every migration that has not run yet, in file name order.
func (s *Store) Migrate(ctx context.Context) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The lock keeps two processes that start together from both migrating.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7283001)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS migrations (name text PRIMARY KEY)`); err != nil {
			return err
		}
		for _, name := range files {
			tag, err := tx.Exec(ctx, `INSERT INTO migrations VALUES ($1) ON CONFLICT DO NOTHING`, name)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			sql, err := migrations.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		return nil
	})
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
