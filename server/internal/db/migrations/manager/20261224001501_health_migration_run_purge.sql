-- Finished migration runs are redacted evidence, not owners of the extension storage space. Explicit owner purge can
-- therefore unlink CLAIMED/ABORTED history and delete the space. Active phases keep the existing RESTRICT foreign key,
-- so deleting their space still fails. The six JSON envelopes are opaque to SQL: their versioned shapes are decoded
-- and digest-checked by the host migration code, never queried as database columns.
ALTER TABLE health_migration_runs ALTER COLUMN target_space_id DROP NOT NULL;

COMMENT ON COLUMN health_migration_runs.source_watermarks IS
    'opaque: source collection watermark map, decoded and digest-checked by the migration snapshot';
COMMENT ON COLUMN health_migration_runs.snapshot IS
    'opaque: redacted source manifest envelope, bound by snapshot_digest and decoded by the migration service';
COMMENT ON COLUMN health_migration_runs.conversion IS
    'opaque: per-domain conversion evidence envelope, bound by conversion_digest and interpreted by the migration service';
COMMENT ON COLUMN health_migration_runs.verification IS
    'opaque: independent target-readback evidence, bound by verification_digest and validated by the verifier';
COMMENT ON COLUMN health_migration_runs.expected_heads IS
    'opaque: ordered per-collection expected-head list, consumed and checked by the migration verifier';
COMMENT ON COLUMN health_migration_runs.recovery IS
    'opaque: recovery manifest produced and consumed by migration abort and recovery flows';
