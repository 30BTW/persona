-- Add optional explicit wake target session (target_machine_id, target_session_id) and trigger cooldown (cooldown_seconds)
-- to assistant_external_watches. Existing rows keep empty targets and 0 cooldown for N-1 expand-only compatibility.
ALTER TABLE assistant_external_watches
    ADD COLUMN IF NOT EXISTS target_machine_id text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS target_session_id text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cooldown_seconds integer NOT NULL DEFAULT 0;
