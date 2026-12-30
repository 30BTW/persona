package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/extension"
)

// Health migration phases are checkpoint states inside the single FROZEN ownership state, not extra authority states.
const (
	HealthMigrationFrozen    = "FROZEN"
	HealthMigrationImporting = "IMPORTING"
	HealthMigrationVerified  = "VERIFIED"
	HealthMigrationMismatch  = "MISMATCH"
	HealthMigrationClaimed   = "CLAIMED"
	HealthMigrationAborted   = "ABORTED"
)

// Health ordered collections preserve the legacy table seq. Every other Health collection gets deterministic host
// sequence allocation because its source has no change cursor.
var healthMigrationOrderedCollections = []string{"entries", "strength_sets", "archive_samples"}

var (
	// ErrHealthMigrationConflict rejects a stale epoch, changed installation, mismatched migration identity or
	// non-sequential batch. It wraps the authority conflict so existing callers can use one sentinel.
	ErrHealthMigrationConflict = fmt.Errorf("%w: health migration conflict", ErrHealthAuthorityConflict)
	// ErrHealthMigrationVerification reports an independent target-readback mismatch.
	ErrHealthMigrationVerification = errors.New("health migration verification failed")
	// ErrHealthMigrationWriteClosed rejects ordinary RecordStore writes to an isolated migration target.
	ErrHealthMigrationWriteClosed = errors.New("extension records are closed by an unfinished health migration")
)

// HealthMigrationTarget is the exact local installation and stable space pinned by preflight. PluginID/PublicID are
// database identities; StorageKey is the extension's stable record identity and InstallationGeneration is the
// microsecond installation epoch.
type HealthMigrationTarget struct {
	Extension              string    `json:"extension"`
	StorageKey             string    `json:"storage_key"`
	SpaceID                string    `json:"space_id"`
	PluginID               string    `json:"plugin_id"`
	PublicID               string    `json:"public_id"`
	InstallationID         string    `json:"installation_id"`
	InstallationGeneration int64     `json:"installation_generation"`
	InstalledAt            time.Time `json:"installed_at"`
	UpdatedAt              time.Time `json:"updated_at"`
	PackageVersion         string    `json:"package_version"`
	PackageDigest          string    `json:"package_digest"`
	GrantDigest            [32]byte  `json:"-"`
	Runtime                string    `json:"runtime"`
}

// HealthMigrationBegin starts one migration attempt while authority is FROZEN. Digests bind the owner confirmation and
// the read-only preflight; neither raw token nor health data is persisted here.
type HealthMigrationBegin struct {
	MigrationID         string
	ManagerID           string
	Epoch               int64
	Target              HealthMigrationTarget
	ApprovedCollections []string
	ConfirmationDigest  [32]byte
	PreflightDigest     [32]byte
	SourceDigest        [32]byte
	BackupID            string
	BackupDigest        string
}

// HealthMigrationHead is the durable per-collection head accounting used by verification and claim.
type HealthMigrationHead struct {
	Collection string `json:"collection"`
	HighSeq    int64  `json:"high_seq"`
	RowCount   int64  `json:"row_count"`
	UsedBytes  int64  `json:"used_bytes"`
}

// HealthMigrationRun is the redacted durable migration progress record. Snapshot, Conversion, Verification and
// Recovery contain counts, identifiers and digests only; never record values.
type HealthMigrationRun struct {
	MigrationID         string
	ManagerID           string
	Epoch               int64
	Phase               string
	Target              HealthMigrationTarget
	ApprovedCollections []string
	ConfirmationDigest  [32]byte
	PreflightDigest     [32]byte
	SourceDigest        [32]byte
	BackupID            string
	BackupDigest        string
	SourceWatermarks    map[string]int64
	Snapshot            json.RawMessage
	SnapshotDigest      [32]byte
	Conversion          json.RawMessage
	ConversionDigest    [32]byte
	Verification        json.RawMessage
	VerificationDigest  [32]byte
	ExpectedHeads       []HealthMigrationHead
	LastBatchIndex      int
	LastBatchID         string
	RecordCount         int64
	TargetDigest        [32]byte
	FailureStage        string
	ErrorClass          string
	Recovery            json.RawMessage
	CreatedAt           time.Time
	UpdatedAt           time.Time
	hasSnapshot         bool
	hasConversion       bool
	hasVerification     bool
	hasTargetDigest     bool
}

const healthMigrationDetachedSpaceID = "health-migration-detached-space"

// repairDetachedHealthMigrationRuns makes terminal rows written by the preceding purge build readable by older
// Managers again. It is application-side compatibility repair rather than an ordinary migration data rewrite.
// Active phases are deliberately untouched, so their RESTRICT foreign key still blocks storage-space deletion.
func (d *DB) repairDetachedHealthMigrationRuns(ctx context.Context) error {
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO extension_storage_spaces (id, plugin, extension_key, installed_at, state)
		VALUES ($1, NULL, '', NULL, '{}'::jsonb)
		ON CONFLICT (id) DO NOTHING`, healthMigrationDetachedSpaceID); err != nil {
		return err
	}
	_, err := d.pool.Exec(ctx, `UPDATE health_migration_runs SET target_space_id=$1, updated_at=now()
		WHERE target_space_id IS NULL AND phase IN ('CLAIMED', 'ABORTED')`, healthMigrationDetachedSpaceID)
	return err
}

const healthMigrationTargetSpaceSQL = "coalesce(nullif(target_space_id, '" + healthMigrationDetachedSpaceID + "'), '')"

const healthMigrationRunColumns = `migration_id, manager_id, epoch, phase,
	target_extension, target_storage_key, ` + healthMigrationTargetSpaceSQL + `, plugin_id, public_id, installation_id,
	installed_at, installation_updated_at, installation_generation, package_version, package_digest,
	grant_digest, runtime_pinned, approved_collections, confirmation_digest, preflight_digest,
	source_digest, backup_id, backup_digest, source_watermarks, snapshot, snapshot_digest, conversion, conversion_digest,
	verification, verification_digest, expected_heads, last_batch_index, last_batch_id,
	record_count, target_digest, failure_stage, error_class, recovery, created_at, updated_at`

func decodeHealthDigest(raw []byte) ([32]byte, bool) {
	var out [32]byte
	if len(raw) != sha256.Size {
		return out, false
	}
	copy(out[:], raw)
	return out, true
}

func scanHealthMigrationRun(row pgx.Row) (*HealthMigrationRun, error) {
	var run HealthMigrationRun
	var grant, confirmation, preflight, sourceDigest, snapshotDigest, conversionDigest, verificationDigest, targetDigest []byte
	var watermarks, snapshot, conversion, verification, expectedHeads, recovery []byte
	err := row.Scan(
		&run.MigrationID, &run.ManagerID, &run.Epoch, &run.Phase,
		&run.Target.Extension, &run.Target.StorageKey, &run.Target.SpaceID, &run.Target.PluginID, &run.Target.PublicID,
		&run.Target.InstallationID,
		&run.Target.InstalledAt, &run.Target.UpdatedAt, &run.Target.InstallationGeneration,
		&run.Target.PackageVersion, &run.Target.PackageDigest, &grant, &run.Target.Runtime,
		&run.ApprovedCollections, &confirmation, &preflight,
		&sourceDigest,
		&run.BackupID, &run.BackupDigest,
		&watermarks, &snapshot, &snapshotDigest, &conversion, &conversionDigest,
		&verification, &verificationDigest, &expectedHeads, &run.LastBatchIndex, &run.LastBatchID,
		&run.RecordCount, &targetDigest, &run.FailureStage, &run.ErrorClass, &recovery,
		&run.CreatedAt, &run.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if len(grant) != sha256.Size || len(confirmation) != sha256.Size || len(preflight) != sha256.Size {
		return nil, fmt.Errorf("%w: invalid migration binding digest", ErrHealthMigrationConflict)
	}
	copy(run.Target.GrantDigest[:], grant)
	copy(run.ConfirmationDigest[:], confirmation)
	copy(run.PreflightDigest[:], preflight)
	if len(sourceDigest) == sha256.Size {
		copy(run.SourceDigest[:], sourceDigest)
	}
	run.SnapshotDigest, run.hasSnapshot = decodeHealthDigest(snapshotDigest)
	run.ConversionDigest, run.hasConversion = decodeHealthDigest(conversionDigest)
	run.VerificationDigest, run.hasVerification = decodeHealthDigest(verificationDigest)
	run.TargetDigest, run.hasTargetDigest = decodeHealthDigest(targetDigest)
	run.SourceWatermarks = map[string]int64{}
	if len(watermarks) > 0 {
		if err := json.Unmarshal(watermarks, &run.SourceWatermarks); err != nil {
			return nil, err
		}
	}
	run.Snapshot = append(json.RawMessage(nil), snapshot...)
	run.Conversion = append(json.RawMessage(nil), conversion...)
	run.Verification = append(json.RawMessage(nil), verification...)
	run.Recovery = append(json.RawMessage(nil), recovery...)
	if len(expectedHeads) > 0 {
		if err := json.Unmarshal(expectedHeads, &run.ExpectedHeads); err != nil {
			return nil, err
		}
	}
	return &run, nil
}

// HealthMigrationRun reads a migration by its opaque id.
func (d *DB) HealthMigrationRun(ctx context.Context, migrationID string) (*HealthMigrationRun, error) {
	return scanHealthMigrationRun(d.pool.QueryRow(ctx,
		`SELECT `+healthMigrationRunColumns+` FROM health_migration_runs WHERE migration_id=$1`, migrationID))
}

// CurrentHealthMigrationRun returns the run named by the FROZEN authority checkpoint, or the newest unfinished run.
func (d *DB) CurrentHealthMigrationRun(ctx context.Context) (*HealthMigrationRun, error) {
	var migrationID string
	err := d.pool.QueryRow(ctx, `SELECT COALESCE(NULLIF(migration_checkpoint->>'migration_id',''),'')
		FROM health_authority WHERE singleton=1`).Scan(&migrationID)
	if err != nil {
		return nil, err
	}
	if migrationID != "" {
		return d.HealthMigrationRun(ctx, migrationID)
	}
	run, err := scanHealthMigrationRun(d.pool.QueryRow(ctx,
		`SELECT `+healthMigrationRunColumns+` FROM health_migration_runs
		 WHERE phase IN ('FROZEN','IMPORTING','VERIFIED','MISMATCH')
		 ORDER BY created_at DESC LIMIT 1`))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return run, err
}

func validateMigrationID(id string) error {
	if len(id) < 16 || len(id) > 80 || strings.TrimSpace(id) != id || strings.ContainsAny(id, "\x00\r\n") {
		return fmt.Errorf("%w: invalid migration id", ErrHealthMigrationConflict)
	}
	return nil
}

// ValidateHealthMigrationIDForHost applies the same opaque-id check to Manager orchestration before freezing.
func ValidateHealthMigrationIDForHost(id string) error { return validateMigrationID(id) }

// HasConversion reports whether a deterministic conversion manifest is already bound to this run.
func (r *HealthMigrationRun) HasConversion() bool { return r != nil && r.hasConversion }

// HasSnapshot reports whether the frozen source manifest is bound to this run.
func (r *HealthMigrationRun) HasSnapshot() bool { return r != nil && r.hasSnapshot }

// HasVerification reports whether independent target verification is bound to this run.
func (r *HealthMigrationRun) HasVerification() bool { return r != nil && r.hasVerification }

// HasTargetDigest reports whether the chained target digest is bound to this run.
func (r *HealthMigrationRun) HasTargetDigest() bool { return r != nil && r.hasTargetDigest }

func validateApprovedCollections(collections []string) ([]string, error) {
	if len(collections) == 0 || len(collections) > 32 {
		return nil, fmt.Errorf("%w: approved collection set", ErrHealthMigrationConflict)
	}
	seen := make(map[string]bool, len(collections))
	out := make([]string, 0, len(collections))
	for _, collection := range collections {
		if !validHealthCollectionName(collection) || seen[collection] {
			return nil, fmt.Errorf("%w: invalid or duplicate approved collection", ErrHealthMigrationConflict)
		}
		seen[collection] = true
		out = append(out, collection)
	}
	sort.Strings(out)
	return out, nil
}

// checkHealthMigrationWriteFenceTx blocks ordinary runtime writes to a space that belongs to any migration run until
// authority is CLAIMED for that exact space. Historical ABORTED rows therefore keep a cleared target closed while
// LEGACY; seed and claim use their own transaction paths and never pass through this check.
func checkHealthMigrationWriteFenceTx(ctx context.Context, tx pgx.Tx, spaceID string) error {
	var runExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM health_migration_runs WHERE target_space_id=$1)`, spaceID).
		Scan(&runExists); err != nil {
		return err
	}
	var state, pinnedSpace string
	err := tx.QueryRow(ctx, `SELECT state, target_space_id FROM health_authority WHERE singleton=1`).
		Scan(&state, &pinnedSpace)
	if errors.Is(err, pgx.ErrNoRows) {
		// Older/non-Health test fixtures may truncate the optional authority singleton. Once a migration run exists
		// for this exact space, missing authority remains fail-closed; otherwise there is no migration fence.
		if runExists {
			return ErrHealthMigrationWriteClosed
		}
		return nil
	}
	if err != nil {
		return err
	}
	if state == HealthAuthorityClaimed && pinnedSpace == spaceID {
		return nil
	}
	if pinnedSpace == spaceID || runExists {
		return ErrHealthMigrationWriteClosed
	}
	return nil
}

func validHealthCollectionName(collection string) bool {
	if len(collection) < 1 || len(collection) > 64 || collection[0] < 'a' || collection[0] > 'z' {
		return false
	}
	for i := 1; i < len(collection); i++ {
		c := collection[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func healthGrantDigest(granted []byte) ([32]byte, error) {
	var permissions extension.Permissions
	if err := json.Unmarshal(granted, &permissions); err != nil {
		return [32]byte{}, fmt.Errorf("decode target grants: %w", err)
	}
	raw, err := json.Marshal(permissions.Storage)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(raw), nil
}

type healthMigrationPluginRow struct {
	publicID      string
	installedAt   time.Time
	updatedAt     time.Time
	granted       []byte
	packageDigest string
	remote        []byte
}

func lockHealthMigrationPlugin(ctx context.Context, tx pgx.Tx, pluginID string) (*healthMigrationPluginRow, error) {
	var row healthMigrationPluginRow
	err := tx.QueryRow(ctx, `SELECT COALESCE(NULLIF(public_id,''),id), installed_at, updated_at,
		granted, package_digest, remote FROM plugins WHERE id=$1 FOR UPDATE`, pluginID).Scan(
		&row.publicID, &row.installedAt, &row.updatedAt, &row.granted, &row.packageDigest, &row.remote)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, extension.ErrStorageScope
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func lockHealthMigrationSpace(ctx context.Context, tx pgx.Tx, target HealthMigrationTarget) (string, error) {
	var pluginID, runtime string
	var installedAt time.Time
	var retained bool
	err := tx.QueryRow(ctx, `SELECT plugin, installed_at, runtime, retained
		FROM extension_storage_spaces WHERE id=$1 FOR UPDATE`, target.SpaceID).Scan(
		&pluginID, &installedAt, &runtime, &retained)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", extension.ErrStorageScope
	}
	if err != nil {
		return "", err
	}
	if pluginID != target.PluginID || retained || installedAt.UnixMicro() != target.InstallationGeneration ||
		runtime != target.Runtime {
		return "", fmt.Errorf("%w: target space or runtime changed", ErrHealthMigrationConflict)
	}
	return runtime, nil
}

func lockHealthMigrationHeads(ctx context.Context, tx pgx.Tx, spaceID string) (map[string]HealthMigrationHead, error) {
	rows, err := tx.Query(ctx, `SELECT collection, high_seq, row_count, used_bytes
		FROM extension_record_heads WHERE space_id=$1 ORDER BY collection FOR UPDATE`, spaceID)
	if err != nil {
		return nil, err
	}
	heads := make(map[string]HealthMigrationHead)
	for rows.Next() {
		var head HealthMigrationHead
		if err := rows.Scan(&head.Collection, &head.HighSeq, &head.RowCount, &head.UsedBytes); err != nil {
			rows.Close()
			return nil, err
		}
		heads[head.Collection] = head
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	return heads, nil
}

// lockHealthMigrationAuthority is always last: plugin, space, ordered heads and the global quota lock precede the
// writer lease and authority row. Freeze takes only lease then authority and never inverts this order.
func (d *DB) lockHealthMigrationAuthority(ctx context.Context, tx pgx.Tx, epoch int64, allowClaimed bool,
	spaceID string) (string, error) {
	if err := d.requireAuthorityLease(ctx, tx); err != nil {
		return "", err
	}
	var state string
	var currentEpoch int64
	var pinnedSpace string
	if err := tx.QueryRow(ctx, `SELECT state, epoch, target_space_id FROM health_authority WHERE singleton=1 FOR UPDATE`).
		Scan(&state, &currentEpoch, &pinnedSpace); err != nil {
		return "", err
	}
	if pinnedSpace != "" && pinnedSpace != spaceID {
		return "", ErrHealthMigrationConflict
	}
	if allowClaimed && state == HealthAuthorityClaimed && currentEpoch == epoch+1 && pinnedSpace == spaceID {
		return state, nil
	}
	if state != HealthAuthorityFrozen || currentEpoch != epoch {
		return "", ErrHealthMigrationConflict
	}
	return state, nil
}

// verifyHealthMigrationPlugin proves that the installation is still the one the owner confirmed, to its last saved change.
func verifyHealthMigrationPlugin(target HealthMigrationTarget, plugin *healthMigrationPluginRow) error {
	if len(plugin.remote) != 0 && string(plugin.remote) != "null" {
		return fmt.Errorf("%w: attached or remote installation is not eligible", ErrHealthMigrationConflict)
	}
	grant, err := healthGrantDigest(plugin.granted)
	if err != nil {
		return err
	}
	if plugin.publicID != target.PublicID || plugin.installedAt.UnixMicro() != target.InstallationGeneration ||
		plugin.updatedAt.UnixMicro() != target.UpdatedAt.UnixMicro() ||
		plugin.packageDigest != target.PackageDigest || grant != target.GrantDigest {
		return fmt.Errorf("%w: installation, package or grants digest changed", ErrHealthMigrationConflict)
	}
	return nil
}

// lockHealthMigrationRunTx locks a run with its extension, space, heads and authority. Only an undo passes undoing: it
// deletes what the run itself wrote to this space, so what the extension looks like by now does not matter to it. An
// import, a verification and a claim need the confirmed installation.
func lockHealthMigrationRunTx(ctx context.Context, d *DB, tx pgx.Tx, migrationID string, epoch int64,
	withQuota, allowClaimed, undoing bool) (*HealthMigrationRun, map[string]HealthMigrationHead, error) {
	if err := validateMigrationID(migrationID); err != nil {
		return nil, nil, err
	}
	// Read the immutable target without locking so the first lock can be plugins, matching ordinary RecordStore
	// commits. The run row is locked only after authority and rechecked below.
	var target HealthMigrationTarget
	if err := tx.QueryRow(ctx, `SELECT plugin_id, `+healthMigrationTargetSpaceSQL+`, installation_id, installed_at, installation_updated_at,
		installation_generation, runtime_pinned FROM health_migration_runs WHERE migration_id=$1`,
		migrationID).Scan(&target.PluginID, &target.SpaceID, &target.InstallationID, &target.InstalledAt,
		&target.UpdatedAt, &target.InstallationGeneration, &target.Runtime); err != nil {
		return nil, nil, err
	}
	plugin, err := lockHealthMigrationPlugin(ctx, tx, target.PluginID)
	if err != nil {
		return nil, nil, err
	}
	if _, err := lockHealthMigrationSpace(ctx, tx, target); err != nil {
		return nil, nil, err
	}
	heads, err := lockHealthMigrationHeads(ctx, tx, target.SpaceID)
	if err != nil {
		return nil, nil, err
	}
	if withQuota {
		if err := checkRecordCommittedBudget(ctx, tx, target.SpaceID); err != nil {
			return nil, nil, err
		}
	}
	if _, err := d.lockHealthMigrationAuthority(ctx, tx, epoch, allowClaimed, target.SpaceID); err != nil {
		return nil, nil, err
	}
	run, err := scanHealthMigrationRun(tx.QueryRow(ctx,
		`SELECT `+healthMigrationRunColumns+` FROM health_migration_runs WHERE migration_id=$1 FOR UPDATE`, migrationID))
	if err != nil {
		return nil, nil, err
	}
	if run.Target.PluginID != target.PluginID || run.Target.SpaceID != target.SpaceID || run.Epoch != epoch {
		return nil, nil, ErrHealthMigrationConflict
	}
	if !undoing {
		if err := verifyHealthMigrationPlugin(run.Target, plugin); err != nil {
			return nil, nil, err
		}
	}
	if _, err := lockHealthMigrationSpace(ctx, tx, run.Target); err != nil {
		return nil, nil, err
	}
	return run, heads, nil
}

// detachFinishedHealthMigrationRunsTx preserves redacted terminal history when its owner explicitly purges the
// space. Active runs are deliberately left bound: the existing RESTRICT foreign key then rejects the space delete.
func detachFinishedHealthMigrationRunsTx(ctx context.Context, tx pgx.Tx, spaceIDs []string) error {
	if len(spaceIDs) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE health_migration_runs SET target_space_id=$2, updated_at = now()
		WHERE target_space_id = ANY($1::text[]) AND phase IN ('CLAIMED', 'ABORTED')`, spaceIDs,
		healthMigrationDetachedSpaceID)
	return err
}

// BeginHealthMigration pins the exact target and stores the owner/preflight binding. The target must be pristine: no
// head (even an empty one), record or live staging batch. The check reuses extensionRecordsPresentTx semantics.
func (d *DB) BeginHealthMigration(ctx context.Context, in HealthMigrationBegin) (run *HealthMigrationRun, err error) {
	if err := validateMigrationID(in.MigrationID); err != nil {
		return nil, err
	}
	if in.Epoch <= 0 || in.ManagerID == "" || in.Target.Extension == "" || in.Target.StorageKey == "" ||
		in.Target.SpaceID == "" || in.Target.PluginID == "" || in.Target.PublicID == "" ||
		in.Target.InstallationGeneration <= 0 || in.Target.InstalledAt.UnixMicro() != in.Target.InstallationGeneration ||
		in.Target.PackageDigest == "" {
		return nil, fmt.Errorf("%w: incomplete migration target", ErrHealthMigrationConflict)
	}
	collections, err := validateApprovedCollections(in.ApprovedCollections)
	if err != nil {
		return nil, err
	}
	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		plugin, err := lockHealthMigrationPlugin(ctx, tx, in.Target.PluginID)
		if err != nil {
			return err
		}
		if err := verifyHealthMigrationPlugin(in.Target, plugin); err != nil {
			return err
		}
		if _, err := lockHealthMigrationSpace(ctx, tx, in.Target); err != nil {
			return err
		}
		if _, err := lockHealthMigrationHeads(ctx, tx, in.Target.SpaceID); err != nil {
			return err
		}
		if err := checkRecordCommittedBudget(ctx, tx, in.Target.SpaceID); err != nil {
			return err
		}
		if _, err := d.lockHealthMigrationAuthority(ctx, tx, in.Epoch, false, in.Target.SpaceID); err != nil {
			return err
		}
		present, err := extensionRecordsPresentTx(ctx, tx, in.Target.SpaceID, d.recordNow())
		if err != nil {
			return err
		}
		if present {
			return fmt.Errorf("%w: target space is not pristine", ErrHealthMigrationConflict)
		}
		var existingID string
		err = tx.QueryRow(ctx, `SELECT migration_id FROM health_migration_runs
			WHERE target_space_id=$1 AND phase IN ('FROZEN','IMPORTING','VERIFIED','MISMATCH')`,
			in.Target.SpaceID).Scan(&existingID)
		if err == nil {
			if existingID != in.MigrationID {
				return fmt.Errorf("%w: another migration owns this target", ErrHealthMigrationConflict)
			}
			run, err = scanHealthMigrationRun(tx.QueryRow(ctx,
				`SELECT `+healthMigrationRunColumns+` FROM health_migration_runs WHERE migration_id=$1`, in.MigrationID))
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		watermarks, _ := json.Marshal(map[string]int64{})
		_, err = tx.Exec(ctx, `INSERT INTO health_migration_runs(
			migration_id, manager_id, epoch, phase, target_extension, target_storage_key, target_space_id,
			plugin_id, public_id, installation_id, installed_at, installation_updated_at, installation_generation, package_version,
			package_digest, grant_digest, runtime_pinned, approved_collections, confirmation_digest,
			preflight_digest, source_digest, backup_id, backup_digest, source_watermarks)
			VALUES($1,$2,$3,'FROZEN',$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)`,
			in.MigrationID, in.ManagerID, in.Epoch, in.Target.Extension, in.Target.StorageKey, in.Target.SpaceID,
			in.Target.PluginID, in.Target.PublicID, in.Target.InstallationID, in.Target.InstalledAt,
			in.Target.UpdatedAt, in.Target.InstallationGeneration, in.Target.PackageVersion, in.Target.PackageDigest,
			in.Target.GrantDigest[:], in.Target.Runtime, collections, in.ConfirmationDigest[:],
			in.PreflightDigest[:], in.SourceDigest[:], in.BackupID, in.BackupDigest, watermarks)
		if err != nil {
			return err
		}
		evidence, _ := json.Marshal(HealthAuthorityEvidence{
			Source: "legacy-health", PackageVersion: in.Target.PackageVersion,
			PackageDigest:       in.Target.PackageDigest,
			AuthorizationDigest: hex.EncodeToString(in.Target.GrantDigest[:]),
		})
		if _, err := tx.Exec(ctx, `UPDATE health_authority SET target_extension=$2, target_storage_key=$3,
			target_space_id=$4, installation_generation=$5, claim_evidence=$6,
			migration_checkpoint=jsonb_build_object('migration_id',$7::text,'format_version',1)
			WHERE singleton=1 AND state='FROZEN' AND epoch=$1`, in.Epoch, in.Target.Extension,
			in.Target.StorageKey, in.Target.SpaceID, in.Target.InstallationGeneration, evidence, in.MigrationID); err != nil {
			return err
		}
		run, err = scanHealthMigrationRun(tx.QueryRow(ctx,
			`SELECT `+healthMigrationRunColumns+` FROM health_migration_runs WHERE migration_id=$1`, in.MigrationID))
		return err
	})
	return run, err
}

// ReadMigrationTarget loads the exact plugin/space identity and runtime pin without locking. The inspector uses it
// for preflight; Begin/seed repeat the same reads with FOR UPDATE and compare every field.
func (d *DB) ReadMigrationTarget(ctx context.Context, pluginID, storageKey, extensionID, installationID string,
	installedAt time.Time) (HealthMigrationTarget, error) {
	var target HealthMigrationTarget
	var granted []byte
	var remote []byte
	err := d.pool.QueryRow(ctx, `SELECT COALESCE(NULLIF(p.public_id,''),p.id), p.installed_at, p.updated_at,
		p.granted, p.package_digest, p.remote, s.id, s.runtime
		FROM plugins p JOIN extension_storage_spaces s ON s.plugin=p.id AND s.installed_at=p.installed_at AND NOT s.retained
		WHERE p.id=$1 AND p.installed_at=$2`, pluginID, installedAt).Scan(
		&target.PublicID, &target.InstalledAt, &target.UpdatedAt, &granted, &target.PackageDigest, &remote,
		&target.SpaceID, &target.Runtime)
	if errors.Is(err, pgx.ErrNoRows) {
		return target, extension.ErrStorageScope
	}
	if err != nil {
		return target, err
	}
	if len(remote) != 0 && string(remote) != "null" {
		return target, ErrHealthMigrationConflict
	}
	digest, err := healthGrantDigest(granted)
	if err != nil {
		return target, err
	}
	target.GrantDigest = digest
	target.Extension = extensionID
	target.StorageKey = storageKey
	target.PluginID = pluginID
	target.InstallationID = installationID
	target.InstallationGeneration = target.InstalledAt.UnixMicro()
	return target, nil
}

// CheckHealthMigrationLease performs the same live writer-lease validation used by seed and claim without changing
// ownership. It is a read-only preflight helper (the lease GUC is transaction-local).
func (d *DB) CheckHealthMigrationLease(ctx context.Context) error {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadWrite})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	return d.requireAuthorityLease(ctx, tx)
}

// HealthMigrationTargetPristine applies extensionRecordsPresentTx: any head, even row_count=0, or a live staging batch
// makes the target nonempty.
func (d *DB) HealthMigrationTargetPristine(ctx context.Context, spaceID string) (bool, error) {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	present, err := extensionRecordsPresentTx(ctx, tx, spaceID, d.recordNow())
	return !present, err
}

// SaveHealthMigrationSnapshot durably binds the frozen-source manifest and initializes the three ordered heads to the
// source high-water marks. It may be retried after a lost response with the same digest.
func (d *DB) SaveHealthMigrationSnapshot(ctx context.Context, migrationID string, epoch int64,
	manifest json.RawMessage, digest [32]byte, watermarks map[string]int64) error {
	if !json.Valid(manifest) {
		return errors.New("health migration snapshot is not JSON")
	}
	for _, collection := range healthMigrationOrderedCollections {
		if watermarks[collection] < 0 {
			return fmt.Errorf("negative source watermark for %s", collection)
		}
	}
	rawWatermarks, _ := json.Marshal(watermarks)
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		run, _, err := lockHealthMigrationRunTx(ctx, d, tx, migrationID, epoch, false, false, false)
		if err != nil {
			return err
		}
		if run.hasSnapshot {
			if run.SnapshotDigest != digest {
				return fmt.Errorf("%w: frozen source snapshot changed", ErrHealthMigrationConflict)
			}
			return nil
		}
		if run.RecordCount != 0 {
			return fmt.Errorf("%w: snapshot must be bound before import", ErrHealthMigrationConflict)
		}
		for _, collection := range healthMigrationOrderedCollections {
			watermark := watermarks[collection]
			if _, err := tx.Exec(ctx, `INSERT INTO extension_record_heads(space_id,collection,high_seq,row_count,used_bytes)
				VALUES($1,$2,$3,0,0)
				ON CONFLICT(space_id,collection) DO UPDATE SET high_seq=GREATEST(extension_record_heads.high_seq,EXCLUDED.high_seq)`,
				run.Target.SpaceID, collection, watermark); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE health_migration_runs SET snapshot=$2, snapshot_digest=$3,
			source_watermarks=$4, phase=CASE WHEN phase='FROZEN' THEN 'IMPORTING' ELSE phase END, updated_at=now()
			WHERE migration_id=$1`, migrationID, manifest, digest[:], rawWatermarks)
		return err
	})
}

// SaveHealthMigrationConversion binds the deterministic converter manifest (per-domain counts and digests) before
// import. The actual target is never compared against this summary alone.
func (d *DB) SaveHealthMigrationConversion(ctx context.Context, migrationID string, epoch int64,
	manifest json.RawMessage, digest [32]byte) error {
	if !json.Valid(manifest) {
		return errors.New("health migration conversion manifest is not JSON")
	}
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		run, _, err := lockHealthMigrationRunTx(ctx, d, tx, migrationID, epoch, false, false, false)
		if err != nil {
			return err
		}
		if run.hasConversion && run.ConversionDigest != digest {
			return fmt.Errorf("%w: converter output changed for the frozen source", ErrHealthMigrationConflict)
		}
		_, err = tx.Exec(ctx, `UPDATE health_migration_runs SET conversion=$2, conversion_digest=$3, updated_at=now()
			WHERE migration_id=$1`, migrationID, manifest, digest[:])
		return err
	})
}

// SaveHealthMigrationVerification stores the independent target-readback verdict and the exact head tuple that claim
// rechecks under lock. When verified is false the run enters MISMATCH and claim remains forbidden.
func (d *DB) SaveHealthMigrationVerification(ctx context.Context, migrationID string, epoch int64,
	report json.RawMessage, digest [32]byte, heads []HealthMigrationHead, verified bool) error {
	if !json.Valid(report) {
		return errors.New("health migration verification report is not JSON")
	}
	rawHeads, _ := json.Marshal(heads)
	phase := HealthMigrationMismatch
	if verified {
		phase = HealthMigrationVerified
	}
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		run, current, err := lockHealthMigrationRunTx(ctx, d, tx, migrationID, epoch, false, false, false)
		if err != nil {
			return err
		}
		if !run.hasSnapshot || !run.hasConversion {
			return fmt.Errorf("%w: snapshot and conversion must be bound before verification", ErrHealthMigrationConflict)
		}
		for _, head := range heads {
			got, ok := current[head.Collection]
			if !ok {
				return fmt.Errorf("%w: target head %s missing", ErrHealthMigrationVerification, head.Collection)
			}
			if got != head {
				return fmt.Errorf("%w: target head changed during readback", ErrHealthMigrationVerification)
			}
		}
		_, err = tx.Exec(ctx, `UPDATE health_migration_runs SET verification=$2, verification_digest=$3,
			expected_heads=$4, phase=$5, failure_stage='', error_class='', updated_at=now() WHERE migration_id=$1`,
			migrationID, report, digest[:], rawHeads, phase)
		return err
	})
}

// RecordHealthMigrationFailure persists only a sanitized stage/class; it never receives record values or error text.
func (d *DB) RecordHealthMigrationFailure(ctx context.Context, migrationID string, epoch int64, stage, class string) error {
	if len(stage) > 64 || len(class) > 64 {
		return errors.New("health migration diagnostic is too long")
	}
	tag, err := d.pool.Exec(ctx, `UPDATE health_migration_runs SET failure_stage=$3, error_class=$4, updated_at=now()
		WHERE migration_id=$1 AND epoch=$2 AND phase NOT IN ('CLAIMED','ABORTED')`, migrationID, epoch, stage, class)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrHealthMigrationConflict
	}
	return nil
}
