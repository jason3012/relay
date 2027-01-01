CREATE TABLE customers (
    id         text PRIMARY KEY,
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE endpoints (
    id          text PRIMARY KEY,
    customer_id text NOT NULL REFERENCES customers,
    url         text NOT NULL,
    secret      text NOT NULL,
    event_types text[] NOT NULL CHECK (cardinality(event_types) > 0),
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX endpoints_customer ON endpoints (customer_id);

-- data is bytea, not jsonb, so that every attempt sends the same bytes.
CREATE TABLE events (
    id          text PRIMARY KEY,
    customer_id text NOT NULL REFERENCES customers,
    key         text NOT NULL,
    type        text NOT NULL,
    data        bytea NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (customer_id, key)
);

CREATE TABLE deliveries (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id        text NOT NULL REFERENCES events,
    endpoint_id     text NOT NULL REFERENCES endpoints,
    state           text NOT NULL DEFAULT 'waiting',
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (event_id, endpoint_id)
);
