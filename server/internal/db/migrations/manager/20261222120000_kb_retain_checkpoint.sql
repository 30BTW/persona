-- An optional consumer stages only its current delivery. Older consumers
-- continue to use the original contiguous position.
ALTER TABLE kb_event_checkpoints
    ADD COLUMN IF NOT EXISTS retain_version bigint NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS retain_progress jsonb;
