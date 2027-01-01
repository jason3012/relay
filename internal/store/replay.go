package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	ErrDisabled  = errors.New("the endpoint is disabled, enable it before replaying")
	ErrNotFailed = errors.New("only a failed delivery can be replayed")
)

const replay = `UPDATE deliveries SET state = 'waiting', due_at = now(), attempts_used = 0, failure_reason = NULL, failed_at = NULL `

// Replay gives a failed delivery a fresh set of attempts.
func (s *Store) Replay(ctx context.Context, customerID string, deliveryID int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var endpointID string
		err := tx.QueryRow(ctx, `
			SELECT endpoint_id FROM deliveries d JOIN endpoints e ON e.id = d.endpoint_id
			WHERE d.id = $1 AND e.customer_id = $2`, deliveryID, customerID).Scan(&endpointID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := requireEnabled(ctx, tx, customerID, endpointID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, replay+`WHERE id = $1 AND state = 'failed'`, deliveryID)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFailed
		}
		return err
	})
}

// ReplayRange replays every delivery to an endpoint that failed from one time
// up to, and not including, another. It returns how many there were.
func (s *Store) ReplayRange(ctx context.Context, customerID, endpointID string, from, to time.Time) (int64, error) {
	var count int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := requireEnabled(ctx, tx, customerID, endpointID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, replay+`
			WHERE endpoint_id = $1 AND state = 'failed' AND failed_at >= $2 AND failed_at < $3`, endpointID, from, to)
		count = tag.RowsAffected()
		return err
	})
	return count, err
}

// requireEnabled also keeps the endpoint from being disabled until tx ends.
func requireEnabled(ctx context.Context, tx pgx.Tx, customerID, endpointID string) error {
	var disabled bool
	err := tx.QueryRow(ctx, `
		SELECT disabled_at IS NOT NULL FROM endpoints
		WHERE id = $1 AND customer_id = $2 FOR SHARE`, endpointID, customerID).Scan(&disabled)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	case disabled:
		return ErrDisabled
	}
	return nil
}

type FailedDelivery struct {
	ID            int64     `json:"id"`
	EventID       string    `json:"event_id"`
	EventType     string    `json:"event_type"`
	FailedAt      time.Time `json:"failed_at"`
	FailureReason string    `json:"failure_reason"`
}

// ListFailed returns up to 100 of an endpoint's failed deliveries, newest
// first. Passing the last ID as before gets the next page.
func (s *Store) ListFailed(ctx context.Context, customerID, endpointID string, before int64) ([]FailedDelivery, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM endpoints WHERE id = $1 AND customer_id = $2)`,
		endpointID, customerID).Scan(&exists)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, event_id, type, failed_at, failure_reason
		FROM deliveries d JOIN events ON events.id = event_id
		WHERE endpoint_id = $1 AND state = 'failed' AND d.id < $2
		ORDER BY d.id DESC LIMIT 100`, endpointID, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[FailedDelivery])
}
