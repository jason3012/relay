-- quick_needed is how many quick answers a slow endpoint still owes before it
-- counts as quick again. Zero is a quick endpoint. See internal/health.
ALTER TABLE endpoints
    ADD COLUMN quick_needed int NOT NULL DEFAULT 0 CHECK (quick_needed >= 0),
    -- When it last had a turn. The slow endpoint that has waited longest is next.
    ADD COLUMN slow_turn_at timestamptz;
