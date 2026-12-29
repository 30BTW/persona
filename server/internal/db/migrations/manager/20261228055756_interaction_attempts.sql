-- Attempts and replaced occurrences survive runtime ID reuse and outbox cleanup.
CREATE TABLE interaction_attempts (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurrence text NOT NULL,
    attempted_at timestamptz NOT NULL,
    channel text NOT NULL,
    -- Manager dispatch outcomes emitted by cardledger.Attempt.
    status text NOT NULL CHECK (status IN ('queued', 'held', 'dispatched', 'buffered', 'failed', 'dropped', 'unknown')),
    error_code text NOT NULL,
    selected_count integer NOT NULL,
    kept integer NOT NULL
);
CREATE INDEX interaction_attempts_card ON interaction_attempts (occurrence, seq);

CREATE TABLE interaction_prior_metadata (
    id text NOT NULL,
    occurrence_time text NOT NULL,
    created_at timestamptz NOT NULL,
    -- proto.IxQuestion, IxPlan, IxPermission, IxScreen and IxElicitation.
    kind text NOT NULL CHECK (kind IN ('question', 'plan', 'permission', 'screen', 'elicitation', 'unknown')),
    -- The interaction lifecycle including cardanswer.EndStatus and failed settings changes.
    status text NOT NULL CHECK (status IN ('pending', 'resolved', 'dismissed', 'cancelled', 'expired', 'failed', 'unknown')),
    resolved_at timestamptz,
    todo_id text NOT NULL,
    PRIMARY KEY (id, occurrence_time)
);
CREATE INDEX interaction_prior_created ON interaction_prior_metadata (created_at DESC);
