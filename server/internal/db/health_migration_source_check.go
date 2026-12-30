package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The converter's own output cannot show a row it always leaves out. These checks never see that output: PostgreSQL
// compares the frozen tables with the imported records, both ways and counting duplicates.

// healthImported is one collection's JSON records as v, with their key as k. Name indexes and report parts hold other
// bytes and are left out before anything is parsed.
func healthImported(collection string) string {
	return `(SELECT k, seq, v FROM (SELECT record_key k, seq, CASE WHEN get_byte(value_bytes,0)=123
		AND record_key NOT LIKE 'reportpart%' THEN convert_from(value_bytes,'UTF8')::json END v
		FROM extension_records WHERE space_id=$1 AND collection='` + collection + `') r WHERE v IS NOT NULL) r`
}

// healthSampleField is a sample's field, kept in the sample itself or in parts beside it.
func healthSampleField(field string) string {
	return `CASE WHEN v->'` + field + `_part' IS NULL THEN v->'` + field + `' ELSE (SELECT convert_from(string_agg(p.value_bytes,''::bytea
		ORDER BY p.record_key),'UTF8')::json FROM extension_records p WHERE p.space_id=$1 AND p.collection='archive_parts'
		AND p.record_key = ANY(ARRAY(SELECT json_array_elements_text(v->'` + field + `_part'->'keys')))) END`
}

type healthSourceCheck struct{ name, source, target string }

var healthSourceChecks = []healthSourceCheck{
	{"health_intake", `SELECT id::text, seq, kind, (amount*10)::bigint, note, deleted_at IS NOT NULL FROM health_intake`,
		`SELECT v->>'id', seq, v->>'kind', (v->>'amount_tenths')::bigint, coalesce(v->>'note',''), v->>'deleted_at' IS NOT NULL
			FROM ` + healthImported("entries")},
	{"health_strength_exercises", `SELECT id::text, name, deleted_at IS NOT NULL FROM health_strength_exercises`,
		`SELECT v->>'id', v->>'name', v->>'deleted_at' IS NOT NULL FROM ` + healthImported("strength_exercises")},
	{"health_strength_sets", `SELECT id::text, seq, exercise_id::text, (weight*100)::bigint, reps, warmup,
			coalesce(workout_id::text,''), deleted_at IS NOT NULL FROM health_strength_sets`,
		`SELECT v->>'id', seq, v->>'exercise_id', (v->>'weight_hundredths')::bigint, (v->>'reps')::int, (v->>'warmup')::bool,
			coalesce(v->>'workout_id',''), v->>'deleted_at' IS NOT NULL FROM ` + healthImported("strength_sets")},
	{"health_strength_workouts", `SELECT id::text, md5(nullif(report,'{}'::jsonb)::text) FROM health_strength_workouts`,
		`SELECT v->>'id', md5(coalesce((v->'legacy_report')::jsonb, (SELECT convert_from(string_agg(p.value_bytes,''::bytea
				ORDER BY p.record_key),'UTF8')::jsonb FROM extension_records p WHERE p.space_id=$1 AND p.collection='strength_workouts'
				AND p.record_key = ANY(ARRAY(SELECT json_array_elements_text(v->'legacy_report_part'->'keys')))))::text)
			FROM ` + healthImported("strength_workouts")},
	{"health_strength_drafts", `SELECT id::text, status, revision, card_id, md5(body::text) FROM health_strength_drafts`,
		`SELECT v->>'id', v->>'status', (v->>'revision')::bigint, v->'card'->>'id', md5((v->'legacy'->'body')::jsonb::text)
			FROM ` + healthImported("strength_drafts")},
	{"health_strength_drafts.settled", `SELECT id::text, revision, card_id, card_version, coalesce(nullif(body->'settled'->>'action',''),
			CASE status WHEN 'saved' THEN 'save' ELSE 'discard' END) FROM health_strength_drafts WHERE status<>'open'`,
		`SELECT v->>'draft_id', (v->>'draft_revision')::bigint, v->>'card_id', (v->>'card_version')::bigint, v->>'action'
			FROM ` + healthImported("strength_receipts")},
	{"health_tells", `SELECT id, client_id, status, CASE WHEN status='delivered' THEN '' ELSE text END FROM health_tells`,
		`SELECT v->>'id', v->>'client_id', v->>'state', v->>'text' FROM ` + healthImported("devices_tells") + ` WHERE k<>'__tell_order__'`},
	{"health_tells.client_id", `SELECT id FROM health_tells`, `SELECT v->>'tell_id' FROM ` + healthImported("devices_clients")},
	{"health_archive_streams", `SELECT id, device_model, time_zone FROM health_archive_streams`,
		`SELECT v->>'stream_id', v->'stream'->>'device_model', v->'stream'->>'time_zone'
			FROM ` + healthImported("archive_progress") + ` WHERE v->>'kind'='stream'`},
	{"health_archive_progress", `SELECT stream_id, type, generation, samples, phase, reconcile FROM health_archive_progress`,
		`SELECT v->>'stream_id', v->'progress'->>'type', (v->'progress'->>'generation')::int, (v->'progress'->>'samples')::bigint,
			v->'progress'->>'phase', v->'progress'->>'reconcile' FROM ` + healthImported("archive_progress") + ` WHERE v->>'kind'='progress'`},
	{"health_archive_sources", `SELECT encode(digest,'base64'), bundle_id, name, version FROM health_archive_sources`,
		`SELECT v->>'legacy_digest', v->>'bundle_id', v->>'name', v->>'version' FROM ` + healthImported("archive_refs") + ` WHERE k LIKE 'src%'`},
	{"health_archive_devices", `SELECT encode(digest,'base64') FROM health_archive_devices`,
		`SELECT v->>'legacy_digest' FROM ` + healthImported("archive_refs") + ` WHERE k LIKE 'dev%'`},
	{"health_archive_samples", `SELECT uuid, seq, revision, type, value, unit, deleted_at IS NOT NULL, delete_reason,
			start_at, end_at, received_at, deleted_at, md5(metadata::jsonb::text), md5(extra::jsonb::text),
			coalesce(json_array_length(associations),0) FROM health_archive_samples`,
		`SELECT v->>'uuid', seq, (v->>'revision')::int, v->>'type', (v->>'value')::float8, coalesce(v->>'unit',''),
			v->>'op'='delete', coalesce(v->>'reason',''), (v->'legacy_times'->>'start')::timestamptz, (v->'legacy_times'->>'end')::timestamptz,
			(v->'legacy_times'->>'received_at')::timestamptz, (v->'legacy_times'->>'deleted_at')::timestamptz,
			md5((` + healthSampleField("metadata") + `)::jsonb::text), md5((` + healthSampleField("extra") + `)::jsonb::text),
			coalesce(json_array_length(` + healthSampleField("associations") + `),0) FROM ` + healthImported("archive_samples")},
	{"health_archive_samples.stream_id", `SELECT 'obs_'||uuid, stream_id, generation FROM health_archive_samples`,
		`SELECT k, v->>'stream', (v->>'generation')::int FROM ` + healthImported("archive_observations")},
	{"health_archive_batches", `SELECT 'batch_'||batch_id, stream_id, type, md5(result::text) FROM health_archive_batches`,
		`SELECT k, v->>'stream', v->>'type', md5((v->'legacy_result')::jsonb::text) FROM ` + healthImported("archive_batches")},
	{"settings", `SELECT m.k FROM settings s JOIN (VALUES ('health.intake','state/settings'), ('health.items','state/items'),
			('health.intake.water_reminder','state/reminder'), ('health.intake.water_import','state/import_receipt'),
			('health.archive','archive_settings/settings')) m(key,k) USING (key) WHERE s.value<>'null'::jsonb`,
		`SELECT collection||'/'||record_key FROM extension_records WHERE space_id=$1 AND (collection='archive_settings'
			OR collection='state' AND record_key<>'legacy_defaults')`},
	{"workouts", `SELECT lower(substr(key,length('health.workout.receipt.')+1)) FROM settings
			WHERE key LIKE 'health.workout.receipt.%' AND (value='true'::jsonb OR value @> '{"accepted":true}' OR value @> '{"task_exists":true}')
		UNION SELECT w FROM (SELECT CASE WHEN btrim(coalesce(t->>'workout_id',''),E' \t\r\n')<>'' THEN lower(btrim(t->>'workout_id',E' \t\r\n'))
				WHEN lower(btrim(t->>'id',E' \t\r\n')) LIKE 'workout-_%' THEN substr(lower(btrim(t->>'id',E' \t\r\n')),9) END w
			FROM settings, jsonb_array_elements(CASE WHEN jsonb_typeof(value)='array' THEN value ELSE '[]' END) t
			WHERE key='assistant.tasks') x WHERE w IS NOT NULL`,
		`SELECT lower(v->>'workout_id') FROM ` + healthImported("devices_workouts")},
}

// checkHealthImportedSource proves that every frozen source row is in the target once and that nothing else is.
func checkHealthImportedSource(ctx context.Context, tx pgx.Tx, spaceID string, reports map[string][32]byte) (HealthMigrationDomainReport, error) {
	report := HealthMigrationDomainReport{Domain: "source_rows"}
	digest := sha256.New()
	for _, check := range healthSourceChecks {
		var rows, missing, extra int64
		err := tx.QueryRow(ctx, `WITH s AS MATERIALIZED (`+check.source+`), t AS MATERIALIZED (`+check.target+`)
			SELECT (SELECT count(*) FROM s), (SELECT count(*) FROM (SELECT * FROM s EXCEPT ALL SELECT * FROM t) m),
				(SELECT count(*) FROM (SELECT * FROM t EXCEPT ALL SELECT * FROM s) e)`, spaceID).Scan(&rows, &missing, &extra)
		var invalid *pgconn.PgError
		if errors.As(err, &invalid) && strings.HasPrefix(invalid.Code, "22") {
			// A value that cannot be read at all, such as a report without one of its parts, is a mismatch too.
			return report, fmt.Errorf("%w: %s has unreadable values in the import (%s)", ErrHealthMigrationVerification, check.name, invalid.Code)
		}
		if err != nil {
			return report, fmt.Errorf("compare %s with the import: %w", check.name, err)
		}
		if missing != 0 || extra != 0 {
			return report, fmt.Errorf("%w: %s has %d rows, %d of them are missing or different in the import and %d imported rows have no source",
				ErrHealthMigrationVerification, check.name, rows, missing, extra)
		}
		report.Source.Rows += rows
		fmt.Fprintf(digest, "%s=%d\n", check.name, rows)
	}
	if err := checkHealthImportedReports(ctx, tx, spaceID, reports); err != nil {
		return report, err
	}
	report.Source.Digest = hex.EncodeToString(digest.Sum(nil))
	report.Target, report.Match = report.Source, true
	return report, nil
}

// readHealthReportPart appends one part to report. Only a part that is not there is a difference in the data.
func readHealthReportPart(ctx context.Context, tx pgx.Tx, spaceID, key string, report *[]byte) error {
	var part []byte
	err := tx.QueryRow(ctx, `SELECT value_bytes FROM extension_records WHERE space_id=$1
		AND collection='devices_workout_parts' AND record_key=$2`, spaceID, key).Scan(&part)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: a part of a workout report is missing", ErrHealthMigrationVerification)
	}
	*report = append(*report, part...)
	return err
}

// checkHealthImportedReports puts every imported workout report together again and compares it with the frozen one.
func checkHealthImportedReports(ctx context.Context, tx pgx.Tx, spaceID string, reports map[string][32]byte) error {
	type stored struct {
		workout string
		inline  []byte
		keys    []string
	}
	rows, err := tx.Query(ctx, `SELECT lower(v->>'workout_id'), (v->'legacy_report')::text,
		ARRAY(SELECT json_array_elements_text(v->'compat_raw_parts'->'part_keys')) FROM `+healthImported("devices_workouts"), spaceID)
	if err != nil {
		return err
	}
	workouts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (out stored, err error) {
		err = row.Scan(&out.workout, &out.inline, &out.keys)
		return out, err
	})
	if err != nil {
		return err
	}
	found := 0
	for _, workout := range workouts {
		raw := workout.inline
		for _, key := range workout.keys {
			if err := readHealthReportPart(ctx, tx, spaceID, key, &raw); err != nil {
				return err
			}
		}
		want, expected := reports[workout.workout]
		if !expected && len(raw) == 0 {
			continue
		}
		if !json.Valid(raw) {
			return fmt.Errorf("%w: a workout report is missing or broken in the import", ErrHealthMigrationVerification)
		}
		normalized, err := healthNormalizeValue(raw)
		if err != nil {
			return err
		}
		if !expected || sha256.Sum256(normalized) != want {
			return fmt.Errorf("%w: a workout report differs from its source", ErrHealthMigrationVerification)
		}
		found++
	}
	if found != len(reports) {
		return fmt.Errorf("%w: %d of %d workout reports are in the import", ErrHealthMigrationVerification, found, len(reports))
	}
	return nil
}
