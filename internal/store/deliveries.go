package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jason3012/relay/internal/health"
)

type Outcome string

const (
	Succeeded Outcome = "succeeded"
	Failed    Outcome = "failed"
	// Unknown means the worker vanished after starting the attempt. The
	// endpoint may or may not have received the event.
	Unknown Outcome = "unknown"
	// RetryLater means the endpoint asked for a wait.
	RetryLater Outcome = "retry_later"
)

const (
	reasonAttemptsRanOut = "attempts ran out"
	reasonDisabled       = "endpoint disabled"
)

// Rules are the waits and limits that decide what follows an attempt.
type Rules struct {
	// RetryWait says how long to wait after a delivery has used this many
	// attempts. ok is false when none are left.
	RetryWait func(attemptsUsed int) (wait time.Duration, ok bool)
	Health    health.Policy
}

// Claim is a delivery that this worker alone may send until its lease ends.
type Claim struct {
	DeliveryID int64
	AttemptID  int64
	// StartedAt identifies the attempt together with its ID. A Postgres crash
	// can forget the latest attempt, and then its ID is given out again.
	StartedAt    time.Time
	AttemptsUsed int
	EndpointID   string
	// Test means the endpoint is paused and this finds out if it recovered.
	Test      bool
	URL       string
	Secret    string
	EventID   string
	EventType string
	Data      []byte
	EventTime time.Time
}

type Result struct {
	Outcome    Outcome
	StatusCode int // 0 when there was no response
	Error      string
	// Wait is how long the endpoint asked for with RetryLater.
	Wait time.Duration
	// Took is how long the request ran.
	Took time.Duration
}

// Limits are the most deliveries that may be on their way at once.
type Limits struct {
	// Queue is the most queued in total.
	Queue int
	// Endpoint is the most queued or sending for one endpoint.
	Endpoint int
	// Slow is the most queued or sending for all slow endpoints together.
	Slow int
}

// QueueDue marks due deliveries as queued, within limits, and returns their IDs.
// The caller sends the messages afterwards, because a message that arrived
// before this commit would look stale.
func (s *Store) QueueDue(ctx context.Context, limits Limits, timeout time.Duration) ([]int64, error) {
	var ids []int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if leader, err := lead(ctx, tx); err != nil || !leader {
			return err
		}
		// Sorting by turn gives every endpoint its first slot before any gets a
		// second, so endpoints with a backlog can't use up the whole queue.
		// MATERIALIZED makes Postgres choose once. It may otherwise choose again
		// for each row, and then the limits would not limit anything.
		//
		// Slow endpoints share limits.Slow. The one that had its last turn
		// longest ago goes first, however old the others' deliveries are, so a
		// short hiccup doesn't put an endpoint behind everyone's backlog.
		rows, err := tx.Query(ctx, `
			WITH active AS (
				SELECT endpoint_id, count(*) AS n FROM deliveries
				WHERE state IN ('queued', 'sending') GROUP BY endpoint_id
			), ready AS (
				SELECT e.id, e.quick_needed > 0 AS slow, e.slow_turn_at, coalesce(active.n, 0) AS active, CASE
					WHEN e.pauses > 0 THEN 1
					WHEN e.allowance > 0 THEN least(e.allowance, $2)
					ELSE $2 END AS allowed
				FROM endpoints e LEFT JOIN active ON active.endpoint_id = e.id
				WHERE e.disabled_at IS NULL AND (e.resume_at IS NULL OR e.resume_at <= now())
			), due AS NOT MATERIALIZED (
				SELECT next.id, next.due_at, next.turn, ready.slow, ready.slow_turn_at
				FROM ready CROSS JOIN LATERAL (
					SELECT id, due_at, active + row_number() OVER (ORDER BY due_at, id) AS turn
					FROM deliveries
					WHERE endpoint_id = ready.id AND state = 'waiting' AND due_at <= now()
					ORDER BY due_at, id
					LIMIT greatest(0, allowed - active)
				) next
			), slow AS MATERIALIZED (
				SELECT id, due_at, turn FROM due WHERE slow
				ORDER BY turn, slow_turn_at NULLS FIRST, due_at, id
				LIMIT greatest(0, $4 - (
					SELECT coalesce(sum(active.n), 0) FROM active JOIN endpoints e ON e.id = active.endpoint_id
					WHERE e.quick_needed > 0))
			), chosen AS MATERIALIZED (
				SELECT id FROM (
					SELECT id, due_at, turn FROM slow
					UNION ALL
					SELECT id, due_at, turn FROM due WHERE NOT slow
				) every
				ORDER BY turn, due_at
				LIMIT greatest(0, $1 - (SELECT count(*) FROM deliveries WHERE state = 'queued'))
			)
			UPDATE deliveries SET state = 'queued', due_at = now() + $3
			WHERE id = ANY (ARRAY(SELECT id FROM chosen)) AND state = 'waiting'
			RETURNING id`, limits.Queue, limits.Endpoint, timeout, limits.Slow)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	})
	return ids, err
}

// FailDisabled moves deliveries that wait for a disabled endpoint to the failed
// list, a limited number at a time. Doing it here, and not when the endpoint is
// disabled, also catches an event that arrived at the same moment.
func (s *Store) FailDisabled(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if leader, err := lead(ctx, tx); err != nil || !leader {
			return err
		}
		_, err := tx.Exec(ctx, `
			WITH stranded AS MATERIALIZED (
				SELECT d.id FROM endpoints e JOIN deliveries d ON d.endpoint_id = e.id
				WHERE e.disabled_at IS NOT NULL AND d.state = 'waiting' LIMIT 5000
			)
			UPDATE deliveries d SET state = 'failed', failed_at = now(), failure_reason = $1
			FROM stranded, endpoints e
			WHERE d.id = stranded.id AND d.state = 'waiting' AND e.id = d.endpoint_id AND e.disabled_at IS NOT NULL`, reasonDisabled)
		return err
	})
}

// lead reports whether this scheduler is the one working. Two that counted at
// the same time would both fill the limits. It lasts until tx ends.
func lead(ctx context.Context, tx pgx.Tx) (leader bool, err error) {
	err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(7283002)`).Scan(&leader)
	return leader, err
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
// are left out: their messages are stale. Deliveries go back to waiting if their
// endpoint was paused or disabled after they were queued, or became slow while
// slowLimit requests to slow endpoints are already in progress.
func (s *Store) Claim(ctx context.Context, ids []int64, slowLimit int, lease time.Duration) ([]Claim, error) {
	var claims []Claim
	// A batch is one round trip and one transaction.
	batch := &pgx.Batch{}
	// The lock keeps an endpoint from being paused or disabled between the next
	// two statements, and two workers from both sending it a test.
	batch.Queue(`
		SELECT FROM endpoints
		WHERE id IN (SELECT endpoint_id FROM deliveries WHERE id = ANY($1) AND state = 'queued')
		ORDER BY id FOR NO KEY UPDATE`, ids)
	batch.Queue(`
		WITH held AS (
			SELECT d.id FROM deliveries d JOIN endpoints e ON e.id = d.endpoint_id
			WHERE d.id = ANY($1) AND d.state = 'queued' AND (
				e.disabled_at IS NOT NULL
				OR e.resume_at > now()
				OR e.pauses > 0 AND EXISTS (
					SELECT FROM deliveries other WHERE other.endpoint_id = e.id
					AND (other.state = 'sending' OR other.state = 'queued' AND other.id = ANY($1) AND other.id < d.id)
				)
				OR e.quick_needed > 0 AND (
					SELECT count(*) FROM deliveries s JOIN endpoints se ON se.id = s.endpoint_id
					WHERE s.state = 'sending' AND se.quick_needed > 0
				) >= $2
			)
			ORDER BY d.id FOR UPDATE OF d
		)
		UPDATE deliveries SET state = 'waiting', due_at = now()
		WHERE id IN (SELECT id FROM held) AND state = 'queued'`, ids, slowLimit)
	batch.Queue(`
		WITH claimed AS (
			SELECT d.id, e.pauses > 0 AS is_test FROM deliveries d JOIN endpoints e ON e.id = d.endpoint_id
			WHERE d.id = ANY($1) AND d.state = 'queued'
			ORDER BY d.id FOR UPDATE OF d
		), started AS (
			INSERT INTO attempts (delivery_id, is_test) SELECT id, is_test FROM claimed
			RETURNING id, delivery_id, is_test, started_at
		)
		UPDATE deliveries d
		SET state = 'sending', due_at = now() + $2, attempts_used = attempts_used + 1, attempt_id = started.id
		FROM started, endpoints, events
		WHERE d.id = started.delivery_id AND endpoints.id = d.endpoint_id AND events.id = d.event_id
		RETURNING d.id, started.id, started.started_at, d.attempts_used, endpoints.id, started.is_test, endpoints.url, endpoints.secret,
			events.id, events.type, events.data, events.created_at`, ids, lease).Query(func(rows pgx.Rows) error {
		var err error
		claims, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Claim])
		return err
	})
	err := s.pool.SendBatch(ctx, batch).Close()
	return claims, err
}

// MarkSlow records that a request to the endpoint has run for health.SlowAfter,
// without waiting for it to end.
func (s *Store) MarkSlow(ctx context.Context, endpointID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE endpoints SET quick_needed = $2 WHERE id = $1 AND quick_needed < $2`, endpointID, health.QuickToRecover)
	return err
}

// Finish records an attempt's result and decides what happens to its delivery
// and endpoint. recorded is false, and nothing changes, if the attempt was
// already given up on.
func (s *Store) Finish(ctx context.Context, c Claim, r Result, rules Rules) (recorded bool, err error) {
	next := afterAttempt(c.AttemptsUsed, c.Test, r, rules)
	if r.Outcome == Unknown {
		// The worker stopped. That says nothing about the endpoint.
		return finish(ctx, s.pool, c, r, next, false)
	}
	if r.Outcome == Succeeded && r.Took < health.SlowAfter {
		// Most attempts succeed quickly on a healthy endpoint, whose row then needs
		// no change. Skipping its lock keeps busy endpoints fast.
		if done, err := finish(ctx, s.pool, c, r, next, true); done || err != nil {
			return done, err
		}
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Everything locks the endpoint before its deliveries, which rules out
		// deadlocks. NO KEY keeps it from blocking intake, whose new deliveries
		// refer to the endpoint.
		var h health.State
		report := health.Report{Wait: r.Wait, Test: c.Test, Took: r.Took}
		err := tx.QueryRow(ctx, `
			SELECT failures_in_a_row, unsuccessful, first_failure_at, pauses, resume_at, allowance,
				quick_needed, disabled_at IS NOT NULL, clock_timestamp(),
				EXISTS (SELECT FROM deliveries d JOIN attempts a ON a.id = d.attempt_id
					WHERE d.endpoint_id = $1 AND d.state = 'sending' AND d.id <> $2
					AND a.started_at <= clock_timestamp() - $3::interval)
			FROM endpoints WHERE id = $1 FOR NO KEY UPDATE`, c.EndpointID, c.DeliveryID, health.SlowAfter).
			Scan(&h.FailuresInARow, &h.Unsuccessful, &h.FirstFailureAt, &h.Pauses, &h.ResumeAt, &h.Allowance,
				&h.QuickNeeded, &h.Disabled, &report.At, &report.OthersSlow)
		if err != nil {
			return err
		}
		if recorded, err = finish(ctx, tx, c, r, next, false); !recorded || err != nil {
			return err
		}
		switch r.Outcome {
		case Succeeded:
			report.Outcome = health.Succeeded
		case RetryLater:
			report.Outcome = health.RetryLater
		default:
			report.Outcome = health.Failed
		}
		if h.Disabled {
			return nil
		}
		h = rules.Health.After(h, report)
		_, err = tx.Exec(ctx, `
			UPDATE endpoints SET failures_in_a_row = $2, unsuccessful = $3, first_failure_at = $4, pauses = $5,
				resume_at = $6, allowance = $7, quick_needed = $9, slow_turn_at = now(),
				disabled_at = CASE WHEN $8 THEN now() END,
				disabled_reason = CASE WHEN $8 THEN 'no successful delivery for 5 days' END
			WHERE id = $1`, c.EndpointID, h.FailuresInARow, h.Unsuccessful, h.FirstFailureAt, h.Pauses,
			h.ResumeAt, h.Allowance, h.Disabled, h.QuickNeeded)
		return err
	})
	return recorded && err == nil, err
}

// RecoverCrashed gives up on attempts whose lease has ended and returns how
// many it recorded. Each counts as an attempt and is retried like a failure.
func (s *Store) RecoverCrashed(ctx context.Context, rules Rules) (int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, a.id, a.started_at, attempts_used
		FROM deliveries d JOIN attempts a ON a.id = d.attempt_id
		WHERE state = 'sending' AND due_at <= now()
		ORDER BY due_at LIMIT 500`)
	if err != nil {
		return 0, err
	}
	crashed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c Claim, err error) {
		err = row.Scan(&c.DeliveryID, &c.AttemptID, &c.StartedAt, &c.AttemptsUsed)
		return c, err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range crashed {
		r := Result{Outcome: Unknown, Error: "the worker stopped before recording a result"}
		recorded, err := s.Finish(ctx, c, r, rules)
		if err != nil {
			return n, err
		}
		if recorded { // and not by the other scheduler
			n++
		}
	}
	return n, nil
}

// transition is where a delivery goes after an attempt.
type transition struct {
	state  string
	wait   time.Duration
	reason string
	// refund is 1 when the attempt does not count toward the eight.
	refund int
}

func afterAttempt(attemptsUsed int, test bool, r Result, rules Rules) transition {
	if r.Outcome == Succeeded {
		return transition{state: "succeeded"}
	}
	// An unknown test still counts. Otherwise an event that crashes workers
	// would be tested forever.
	if test && r.Outcome != Unknown {
		// The pause decides when this is sent again. Being due now, and not
		// earlier, lets the next test use a different delivery.
		return transition{state: "waiting", refund: 1}
	}
	wait, ok := rules.RetryWait(attemptsUsed)
	if !ok {
		return transition{state: "failed", reason: reasonAttemptsRanOut}
	}
	return transition{state: "waiting", wait: max(wait, r.Wait)}
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// finish reports false if the attempt no longer owns the delivery, or if
// onlyHealthy is set and the endpoint's row needs to change as well.
func finish(ctx context.Context, q querier, c Claim, r Result, next transition, onlyHealthy bool) (done bool, err error) {
	// Postgres text cannot hold invalid UTF-8 or null characters, and an
	// error can quote whatever the endpoint sent.
	message := strings.ReplaceAll(strings.ToValidUTF8(r.Error, "?"), "\x00", "?")
	err = q.QueryRow(ctx, `
		WITH delivery AS (
			UPDATE deliveries
			SET state = $6, due_at = now() + $7, failure_reason = nullif($8, ''), attempt_id = NULL,
				failed_at = CASE WHEN $6 = 'failed' THEN now() END, attempts_used = attempts_used - $9
			WHERE id = $1 AND attempt_id = $2
				AND EXISTS (SELECT FROM attempts WHERE id = $2 AND started_at = $11) AND (NOT $10 OR EXISTS (
				SELECT FROM endpoints WHERE id = endpoint_id AND unsuccessful = 0 AND pauses = 0 AND allowance = 0 AND quick_needed = 0
			))
			RETURNING id
		), attempt AS (
			UPDATE attempts
			SET finished_at = now(), outcome = $3, status_code = nullif($4, 0), error = nullif($5, '')
			WHERE id = $2 AND EXISTS (SELECT FROM delivery)
		)
		SELECT EXISTS (SELECT FROM delivery)`,
		c.DeliveryID, c.AttemptID, r.Outcome, r.StatusCode, message,
		next.state, next.wait, next.reason, next.refund, onlyHealthy, c.StartedAt).Scan(&done)
	return done, err
}
