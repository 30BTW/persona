-- Per-turn resolved execution configuration for restart resume. The column is
-- nullable on purpose: rows recorded before this migration keep the legacy
-- segment-based recovery behavior, and historical conversations are never
-- backfilled. The snapshot is a whitelisted Go value with nested proto structs;
-- its shape is validated by the writer, so no SQL JSON shape CHECK is added.
ALTER TABLE conversation_turn_executions
    ADD COLUMN execution_config jsonb;

COMMENT ON COLUMN conversation_turn_executions.execution_config IS
    'opaque: whitelisted per-turn execution snapshot encoded by db.TurnExecutionConfig; shape enforced in Go';
