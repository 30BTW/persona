package db

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// HealthMigrationRecoveryManifest is deliberately allowlisted: no record values, keys, tell text, note content,
// conversation identifiers or raw SQL are included. Space/install digests are protected host identifiers.
type HealthMigrationRecoveryManifest struct {
	MigrationID            string           `json:"migration_id"`
	Epoch                  int64            `json:"epoch"`
	AuthorityState         string           `json:"authority_state"`
	Phase                  string           `json:"phase"`
	SpaceID                string           `json:"space_id"`
	InstallationGeneration int64            `json:"installation_generation"`
	PackageVersion         string           `json:"package_version"`
	PackageDigest          string           `json:"package_digest"`
	GrantDigest            string           `json:"grant_digest"`
	BackupID               string           `json:"backup_id"`
	BackupDigest           string           `json:"backup_digest"`
	SourceDigest           string           `json:"source_digest"`
	ConversionDigest       string           `json:"conversion_digest"`
	VerificationDigest     string           `json:"verification_digest"`
	TargetDigest           string           `json:"target_digest"`
	LastBatchIndex         int              `json:"last_batch_index"`
	LastBatchID            string           `json:"last_batch_id"`
	RecordCount            int64            `json:"record_count"`
	DomainRows             map[string]int64 `json:"domain_rows,omitempty"`
	FailureStage           string           `json:"failure_stage,omitempty"`
	ErrorClass             string           `json:"error_class,omitempty"`
	Cleaned                bool             `json:"cleaned"`
	AllowedDirections      []string         `json:"allowed_directions"`
}

func healthMigrationRecovery(run *HealthMigrationRun, authorityState, phase, stage, class string,
	cleaned bool, directions []string) HealthMigrationRecoveryManifest {
	manifest := HealthMigrationRecoveryManifest{
		MigrationID: run.MigrationID, Epoch: run.Epoch, AuthorityState: authorityState, Phase: phase,
		SpaceID: run.Target.SpaceID, InstallationGeneration: run.Target.InstallationGeneration,
		PackageVersion: run.Target.PackageVersion, PackageDigest: run.Target.PackageDigest,
		GrantDigest: hex.EncodeToString(run.Target.GrantDigest[:]),
		BackupID:    run.BackupID, BackupDigest: run.BackupDigest,
		LastBatchIndex: run.LastBatchIndex, LastBatchID: run.LastBatchID, RecordCount: run.RecordCount,
		FailureStage: stage, ErrorClass: class, Cleaned: cleaned, AllowedDirections: directions,
		DomainRows: map[string]int64{},
	}
	if run.hasSnapshot {
		manifest.SourceDigest = hex.EncodeToString(run.SnapshotDigest[:])
	}
	if run.hasConversion {
		manifest.ConversionDigest = hex.EncodeToString(run.ConversionDigest[:])
	}
	if run.hasVerification {
		manifest.VerificationDigest = hex.EncodeToString(run.VerificationDigest[:])
	}
	if run.hasTargetDigest {
		manifest.TargetDigest = hex.EncodeToString(run.TargetDigest[:])
	}
	var verification struct {
		Domains []HealthMigrationDomainReport `json:"domains"`
	}
	if len(run.Verification) > 0 && json.Unmarshal(run.Verification, &verification) == nil {
		for _, domain := range verification.Domains {
			manifest.DomainRows[domain.Domain] = domain.Target.Rows
		}
	}
	return manifest
}

func healthMigrationZeroTargetDigest() [32]byte {
	return [32]byte{}
}

func healthMigrationTargetDigestTx(ctx context.Context, tx pgx.Tx, spaceID string) ([32]byte, int64, error) {
	digest := healthMigrationZeroTargetDigest()
	rows, err := tx.Query(ctx, `SELECT collection,record_key,seq,sort_key,value_bytes FROM extension_records
		WHERE space_id=$1 ORDER BY collection,record_key`, spaceID)
	if err != nil {
		return [32]byte{}, 0, err
	}
	var count int64
	for rows.Next() {
		var collection, key string
		var seq int64
		var sortKey, value []byte
		if err := rows.Scan(&collection, &key, &seq, &sortKey, &value); err != nil {
			rows.Close()
			return [32]byte{}, 0, err
		}
		recordDigest := healthRecordDigest(collection, key, seq, sortKey, value)
		digest = advanceHealthTargetDigest(digest, recordDigest)
		count++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return [32]byte{}, 0, err
	}
	rows.Close()
	return digest, count, nil
}

func sameHealthHeads(current map[string]HealthMigrationHead, expected []HealthMigrationHead) bool {
	if len(current) != len(expected) {
		return false
	}
	for _, want := range expected {
		if got, ok := current[want.Collection]; !ok || got != want {
			return false
		}
	}
	return true
}

// ClaimHealthMigration performs the sole ownership flip. It verifies the stored verification digest and exact current
// head tuple while holding plugin, space, head, quota, lease and authority locks, then commits CLAIMED, epoch+1, the
// generation-3 rollback receipt and run state in one short transaction. No converter or network call occurs inside.
// first says that this call moved the ownership: a replay with the same digest succeeds without it.
func (d *DB) ClaimHealthMigration(ctx context.Context, migrationID string, epoch int64,
	verificationDigest [32]byte) (out HealthAuthority, first bool, err error) {
	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		run, heads, err := lockHealthMigrationRunTx(ctx, d, tx, migrationID, epoch, true, true, false)
		if err != nil {
			return err
		}
		if run.Phase == HealthMigrationClaimed {
			if run.VerificationDigest != verificationDigest {
				return ErrHealthMigrationConflict
			}
			out.State, out.Epoch = HealthAuthorityClaimed, epoch+1
			return nil
		}
		if run.Phase != HealthMigrationVerified || !run.hasVerification ||
			run.VerificationDigest != verificationDigest || !run.hasSnapshot || !run.hasConversion {
			return fmt.Errorf("%w: complete independent verification is required", ErrHealthMigrationConflict)
		}
		if !sameHealthHeads(heads, run.ExpectedHeads) {
			return fmt.Errorf("%w: target heads changed after verification", ErrHealthMigrationConflict)
		}
		var liveStaging int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM extension_record_batches
			WHERE space_id=$1 AND state='staging' AND expires_at > now()`, run.Target.SpaceID).Scan(&liveStaging); err != nil {
			return err
		}
		if liveStaging != 0 {
			return fmt.Errorf("%w: active staging remains on target", ErrHealthMigrationConflict)
		}
		evidence, _ := json.Marshal(HealthAuthorityEvidence{
			Source: "owner-confirmed-migration", PackageVersion: run.Target.PackageVersion,
			PackageDigest:       run.Target.PackageDigest,
			AuthorizationDigest: hex.EncodeToString(run.Target.GrantDigest[:]),
		})
		checkpoint, _ := json.Marshal(HealthAuthorityMigration{
			MigrationID: migrationID, FormatVersion: 1,
			SourceWatermark: maxHealthWatermark(run.SourceWatermarks),
			BatchCursor:     run.LastBatchID, ChecksumDigest: hex.EncodeToString(run.TargetDigest[:]),
		})
		tag, err := tx.Exec(ctx, `UPDATE health_authority SET state='CLAIMED', epoch=epoch+1,
			target_extension=$2, target_storage_key=$3, target_space_id=$4, installation_generation=$5,
			claim_evidence=$6, migration_checkpoint=$7, failure_stage='', error_class=''
			WHERE singleton=1 AND state='FROZEN' AND epoch=$1`, epoch, run.Target.Extension,
			run.Target.StorageKey, run.Target.SpaceID, run.Target.InstallationGeneration, evidence, checkpoint)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrHealthMigrationConflict
		}
		var receiptName string
		err = tx.QueryRow(ctx, `SELECT name FROM schema_migrations
			WHERE version=-3 AND part='upgrade:manager'`).Scan(&receiptName)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version,name,part,applied_at)
				VALUES(-3,$1,'upgrade:manager',now())`, healthAuthorityReceiptName); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if receiptName != healthAuthorityReceiptName {
			return fmt.Errorf("%w: conflicting generation-3 receipt", ErrHealthMigrationConflict)
		}
		recovery, _ := json.Marshal(healthMigrationRecovery(run, HealthAuthorityClaimed, HealthMigrationClaimed,
			"", "", false, []string{"read_target_history", "repair_current_installation"}))
		if _, err := tx.Exec(ctx, `UPDATE health_migration_runs SET phase='CLAIMED', recovery=$2, updated_at=now()
			WHERE migration_id=$1`, migrationID, recovery); err != nil {
			return err
		}
		out.State, out.Epoch, first = HealthAuthorityClaimed, epoch+1, true
		return nil
	})
	return out, first && err == nil, err
}

func maxHealthWatermark(watermarks map[string]int64) int64 {
	var max int64
	for _, value := range watermarks {
		if value > max {
			max = value
		}
	}
	return max
}

// AbortHealthMigration restores LEGACY only before claim and only after proving that every target row is part of this
// migration's committed, globally ordered seed. The record/head/batch cleanup and authority rollback commit together.
func (d *DB) AbortHealthMigration(ctx context.Context, migrationID string, epoch int64) (
	HealthMigrationRecoveryManifest, error) {
	// A lost abort response is answered from the durable run without trying to move LEGACY backwards again.
	if snapshot, err := d.HealthAuthoritySnapshot(ctx); err == nil &&
		snapshot.State == HealthAuthorityLegacy && snapshot.Epoch == epoch+1 {
		if run, readErr := d.HealthMigrationRun(ctx, migrationID); readErr == nil && run.Phase == HealthMigrationAborted {
			var manifest HealthMigrationRecoveryManifest
			if len(run.Recovery) > 0 && json.Unmarshal(run.Recovery, &manifest) == nil {
				return manifest, nil
			}
		}
	}
	var manifest HealthMigrationRecoveryManifest
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		run, _, err := lockHealthMigrationRunTx(ctx, d, tx, migrationID, epoch, true, false, true)
		if err != nil {
			return err
		}
		if run.Phase == HealthMigrationClaimed {
			return fmt.Errorf("%w: cannot abort after CLAIMED", ErrHealthMigrationConflict)
		}
		var liveStaging, committedBatches int64
		if err := tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM extension_record_batches WHERE space_id=$1 AND state='staging' AND expires_at > now()),
			(SELECT count(*) FROM extension_record_batches WHERE space_id=$1 AND state='committed')`,
			run.Target.SpaceID).Scan(&liveStaging, &committedBatches); err != nil {
			return err
		}
		if liveStaging != 0 || committedBatches != 0 {
			return fmt.Errorf("%w: target contains ordinary runtime transfer state", ErrHealthMigrationVerification)
		}
		actualDigest, count, err := healthMigrationTargetDigestTx(ctx, tx, run.Target.SpaceID)
		if err != nil {
			return err
		}
		expectedDigest := healthMigrationZeroTargetDigest()
		if run.hasTargetDigest {
			expectedDigest = run.TargetDigest
		}
		if count != run.RecordCount || actualDigest != expectedDigest {
			return fmt.Errorf("%w: target contains rows outside this migration or is missing committed rows",
				ErrHealthMigrationVerification)
		}
		if err := clearExtensionRecordsTx(ctx, tx, run.Target.SpaceID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE health_authority SET state='LEGACY', epoch=epoch+1,
			target_extension='', target_storage_key='', target_space_id='', installation_generation=0,
			claim_evidence='{}'::jsonb, migration_checkpoint='{}'::jsonb, failure_stage='', error_class=''
			WHERE singleton=1 AND state='FROZEN' AND epoch=$1`, epoch)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrHealthMigrationConflict
		}
		manifest = healthMigrationRecovery(run, HealthAuthorityLegacy, HealthMigrationAborted,
			"", "", true, []string{"restore_legacy_module", "retry_from_new_preflight"})
		raw, _ := json.Marshal(manifest)
		if _, err := tx.Exec(ctx, `UPDATE health_migration_runs SET phase='ABORTED', recovery=$2, updated_at=now()
			WHERE migration_id=$1`, migrationID, raw); err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		d.reopenHealthAdmissionIfLegacy(ctx, epoch+1)
	}
	return manifest, err
}

func (d *DB) reopenHealthAdmissionIfLegacy(ctx context.Context, epoch int64) {
	state, current, err := d.HealthAuthorityState(context.WithoutCancel(ctx))
	if err != nil || state != HealthAuthorityLegacy || current != epoch {
		return
	}
	d.healthAuthority.mu.Lock()
	d.healthAuthority.gate = &healthAdmissionGate{}
	d.healthAuthority.mu.Unlock()
}

// HealthMigrationRecovery returns the redacted recovery manifest for an active or failed run.
func (d *DB) HealthMigrationRecovery(ctx context.Context, migrationID string) (HealthMigrationRecoveryManifest, error) {
	run, err := d.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return HealthMigrationRecoveryManifest{}, err
	}
	if len(run.Recovery) > 0 {
		var manifest HealthMigrationRecoveryManifest
		if err := json.Unmarshal(run.Recovery, &manifest); err == nil && manifest.MigrationID != "" {
			return manifest, nil
		}
	}
	directions := []string{"resume_same_migration", "explicit_abort_if_isolation_proof_matches", "restore_verified_backup"}
	if run.Phase == HealthMigrationVerified {
		directions = []string{"claim_after_head_recheck", "explicit_abort_if_isolation_proof_matches"}
	}
	return healthMigrationRecovery(run, HealthAuthorityFrozen, run.Phase, run.FailureStage, run.ErrorClass,
		false, directions), nil
}
