package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/extension"
)

const testHealthMigrationSpace = "health-migration-test-space-0001"

type healthMigrationFixture struct {
	db     *DB
	ctx    context.Context
	target HealthMigrationTarget
	grants *extension.StoragePermission
	epoch  int64
	water  HealthLegacyWaterState
}

func newHealthMigrationFixture(t *testing.T) *healthMigrationFixture {
	t.Helper()
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	at := time.Now().UTC().Truncate(time.Microsecond)
	// TruncateForTest removes the migration's synthetic parent along with application rows.
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,state)
		VALUES($1,NULL,'',NULL,'{}'::jsonb) ON CONFLICT (id) DO NOTHING`,
		healthMigrationDetachedSpaceID); err != nil {
		t.Fatalf("insert detached-space anchor: %v", err)
	}
	grants := &extension.StoragePermission{Records: []string{"entries", "state", "strength_sets", "archive_samples"}}
	grantedJSON, _ := json.Marshal(map[string]any{"storage": grants})
	grantDigest := sha256.Sum256(mustMigrationJSON(t, grants))
	_, err := d.pool.Exec(ctx, `INSERT INTO plugins(id,source,version,manifest,granted,granted_digest,
		enabled,public_id,package_digest,installed_at,updated_at,remote)
		VALUES('health','installed','0.1.0','{}'::jsonb,$2::jsonb,'',true,'health','sha256:test-package',$1,$1,NULL)`,
		at, grantedJSON)
	if err != nil {
		t.Fatalf("insert plugin: %v", err)
	}
	_, err = d.pool.Exec(ctx, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,runtime,state)
		VALUES($1,'health','health',$2,'','{}'::jsonb)`, testHealthMigrationSpace, at)
	if err != nil {
		t.Fatalf("insert space: %v", err)
	}
	f := &healthMigrationFixture{db: d, ctx: ctx, grants: grants, epoch: 1}
	f.target = HealthMigrationTarget{
		Extension: "health", StorageKey: "health", SpaceID: testHealthMigrationSpace,
		PluginID: "health", PublicID: "health", InstallationGeneration: at.UnixMicro(),
		InstalledAt: at, UpdatedAt: at, PackageVersion: "0.1.0",
		PackageDigest: "sha256:test-package", GrantDigest: grantDigest, Runtime: "",
	}
	return f
}

func mustMigrationJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (f *healthMigrationFixture) freeze(t *testing.T) int64 {
	t.Helper()
	out, err := f.db.FreezeHealthAuthority(f.ctx, f.epoch)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	f.epoch = out.Epoch
	return out.Epoch
}

func (f *healthMigrationFixture) begin(t *testing.T, migrationID string) *HealthMigrationRun {
	t.Helper()
	run, err := f.db.BeginHealthMigration(f.ctx, HealthMigrationBegin{
		MigrationID: migrationID, ManagerID: "manager-test", Epoch: f.epoch, Target: f.target,
		ApprovedCollections: []string{"entries", "state", "strength_sets", "archive_samples"},
		ConfirmationDigest:  [32]byte{1}, PreflightDigest: [32]byte{2},
		BackupID: "backup-test-1", BackupDigest: "sha256:backup",
	})
	if err != nil {
		t.Fatalf("begin migration: %v", err)
	}
	return run
}

func (f *healthMigrationFixture) bindSourceAndConversion(t *testing.T, migrationID string) *HealthLegacySource {
	t.Helper()
	source, err := f.db.SnapshotHealthLegacySource(f.ctx, f.epoch, f.water)
	if err != nil {
		t.Fatalf("snapshot source: %v", err)
	}
	if err := f.db.SaveHealthMigrationSnapshot(f.ctx, migrationID, f.epoch,
		mustMigrationJSON(t, source.Manifest), source.Digest, source.Manifest.Watermarks); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	conversion := json.RawMessage(`{"domains":{"intake":"test"}}`)
	if err := f.db.SaveHealthMigrationConversion(f.ctx, migrationID, f.epoch, conversion, [32]byte{3}); err != nil {
		t.Fatalf("save conversion: %v", err)
	}
	return source
}

func testEntryOp(seq int64) HealthMigrationSeedOp {
	return HealthMigrationSeedOp{
		Collection: "entries", Key: "11111111-1111-5111-8111-111111111111",
		SortKey: []byte("entry-sort"), SourceSeq: seq,
		Value: []byte(`{"id":"11111111-1111-5111-8111-111111111111","kind":"water","amount_tenths":2500,"at":"2026-12-23T01:02:03Z"}`),
	}
}

func testStateOp() HealthMigrationSeedOp {
	return HealthMigrationSeedOp{
		Collection: "state", Key: "items", SortKey: []byte("items"),
		Value: []byte(`{"items":["water","protein"],"revision":3}`),
	}
}

func TestAbortHealthAuthorityRejectsActiveMigrationRun(t *testing.T) {
	f := newHealthMigrationFixture(t)
	epoch := f.freeze(t)
	migrationID := "health-abort-active-run-0001"
	run := f.begin(t, migrationID)
	if run.Epoch != epoch || run.Phase != HealthMigrationFrozen {
		t.Fatalf("begin run = %+v", run)
	}

	if _, err := f.db.AbortHealthAuthority(f.ctx, epoch); !errors.Is(err, ErrHealthMigrationConflict) {
		t.Fatalf("abort with active run error = %v, want %v", err, ErrHealthMigrationConflict)
	}

	authority, err := f.db.HealthAuthoritySnapshot(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if authority.State != HealthAuthorityFrozen || authority.Epoch != epoch ||
		authority.Migration.MigrationID != migrationID {
		t.Fatalf("authority changed after rejected abort: %+v", authority)
	}
	current, err := f.db.HealthMigrationRun(f.ctx, migrationID)
	if err != nil || current.Phase != HealthMigrationFrozen {
		t.Fatalf("active run changed after rejected abort: %+v err=%v", current, err)
	}
}

func TestHealthMigrationSeedCrashResumeVerifyAndClaim(t *testing.T) {
	f := newHealthMigrationFixture(t)
	var sourceSeq int64
	if err := f.db.pool.QueryRow(f.ctx, `INSERT INTO health_intake(id,kind,amount,at)
		VALUES('11111111-1111-5111-8111-111111111111','water',250.0,'2026-12-23T01:02:03Z') RETURNING seq`).
		Scan(&sourceSeq); err != nil {
		t.Fatal(err)
	}
	setHealthMigrationSetting(t, f, "health.items", `{"items":["water","protein"],"revision":3}`)
	f.freeze(t)
	const migrationID = "health-migration-claim-0001"
	f.begin(t, migrationID)
	source := f.bindSourceAndConversion(t, migrationID)
	if source.Manifest.Watermarks["entries"] != sourceSeq {
		t.Fatalf("entries watermark = %d, want %d", source.Manifest.Watermarks["entries"], sourceSeq)
	}
	batch := HealthMigrationSeedBatch{
		MigrationID: migrationID, Epoch: f.epoch, Index: 0, Domain: "intake", SourceRows: 2,
		Ops: []HealthMigrationSeedOp{testEntryOp(sourceSeq), testStateOp()},
	}
	crashErr := errors.New("injected crash before checkpoint")
	_, err := f.db.seedHealthMigrationBatch(f.ctx, batch, func(pgx.Tx) error { return crashErr })
	if !errors.Is(err, crashErr) {
		t.Fatalf("crash injection error = %v", err)
	}
	var records, batches int
	if err := f.db.pool.QueryRow(f.ctx, `SELECT count(*) FROM extension_records WHERE space_id=$1`, testHealthMigrationSpace).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if err := f.db.pool.QueryRow(f.ctx, `SELECT count(*) FROM health_migration_batches WHERE migration_id=$1`, migrationID).Scan(&batches); err != nil {
		t.Fatal(err)
	}
	if records != 0 || batches != 0 {
		t.Fatalf("failed batch leaked records=%d batches=%d", records, batches)
	}
	first, err := f.db.SeedHealthMigrationBatch(f.ctx, batch)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	retry, err := f.db.SeedHealthMigrationBatch(f.ctx, batch)
	if err != nil || !retry.Committed || retry.RecordCount != 2 || retry.Digest != first.Digest {
		t.Fatalf("retry = %+v, %v; first=%+v", retry, err, first)
	}
	if err := f.db.pool.QueryRow(f.ctx, `SELECT count(*) FROM extension_records WHERE space_id=$1`, testHealthMigrationSpace).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if records != 2 {
		t.Fatalf("records after retry = %d", records)
	}

	expected := []HealthMigrationSeedOp{testEntryOp(sourceSeq), testStateOp()}
	readback, err := f.db.VerifyHealthMigrationTarget(f.ctx, migrationID, expected, map[string]string{
		"entries": "intake", "state": "settings",
	}, source.Manifest.Watermarks, nil)
	if err != nil {
		t.Fatalf("independent verification: %v", err)
	}
	if len(readback.Domains) != 4 || readback.RecordCount != 2 {
		t.Fatalf("readback = %+v", readback)
	}
	for _, domain := range readback.Domains {
		if !domain.Match {
			t.Fatalf("domain mismatch: %+v", domain)
		}
	}
	verificationRaw := mustMigrationJSON(t, readback)
	if err := f.db.SaveHealthMigrationVerification(f.ctx, migrationID, f.epoch, verificationRaw,
		[32]byte{4}, readback.Heads, true); err != nil {
		t.Fatalf("save verification: %v", err)
	}
	claimed, moved, err := f.db.ClaimHealthMigration(f.ctx, migrationID, f.epoch, [32]byte{4})
	if err != nil || !moved {
		t.Fatalf("claim: first=%v, %v", moved, err)
	}
	if again, first, err := f.db.ClaimHealthMigration(f.ctx, migrationID, f.epoch, [32]byte{4}); err != nil || first || again.Epoch != claimed.Epoch {
		t.Fatalf("the same claim again = %+v, first=%v, %v", again, first, err)
	}
	if _, first, err := f.db.ClaimHealthMigration(f.ctx, migrationID, f.epoch, [32]byte{5}); !errors.Is(err, ErrHealthMigrationConflict) || first {
		t.Fatalf("a claim with another digest: first=%v, %v", first, err)
	}
	if claimed.State != HealthAuthorityClaimed || claimed.Epoch != f.epoch+1 {
		t.Fatalf("claimed = %+v", claimed)
	}
	authority, err := f.db.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.Target.SpaceID != testHealthMigrationSpace || authority.Epoch != f.epoch+1 {
		t.Fatalf("authority = %+v, err=%v", authority, err)
	}
	if err := f.db.CheckHealthAuthorityStartup(f.ctx); err != nil {
		t.Fatalf("claimed startup checks: %v", err)
	}

	// A normal post-claim write must allocate strictly above the frozen source watermark.
	_, err = f.db.pool.Exec(f.ctx, `UPDATE extension_storage_spaces SET runtime='run-after-claim' WHERE id=$1`,
		testHealthMigrationSpace)
	if err != nil {
		t.Fatal(err)
	}
	scope := extension.StorageScope{
		Plugin: "health", PublicID: "health", Run: "run-after-claim",
		InstalledAt: f.target.InstalledAt, UpdatedAt: f.target.UpdatedAt, Granted: f.grants,
	}
	tx, err := f.db.beginStorage(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockRecordSpace(f.ctx, tx, scope); err != nil {
		t.Fatalf("lock claimed space: %v", err)
	}
	nextOp := extension.RecordOperation{
		Op: extension.RecordOpPut, Collection: "entries", Key: "22222222-2222-5222-8222-222222222222",
		Expected: 0, SortKey: []byte("entry-sort-2"),
		Data: []byte(`{"id":"22222222-2222-5222-8222-222222222222","amount_tenths":100}`),
	}
	if _, err := publishRecordOperations(f.ctx, tx, testHealthMigrationSpace, nil,
		[]extension.RecordOperation{nextOp}); err != nil {
		t.Fatalf("post-claim write: %v", err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	var highSeq, maxSeq int64
	if err := f.db.pool.QueryRow(f.ctx, `SELECT high_seq FROM extension_record_heads
		WHERE space_id=$1 AND collection='entries'`, testHealthMigrationSpace).Scan(&highSeq); err != nil {
		t.Fatal(err)
	}
	if err := f.db.pool.QueryRow(f.ctx, `SELECT max(seq) FROM extension_records
		WHERE space_id=$1 AND collection='entries'`, testHealthMigrationSpace).Scan(&maxSeq); err != nil {
		t.Fatal(err)
	}
	if highSeq != sourceSeq+1 || maxSeq != sourceSeq+1 {
		t.Fatalf("post-claim high=%d max=%d, want %d", highSeq, maxSeq, sourceSeq+1)
	}
}

func TestHealthMigrationAbortProofAndAtomicLegacyRestore(t *testing.T) {
	f := newHealthMigrationFixture(t)
	f.freeze(t)
	const migrationID = "health-migration-abort-0001"
	f.begin(t, migrationID)
	source := f.bindSourceAndConversion(t, migrationID)
	batch := HealthMigrationSeedBatch{MigrationID: migrationID, Epoch: f.epoch, Index: 0, Domain: "intake",
		SourceRows: 1, Ops: []HealthMigrationSeedOp{testStateOp()}}
	if _, err := f.db.SeedHealthMigrationBatch(f.ctx, batch); err != nil {
		t.Fatal(err)
	}

	// An extra row that is not covered by the migration digest makes abort refuse cleanup.
	if _, err := f.db.pool.Exec(f.ctx, `INSERT INTO extension_records(space_id,collection,record_key,sort_key,seq,value_bytes)
		VALUES($1,'state','unexpected', '', 99, '{}')`, testHealthMigrationSpace); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AbortHealthMigration(f.ctx, migrationID, f.epoch); !errors.Is(err, ErrHealthMigrationVerification) {
		t.Fatalf("abort with extra row error = %v", err)
	}
	if _, err := f.db.pool.Exec(f.ctx, `DELETE FROM extension_records WHERE space_id=$1 AND collection='state' AND record_key='unexpected'`,
		testHealthMigrationSpace); err != nil {
		t.Fatal(err)
	}
	manifest, err := f.db.AbortHealthMigration(f.ctx, migrationID, f.epoch)
	if err != nil {
		t.Fatalf("abort: %v", err)
	}
	if !manifest.Cleaned || manifest.AuthorityState != HealthAuthorityLegacy || manifest.TargetDigest == "" {
		t.Fatalf("manifest = %+v", manifest)
	}
	var heads, records int
	if err := f.db.pool.QueryRow(f.ctx, `SELECT count(*) FROM extension_record_heads WHERE space_id=$1`,
		testHealthMigrationSpace).Scan(&heads); err != nil {
		t.Fatal(err)
	}
	if err := f.db.pool.QueryRow(f.ctx, `SELECT count(*) FROM extension_records WHERE space_id=$1`,
		testHealthMigrationSpace).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if heads != 0 || records != 0 {
		t.Fatalf("abort left heads=%d records=%d", heads, records)
	}
	authority, err := f.db.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != HealthAuthorityLegacy || authority.Epoch != f.epoch+1 {
		t.Fatalf("authority after abort = %+v, %v", authority, err)
	}
	replayed, err := f.db.AbortHealthMigration(f.ctx, migrationID, f.epoch)
	if err != nil || !replayed.Cleaned {
		t.Fatalf("lost-response abort replay = %+v, %v", replayed, err)
	}
	_ = source
}

func TestAbortHealthMigrationBeginOwnsOnlyItsFreeze(t *testing.T) {
	f := newHealthMigrationFixture(t)
	frozen, created, err := f.db.FreezeHealthMigration(f.ctx, 1, f.target)
	if err != nil || !created || frozen.Epoch != 2 {
		t.Fatalf("creator freeze = %+v created=%v err=%v", frozen, created, err)
	}
	repeated, created, err := f.db.FreezeHealthMigration(f.ctx, 1, f.target)
	if err != nil || created || repeated.Epoch != 2 {
		t.Fatalf("concurrent freeze = %+v created=%v err=%v", repeated, created, err)
	}
	if _, err := f.db.AbortHealthMigrationBegin(f.ctx, 2, "health-migration-loser", false); !errors.Is(err, ErrHealthMigrationConflict) {
		t.Fatalf("non-creator abort error = %v", err)
	}
	authority, err := f.db.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != HealthAuthorityFrozen || authority.Epoch != 2 {
		t.Fatalf("winner freeze after loser abort = %+v, %v", authority, err)
	}
	if _, err := f.db.AbortHealthMigrationBegin(f.ctx, 2, "health-migration-creator", true); err != nil {
		t.Fatalf("creator abort: %v", err)
	}
	authority, err = f.db.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != HealthAuthorityLegacy || authority.Epoch != 3 {
		t.Fatalf("authority after creator abort = %+v, %v", authority, err)
	}
}

func TestAbortHealthMigrationBeginCannotAbortCheckpointedWinner(t *testing.T) {
	f := newHealthMigrationFixture(t)
	f.freeze(t)
	const winnerID = "health-migration-winner-0001"
	f.begin(t, winnerID)
	if _, err := f.db.AbortHealthMigrationBegin(f.ctx, f.epoch, "health-migration-loser-0001", true); !errors.Is(err, ErrHealthMigrationConflict) {
		t.Fatalf("loser abort after winner checkpoint error = %v", err)
	}
	authority, err := f.db.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != HealthAuthorityFrozen || authority.Epoch != f.epoch ||
		authority.Migration.MigrationID != winnerID {
		t.Fatalf("winner authority changed = %+v, %v", authority, err)
	}
	run, err := f.db.HealthMigrationRun(f.ctx, winnerID)
	if err != nil || run.Phase != HealthMigrationFrozen {
		t.Fatalf("winner run = %+v, %v", run, err)
	}
	if _, err := f.db.AbortHealthMigration(f.ctx, winnerID, f.epoch); err != nil {
		t.Fatalf("cleanup abort: %v", err)
	}
}

func TestHealthMigrationAbortedHistoryAllowsRetainedSpacePurge(t *testing.T) {
	f := newHealthMigrationFixture(t)
	f.freeze(t)
	const migrationID = "health-migration-purge-0001"
	f.begin(t, migrationID)
	if _, err := f.db.AbortHealthMigration(f.ctx, migrationID, f.epoch); err != nil {
		t.Fatalf("abort migration: %v", err)
	}
	row := extension.Record{ID: "health", Version: "0.1.0", InstalledAt: f.target.InstalledAt,
		Source: extension.SourceInstalled}
	if err := f.db.DeleteExtensionRecordRetainingData(f.ctx, row, true); err != nil {
		t.Fatalf("uninstall with retained data: %v", err)
	}
	scope := extension.StorageScope{PublicID: "health", Owner: true, InstalledAt: f.target.InstalledAt}
	removed, err := f.db.PurgeRetainedSpace(f.ctx, scope, testHealthMigrationSpace, func(string) error { return nil })
	if err != nil || !removed {
		t.Fatalf("explicit purge after aborted migration: removed=%v err=%v", removed, err)
	}
	var spaceRows int
	if err := f.db.pool.QueryRow(f.ctx, `SELECT count(*) FROM extension_storage_spaces WHERE id=$1`,
		testHealthMigrationSpace).Scan(&spaceRows); err != nil || spaceRows != 0 {
		t.Fatalf("space rows=%d err=%v, want 0", spaceRows, err)
	}
	history, err := f.db.HealthMigrationRun(f.ctx, migrationID)
	if err != nil || history.Phase != HealthMigrationAborted || history.Target.SpaceID != "" {
		t.Fatalf("redacted history = %+v, %v", history, err)
	}
	var rawSpaceID string
	if err := f.db.pool.QueryRow(f.ctx, `SELECT target_space_id FROM health_migration_runs WHERE migration_id=$1`,
		migrationID).Scan(&rawSpaceID); err != nil || rawSpaceID != healthMigrationDetachedSpaceID {
		t.Fatalf("raw target_space_id=%q err=%v, want anchor", rawSpaceID, err)
	}

	// N-1 scans target_space_id directly into a string in both the shared run columns and the lock pre-read.
	oldColumns := strings.Replace(healthMigrationRunColumns, healthMigrationTargetSpaceSQL, "target_space_id", 1)
	oldRun, err := scanHealthMigrationRun(f.db.pool.QueryRow(f.ctx,
		`SELECT `+oldColumns+` FROM health_migration_runs WHERE migration_id=$1`, migrationID))
	if err != nil || oldRun.Target.SpaceID != healthMigrationDetachedSpaceID {
		t.Fatalf("old shared-column scan = %+v, %v", oldRun, err)
	}
	var pluginID, lockSpaceID, installationID, runtime string
	var installedAt, updatedAt time.Time
	var generation int64
	err = f.db.pool.QueryRow(f.ctx, `SELECT plugin_id, target_space_id, installation_id, installed_at,
		installation_updated_at, installation_generation, runtime_pinned
		FROM health_migration_runs WHERE migration_id=$1`, migrationID).
		Scan(&pluginID, &lockSpaceID, &installationID, &installedAt, &updatedAt, &generation, &runtime)
	if err != nil || lockSpaceID != healthMigrationDetachedSpaceID {
		t.Fatalf("old lock pre-read target_space_id=%q err=%v", lockSpaceID, err)
	}

	// Repair a NULL row left by the preceding purge build, as a new Manager startup does before serving older peers.
	if _, err := f.db.pool.Exec(f.ctx,
		`UPDATE health_migration_runs SET target_space_id=NULL WHERE migration_id=$1`, migrationID); err != nil {
		t.Fatalf("old NULL detach write: %v", err)
	}
	if err := f.db.repairDetachedHealthMigrationRuns(f.ctx); err != nil {
		t.Fatalf("repair terminal NULL run: %v", err)
	}
	if err := f.db.pool.QueryRow(f.ctx, `SELECT target_space_id FROM health_migration_runs WHERE migration_id=$1`,
		migrationID).Scan(&rawSpaceID); err != nil || rawSpaceID != healthMigrationDetachedSpaceID {
		t.Fatalf("repaired target_space_id=%q err=%v, want anchor", rawSpaceID, err)
	}
}

func TestHealthMigrationActiveRunBlocksRetainedSpacePurge(t *testing.T) {
	f := newHealthMigrationFixture(t)
	f.freeze(t)
	const migrationID = "health-migration-active-purge-0001"
	f.begin(t, migrationID)
	row := extension.Record{ID: "health", Version: "0.1.0", InstalledAt: f.target.InstalledAt,
		Source: extension.SourceInstalled}
	if err := f.db.DeleteExtensionRecordRetainingData(f.ctx, row, true); err != nil {
		t.Fatalf("uninstall with retained data: %v", err)
	}
	scope := extension.StorageScope{PublicID: "health", Owner: true, InstalledAt: f.target.InstalledAt}
	if removed, err := f.db.PurgeRetainedSpace(f.ctx, scope, testHealthMigrationSpace, func(string) error { return nil }); err == nil {
		t.Fatalf("active migration purge succeeded (removed=%v)", removed)
	}
	var spaceRows, runRows int
	if err := f.db.pool.QueryRow(f.ctx, `SELECT
		(SELECT count(*) FROM extension_storage_spaces WHERE id=$1),
		(SELECT count(*) FROM health_migration_runs WHERE migration_id=$2 AND target_space_id=$1 AND phase='FROZEN')`,
		testHealthMigrationSpace, migrationID).Scan(&spaceRows, &runRows); err != nil {
		t.Fatal(err)
	}
	if spaceRows != 1 || runRows != 1 {
		t.Fatalf("active purge changed ownership: spaces=%d runs=%d", spaceRows, runRows)
	}
}

func TestHealthMigrationRejectsChangedInstallationAndStaleEpoch(t *testing.T) {
	f := newHealthMigrationFixture(t)
	f.freeze(t)
	target := f.target
	target.PackageDigest = "sha256:changed"
	_, err := f.db.BeginHealthMigration(f.ctx, HealthMigrationBegin{
		MigrationID: "health-migration-stale-0001", ManagerID: "manager-test", Epoch: f.epoch,
		Target: target, ApprovedCollections: []string{"entries"}, ConfirmationDigest: [32]byte{1},
		PreflightDigest: [32]byte{2},
	})
	if !errors.Is(err, ErrHealthMigrationConflict) {
		t.Fatalf("changed package error = %v", err)
	}
	if _, err := f.db.BeginHealthMigration(f.ctx, HealthMigrationBegin{
		MigrationID: "health-migration-stale-0002", ManagerID: "manager-test", Epoch: f.epoch - 1,
		Target: f.target, ApprovedCollections: []string{"entries"}, ConfirmationDigest: [32]byte{1},
		PreflightDigest: [32]byte{2},
	}); !errors.Is(err, ErrHealthMigrationConflict) {
		t.Fatalf("stale epoch error = %v", err)
	}
}

func TestHealthMigrationLockOrderDeadlockCounterexample(t *testing.T) {
	f := newHealthMigrationFixture(t)
	f.freeze(t)
	const migrationID = "health-migration-locks-0001"
	f.begin(t, migrationID)
	f.bindSourceAndConversion(t, migrationID)

	// Transaction A takes authority first, then tries plugins: the reverse of the canonical order.
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	txA, err := f.db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer txA.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := txA.Exec(ctx, `SELECT state FROM health_authority WHERE singleton=1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}

	type lockResult struct {
		run *HealthMigrationRun
		err error
	}
	bResult := make(chan lockResult, 1)
	txB, err := f.db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer txB.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	go func() {
		run, _, err := lockHealthMigrationRunTx(ctx, f.db, txB, migrationID, f.epoch, true, false, false)
		bResult <- lockResult{run: run, err: err}
	}()

	// Wait until B holds the plugin/space/head/quota locks and is waiting for authority.
	waitForPGBackendLock(t, f.db, ctx, "%FROM health_authority%", nil)
	_, errA := txA.Exec(ctx, `SELECT id FROM plugins WHERE id='health' FOR UPDATE`)
	var pgErr *pgconn.PgError
	deadlockedA := errors.As(errA, &pgErr) && pgErr.Code == "40P01"

	var errB error
	select {
	case result := <-bResult:
		errB = result.err
	case <-ctx.Done():
		t.Fatal("canonical lock transaction did not finish")
	}
	deadlockedB := errors.As(errB, &pgErr) && pgErr.Code == "40P01"
	if !deadlockedA && !deadlockedB {
		t.Fatalf("reverse-order pair did not reach PostgreSQL deadlock detection: A=%v B=%v", errA, errB)
	}
	_ = txA.Rollback(context.WithoutCancel(ctx))
	_ = txB.Rollback(context.WithoutCancel(ctx))
	// The point of the counterexample: authority-first can deadlock. Canonical seed/retry calls all take the same
	// order and must instead serialize without 40P01.
	batch := HealthMigrationSeedBatch{MigrationID: migrationID, Epoch: f.epoch, Index: 0, Domain: "intake",
		SourceRows: 1, Ops: []HealthMigrationSeedOp{testStateOp()}}
	errs := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := f.db.SeedHealthMigrationBatch(ctx, batch)
			errs <- err
		}()
	}
	for range 8 {
		if err := <-errs; err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "40P01" {
				t.Fatalf("canonical concurrent seed deadlocked: %v", err)
			}
			t.Fatalf("concurrent seed: %v", err)
		}
	}
}

func TestHealthMigrationSnapshotKeysetAcrossAllTables(t *testing.T) {
	f := newHealthMigrationFixture(t)
	f.freeze(t)
	source, err := f.db.SnapshotHealthLegacySource(f.ctx, f.epoch, f.water)
	if err != nil {
		t.Fatal(err)
	}
	if len(source.Manifest.Tables) != len(healthSourceTables) {
		t.Fatalf("table facts = %d, want %d", len(source.Manifest.Tables), len(healthSourceTables))
	}
	read, pages, err := f.walk(source.Digest)
	if err != nil || read.Digest != source.Digest {
		t.Fatalf("walk: digest %x, want %x, %v", read.Digest, source.Digest, err)
	}
	// An empty Hub still has the domains' single records: the default items and the tell counter.
	if len(pages) != 2 || pages[0].Domain != "intake" || pages[1].Domain != "devices" {
		t.Fatalf("pages = %+v", pages)
	}
}

func (f *healthMigrationFixture) walk(digest [32]byte) (*HealthLegacySource, []HealthLegacyPage, error) {
	return f.db.ReadHealthLegacyPages(f.ctx, f.epoch, digest, "health", f.water)
}

// The read of a long history is not cut off by the time the pool allows a statement: a row that reports the setting says
// so from inside the read.
func TestHealthLegacyReadHasNoStatementTimeout(t *testing.T) {
	d, err := Open(t.Context(), migratedDatabase(t, AllSets), AllSets, WithStatementTimeout(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	enableHealthAuthorityForTest(t, d)
	if _, err := d.pool.Exec(t.Context(), `ALTER TABLE health_strength_exercises RENAME TO replaced;
		CREATE VIEW health_strength_exercises AS SELECT '00000000-0000-4000-8000-000000000001'::uuid AS id,
			'timeout ' || current_setting('statement_timeout') AS name`); err != nil {
		t.Fatal(err)
	}
	f := &healthMigrationFixture{db: d, ctx: t.Context(), epoch: 1}
	f.freeze(t)
	source, err := d.SnapshotHealthLegacySource(t.Context(), f.epoch, f.water)
	if err != nil {
		t.Fatal(err)
	}
	_, pages, err := f.walk(source.Digest) // the digest covers the row, so both reads saw the same setting
	if err != nil || len(pages) == 0 || !strings.Contains(string(pages[0].Rows), `"timeout 0"`) {
		t.Fatalf("pages = %s, %v", pages, err)
	}
}

func setHealthMigrationSetting(t *testing.T, f *healthMigrationFixture, key, value string) {
	t.Helper()
	if _, err := f.db.pool.Exec(f.ctx, `INSERT INTO settings(key,value) VALUES($1,$2::jsonb)
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, key, value); err != nil {
		t.Fatalf("set %s: %v", key, err)
	}
}

func TestHealthMigrationWorkoutTaskAndRunEvidence(t *testing.T) {
	f := newHealthMigrationFixture(t)
	const (
		workoutA = "aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa"
		workoutB = "bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb"
		taskA    = "task-a-health"
		taskB    = "workout-" + workoutB
	)
	reportA := `{"id":"` + workoutA + `","activity":"Running","duration":123}`
	reportB := `{"id":"` + workoutB + `","activity":"Strength training","duration":456}`
	tasks := []map[string]any{
		{"id": taskA, "workout_id": "AAAAAAAA-AAAA-5AAA-8AAA-AAAAAAAAAAAA", "created_at": "2026-12-23T10:11:12Z",
			"prompt": "the prompt has no measurement JSON", "space": "health"},
		{"id": taskB, "created_at": "2026-12-23T11:12:13Z",
			"prompt": "Workout measurements:\n" + reportB, "space": "health"},
		{"id": "unrelated-health-task", "space": "health", "prompt": "daily briefing"},
	}
	runs := []map[string]any{
		{"id": "run-a", "ref_id": taskA, "summary": "not the workout report", "at": "2026-12-23T10:12:00Z"},
		{"id": "run-b", "ref_id": taskB, "summary": "another run summary", "at": "2026-12-23T11:13:00Z"},
		{"id": "run-unrelated", "ref_id": "unrelated-health-task", "summary": "exclude me"},
	}
	taskJSON, _ := json.Marshal(tasks)
	runJSON, _ := json.Marshal(runs)
	setHealthMigrationSetting(t, f, "assistant.tasks", string(taskJSON))
	setHealthMigrationSetting(t, f, "assistant.runs", string(runJSON))
	setHealthMigrationSetting(t, f, "health.workout.receipt."+workoutA, `true`)
	if _, err := f.db.pool.Exec(f.ctx, `INSERT INTO health_strength_workouts(id,start_at,end_at,report,created_at)
		VALUES($1::uuid,'2026-12-23T10:00:00Z','2026-12-23T11:00:00Z',$2::jsonb,'2026-12-23T10:00:00Z')`,
		workoutA, reportA); err != nil {
		t.Fatalf("insert strength report: %v", err)
	}

	first, err := f.db.PreflightHealthLegacyManifest(f.ctx, 1, f.water)
	if err != nil {
		t.Fatalf("first preflight: %v", err)
	}
	tasks[0], tasks[1] = tasks[1], tasks[0]
	runs[0], runs[1] = runs[1], runs[0]
	taskJSON, _ = json.Marshal(tasks)
	runJSON, _ = json.Marshal(runs)
	setHealthMigrationSetting(t, f, "assistant.tasks", string(taskJSON))
	setHealthMigrationSetting(t, f, "assistant.runs", string(runJSON))
	second, err := f.db.PreflightHealthLegacyManifest(f.ctx, 1, f.water)
	if err != nil {
		t.Fatalf("reordered preflight: %v", err)
	}
	if first.Digest != second.Digest {
		t.Fatal("assistant evidence order changed the source digest")
	}

	f.freeze(t)
	snapshot, err := f.db.SnapshotHealthLegacySource(f.ctx, f.epoch, f.water)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Digest != second.Digest {
		t.Fatal("frozen source digest differs from preflight with unchanged evidence")
	}
	read, pages, err := f.walk(snapshot.Digest)
	if err != nil {
		t.Fatalf("read pages: %v", err)
	}
	last := pages[len(pages)-1]
	var devices struct {
		Workouts []struct {
			WorkoutID  string          `json:"workout_id"`
			Accepted   *bool           `json:"accepted"`
			TaskID     string          `json:"task_id"`
			TaskExists bool            `json:"task_exists"`
			AcceptedAt *string         `json:"accepted_at"`
			Report     json.RawMessage `json:"report"`
		} `json:"workouts"`
	}
	if err := json.Unmarshal(last.Rows, &devices); err != nil {
		t.Fatal(err)
	}
	if len(devices.Workouts) != 2 || len(read.Reports) != 2 {
		t.Fatalf("workouts = %d, reports = %d, want receipted plus task-only: %s", len(devices.Workouts), len(read.Reports), last.Rows)
	}
	byID := map[string]int{}
	for i, workout := range devices.Workouts {
		byID[workout.WorkoutID] = i
	}
	a := devices.Workouts[byID[workoutA]]
	if a.Accepted == nil || !*a.Accepted || a.TaskID != taskA || !a.TaskExists ||
		a.AcceptedAt == nil || *a.AcceptedAt != "2026-12-23T10:11:12Z" {
		t.Fatalf("receipted workout evidence = %+v", a)
	}
	var reportAValue map[string]any
	if err := json.Unmarshal(a.Report, &reportAValue); err != nil || reportAValue["activity"] != "Running" {
		t.Fatalf("receipted workout report = %s, %v", a.Report, err)
	}
	b := devices.Workouts[byID[workoutB]]
	if b.Accepted != nil || b.TaskID != taskB || !b.TaskExists || b.AcceptedAt == nil ||
		*b.AcceptedAt != "2026-12-23T11:12:13Z" {
		t.Fatalf("task-only workout evidence = %+v", b)
	}
	var reportBValue map[string]any
	if err := json.Unmarshal(b.Report, &reportBValue); err != nil || reportBValue["activity"] != "Strength training" {
		t.Fatalf("task-only workout report = %s, %v", b.Report, err)
	}
	if _, ok := reportBValue["summary"]; ok {
		t.Fatalf("run summary was used as workout report: %s", b.Report)
	}
	for _, key := range []string{"assistant.tasks", "assistant.runs"} {
		if snapshot.Manifest.HostPointers[key] == "" {
			t.Fatalf("%s evidence is not bound by the manifest", key)
		}
	}

	setHealthMigrationSetting(t, f, "assistant.runs", `[]`)
	if _, _, err := f.walk(snapshot.Digest); !errors.Is(err, ErrHealthMigrationConflict) {
		t.Fatalf("assistant evidence mutation error = %v, want digest conflict", err)
	}
}

func TestHealthMigrationWaterPendingDigestAndDefault(t *testing.T) {
	f := newHealthMigrationFixture(t)
	preflight := func() *HealthLegacySource {
		t.Helper()
		source, err := f.db.PreflightHealthLegacyManifest(f.ctx, 1, f.water)
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	noWater := preflight()
	if noWater.Manifest.Settings.WaterPending {
		t.Fatal("water pending without an installed water extension")
	}
	f.water = HealthLegacyWaterState{Installed: true}
	disabledNoReceipt := preflight()
	if !disabledNoReceipt.Manifest.Settings.WaterPending || disabledNoReceipt.Digest == noWater.Digest {
		t.Fatal("disabled water without import receipt was not bound as pending")
	}
	setHealthMigrationSetting(t, f, "health.intake.water_import", `{"at":"2026-12-23T00:00:00Z"}`)
	disabledWithReceipt := preflight()
	if disabledWithReceipt.Manifest.Settings.WaterPending || disabledWithReceipt.Digest == disabledNoReceipt.Digest {
		t.Fatal("disabled water with import receipt should clear pending and change the settings digest")
	}
	f.water.Enabled = true
	enabledWithReceipt := preflight()
	if !enabledWithReceipt.Manifest.Settings.WaterPending || enabledWithReceipt.Digest == disabledWithReceipt.Digest {
		t.Fatal("enabled water must remain pending even with an import receipt")
	}

	f.freeze(t)
	snapshot, err := f.db.SnapshotHealthLegacySource(f.ctx, f.epoch, f.water)
	if err != nil {
		t.Fatal(err)
	}
	_, pages, err := f.walk(snapshot.Digest)
	if err != nil {
		t.Fatal(err)
	}
	var intake struct {
		WaterPending bool `json:"water_pending"`
	}
	if err := json.Unmarshal(pages[0].Rows, &intake); err != nil {
		t.Fatal(err)
	}
	if !intake.WaterPending {
		t.Fatalf("intake input omitted water_pending: %s", pages[0].Rows)
	}
}

func TestHealthMigrationBatchQuotaFailureRollsBackWithoutCheckpoint(t *testing.T) {
	f := newHealthMigrationFixture(t)
	if _, err := f.db.pool.Exec(f.ctx, `INSERT INTO health_intake(id,kind,amount,at)
		VALUES('22222222-2222-5222-8222-222222222222','water',250.0,'2026-12-23T01:02:03Z')`); err != nil {
		t.Fatal(err)
	}
	f.freeze(t)
	const migrationID = "health-migration-quota-0001"
	f.begin(t, migrationID)
	f.bindSourceAndConversion(t, migrationID)
	if _, err := f.db.pool.Exec(f.ctx,
		`UPDATE extension_record_heads SET used_bytes=$2 WHERE space_id=$1`,
		testHealthMigrationSpace, extension.RecordSpaceBytes); err != nil {
		t.Fatal(err)
	}

	_, err := f.db.SeedHealthMigrationBatch(f.ctx, HealthMigrationSeedBatch{
		MigrationID: migrationID, Epoch: f.epoch, Index: 0, Domain: "intake", SourceRows: 1,
		Ops: []HealthMigrationSeedOp{testStateOp()},
	})
	if !errors.Is(err, extension.ErrStorageQuota) {
		t.Fatalf("quota failure error = %v, want %v", err, extension.ErrStorageQuota)
	}

	var records, batches, sourceRows int
	var lastBatchIndex int
	var phase string
	if err := f.db.pool.QueryRow(f.ctx,
		`SELECT count(*) FROM extension_records WHERE space_id=$1`, testHealthMigrationSpace).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if err := f.db.pool.QueryRow(f.ctx,
		`SELECT count(*) FROM health_migration_batches WHERE migration_id=$1`, migrationID).Scan(&batches); err != nil {
		t.Fatal(err)
	}
	if err := f.db.pool.QueryRow(f.ctx,
		`SELECT last_batch_index, phase FROM health_migration_runs WHERE migration_id=$1`, migrationID).
		Scan(&lastBatchIndex, &phase); err != nil {
		t.Fatal(err)
	}
	if err := f.db.pool.QueryRow(f.ctx, `SELECT count(*) FROM health_intake`).Scan(&sourceRows); err != nil {
		t.Fatal(err)
	}
	if records != 0 || batches != 0 || lastBatchIndex != -1 || phase != HealthMigrationImporting || sourceRows != 1 {
		t.Fatalf("quota failure leaked state: records=%d batches=%d last=%d phase=%s sourceRows=%d",
			records, batches, lastBatchIndex, phase, sourceRows)
	}
	authority, err := f.db.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != HealthAuthorityFrozen || authority.Epoch != f.epoch {
		t.Fatalf("authority after quota failure = %+v err=%v", authority, err)
	}
}
