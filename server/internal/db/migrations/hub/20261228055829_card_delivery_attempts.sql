-- One row per transport attempt, including retries. No device identifiers or error text.
CREATE TABLE card_delivery_attempts (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    manager text NOT NULL,
    occurrence text NOT NULL,
    attempted_at timestamptz NOT NULL,
    channel text NOT NULL,
    -- Transport outcomes emitted by CardLog.Record and CardLog.Response.
    status text NOT NULL CHECK (status IN ('accepted', 'refused', 'unknown', 'failed', 'queued', 'buffered')),
    error_code text NOT NULL
);
CREATE INDEX card_delivery_by_manager ON card_delivery_attempts (manager, occurrence, seq);
