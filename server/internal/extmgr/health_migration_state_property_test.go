package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"pgregory.net/rapid"
)

func resetHealthMigrationPropertyState(t *testing.T, f *e2eFixture) {
	t.Helper()
	ctx := context.Background()
	err := f.database.Transaction(ctx, func(tx pgx.Tx) error {
		statements := []struct {
			sql  string
			args []any
		}{
			{`DELETE FROM health_migration_batches`, nil},
			{`DELETE FROM health_migration_runs`, nil},
			{`DELETE FROM extension_record_batches WHERE space_id=$1`, []any{e2eSpaceID}},
			{`DELETE FROM extension_record_heads WHERE space_id=$1`, []any{e2eSpaceID}},
			{`ALTER TABLE health_authority DISABLE TRIGGER health_authority_row_guard`, nil},
			{`DELETE FROM health_authority`, nil},
			{`INSERT INTO health_authority(singleton,state,epoch) VALUES(1,'LEGACY',1)`, nil},
			{`ALTER TABLE health_authority ENABLE TRIGGER health_authority_row_guard`, nil},
		}
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("reset migration property state: %v", err)
	}
	if err := f.database.EnableHealthAuthority(ctx); err != nil {
		t.Fatalf("enable health authority after reset: %v", err)
	}
}

func freezePropertySource(t *testing.T, f *e2eFixture) (int64, *db.HealthLegacySource) {
	t.Helper()
	frozen, _, err := f.database.FreezeHealthMigration(f.ctx, 1, f.target)
	if err != nil {
		t.Fatalf("freeze property migration: %v", err)
	}
	source, err := f.database.SnapshotHealthLegacySource(f.ctx, frozen.Epoch, db.HealthLegacyWaterState{})
	if err != nil {
		t.Fatalf("snapshot property source: %v", err)
	}
	return frozen.Epoch, source
}

func beginPropertyMigration(t *testing.T, f *e2eFixture, epoch int64,
	sourceDigest [32]byte, migrationID string) *db.HealthMigrationRun {
	t.Helper()
	run, err := f.database.BeginHealthMigration(f.ctx, db.HealthMigrationBegin{
		MigrationID: migrationID, ManagerID: "health-m4-e2e-manager", Epoch: epoch,
		Target: f.target, ApprovedCollections: append([]string(nil), healthMigrationAllCollections...),
		ConfirmationDigest: [32]byte{1}, PreflightDigest: [32]byte{2}, SourceDigest: sourceDigest,
		BackupID: "backup-e2e", BackupDigest: "sha256:backup",
	})
	if err != nil {
		t.Fatalf("begin property migration: %v", err)
	}
	return run
}

func propertyMigrationService(t *testing.T, f *e2eFixture, managerID string,
	inspector healthhost.MigrationInstallationInspector) *healthhost.MigrationService {
	t.Helper()
	service, err := healthhost.NewMigrationService(managerID, f.database, inspector, nil, f.drain,
		healthhost.WithMigrationTriggerEnabled())
	if err != nil {
		t.Fatalf("new property migration service: %v", err)
	}
	return service
}

func TestHealthMigrationResumeStateMachineRapid(t *testing.T) {
	f := newE2EEmptyFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		resetHealthMigrationPropertyState(t, f)
		kind := rapid.SampledFrom([]string{
			"valid_repair", "manager", "epoch", "target", "phase", "migration_id",
			"source_digest", "unbound_digest", "snapshot_digest",
		}).Draw(rt, "resume_counterexample")

		migrationID, err := healthhost.NewMigrationID()
		if err != nil {
			rt.Fatal(err)
		}
		epoch, source := freezePropertySource(t, f)
		boundDigest := source.Digest
		if kind == "source_digest" {
			boundDigest = [32]byte{9}
		}
		if kind == "unbound_digest" {
			boundDigest = [32]byte{}
		}
		run := beginPropertyMigration(t, f, epoch, boundDigest, migrationID)
		if kind == "unbound_digest" {
			if err := f.database.Transaction(f.ctx, func(tx pgx.Tx) error {
				_, err := tx.Exec(f.ctx,
					`UPDATE health_migration_runs SET source_digest=NULL WHERE migration_id=$1`, migrationID)
				return err
			}); err != nil {
				rt.Fatal(err)
			}
		}
		if kind == "snapshot_digest" {
			manifest, err := json.Marshal(source.Manifest)
			if err != nil {
				rt.Fatal(err)
			}
			if err := f.database.SaveHealthMigrationSnapshot(f.ctx, migrationID, run.Epoch,
				manifest, [32]byte{8}, source.Manifest.Watermarks); err != nil {
				rt.Fatal(err)
			}
		}

		service := f.service(&e2eEmptyConverter{}, 0)
		callID := migrationID
		switch kind {
		case "manager":
			service = propertyMigrationService(t, f, "other-manager", e2eInspector{target: f.target})
		case "target":
			target := f.target
			target.SpaceID = e2eSpaceID + "-changed"
			service = propertyMigrationService(t, f, "health-m4-e2e-manager", e2eInspector{target: target})
		case "epoch":
			if err := f.database.Transaction(f.ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(f.ctx,
					`ALTER TABLE health_authority DISABLE TRIGGER health_authority_row_guard`); err != nil {
					return err
				}
				if _, err := tx.Exec(f.ctx,
					`UPDATE health_authority SET epoch=epoch+1 WHERE singleton=1`); err != nil {
					return err
				}
				_, err := tx.Exec(f.ctx,
					`ALTER TABLE health_authority ENABLE TRIGGER health_authority_row_guard`)
				return err
			}); err != nil {
				rt.Fatal(err)
			}
		case "phase":
			if err := f.database.Transaction(f.ctx, func(tx pgx.Tx) error {
				_, err := tx.Exec(f.ctx,
					`UPDATE health_migration_runs SET phase='ABORTED' WHERE migration_id=$1`, migrationID)
				return err
			}); err != nil {
				rt.Fatal(err)
			}
		case "migration_id":
			callID = "0123456789abcdef0123456789abcdef"
		}

		repaired, err := service.Resume(f.ctx, callID)
		if kind == "valid_repair" {
			if err != nil {
				rt.Fatalf("valid snapshot repair failed: %v", err)
			}
			if repaired == nil || !repaired.HasSnapshot() || repaired.SnapshotDigest != source.Digest {
				rt.Fatalf("repaired run = %+v, source = %x", repaired, source.Digest)
			}
			return
		}
		if !errors.Is(err, db.ErrHealthMigrationConflict) {
			rt.Fatalf("kind=%s resume error = %v, want %v", kind, err, db.ErrHealthMigrationConflict)
		}
	})
}

func TestHealthMigrationAuthorityOnlyAbortStateMachineRapid(t *testing.T) {
	f := newE2EEmptyFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		resetHealthMigrationPropertyState(t, f)
		scenario := rapid.SampledFrom([]string{
			"legacy_rejected", "stale_epoch_rejected", "frozen_without_run_aborts", "active_run_rejected",
		}).Draw(rt, "abort_scenario")

		service := f.service(&e2eEmptyConverter{}, 0)
		switch scenario {
		case "legacy_rejected":
			_, err := f.database.AbortHealthAuthority(f.ctx, 1)
			if !errors.Is(err, db.ErrHealthAuthorityConflict) {
				rt.Fatalf("legacy abort error = %v, want authority conflict", err)
			}
		case "stale_epoch_rejected":
			frozen, _, err := f.database.FreezeHealthMigration(f.ctx, 1, f.target)
			if err != nil {
				rt.Fatal(err)
			}
			_, err = f.database.AbortHealthAuthority(f.ctx, frozen.Epoch-1)
			if !errors.Is(err, db.ErrHealthAuthorityConflict) {
				rt.Fatalf("stale epoch abort error = %v, want authority conflict", err)
			}
			authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
			if err != nil || authority.State != db.HealthAuthorityFrozen || authority.Epoch != frozen.Epoch {
				rt.Fatalf("authority = %+v, err=%v", authority, err)
			}
		case "frozen_without_run_aborts":
			frozen, _, err := f.database.FreezeHealthMigration(f.ctx, 1, f.target)
			if err != nil {
				rt.Fatal(err)
			}
			manifest, err := service.Abort(f.ctx, "")
			if err != nil {
				rt.Fatalf("authority-only abort: %v", err)
			}
			if manifest.Epoch != frozen.Epoch+1 || manifest.AuthorityState != db.HealthAuthorityLegacy {
				rt.Fatalf("manifest = %+v", manifest)
			}
			authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
			if err != nil || authority.State != db.HealthAuthorityLegacy || authority.Epoch != frozen.Epoch+1 {
				rt.Fatalf("authority after abort = %+v, err=%v", authority, err)
			}
		case "active_run_rejected":
			migrationID, err := healthhost.NewMigrationID()
			if err != nil {
				rt.Fatal(err)
			}
			epoch, source := freezePropertySource(t, f)
			run := beginPropertyMigration(t, f, epoch, source.Digest, migrationID)
			_, err = service.Abort(f.ctx, "")
			if !errors.Is(err, db.ErrHealthMigrationConflict) {
				rt.Fatalf("service empty-id abort error = %v, want migration conflict", err)
			}
			_, err = f.database.AbortHealthAuthority(f.ctx, run.Epoch)
			if !errors.Is(err, db.ErrHealthMigrationConflict) {
				rt.Fatalf("database abort error = %v, want migration conflict", err)
			}
		}
	})
}

func TestHealthMigrationBeginAbortAuthorityRaceRapid(t *testing.T) {
	f := newE2EEmptyFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		resetHealthMigrationPropertyState(t, f)
		service := f.service(&e2eEmptyConverter{}, 0)
		report := f.preflight(service)
		confirmation := e2eConfirmation(report)
		migrationID, err := healthhost.NewMigrationID()
		if err != nil {
			rt.Fatal(err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		var beginErr, abortErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, beginErr = service.FreezeAndBegin(f.ctx, report, confirmation, migrationID)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, abortErr = service.Abort(f.ctx, "")
		}()
		close(start)
		wg.Wait()

		authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
		if err != nil {
			rt.Fatal(err)
		}
		switch {
		case beginErr == nil:
			if abortErr == nil ||
				(!errors.Is(abortErr, db.ErrHealthMigrationConflict) &&
					!errors.Is(abortErr, healthhost.ErrMigrationConfirmation)) {
				rt.Fatalf("begin won; abort error = %v, want conflict or pre-freeze confirmation", abortErr)
			}
			if authority.State != db.HealthAuthorityFrozen || authority.Migration.MigrationID != migrationID {
				rt.Fatalf("authority after begin win = %+v", authority)
			}
		case abortErr == nil:
			if !errors.Is(beginErr, db.ErrHealthMigrationConflict) {
				rt.Fatalf("abort won; begin error = %v, want migration conflict", beginErr)
			}
			if authority.State != db.HealthAuthorityLegacy || authority.Epoch != 3 {
				rt.Fatalf("authority after abort win = %+v", authority)
			}
			if _, err := f.database.HealthMigrationRun(f.ctx, migrationID); !errors.Is(err, pgx.ErrNoRows) {
				rt.Fatalf("unexpected run after abort win: %v", err)
			}
		default:
			rt.Fatalf("both begin and abort failed: begin=%v abort=%v authority=%+v",
				beginErr, abortErr, authority)
		}
	})
}
