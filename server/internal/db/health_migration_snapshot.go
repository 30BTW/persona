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

// HealthMigrationSettingsFact covers the protected Health settings and workout receipt keys.
type HealthMigrationSettingsFact struct {
	Rows            int64  `json:"rows"`
	WorkoutReceipts int64  `json:"workout_receipts"`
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

// HealthLegacySource is the frozen source manifest plus, when requested, the four private converter input documents.
type HealthLegacySource struct {
	Manifest HealthMigrationSourceManifest
	Digest   [32]byte
	Domains  map[string]json.RawMessage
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
	rowsByField map[string][]json.RawMessage) (HealthMigrationTableFact, error) {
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
			if rowsByField != nil {
				rowsByField[spec.Field] = append(rowsByField[spec.Field], append(json.RawMessage(nil), compact...))
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fact, err
		}
		rows.Close()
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
	settingsByKey map[string]json.RawMessage) (HealthMigrationSettingsFact, map[string]string, error) {
	fact := HealthMigrationSettingsFact{}
	hash := sha256.New()
	hostPointers := map[string]string{}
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
	return fact, hostPointers, nil
}

func buildHealthLegacyDomains(installationID string, rows map[string][]json.RawMessage,
	settings map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	domainRows := map[string]map[string]json.RawMessage{
		"intake": {}, "strength": {}, "archive": {}, "devices": {},
	}
	for field, values := range rows {
		// Table specs share a field name only within one domain; look it up from the fixed registry.
		for _, spec := range healthSourceTables {
			if spec.Field != field {
				continue
			}
			raw, err := json.Marshal(values)
			if err != nil {
				return nil, err
			}
			domainRows[spec.Domain][field] = raw
			break
		}
	}
	setField := func(domain, field, key string) {
		if value, ok := settings[key]; ok {
			domainRows[domain][field] = value
		}
	}
	setField("intake", "settings", "health.intake")
	setField("intake", "items", "health.items")
	setField("intake", "reminder", "health.intake.water_reminder")
	setField("intake", "water_import", "health.intake.water_import")
	setField("archive", "settings", "health.archive")

	workouts := make([]json.RawMessage, 0)
	for key, value := range settings {
		const prefix = "health.workout.receipt."
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		workoutID := strings.TrimPrefix(key, prefix)
		if workoutID == "" {
			continue
		}
		var accepted *bool
		var object struct {
			Accepted   *bool           `json:"accepted"`
			TaskID     string          `json:"task_id"`
			TaskExists bool            `json:"task_exists"`
			AcceptedAt *string         `json:"accepted_at"`
			Report     json.RawMessage `json:"report"`
		}
		if len(value) > 0 && value[0] == '{' {
			if err := json.Unmarshal(value, &object); err != nil {
				return nil, fmt.Errorf("workout receipt %s: %w", workoutID, err)
			}
			accepted = object.Accepted
		} else if err := json.Unmarshal(value, &accepted); err != nil {
			return nil, fmt.Errorf("workout receipt %s: %w", workoutID, err)
		}
		input := struct {
			WorkoutID  string          `json:"workout_id"`
			Accepted   *bool           `json:"accepted,omitempty"`
			TaskID     string          `json:"task_id,omitempty"`
			TaskExists bool            `json:"task_exists,omitempty"`
			AcceptedAt *string         `json:"accepted_at,omitempty"`
			Report     json.RawMessage `json:"report,omitempty"`
		}{WorkoutID: workoutID, Accepted: accepted, TaskID: object.TaskID, TaskExists: object.TaskExists,
			AcceptedAt: object.AcceptedAt, Report: object.Report}
		raw, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		workouts = append(workouts, raw)
	}
	// Deterministic order is part of the source input for the converter.
	sort.Slice(workouts, func(i, j int) bool {
		var left, right struct {
			WorkoutID string `json:"workout_id"`
		}
		_ = json.Unmarshal(workouts[i], &left)
		_ = json.Unmarshal(workouts[j], &right)
		return left.WorkoutID < right.WorkoutID
	})
	workoutsRaw, _ := json.Marshal(workouts)
	domainRows["devices"]["workouts"] = workoutsRaw
	if installationID != "" {
		domainRows["devices"]["installation_id"], _ = json.Marshal(installationID)
	}
	hostPointers := map[string]json.RawMessage{}
	for key, field := range map[string]string{
		"health.training_chat": "training_chat",
		"health.main_chat":     "main_chat",
	} {
		if value, ok := settings[key]; ok {
			hostPointers[field] = value
		}
	}
	if len(hostPointers) > 0 {
		raw, _ := json.Marshal(hostPointers)
		domainRows["devices"]["host_pointers"] = raw
	}
	out := make(map[string]json.RawMessage, 4)
	for domain, fields := range domainRows {
		for _, spec := range healthSourceTables {
			if spec.Domain != domain {
				continue
			}
			if _, ok := fields[spec.Field]; !ok {
				fields[spec.Field] = json.RawMessage("[]")
			}
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		out[domain] = raw
	}
	return out, nil
}

func (d *DB) readHealthLegacySource(ctx context.Context, expected *[32]byte, installationID string,
	collect bool, expectedEpoch int64, allowLegacy bool) (*HealthLegacySource, error) {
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
	rowsByField := map[string][]json.RawMessage{}
	for _, spec := range healthSourceTables {
		var collector map[string][]json.RawMessage
		if collect {
			collector = rowsByField
		}
		fact, err := scanHealthSourceTable(ctx, tx, spec, collector)
		if err != nil {
			return nil, err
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
	settingsFact, hostPointers, err := readHealthSourceSettings(ctx, tx, collect, settings)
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
	if collect {
		out.Domains, err = buildHealthLegacyDomains(installationID, rowsByField, settings)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SnapshotHealthLegacySource scans the frozen source with stable keyset pagination and returns only counts/digests.
func (d *DB) SnapshotHealthLegacySource(ctx context.Context, expectedEpoch int64) (*HealthLegacySource, error) {
	return d.readHealthLegacySource(ctx, nil, "", false, expectedEpoch, false)
}

// PreflightHealthLegacyManifest computes the same deterministic source manifest while LEGACY. The owner confirmation
// binds it; after the drain, the frozen manifest must be identical or confirmation is invalidated.
func (d *DB) PreflightHealthLegacyManifest(ctx context.Context, expectedEpoch int64) (*HealthLegacySource, error) {
	return d.readHealthLegacySource(ctx, nil, "", false, expectedEpoch, true)
}

// ReadHealthLegacyDomains re-reads the frozen source, verifies its manifest against the committed snapshot and builds
// the four converter inputs. It never uses large OFFSET scans.
func (d *DB) ReadHealthLegacyDomains(ctx context.Context, expectedEpoch int64, expectedDigest [32]byte,
	installationID string) (*HealthLegacySource, error) {
	return d.readHealthLegacySource(ctx, &expectedDigest, installationID, true, expectedEpoch, false)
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
