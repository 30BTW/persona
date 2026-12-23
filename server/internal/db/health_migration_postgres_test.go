package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
}

func newHealthMigrationFixture(t *testing.T) *healthMigrationFixture {
	t.Helper()
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	at := time.Now().UTC().Truncate(time.Microsecond)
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
	source, err := f.db.SnapshotHealthLegacySource(f.ctx, f.epoch)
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

func TestHealthMigrationSeedCrashResumeVerifyAndClaim(t *testing.T) {
	f := newHealthMigrationFixture(t)
	var sourceSeq int64
	if err := f.db.pool.QueryRow(f.ctx, `INSERT INTO health_intake(id,kind,amount,at)
		VALUES('11111111-1111-5111-8111-111111111111','water',250.0,'2026-12-23T01:02:03Z') RETURNING seq`).
		Scan(&sourceSeq); err != nil {
		t.Fatal(err)
	}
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
	}, source.Manifest.Watermarks)
	if err != nil {
		t.Fatalf("independent verification: %v", err)
	}
	if len(readback.Domains) != 3 || readback.RecordCount != 2 {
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
	claimed, err := f.db.ClaimHealthMigration(f.ctx, migrationID, f.epoch, [32]byte{4})
	if err != nil {
		t.Fatalf("claim: %v", err)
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
		run, _, err := lockHealthMigrationRunTx(ctx, f.db, txB, migrationID, f.epoch, true, false)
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
	source, err := f.db.SnapshotHealthLegacySource(f.ctx, f.epoch)
	if err != nil {
		t.Fatal(err)
	}
	if len(source.Manifest.Tables) != len(healthSourceTables) {
		t.Fatalf("table facts = %d, want %d", len(source.Manifest.Tables), len(healthSourceTables))
	}
	read, err := f.db.ReadHealthLegacyDomains(f.ctx, f.epoch, source.Digest, "health")
	if err != nil {
		t.Fatal(err)
	}
	for _, domain := range []string{"intake", "strength", "archive", "devices"} {
		if len(read.Domains[domain]) == 0 || !json.Valid(read.Domains[domain]) {
			t.Fatalf("domain %s input = %s", domain, read.Domains[domain])
		}
	}
	if fmt.Sprint(read.Manifest.Watermarks) == "" {
		t.Fatal("missing watermarks")
	}
}
