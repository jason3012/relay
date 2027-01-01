package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type Outcome string

const (
	Succeeded Outcome = "succeeded"
	Failed    Outcome = "failed"
	// Unknown means the worker vanished after starting the attempt. The
	// endpoint may or may not have received the event.
	Unknown Outcome = "unknown"
)

// RetryWait says how long to wait after a delivery has used this many
// attempts. ok is false when none are left.
type RetryWait func(attemptsUsed int) (wait time.Duration, ok bool)

// Claim is a delivery that this worker alone may send until its lease ends.
type Claim struct {
	DeliveryID   int64
	AttemptID    int64
	AttemptsUsed int
	URL          string
	Secret       string
	EventID      string
	EventType    string
	Data         []byte
	EventTime    time.Time
}

type Result struct {
	Outcome    Outcome
	StatusCode int // 0 when there was no response
	Error      string
}

// QueueDue marks due deliveries as queued and returns their IDs, never letting
// more than limit be queued at once. The caller sends the messages afterwards,
// because a message that arrived before this commit would look stale.
func (s *Store) QueueDue(ctx context.Context, limit int, timeout time.Duration) ([]int64, error) {
	var ids []int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Two schedulers counting at the same time would both fill the cap.
		var leader bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(7283002)`).Scan(&leader); err != nil || !leader {
			return err
		}
		// MATERIALIZED matters. Without it Postgres may run the subquery once per
		// row, and each run skips the rows already locked and finds new ones, so
		// the limit would not limit anything.
		rows, err := tx.Query(ctx, `
			WITH due AS MATERIALIZED (
				SELECT id FROM deliveries
				WHERE state = 'waiting' AND due_at <= now()
				ORDER BY due_at
				LIMIT greatest(0, $1 - (SELECT count(*) FROM deliveries WHERE state = 'queued'))
				FOR UPDATE SKIP LOCKED
			)
			UPDATE deliveries d SET state = 'queued', due_at = now() + $2
			FROM due WHERE d.id = due.id
			RETURNING d.id`, limit, timeout)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	})
	return ids, err
}

// Unqueue undoes QueueDue for deliveries whose messages could not be sent.
func (s *Store) Unqueue(ctx context.Context, ids []int64) error {
	_, err := s.pool.Exec(ctx, `
		WITH unsent AS MATERIALIZED (
			SELECT id FROM deliveries WHERE id = ANY($1) AND state = 'queued'
			ORDER BY id FOR UPDATE -- the order Claim uses, which prevents deadlocks
		)
		UPDATE deliveries d SET state = 'waiting', due_at = now()
		FROM unsent WHERE d.id = unsent.id`, ids)
	return err
}

// CountOverdue returns how many deliveries are queued, and how many of those
// have been queued for longer than their timeout.
func (s *Store) CountOverdue(ctx context.Context) (queued, overdue int, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE due_at <= now())
		FROM deliveries WHERE state = 'queued'`).Scan(&queued, &overdue)
	return queued, overdue, err
}

// Requeue returns up to limit overdue queued deliveries, so that the caller can
// send their messages again.
func (s *Store) Requeue(ctx context.Context, limit int, timeout time.Duration) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `
		WITH overdue AS MATERIALIZED (
			SELECT id FROM deliveries
			WHERE state = 'queued' AND due_at <= now()
			ORDER BY due_at LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE deliveries d SET due_at = now() + $2
		FROM overdue WHERE d.id = overdue.id
		RETURNING d.id`, limit, timeout)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// Claim starts an attempt for each delivery that is still queued. The others
// are left out: their messages are stale.
func (s *Store) Claim(ctx context.Context, ids []int64, lease time.Duration) ([]Claim, error) {
	rows, err := s.pool.Query(ctx, `
		WITH claimed AS (
			SELECT id FROM deliveries
			WHERE id = ANY($1) AND state = 'queued'
			ORDER BY id FOR UPDATE
		), started AS (
			INSERT INTO attempts (delivery_id) SELECT id FROM claimed
			RETURNING id, delivery_id
		)
		UPDATE deliveries d
		SET state = 'sending', due_at = now() + $2, attempts_used = attempts_used + 1, attempt_id = started.id
		FROM started, endpoints, events
		WHERE d.id = started.delivery_id AND endpoints.id = d.endpoint_id AND events.id = d.event_id
		RETURNING d.id, started.id, d.attempts_used, endpoints.url, endpoints.secret,
			events.id, events.type, events.data, events.created_at`, ids, lease)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Claim])
}

// Finish records an attempt's result and decides what happens to its delivery.
// It does nothing if the lease ended and the attempt was already given up on.
func (s *Store) Finish(ctx context.Context, c Claim, r Result, wait RetryWait) error {
	return finish(ctx, s.pool, c.DeliveryID, c.AttemptID, c.AttemptsUsed, r, wait)
}

// RecoverCrashed gives up on attempts whose lease has ended and returns how
// many there were. Each counts as an attempt and is retried like a failure.
func (s *Store) RecoverCrashed(ctx context.Context, wait RetryWait) (int, error) {
	recovered := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, attempt_id, attempts_used FROM deliveries
			WHERE state = 'sending' AND due_at <= now()
			ORDER BY due_at LIMIT 500
			FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return err
		}
		type crashed struct {
			DeliveryID, AttemptID int64
			AttemptsUsed          int
		}
		all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[crashed])
		if err != nil {
			return err
		}
		recovered = len(all)
		for _, c := range all {
			r := Result{Outcome: Unknown, Error: "the worker stopped before recording a result"}
			if err := finish(ctx, tx, c.DeliveryID, c.AttemptID, c.AttemptsUsed, r, wait); err != nil {
				return err
			}
		}
		return nil
	})
	return recovered, err
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func finish(ctx context.Context, q querier, deliveryID, attemptID int64, attemptsUsed int, r Result, wait RetryWait) error {
	state, reason := "succeeded", ""
	var delay time.Duration
	if r.Outcome != Succeeded {
		var ok bool
		state = "waiting"
		if delay, ok = wait(attemptsUsed); !ok {
			state, reason = "failed", "attempts ran out"
		}
	}
	// Postgres text cannot hold invalid UTF-8 or null characters, and an
	// error can quote whatever the endpoint sent.
	message := strings.ReplaceAll(strings.ToValidUTF8(r.Error, "?"), "\x00", "?")
	var updated int
	return q.QueryRow(ctx, `
		WITH attempt AS (
			UPDATE attempts
			SET finished_at = now(), outcome = $3, status_code = nullif($4, 0), error = nullif($5, '')
			WHERE id = $2 AND outcome IS NULL
		), delivery AS (
			UPDATE deliveries SET state = $6, due_at = now() + $7, failure_reason = nullif($8, ''), attempt_id = NULL
			WHERE id = $1 AND attempt_id = $2
			RETURNING id
		)
		SELECT count(*) FROM delivery`,
		deliveryID, attemptID, r.Outcome, r.StatusCode, message, state, delay, reason).Scan(&updated)
}
