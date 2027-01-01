-- A delivery moves waiting -> queued -> sending, then back to waiting, or on
-- to succeeded or failed. due_at is when the scheduler must act if nothing else
-- has: queue a waiting delivery, or recover one whose message or worker vanished.
ALTER TABLE deliveries RENAME COLUMN next_attempt_at TO due_at;
ALTER TABLE deliveries
    ADD CHECK (state IN ('waiting', 'queued', 'sending', 'succeeded', 'failed')),
    ADD COLUMN attempts_used int NOT NULL DEFAULT 0,
    ADD COLUMN failure_reason text,
    ADD CHECK ((state = 'failed') = (failure_reason IS NOT NULL));

CREATE INDEX deliveries_waiting ON deliveries (due_at) WHERE state = 'waiting';
CREATE INDEX deliveries_queued ON deliveries (due_at) WHERE state = 'queued';
CREATE INDEX deliveries_sending ON deliveries (due_at) WHERE state = 'sending';

-- An attempt is saved before its request is sent. outcome stays null until the
-- result is known, so a crash leaves evidence that a request may have gone out.
CREATE TABLE attempts (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    delivery_id bigint NOT NULL REFERENCES deliveries,
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    outcome     text CHECK (outcome IN ('succeeded', 'failed', 'unknown')),
    status_code int,
    error       text
);
CREATE INDEX attempts_delivery ON attempts (delivery_id);

-- The attempt that currently owns a sending delivery.
ALTER TABLE deliveries ADD COLUMN attempt_id bigint REFERENCES attempts;
