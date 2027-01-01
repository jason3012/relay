-- See internal/health for how these change.
ALTER TABLE endpoints
    ADD COLUMN disabled_at timestamptz,
    ADD COLUMN disabled_reason text,
    ADD COLUMN failures_in_a_row int NOT NULL DEFAULT 0,
    ADD COLUMN unsuccessful int NOT NULL DEFAULT 0,
    ADD COLUMN first_failure_at timestamptz,
    ADD COLUMN pauses int NOT NULL DEFAULT 0,
    ADD COLUMN resume_at timestamptz,
    ADD COLUMN allowance int NOT NULL DEFAULT 0,
    ADD CHECK ((disabled_at IS NULL) = (disabled_reason IS NULL));

ALTER TABLE deliveries
    ADD COLUMN failed_at timestamptz,
    ADD CHECK ((state = 'failed') = (failed_at IS NOT NULL));
CREATE INDEX deliveries_failed ON deliveries (endpoint_id, failed_at) WHERE state = 'failed';

-- The scheduler looks for due deliveries one endpoint at a time.
DROP INDEX deliveries_waiting;
CREATE INDEX deliveries_waiting ON deliveries (endpoint_id, due_at, id) WHERE state = 'waiting';
-- Counting what is in progress must not read the whole history.
CREATE INDEX deliveries_active ON deliveries (endpoint_id) WHERE state IN ('queued', 'sending');
CREATE INDEX deliveries_endpoint ON deliveries (endpoint_id, id);

ALTER TABLE attempts ADD COLUMN is_test boolean NOT NULL DEFAULT false;
ALTER TABLE attempts DROP CONSTRAINT attempts_outcome_check;
ALTER TABLE attempts ADD CONSTRAINT attempts_outcome_check
    CHECK (outcome IN ('succeeded', 'failed', 'retry_later', 'unknown'));
