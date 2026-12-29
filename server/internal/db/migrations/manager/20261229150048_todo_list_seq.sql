CREATE TABLE IF NOT EXISTS todo_list_seq (
    singleton smallint PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    seq bigint NOT NULL DEFAULT 1
);

INSERT INTO todo_list_seq (singleton, seq)
VALUES (1, 1)
ON CONFLICT (singleton) DO NOTHING;

CREATE OR REPLACE FUNCTION bump_todo_list_seq_once() RETURNS void AS $$
DECLARE
    txid text := pg_current_xact_id()::text;
BEGIN
    IF current_setting('persona.todo_list_seq_tx', true) IS DISTINCT FROM txid THEN
        UPDATE todo_list_seq SET seq = seq + 1 WHERE singleton = 1;
        IF NOT FOUND THEN
            INSERT INTO todo_list_seq (singleton, seq)
            VALUES (1, 2)
            ON CONFLICT (singleton) DO UPDATE SET seq = todo_list_seq.seq + 1;
        END IF;
        PERFORM set_config('persona.todo_list_seq_tx', txid, true);
    END IF;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION bump_todo_list_seq() RETURNS trigger AS $$
BEGIN
    PERFORM bump_todo_list_seq_once();
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION bump_todo_list_seq_settings() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.key IN ('assistant.acceptance', 'assistant.task_review_dismissals') THEN
            PERFORM bump_todo_list_seq_once();
        END IF;
    ELSIF TG_OP = 'INSERT' THEN
        IF NEW.key IN ('assistant.acceptance', 'assistant.task_review_dismissals') THEN
            PERFORM bump_todo_list_seq_once();
        END IF;
    ELSE
        IF OLD.key IN ('assistant.acceptance', 'assistant.task_review_dismissals')
           OR NEW.key IN ('assistant.acceptance', 'assistant.task_review_dismissals') THEN
            PERFORM bump_todo_list_seq_once();
        END IF;
    END IF;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION bump_todo_list_seq_setting_map_entries() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.setting_key = 'assistant.acceptance' THEN
            PERFORM bump_todo_list_seq_once();
        END IF;
    ELSIF TG_OP = 'INSERT' THEN
        IF NEW.setting_key = 'assistant.acceptance' THEN
            PERFORM bump_todo_list_seq_once();
        END IF;
    ELSE
        IF OLD.setting_key = 'assistant.acceptance'
           OR NEW.setting_key = 'assistant.acceptance' THEN
            PERFORM bump_todo_list_seq_once();
        END IF;
    END IF;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
