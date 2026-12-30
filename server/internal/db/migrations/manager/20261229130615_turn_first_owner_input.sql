-- A new session can show its opening input before the manager can adopt it.
ALTER TABLE conversation_turn_executions ADD COLUMN IF NOT EXISTS first_owner_input boolean NOT NULL DEFAULT false;
