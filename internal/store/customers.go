package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// AllEventTypes in an endpoint's EventTypes subscribes it to every type.
const AllEventTypes = "*"

type Customer struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type Endpoint struct {
	ID         string    `json:"id"`
	CustomerID string    `json:"customer_id"`
	URL        string    `json:"url"`
	EventTypes []string  `json:"event_types"`
	CreatedAt  time.Time `json:"created_at"`
	// Status is enabled, paused or disabled.
	Status         string `json:"status"`
	DisabledReason string `json:"disabled_reason,omitempty"`
	// ResumeAt is set while Relay holds off, after failures or because the
	// endpoint asked it to.
	ResumeAt *time.Time `json:"resume_at,omitempty"`
}

const endpointColumns = `id, customer_id, url, event_types, created_at,
	CASE WHEN disabled_at IS NOT NULL THEN 'disabled' WHEN pauses > 0 THEN 'paused' ELSE 'enabled' END,
	coalesce(disabled_reason, ''),
	CASE WHEN disabled_at IS NULL AND resume_at > now() THEN resume_at END`

func (s *Store) PutCustomer(ctx context.Context, id, name string) (Customer, error) {
	c := Customer{ID: id, Name: name}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO customers (id, name) VALUES ($1, $2)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name
		RETURNING created_at`, id, name).Scan(&c.CreatedAt)
	return c, err
}

// CreateEndpoint also returns the signing secret, which no other call reveals.
func (s *Store) CreateEndpoint(ctx context.Context, customerID, url string, eventTypes []string) (Endpoint, string, error) {
	id, err := newID("ep_")
	if err != nil {
		return Endpoint{}, "", err
	}
	key := make([]byte, 32)
	rand.Read(key)
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)

	e := Endpoint{ID: id, CustomerID: customerID, URL: url, EventTypes: eventTypes, Status: "enabled"}
	err = s.pool.QueryRow(ctx, `
		INSERT INTO endpoints (id, customer_id, url, secret, event_types)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING created_at`, e.ID, customerID, url, secret, eventTypes).Scan(&e.CreatedAt)
	if isForeignKeyViolation(err) {
		return Endpoint{}, "", ErrNotFound
	}
	return e, secret, err
}

func (s *Store) ListEndpoints(ctx context.Context, customerID string) ([]Endpoint, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM customers WHERE id = $1)`, customerID).Scan(&exists)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+endpointColumns+`
		FROM endpoints WHERE customer_id = $1 ORDER BY id`, customerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Endpoint])
}

// DisableEndpoint stops sending to an endpoint at its owner's request.
func (s *Store) DisableEndpoint(ctx context.Context, customerID, id string) (Endpoint, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE endpoints SET disabled_at = coalesce(disabled_at, now()),
			disabled_reason = coalesce(disabled_reason, 'disabled by request')
		WHERE customer_id = $1 AND id = $2 RETURNING `+endpointColumns, customerID, id)
	return oneEndpoint(rows, err)
}

// EnableEndpoint starts sending again with a clean history. It does nothing to
// an endpoint that is already enabled, so it can't be used to skip a pause.
func (s *Store) EnableEndpoint(ctx context.Context, customerID, id string) (Endpoint, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			SELECT FROM endpoints
			WHERE customer_id = $1 AND id = $2 AND disabled_at IS NOT NULL FOR NO KEY UPDATE`, customerID, id)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		// The scheduler may not have failed all of these yet, and enabling must
		// not send anything by itself.
		if _, err := tx.Exec(ctx, `
			UPDATE deliveries SET state = 'failed', failed_at = now(), failure_reason = $2
			WHERE endpoint_id = $1 AND state IN ('waiting', 'queued')`, id, reasonDisabled); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE endpoints SET disabled_at = NULL, disabled_reason = NULL, failures_in_a_row = 0, unsuccessful = 0,
				first_failure_at = NULL, pauses = 0, resume_at = NULL, allowance = 1
			WHERE id = $1`, id)
		return err
	})
	if err != nil {
		return Endpoint{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+endpointColumns+` FROM endpoints WHERE customer_id = $1 AND id = $2`, customerID, id)
	return oneEndpoint(rows, err)
}

func oneEndpoint(rows pgx.Rows, err error) (Endpoint, error) {
	if err != nil {
		return Endpoint{}, err
	}
	e, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Endpoint])
	if errors.Is(err, pgx.ErrNoRows) {
		return Endpoint{}, ErrNotFound
	}
	return e, err
}
