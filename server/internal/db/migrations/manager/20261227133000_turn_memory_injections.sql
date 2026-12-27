-- Per-turn sanitized reference memories injected into main and direction conversations
-- (assistant_turn_memory_injections). Stores only user-safe summaries and closed source labels
-- (local_kb, hindsight, project_shared), never raw credentials or internal entry/machine IDs.
CREATE TABLE IF NOT EXISTS assistant_turn_memory_injections (
    id bigserial PRIMARY KEY,
    conversation_id text NOT NULL CHECK (conversation_id <> ''),
    machine_id text NOT NULL DEFAULT '',
    session_id text NOT NULL DEFAULT '',
    client_msg_id text NOT NULL DEFAULT '',
    query_hash text NOT NULL DEFAULT '',
    delivered_at timestamptz NOT NULL DEFAULT now(),
    items_json jsonb NOT NULL CHECK (jsonb_typeof(items_json) = 'array')
);

CREATE INDEX IF NOT EXISTS idx_turn_memory_injections_conv_time
    ON assistant_turn_memory_injections (conversation_id, delivered_at DESC, id DESC);

CREATE UNIQUE INDEX IF NOT EXISTS idx_turn_memory_injections_conv_client_msg
    ON assistant_turn_memory_injections (conversation_id, client_msg_id)
    WHERE client_msg_id <> '';
