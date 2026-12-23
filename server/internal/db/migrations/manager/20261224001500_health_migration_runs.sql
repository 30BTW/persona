-- Health migration runs (M4). The ownership state remains the single source of truth in health_authority; this table
-- holds only the restricted migration binding, source/conversion digests, verification evidence and resumable batch
-- progress. It never stores health record values or bodies. Batches are immutable proof of what each seed transaction
-- committed, and the run row is updated in that same transaction as the records, heads and authority checkpoint.
CREATE TABLE health_migration_runs (
    migration_id text PRIMARY KEY CHECK (octet_length(migration_id) BETWEEN 16 AND 80),
    manager_id text NOT NULL DEFAULT '',
    epoch bigint NOT NULL CHECK (epoch > 0),
    phase text NOT NULL CHECK (phase IN ('FROZEN', 'IMPORTING', 'VERIFIED', 'MISMATCH', 'CLAIMED', 'ABORTED')),
    target_extension text NOT NULL,
    target_storage_key text NOT NULL,
    target_space_id text NOT NULL REFERENCES extension_storage_spaces(id) ON DELETE RESTRICT,
    plugin_id text NOT NULL,
    public_id text NOT NULL,
    installation_id text NOT NULL DEFAULT '',
    installed_at timestamptz NOT NULL,
    installation_updated_at timestamptz NOT NULL,
    installation_generation bigint NOT NULL CHECK (installation_generation > 0),
    package_version text NOT NULL DEFAULT '',
    package_digest text NOT NULL DEFAULT '',
    grant_digest bytea NOT NULL CHECK (octet_length(grant_digest) = 32),
    runtime_pinned text NOT NULL DEFAULT '',
    approved_collections text[] NOT NULL,
    confirmation_digest bytea NOT NULL CHECK (octet_length(confirmation_digest) = 32),
    preflight_digest bytea NOT NULL CHECK (octet_length(preflight_digest) = 32),
    backup_id text NOT NULL DEFAULT '',
    backup_digest text NOT NULL DEFAULT '',
    source_watermarks jsonb NOT NULL DEFAULT '{}'::jsonb,
    snapshot jsonb NOT NULL DEFAULT '{}'::jsonb,
    snapshot_digest bytea CHECK (snapshot_digest IS NULL OR octet_length(snapshot_digest) = 32),
    conversion jsonb NOT NULL DEFAULT '{}'::jsonb,
    conversion_digest bytea CHECK (conversion_digest IS NULL OR octet_length(conversion_digest) = 32),
    verification jsonb NOT NULL DEFAULT '{}'::jsonb,
    verification_digest bytea CHECK (verification_digest IS NULL OR octet_length(verification_digest) = 32),
    expected_heads jsonb NOT NULL DEFAULT '[]'::jsonb,
    last_batch_index integer NOT NULL DEFAULT -1 CHECK (last_batch_index >= -1),
    last_batch_id text NOT NULL DEFAULT '',
    record_count bigint NOT NULL DEFAULT 0 CHECK (record_count >= 0),
    target_digest bytea CHECK (target_digest IS NULL OR octet_length(target_digest) = 32),
    failure_stage text NOT NULL DEFAULT '' CHECK (char_length(failure_stage) <= 64),
    error_class text NOT NULL DEFAULT '' CHECK (char_length(error_class) <= 64),
    recovery jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- A space can have only one unfinished migration. Abort and claim release this partial unique index; historical rows
-- remain as redacted evidence and as a permanent write fence while authority is not CLAIMED.
CREATE UNIQUE INDEX health_migration_one_active_space
    ON health_migration_runs(target_space_id)
    WHERE phase IN ('FROZEN', 'IMPORTING', 'VERIFIED', 'MISMATCH');
CREATE INDEX health_migration_runs_space ON health_migration_runs(target_space_id, created_at);

CREATE TABLE health_migration_batches (
    migration_id text NOT NULL REFERENCES health_migration_runs(migration_id) ON DELETE RESTRICT,
    batch_index integer NOT NULL CHECK (batch_index >= 0),
    batch_id text NOT NULL CHECK (octet_length(batch_id) BETWEEN 16 AND 128),
    domain text NOT NULL CHECK (domain IN ('intake', 'strength', 'archive', 'devices')),
    source_rows integer NOT NULL CHECK (source_rows BETWEEN 1 AND 256),
    op_count integer NOT NULL CHECK (op_count BETWEEN 1 AND 256),
    byte_count bigint NOT NULL CHECK (byte_count > 0 AND byte_count <= 4194304),
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    committed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (migration_id, batch_index),
    UNIQUE (migration_id, batch_id)
);
