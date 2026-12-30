-- A history outage must not move the dispatch clock or replace a retryable refusal.
ALTER TABLE conversation_turn_executions ADD COLUMN IF NOT EXISTS history_wait_at timestamptz;
