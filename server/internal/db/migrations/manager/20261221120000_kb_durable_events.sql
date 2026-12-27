-- Additive durable source events for the Phase 2 memory engine boundary.
-- The event body contains references and bounded metadata only. Source content
-- remains in the knowledge-base files and is read through the existing contract.
CREATE TABLE IF NOT EXISTS kb_source_events (
    stream_id        text NOT NULL,
    position         bigint NOT NULL CHECK (position > 0),
    event_id         text NOT NULL,
    kind             text NOT NULL CONSTRAINT kb_source_event_kind_check CHECK (kind IN ('source_committed', 'source_updated')),
    source_id        text NOT NULL,
    source_revision  text NOT NULL,
    source_epoch     text NOT NULL DEFAULT '',
    source_refs      jsonb NOT NULL CHECK (jsonb_typeof(source_refs) = 'array' AND jsonb_array_length(source_refs) > 0),
    observed_at      timestamptz NOT NULL,
    PRIMARY KEY (stream_id, position),
    UNIQUE (stream_id, event_id),
    UNIQUE (stream_id, source_id, source_epoch, source_revision)
);

CREATE INDEX IF NOT EXISTS kb_source_events_source_revision
    ON kb_source_events (source_id, source_revision, position);

CREATE TABLE IF NOT EXISTS kb_event_checkpoints (
    stream_id   text NOT NULL,
    consumer    text NOT NULL,
    position    bigint NOT NULL DEFAULT 0 CHECK (position >= 0),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (stream_id, consumer)
);
