package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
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
}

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

	e := Endpoint{ID: id, CustomerID: customerID, URL: url, EventTypes: eventTypes}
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
		SELECT id, customer_id, url, event_types, created_at
		FROM endpoints WHERE customer_id = $1 ORDER BY id`, customerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Endpoint])
}
