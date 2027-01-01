package store

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrKeyReused means the customer already has an event with the same key and
// different contents.
var ErrKeyReused = errors.New("key already used for an event with different contents")

type Event struct {
	ID         string          `json:"id"`
	CustomerID string          `json:"customer_id"`
	Key        string          `json:"key"`
	Type       string          `json:"type"`
	Data       json.RawMessage `json:"data"`
	CreatedAt  time.Time       `json:"created_at"`
}

type Delivery struct {
	ID            int64     `json:"id"`
	EndpointID    string    `json:"endpoint_id"`
	State         string    `json:"state"`
	FailureReason string    `json:"failure_reason,omitempty"`
	AttemptsUsed  int       `json:"attempts_used"`
	Attempts      []Attempt `json:"attempts"`
}

type Attempt struct {
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	// Outcome is empty while the attempt is in progress.
	Outcome    Outcome `json:"outcome,omitempty"`
	StatusCode int     `json:"status_code,omitempty"`
	Error      string  `json:"error,omitempty"`
	// Test means a paused endpoint was being tested.
	Test bool `json:"test,omitempty"`
}

// AcceptEvent saves an event and one delivery per matching endpoint. When it
// returns without an error, both are committed. If the key was already used
// for the same contents, it returns the original event and duplicate is true.
func (s *Store) AcceptEvent(ctx context.Context, customerID, key, eventType string, data json.RawMessage) (e Event, duplicate bool, err error) {
	id, err := newID("evt_")
	if err != nil {
		return Event{}, false, err
	}
	e = Event{ID: id, CustomerID: customerID, Key: key, Type: eventType, Data: data}

	// One statement is one transaction, so a crash leaves both the event and
	// its deliveries, or neither.
	err = s.pool.QueryRow(ctx, `
		WITH event AS (
			INSERT INTO events (id, customer_id, key, type, data)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (customer_id, key) DO NOTHING
			RETURNING id, customer_id, type, created_at
		), new_deliveries AS (
			INSERT INTO deliveries (event_id, endpoint_id, state, failure_reason, failed_at)
			SELECT event.id, endpoints.id,
				CASE WHEN disabled_at IS NULL THEN 'waiting' ELSE 'failed' END,
				CASE WHEN disabled_at IS NOT NULL THEN $7 END,
				CASE WHEN disabled_at IS NOT NULL THEN now() END
			FROM event JOIN endpoints USING (customer_id)
			WHERE endpoints.event_types && ARRAY[event.type, $6]
		)
		SELECT created_at FROM event`,
		id, customerID, key, eventType, []byte(data), AllEventTypes, reasonDisabled).Scan(&e.CreatedAt)
	switch {
	case err == nil:
		return e, false, nil
	case isForeignKeyViolation(err):
		return Event{}, false, ErrNotFound
	case !errors.Is(err, pgx.ErrNoRows):
		return Event{}, false, err
	}

	original, err := s.scanEvent(ctx, `customer_id = $1 AND key = $2`, customerID, key)
	if err != nil {
		return Event{}, false, err
	}
	if original.Type != eventType || !sameJSON(original.Data, data) {
		return Event{}, false, ErrKeyReused
	}
	return original, true, nil
}

func (s *Store) GetEvent(ctx context.Context, customerID, id string) (Event, []Delivery, error) {
	e, err := s.scanEvent(ctx, `customer_id = $1 AND id = $2`, customerID, id)
	if err != nil {
		return Event{}, nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, endpoint_id, state, coalesce(failure_reason, ''), attempts_used,
			started_at, finished_at, coalesce(outcome, ''), coalesce(status_code, 0), coalesce(error, ''), coalesce(is_test, false)
		FROM deliveries d LEFT JOIN attempts a ON a.delivery_id = d.id
		WHERE event_id = $1 ORDER BY d.id, a.id`, id)
	if err != nil {
		return Event{}, nil, err
	}
	deliveries := []Delivery{}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		d := Delivery{Attempts: []Attempt{}}
		var startedAt *time.Time
		var a Attempt
		err := row.Scan(&d.ID, &d.EndpointID, &d.State, &d.FailureReason, &d.AttemptsUsed,
			&startedAt, &a.FinishedAt, &a.Outcome, &a.StatusCode, &a.Error, &a.Test)
		if n := len(deliveries); n == 0 || deliveries[n-1].ID != d.ID {
			deliveries = append(deliveries, d)
		}
		if startedAt != nil {
			a.StartedAt = *startedAt
			last := &deliveries[len(deliveries)-1]
			last.Attempts = append(last.Attempts, a)
		}
		return struct{}{}, err
	})
	return e, deliveries, err
}

func (s *Store) scanEvent(ctx context.Context, where string, args ...any) (Event, error) {
	var e Event
	var data []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, customer_id, key, type, data, created_at FROM events WHERE `+where, args...).
		Scan(&e.ID, &e.CustomerID, &e.Key, &e.Type, &data, &e.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, ErrNotFound
	}
	e.Data = data
	return e, err
}

// sameJSON ignores whitespace and object key order, which can change when an
// application builds the same event twice. When in doubt it says no: a wrong
// yes would silently drop an event.
func sameJSON(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	x, errX := parse(a)
	y, errY := parse(b)
	return errX == nil && errY == nil && reflect.DeepEqual(x, y)
}

// object keeps repeated names, which a map would drop.
type object []member

type member struct {
	name  string
	value any
}

func parse(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	// Floats would make two different large integers look equal.
	d.UseNumber()
	return parseValue(d)
}

func parseValue(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('['):
		list := []any{}
		for d.More() {
			v, err := parseValue(d)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := d.Token()
		return list, err
	case json.Delim('{'):
		o := object{}
		for d.More() {
			name, err := parseValue(d)
			if err != nil {
				return nil, err
			}
			v, err := parseValue(d)
			if err != nil {
				return nil, err
			}
			o = append(o, member{name.(string), v})
		}
		slices.SortStableFunc(o, func(a, b member) int { return strings.Compare(a.name, b.name) })
		_, err := d.Token()
		return o, err
	}
	// Go turns every broken \u escape into U+FFFD, so two strings that contain
	// it may have been different.
	if s, ok := token.(string); ok && strings.ContainsRune(s, '\uFFFD') {
		return nil, errors.New("string may not have been decoded exactly")
	}
	return token, nil
}

// newID returns a time-ordered ID, which keeps index inserts at the end.
func newID(prefix string) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(id[:]), nil
}
