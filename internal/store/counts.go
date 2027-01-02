package store

import "context"

type Counts struct {
	Deliveries map[string]int64 // by state, without succeeded
	Endpoints  map[string]int64 // by status
	// Slow endpoints are enabled, paused or disabled as well.
	Slow int64
}

// Counts skips succeeded deliveries, which would mean reading nearly the whole
// table. Every other state has an index that holds only its own rows.
func (s *Store) Counts(ctx context.Context) (Counts, error) {
	c := Counts{Deliveries: map[string]int64{}, Endpoints: map[string]int64{}}
	var waiting, queued, sending, failed, enabled, paused, disabled int64
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM deliveries WHERE state = 'waiting'),
			(SELECT count(*) FROM deliveries WHERE state = 'queued'),
			(SELECT count(*) FROM deliveries WHERE state = 'sending'),
			(SELECT count(*) FROM deliveries WHERE state = 'failed'),
			(SELECT count(*) FROM endpoints WHERE disabled_at IS NULL AND pauses = 0),
			(SELECT count(*) FROM endpoints WHERE disabled_at IS NULL AND pauses > 0),
			(SELECT count(*) FROM endpoints WHERE disabled_at IS NOT NULL),
			(SELECT count(*) FROM endpoints WHERE quick_needed > 0)`).
		Scan(&waiting, &queued, &sending, &failed, &enabled, &paused, &disabled, &c.Slow)
	c.Deliveries["waiting"], c.Deliveries["queued"] = waiting, queued
	c.Deliveries["sending"], c.Deliveries["failed"] = sending, failed
	c.Endpoints["enabled"], c.Endpoints["paused"], c.Endpoints["disabled"] = enabled, paused, disabled
	return c, err
}
