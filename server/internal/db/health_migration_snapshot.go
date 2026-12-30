package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// HealthMigrationSourceFormat is the Manager-side frozen source manifest format. It is independent of the plugin's
// converter format, though both currently start at 1.
const HealthMigrationSourceFormat = 1

const healthSourcePageSize = HealthMigrationBatchMaxSourceRows

// HealthMigrationTableFact is a count and nondata digest for one legacy table. It deliberately contains no primary
// keys, values, names, bodies or timestamps beyond numeric bounds already represented by the row digest.
type HealthMigrationTableFact struct {
	Rows             int64  `json:"rows"`
	MaxSeq           int64  `json:"max_seq,omitempty"`
	PrimaryKeyDigest string `json:"primary_key_digest"`
	RowDigest        string `json:"row_digest"`
}

// HealthLegacyWaterState is the host extension manager's view of the legacy water provider. Core SQL does not infer
// extension identity from the plugins table.
type HealthLegacyWaterState struct {
	Installed bool
	Enabled   bool
}

// HealthMigrationSettingsFact covers the protected Health settings and workout receipt keys.
type HealthMigrationSettingsFact struct {
	Rows            int64  `json:"rows"`
	WorkoutReceipts int64  `json:"workout_receipts"`
	WaterPending    bool   `json:"water_pending,omitempty"`
	Digest          string `json:"digest"`
}

// HealthMigrationSourceManifest is the deterministic evidence bound to owner confirmation and every resume.
type HealthMigrationSourceManifest struct {
	FormatVersion int                                 `json:"format_version"`
	Tables        map[string]HealthMigrationTableFact `json:"tables"`
	Settings      HealthMigrationSettingsFact         `json:"settings"`
	Watermarks    map[string]int64                    `json:"watermarks"`
	HostPointers  map[string]string                   `json:"host_pointers,omitempty"`
	TotalRows     int64                               `json:"total_rows"`
}

// Digest hashes the canonical manifest. json.Marshal sorts map keys and omits no count, so identical frozen rows
// produce the same digest irrespective of table scan concurrency.
func (m HealthMigrationSourceManifest) Digest() [32]byte {
	raw, _ := json.Marshal(m)
	return sha256.Sum256(raw)
}

// HealthLegacySource is the source manifest plus, after a walk, the digest of every accepted workout's report.
type HealthLegacySource struct {
	Manifest HealthMigrationSourceManifest
	Digest   [32]byte
	Reports  map[string][32]byte
}

type healthSourceKey struct {
	Column string
	// Cast is the PostgreSQL parameter type used by the keyset predicate: text, uuid or bigint.
	Cast string
}

type healthSourceTable struct {
	Domain    string
	Field     string
	Table     string
	Keys      []healthSourceKey
	SeqColumn string
	// Base64Columns are bytea fields the M2 JSON decoder expects as standard base64; to_jsonb(bytea) instead emits
	// PostgreSQL hex text, so the row object is patched explicitly.
	Base64Columns []string
	// Refs are the rows of other tables a page of this one needs beside it.
	Refs []healthSourceRef
}

var healthSourceTables = []healthSourceTable{
	{Domain: "intake", Field: "entries", Table: "health_intake", SeqColumn: "seq",
		Keys: []healthSourceKey{{Column: "id", Cast: "uuid"}}},
	{Domain: "strength", Field: "exercises", Table: "health_strength_exercises",
		Keys: []healthSourceKey{{Column: "id", Cast: "uuid"}}},
	{Domain: "strength", Field: "sets", Table: "health_strength_sets", SeqColumn: "seq",
		Keys: []healthSourceKey{{Column: "id", Cast: "uuid"}}},
	{Domain: "strength", Field: "workouts", Table: "health_strength_workouts",
		Keys: []healthSourceKey{{Column: "id", Cast: "uuid"}}},
	{Domain: "strength", Field: "drafts", Table: "health_strength_drafts",
		Refs: []healthSourceRef{{Field: "sets", Column: "id", Key: "draft_id"}},
		Keys: []healthSourceKey{{Column: "id", Cast: "uuid"}}},
	{Domain: "devices", Field: "tells", Table: "health_tells",
		Keys: []healthSourceKey{{Column: "id", Cast: "text"}}},
	{Domain: "archive", Field: "streams", Table: "health_archive_streams",
		Keys: []healthSourceKey{{Column: "id", Cast: "text"}}},
	{Domain: "archive", Field: "sources", Table: "health_archive_sources", Base64Columns: []string{"digest"},
		Keys: []healthSourceKey{{Column: "id", Cast: "bigint"}}},
	{Domain: "archive", Field: "devices", Table: "health_archive_devices", Base64Columns: []string{"digest"},
		Keys: []healthSourceKey{{Column: "id", Cast: "bigint"}}},
	{Domain: "archive", Field: "samples", Table: "health_archive_samples", SeqColumn: "seq",
		Refs:          []healthSourceRef{{Field: "sources", Column: "source_id", Key: "id"}, {Field: "devices", Column: "device_id", Key: "id"}},
		Base64Columns: []string{"content_sha"}, Keys: []healthSourceKey{{Column: "uuid", Cast: "text"}}},
	{Domain: "archive", Field: "batches", Table: "health_archive_batches",
		Keys: []healthSourceKey{{Column: "batch_id", Cast: "text"}}},
	{Domain: "archive", Field: "progress", Table: "health_archive_progress",
		Keys: []healthSourceKey{{Column: "stream_id", Cast: "text"}, {Column: "type", Cast: "text"}}},
}

func writeHealthSourceHash(h hash.Hash, value string) {
	writeHealthHashedBytes(h, []byte(value))
}

func compactHealthJSON(raw []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func healthKeysetWhere(table healthSourceTable, last []string, args []any) (string, []any) {
	if len(last) == 0 {
		return "", args
	}
	parts := make([]string, 0, len(table.Keys))
	// Previous keys occupy len(args)+1..len(args)+n.
	for i := range table.Keys {
		clauses := make([]string, 0, i+1)
		for j := 0; j < i; j++ {
			clauses = append(clauses, fmt.Sprintf("t.%s = $%d::%s", table.Keys[j].Column, len(args)+j+1, table.Keys[j].Cast))
		}
		clauses = append(clauses, fmt.Sprintf("t.%s > $%d::%s", table.Keys[i].Column, len(args)+i+1, table.Keys[i].Cast))
		parts = append(parts, "("+strings.Join(clauses, " AND ")+")")
	}
	for i, value := range last {
		if table.Keys[i].Cast == "bigint" {
			n64, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				// Values came from this same scan; this is a programming error, not user input.
				panic(err)
			}
			args = append(args, n64)
		} else {
			args = append(args, value)
		}
	}
	return " WHERE " + strings.Join(parts, " OR "), args
}

func scanHealthSourceTable(ctx context.Context, tx pgx.Tx, spec healthSourceTable,
	pages *healthPageWriter) (HealthMigrationTableFact, error) {
	fact := HealthMigrationTableFact{}
	keyHash := sha256.New()
	rowHash := sha256.New()
	var last []string
	for {
		args := make([]any, 0, len(spec.Keys)+1)
		where, args := healthKeysetWhere(spec, last, args)
		order := make([]string, len(spec.Keys))
		selectKeys := make([]string, len(spec.Keys))
		for i, key := range spec.Keys {
			order[i] = "t." + key.Column
			selectKeys[i] = "t." + key.Column + "::text"
		}
		rowExpr := "to_jsonb(t)"
		patches := make([]string, 0, len(spec.Base64Columns)+1)
		for _, column := range spec.Base64Columns {
			patches = append(patches, fmt.Sprintf("'%s', encode(t.%s, 'base64')", column, column))
		}
		if spec.Table == "health_tells" {
			// The legacy table has no uncertainty column. The disaster-recovery ledger is the only durable evidence
			// that a send outcome remains unknown; preserve it for the converter's no-redelivery marker.
			patches = append(patches, `'uncertain', EXISTS(SELECT 1 FROM dr_uncertain_side_effects d
				WHERE d.source_table='health_tells' AND d.row_key=t.id AND d.state='uncertain')`)
		}
		if len(patches) > 0 {
			rowExpr = "to_jsonb(t) || jsonb_build_object(" + strings.Join(patches, ",") + ")"
		}
		query := "SELECT " + strings.Join(selectKeys, ",") + ", " + rowExpr +
			" FROM " + spec.Table + " t" + where +
			" ORDER BY " + strings.Join(order, ",") + " LIMIT " + strconv.Itoa(healthSourcePageSize)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return fact, err
		}
		pageRows := 0
		var collected []json.RawMessage
		nextLast := make([]string, len(spec.Keys))
		for rows.Next() {
			keyValues := make([]string, len(spec.Keys))
			scanTargets := make([]any, len(spec.Keys)+1)
			for i := range keyValues {
				scanTargets[i] = &keyValues[i]
			}
			var raw []byte
			scanTargets[len(keyValues)] = &raw
			if err := rows.Scan(scanTargets...); err != nil {
				rows.Close()
				return fact, err
			}
			compact, err := compactHealthJSON(raw)
			if err != nil {
				rows.Close()
				return fact, fmt.Errorf("%s: invalid row JSON: %w", spec.Table, err)
			}
			for i, value := range keyValues {
				writeHealthSourceHash(keyHash, spec.Keys[i].Column+"\x00"+value)
				nextLast[i] = value
			}
			writeHealthHashedBytes(rowHash, compact)
			fact.Rows++
			pageRows++
			if pages != nil {
				collected = append(collected, compact)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fact, err
		}
		rows.Close()
		for _, raw := range collected {
			if err := pages.row(spec, raw); err != nil {
				return fact, err
			}
		}
		if pageRows == 0 {
			break
		}
		last = nextLast
		if pageRows < healthSourcePageSize {
			break
		}
	}
	if spec.SeqColumn != "" {
		if err := tx.QueryRow(ctx, "SELECT coalesce(max("+spec.SeqColumn+"),0) FROM "+spec.Table).Scan(&fact.MaxSeq); err != nil {
			return fact, err
		}
	}
	fact.PrimaryKeyDigest = hex.EncodeToString(keyHash.Sum(nil))
	fact.RowDigest = hex.EncodeToString(rowHash.Sum(nil))
	return fact, nil
}

type healthSourceSetting struct {
	Key       string
	Value     json.RawMessage
	UpdatedAt string
}

func readHealthSourceSettings(ctx context.Context, tx pgx.Tx, collect bool,
	settingsByKey map[string]json.RawMessage, water HealthLegacyWaterState) (HealthMigrationSettingsFact, map[string]string, error) {
	fact := HealthMigrationSettingsFact{}
	hash := sha256.New()
	hostPointers := map[string]string{}
	waterImportPresent := false
	exactKeys := []string{
		"health.intake", "health.items", "health.intake.water_reminder", "health.intake.water_import",
		"health.archive", "health.training_chat", "health.main_chat",
	}
	const pageSize = healthSourcePageSize
	last := ""
	for {
		rows, err := tx.Query(ctx, `SELECT key, value, updated_at::text FROM settings
			WHERE (key = ANY($1) OR left(key, length('health.workout.receipt.')) = 'health.workout.receipt.')
			  AND key > $2
			ORDER BY key LIMIT $3`, exactKeys, last, pageSize)
		if err != nil {
			return fact, nil, err
		}
		pageRows := 0
		for rows.Next() {
			var row healthSourceSetting
			if err := rows.Scan(&row.Key, &row.Value, &row.UpdatedAt); err != nil {
				rows.Close()
				return fact, nil, err
			}
			compact, err := compactHealthJSON(row.Value)
			if err != nil {
				rows.Close()
				return fact, nil, fmt.Errorf("setting %s is not JSON: %w", row.Key, err)
			}
			writeHealthSourceHash(hash, row.Key+"\x00"+row.UpdatedAt)
			writeHealthHashedBytes(hash, compact)
			fact.Rows++
			if strings.HasPrefix(row.Key, "health.workout.receipt.") {
				fact.WorkoutReceipts++
			}
			if row.Key == "health.training_chat" || row.Key == "health.main_chat" {
				digest := sha256.Sum256(compact)
				hostPointers[row.Key] = hex.EncodeToString(digest[:])
			}
			if row.Key == "health.intake.water_import" {
				waterImportPresent = true
			}
			if collect {
				settingsByKey[row.Key] = append(json.RawMessage(nil), compact...)
			}
			last = row.Key
			pageRows++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fact, nil, err
		}
		rows.Close()
		if pageRows < pageSize {
			break
		}
	}
	fact.Digest = hex.EncodeToString(hash.Sum(nil))
	// This is the read-only form of pendingWaterExtension: an enabled water provider is always pending; a disabled
	// one is pending until its import receipt exists. The host supplies extension identity and enabled state.
	fact.WaterPending = water.Installed && (water.Enabled || !waterImportPresent)
	assistantPointers, err := readHealthAssistantEvidence(ctx, tx, collect, settingsByKey)
	if err != nil {
		return fact, nil, err
	}
	for key, digest := range assistantPointers {
		hostPointers[key] = digest
	}
	return fact, hostPointers, nil
}

const (
	healthAssistantTasksSetting = "assistant.tasks"
	healthAssistantRunsSetting  = "assistant.runs"
)

type healthWorkoutTaskHeader struct {
	ID        string `json:"id"`
	WorkoutID string `json:"workout_id"`
	CreatedAt string `json:"created_at"`
	Prompt    string `json:"prompt"`
}

type healthScopedEvidenceRow struct {
	id  string
	raw json.RawMessage
}

// healthWorkoutIdentity correlates receipt suffixes and task ids without changing the receipt's original workout id.
func healthWorkoutIdentity(id, workoutID string) (string, bool) {
	if key := strings.ToLower(strings.TrimSpace(workoutID)); key != "" {
		return key, true
	}
	key := strings.ToLower(strings.TrimSpace(id))
	const prefix = "workout-"
	if strings.HasPrefix(key, prefix) && len(key) > len(prefix) {
		return strings.TrimPrefix(key, prefix), true
	}
	return "", false
}

func sortHealthScopedEvidence(rows []healthScopedEvidenceRow) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].id != rows[j].id {
			return rows[i].id < rows[j].id
		}
		return bytes.Compare(rows[i].raw, rows[j].raw) < 0
	})
}

func decodeHealthAssistantArray(setting string, raw json.RawMessage) ([]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("%s is not a JSON array: %w", setting, err)
	}
	return items, nil
}

// readHealthAssistantEvidence selects only workout tasks and their runs. Full objects are preserved for the
// converter's host-pointer evidence, but unrelated schedules and summaries never leave the settings row.
func readHealthAssistantEvidence(ctx context.Context, tx pgx.Tx, collect bool,
	settingsByKey map[string]json.RawMessage) (map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT key, value FROM settings
		WHERE key = ANY($1) ORDER BY key`, []string{healthAssistantTasksSetting, healthAssistantRunsSetting})
	if err != nil {
		return nil, err
	}
	values := map[string]json.RawMessage{}
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			rows.Close()
			return nil, err
		}
		compact, err := compactHealthJSON(value)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("setting %s is not JSON: %w", key, err)
		}
		values[key] = compact
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	tasks := make([]healthScopedEvidenceRow, 0)
	taskIDs := map[string]struct{}{}
	taskItems, err := decodeHealthAssistantArray(healthAssistantTasksSetting, values[healthAssistantTasksSetting])
	if err != nil {
		return nil, err
	}
	for i, item := range taskItems {
		compact, err := compactHealthJSON(item)
		if err != nil {
			return nil, fmt.Errorf("%s item %d: %w", healthAssistantTasksSetting, i, err)
		}
		var task healthWorkoutTaskHeader
		if err := json.Unmarshal(compact, &task); err != nil {
			return nil, fmt.Errorf("%s item %d: %w", healthAssistantTasksSetting, i, err)
		}
		if _, ok := healthWorkoutIdentity(task.ID, task.WorkoutID); !ok {
			continue
		}
		tasks = append(tasks, healthScopedEvidenceRow{id: task.ID, raw: compact})
		if task.ID != "" {
			taskIDs[task.ID] = struct{}{}
		}
	}
	sortHealthScopedEvidence(tasks)

	runs := make([]healthScopedEvidenceRow, 0)
	runItems, err := decodeHealthAssistantArray(healthAssistantRunsSetting, values[healthAssistantRunsSetting])
	if err != nil {
		return nil, err
	}
	for i, item := range runItems {
		compact, err := compactHealthJSON(item)
		if err != nil {
			return nil, fmt.Errorf("%s item %d: %w", healthAssistantRunsSetting, i, err)
		}
		var run struct {
			ID    string `json:"id"`
			RefID string `json:"ref_id"`
		}
		if err := json.Unmarshal(compact, &run); err != nil {
			return nil, fmt.Errorf("%s item %d: %w", healthAssistantRunsSetting, i, err)
		}
		_, taskMatch := taskIDs[run.RefID]
		_, workoutRef := healthWorkoutIdentity(run.RefID, "")
		if !taskMatch && !workoutRef {
			continue
		}
		runs = append(runs, healthScopedEvidenceRow{id: run.ID, raw: compact})
	}
	sortHealthScopedEvidence(runs)

	pointers := map[string]string{}
	for setting, evidence := range map[string][]healthScopedEvidenceRow{
		healthAssistantTasksSetting: tasks,
		healthAssistantRunsSetting:  runs,
	} {
		if len(evidence) == 0 {
			continue
		}
		raws := make([]json.RawMessage, 0, len(evidence))
		for _, row := range evidence {
			raws = append(raws, row.raw)
		}
		raw, err := json.Marshal(raws)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(raw)
		pointers[setting] = hex.EncodeToString(digest[:])
		if collect && settingsByKey != nil {
			settingsByKey[setting] = raw
		}
	}
	return pointers, nil
}

func healthWorkoutReportFromPrompt(prompt, workoutKey string) json.RawMessage {
	text := bytes.TrimSpace([]byte(prompt))
	for {
		index := bytes.LastIndex(text, []byte("\n{"))
		if index < 0 {
			return nil
		}
		candidate := bytes.TrimSpace(text[index+1:])
		if json.Valid(candidate) {
			var identity struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(candidate, &identity) == nil && strings.EqualFold(identity.ID, workoutKey) {
				return append(json.RawMessage(nil), candidate...)
			}
		}
		text = bytes.TrimSpace(text[:index])
	}
}

func (d *DB) readHealthLegacySource(ctx context.Context, expected *[32]byte, expectedEpoch int64, allowLegacy bool,
	water HealthLegacyWaterState, pages *healthPageWriter) (*HealthLegacySource, error) {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	var authorityState string
	var authorityEpoch int64
	if err := tx.QueryRow(ctx, `SELECT state, epoch FROM health_authority WHERE singleton=1`).
		Scan(&authorityState, &authorityEpoch); err != nil {
		return nil, err
	}
	if authorityEpoch != expectedEpoch ||
		(authorityState != HealthAuthorityFrozen && !(allowLegacy && authorityState == HealthAuthorityLegacy)) {
		return nil, ErrHealthMigrationConflict
	}
	manifest := HealthMigrationSourceManifest{
		FormatVersion: HealthMigrationSourceFormat,
		Tables:        make(map[string]HealthMigrationTableFact, len(healthSourceTables)),
		Watermarks:    map[string]int64{},
	}
	if pages != nil {
		// The converter works on a page while this transaction waits.
		if _, err := tx.Exec(ctx, `SET LOCAL idle_in_transaction_session_timeout = '0'`); err != nil {
			return nil, err
		}
		if err := pages.readTellOrder(ctx, tx); err != nil {
			return nil, err
		}
	}
	for _, spec := range healthSourceTables {
		fact, err := scanHealthSourceTable(ctx, tx, spec, pages)
		if err != nil {
			return nil, err
		}
		if pages != nil {
			if err := pages.flush(); err != nil {
				return nil, err
			}
		}
		manifest.Tables[spec.Table] = fact
		manifest.TotalRows += fact.Rows
		if spec.SeqColumn == "seq" {
			switch spec.Table {
			case "health_intake":
				manifest.Watermarks["entries"] = fact.MaxSeq
			case "health_strength_sets":
				manifest.Watermarks["strength_sets"] = fact.MaxSeq
			case "health_archive_samples":
				manifest.Watermarks["archive_samples"] = fact.MaxSeq
			}
		}
	}
	settings := map[string]json.RawMessage{}
	settingsFact, hostPointers, err := readHealthSourceSettings(ctx, tx, pages != nil, settings, water)
	if err != nil {
		return nil, err
	}
	manifest.Settings = settingsFact
	manifest.HostPointers = hostPointers
	digest := manifest.Digest()
	if expected != nil && digest != *expected {
		return nil, fmt.Errorf("%w: frozen legacy source changed (manifest digest mismatch)", ErrHealthMigrationConflict)
	}
	out := &HealthLegacySource{Manifest: manifest, Digest: digest}
	if pages != nil {
		if err := pages.singles(settings, manifest); err != nil {
			return nil, err
		}
		if out.Reports, err = pages.workouts(ctx, tx, settings); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SnapshotHealthLegacySource scans the frozen source with stable keyset pagination and returns only counts/digests.
func (d *DB) SnapshotHealthLegacySource(ctx context.Context, expectedEpoch int64,
	water HealthLegacyWaterState) (*HealthLegacySource, error) {
	return d.readHealthLegacySource(ctx, nil, expectedEpoch, false, water, nil)
}

// PreflightHealthLegacyManifest computes the same deterministic source manifest while LEGACY. The owner confirmation
// binds it; after the drain, the frozen manifest must be identical or confirmation is invalidated.
func (d *DB) PreflightHealthLegacyManifest(ctx context.Context, expectedEpoch int64,
	water HealthLegacyWaterState) (*HealthLegacySource, error) {
	return d.readHealthLegacySource(ctx, nil, expectedEpoch, true, water, nil)
}

// HealthLegacyPreflightFacts are read-only structural checks that do not depend on the final frozen manifest.
type HealthLegacyPreflightFacts struct {
	UnknownTellStatuses  int64 `json:"unknown_tell_statuses"`
	UncertainTells       int64 `json:"uncertain_tells"`
	HeldArchiveReconcile int64 `json:"held_archive_reconcile"`
	SourceRelationBytes  int64 `json:"source_relation_bytes"`
	DatabaseBytes        int64 `json:"database_bytes"`
	ActiveTargetSpaces   int64 `json:"active_target_spaces"`
}

// HealthLegacyPreflight inspects unresolved outbound/archive state and capacity-related sizes. It performs no writes.
func (d *DB) HealthLegacyPreflight(ctx context.Context, extensionKey string) (HealthLegacyPreflightFacts, error) {
	var facts HealthLegacyPreflightFacts
	if err := d.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM health_tells WHERE status NOT IN ('received','delivered','failed')),
		(SELECT count(*) FROM dr_uncertain_side_effects WHERE source_table='health_tells' AND state='uncertain'),
		(SELECT count(*) FROM health_archive_progress WHERE reconcile='held'),
		(SELECT coalesce(sum(pg_total_relation_size(c.oid)),0) FROM pg_class c
			JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema()
			AND c.relname = ANY($1)),
		(SELECT pg_database_size(current_database())),
		(SELECT count(*) FROM extension_storage_spaces WHERE extension_key=$2 AND NOT retained AND plugin IS NOT NULL)`,
		healthLegacyTables, extensionKey).Scan(&facts.UnknownTellStatuses, &facts.UncertainTells,
		&facts.HeldArchiveReconcile, &facts.SourceRelationBytes, &facts.DatabaseBytes,
		&facts.ActiveTargetSpaces); err != nil {
		return facts, err
	}
	return facts, nil
}
