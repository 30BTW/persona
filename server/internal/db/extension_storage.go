package db

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extension"
)

const (
	extensionStorageDocumentMost  = 12 << 20
	extensionStorageAggregateMost = 128 << 20
	extensionStorageSpacesMost    = 512
)

// One fixed transaction lock protects aggregate quotas across manager processes.
// Every caller first holds its installation's plugins row. ExtensionStorage then
// locks its own active space and takes this lock only right before its first
// write, so read-only calls never wait for it. Restore and uninstall take it
// before their space rows, but those are retained rows or the same installation's
// active row, which another installation's ExtensionStorage never locks.
func storageBudget(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1187, 1)`)
	return err
}

// storageBudgetSQL sums the stored state_bytes column (0452), the encoded size Postgres keeps per write, so the check
// under the global lock never turns the stored documents back into text.
const storageBudgetSQL = `SELECT coalesce(sum(state_bytes),0),count(*) FROM extension_storage_spaces`

func checkStorageBudget(ctx context.Context, tx pgx.Tx) error {
	var bytes, count int64
	if err := tx.QueryRow(ctx, storageBudgetSQL).Scan(&bytes, &count); err != nil {
		return err
	}
	if bytes > extensionStorageAggregateMost || count > extensionStorageSpacesMost {
		return extension.ErrStorageQuota
	}
	return nil
}

// StorageUpdate is a detached business-data transformation supplied only by the
// manager. The DB layer does not depend on manager implementations or accept SQL
// from an extension. The plugin row lock fences disable/uninstall and changes in
// grants, public identity, installation epoch or configuration revision.
type StorageUpdate func(data json.RawMessage, previousRun string) (next json.RawMessage, result any, changed bool, err error)

func storageRollback(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

func storageOwner(ctx context.Context, tx pgx.Tx, scope extension.StorageScope) error {
	var publicID string
	var installed, updated time.Time
	var enabled bool
	var granted json.RawMessage
	if err := tx.QueryRow(ctx, `SELECT COALESCE(NULLIF(public_id,''),id), installed_at, updated_at, enabled, granted FROM plugins WHERE id=$1 FOR UPDATE`, scope.Plugin).Scan(&publicID, &installed, &updated, &enabled, &granted); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return extension.ErrStorageScope
		}
		return err
	}
	// pgx/Postgres persist timestamptz at microsecond precision. Registry records
	// can still carry time.Now's nanoseconds before a reload; compare the actual
	// persisted precision, without dropping a representable epoch/revision change.
	if publicID != scope.PublicID || installed.UnixMicro() != scope.InstalledAt.UnixMicro() || updated.UnixMicro() != scope.UpdatedAt.UnixMicro() || !enabled && !scope.Owner {
		return extension.ErrStorageScope
	}
	var permission extension.Permissions
	if json.Unmarshal(granted, &permission) != nil || permission.Storage == nil || scope.Granted == nil {
		return extension.ErrStorageDenied
	}
	want, _ := json.Marshal(scope.Granted)
	have, _ := json.Marshal(permission.Storage)
	if string(want) != string(have) {
		return extension.ErrStorageScope
	}
	return nil
}

// ExtensionStorage commits a logical mutation and its replay receipt together.
// New installations create empty private spaces; retained same-ID spaces are not
// discovered or rebound by this method. It never falls back to in-memory state.
func (d *DB) ExtensionStorage(ctx context.Context, scope extension.StorageScope, initial json.RawMessage, update StorageUpdate) (any, error) {
	if scope.Plugin == "" || scope.PublicID == "" || scope.Run == "" || scope.InstalledAt.IsZero() || scope.Granted == nil || !json.Valid(initial) {
		return nil, extension.ErrStorageDenied
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer storageRollback(tx)
	if err := storageOwner(ctx, tx, scope); err != nil {
		return nil, err
	}
	var id, previousRun string
	var data json.RawMessage
	wrote := false
	err = tx.QueryRow(ctx, `SELECT id, runtime, state FROM extension_storage_spaces WHERE plugin=$1 AND installed_at=$2 AND NOT retained FOR UPDATE`, scope.Plugin, scope.InstalledAt).Scan(&id, &previousRun, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		id, data, wrote = rand.Text(), initial, true
		if err = storageBudget(ctx, tx); err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,state) VALUES($1,$2,$3,$4,$5)`, id, scope.Plugin, scope.PublicID, scope.InstalledAt, []byte(data))
		}
	}
	if err != nil {
		return nil, err
	}
	if !scope.Start && previousRun != scope.Run {
		return nil, extension.ErrStorageScope
	}
	next, result, changed, err := update(data, previousRun)
	if err != nil {
		return nil, err
	}
	if changed || previousRun != scope.Run {
		if len(next) > extensionStorageDocumentMost || !json.Valid(next) {
			return nil, extension.ErrStorageQuota
		}
		if !wrote {
			if err := storageBudget(ctx, tx); err != nil {
				return nil, err
			}
			wrote = true
		}
		if _, err := tx.Exec(ctx, `UPDATE extension_storage_spaces SET state=$1,runtime=$2,revision=revision+1 WHERE id=$3`, []byte(next), scope.Run, id); err != nil {
			return nil, err
		}
	}
	// A read-only call changed nothing, so it cannot have moved the totals.
	if wrote {
		if err := checkStorageBudget(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err := extensionCommitResult(tx.Commit(ctx)); err != nil {
		return nil, err
	}
	return result, nil
}

type ExtensionStorageRetained struct {
	ID        string    `json:"id"`
	RetiredAt time.Time `json:"retired_at"`
	Bytes     int       `json:"bytes"`
}

// RetainedExtensionStorage is owner-only metadata. A retained opaque ID is not a
// source capability; data remains inaccessible until an explicit owner restore.
func (d *DB) RetainedExtensionStorage(ctx context.Context, scope extension.StorageScope) ([]ExtensionStorageRetained, error) {
	if !scope.Owner || scope.PublicID == "" {
		return nil, extension.ErrStorageDenied
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer storageRollback(tx)
	if err := storageOwner(ctx, tx, scope); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id,retired_at,state_bytes FROM extension_storage_spaces WHERE retained AND extension_key=$1 ORDER BY retired_at DESC,id LIMIT 32`, scope.PublicID)
	if err != nil {
		return nil, err
	}
	out := []ExtensionStorageRetained{}
	for rows.Next() {
		var row ExtensionStorageRetained
		if err := rows.Scan(&row.ID, &row.RetiredAt, &row.Bytes); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err = extensionCommitResult(tx.Commit(ctx)); err != nil {
		return nil, err
	}
	return out, nil
}

// RestoreExtensionStorage rebinding is explicit, authenticated and transactional.
// An occupied target is refused instead of overwriting newly created business
// data. The original source ID plus request fingerprint makes a lost reply
// replayable, while a changed request or another installation is refused.
func (d *DB) RestoreExtensionStorage(ctx context.Context, scope extension.StorageScope, source, requestID, fingerprint string, initial json.RawMessage, update StorageUpdate) error {
	if !scope.Owner || source == "" || len(source) > 80 || requestID == "" || len(requestID) > 80 || fingerprint == "" || len(fingerprint) > 128 {
		return extension.ErrStorageDenied
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer storageRollback(tx)
	if err = storageOwner(ctx, tx, scope); err != nil {
		return err
	}
	if err = storageBudget(ctx, tx); err != nil {
		return err
	}
	var plugin, run, previousRequest, previousFingerprint string
	var installed *time.Time
	var retained, legacyRetention bool
	var provider, version string
	var data json.RawMessage
	// Only a retained row or this installation's own (replayed) row is locked, never
	// another installation's active space: see the lock order at storageBudget.
	err = tx.QueryRow(ctx, `SELECT coalesce(plugin,''),installed_at,retained,runtime,state,restore_request,restore_fingerprint,
		coalesce(retained_provider,''),retained_version,retained_provider IS NULL AND retained_version=''
		FROM extension_storage_spaces WHERE id=$1 AND extension_key=$2 AND (retained OR plugin=$3) FOR UPDATE`,
		source, scope.PublicID, scope.Plugin).Scan(&plugin, &installed, &retained, &run, &data, &previousRequest, &previousFingerprint, &provider, &version, &legacyRetention)
	if errors.Is(err, pgx.ErrNoRows) {
		return extension.ErrStorageScope
	}
	if err != nil {
		return err
	}
	if !retained {
		if plugin == scope.Plugin && installed != nil && installed.UnixMicro() == scope.InstalledAt.UnixMicro() && previousRequest == requestID && previousFingerprint == fingerprint {
			return extensionCommitResult(tx.Commit(ctx))
		}
		return extension.ErrStorageScope
	}
	var current extension.Record
	if err = tx.QueryRow(ctx, `SELECT origin,market_key,package_digest,version FROM plugins WHERE id=$1`, scope.Plugin).
		Scan(&current.Origin, &current.MarketKey, &current.PackageDigest, &current.Version); err != nil {
		return err
	}
	if !legacyRetention && !current.AcceptsData(provider, version) {
		return extension.ErrStorageScope
	}
	var occupied, pristine bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM extension_storage_spaces WHERE plugin=$1), NOT EXISTS(SELECT 1 FROM extension_storage_spaces WHERE plugin=$1 AND state <> $2::jsonb)`, scope.Plugin, []byte(initial)).Scan(&occupied, &pristine); err != nil {
		return err
	}
	if occupied && !pristine {
		return extension.ErrStorageScope
	}
	if occupied {
		if _, err = tx.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE plugin=$1 AND state=$2::jsonb`, scope.Plugin, []byte(initial)); err != nil {
			return err
		}
	}
	next, _, _, err := update(data, run)
	if err != nil {
		return err
	}
	if len(next) > extensionStorageDocumentMost || !json.Valid(next) {
		return extension.ErrStorageQuota
	}
	_, err = tx.Exec(ctx, `UPDATE extension_storage_spaces SET plugin=$1,installed_at=$2,retained=false,retired_at=NULL,runtime=$3,state=$4,restore_request=$5,restore_fingerprint=$6,revision=revision+1 WHERE id=$7`, scope.Plugin, scope.InstalledAt, "", []byte(next), requestID, fingerprint, source)
	if err != nil {
		return err
	}
	if err = checkStorageBudget(ctx, tx); err != nil {
		return err
	}
	return extensionCommitResult(tx.Commit(ctx))
}

func (d *DB) PrepareExtensionReinstall(ctx context.Context, candidate *extension.Record) error {
	var slot, id, provider, version string
	var installed time.Time
	var config json.RawMessage
	err := d.pool.QueryRow(ctx, `SELECT storage_id,extension_key,installed_at,provider,version,config
		FROM extension_retained_settings WHERE storage_id=$1 OR extension_key=$1`, candidate.ID).
		Scan(&slot, &id, &installed, &provider, &version, &config)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if id != candidate.ID || !candidate.AcceptsData(provider, version) {
		return extension.ErrIdentity
	}
	if slot != id {
		candidate.StorageID = slot
	}
	candidate.ExpectedRetention, candidate.Config = installed, config
	return nil
}

// DeleteExtensionRecordRetainingData is the registry's atomic uninstall hook.
// Business data may be detached before deleting the plugin/credential rows, but
// a fresh installation cannot get it without authenticated explicit restore.
func (d *DB) DeleteExtensionRecordRetainingData(ctx context.Context, row extension.Record, keepData bool) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer storageRollback(tx)
	var matched int
	err = tx.QueryRow(ctx, `SELECT 1 FROM plugins WHERE `+extensionRecordMatch+` FOR UPDATE`,
		row.StorageKey(), row.ID, row.Version, row.InstalledAt, row.Source, row.BuiltinPredecessor).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return extension.ErrIdentity
	}
	if err != nil {
		return err
	}
	if err = storageBudget(ctx, tx); err != nil {
		return err
	}
	if keepData {
		// At most eight retained namespaces per logical extension identity. A full
		// retention set fails uninstall before any data/credential deletion.
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM extension_storage_spaces WHERE retained AND extension_key=$1`, row.ID).Scan(&count); err != nil {
			return err
		}
		var hasData bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM extension_storage_spaces WHERE plugin=$1)`, row.StorageKey()).Scan(&hasData); err != nil {
			return err
		}
		if hasData && count >= 8 {
			return extension.ErrStorageQuota
		}
		provider := row.DataProvider()
		if _, err = tx.Exec(ctx, `INSERT INTO extension_retained_settings(storage_id,extension_key,installed_at,provider,version,config)
			VALUES($1,$2,$3,$4,$5,coalesce($6::jsonb,'{}'::jsonb))`, row.StorageKey(), row.ID, row.InstalledAt, provider, row.Version, []byte(row.Config)); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE extension_storage_spaces SET plugin=NULL,installed_at=NULL,retained=true,retired_at=now(),runtime='',extension_key=$3,retained_provider=$4,retained_version=$5 WHERE plugin=$1 AND installed_at=$2`, row.StorageKey(), row.InstalledAt, row.ID, provider, row.Version); err != nil {
			return err
		}
	} else {
		if _, err = tx.Exec(ctx, `DELETE FROM extension_retained_settings WHERE storage_id=$1 AND extension_key=$2`, row.StorageKey(), row.ID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE plugin=$1 OR retained AND extension_key=$2`, row.StorageKey(), row.ID); err != nil {
			return err
		}
	}
	if err = forgetExtensionTrust(ctx, tx, row.ID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM plugins WHERE id=$1`, row.StorageKey()); err != nil {
		return err
	}
	return extensionCommitResult(tx.Commit(ctx))
}
