package claimtest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

// InsertLegacyRows seeds the synthetic migration input across the legacy tables.
func InsertLegacyRows(t *testing.T, database *db.DB) {
	t.Helper()
	ctx := t.Context()
	err := database.Transaction(ctx, func(tx pgx.Tx) error {
		tables := []string{
			"health_intake", "health_strength_sets", "health_strength_exercises", "health_strength_workouts",
			"health_strength_drafts", "health_tells", "health_archive_samples", "health_archive_batches",
			"health_archive_progress", "health_archive_streams", "health_archive_sources", "health_archive_devices",
		}
		for _, table := range tables {
			if _, err := tx.Exec(ctx, `TRUNCATE `+table+` CASCADE`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key='health.intake' OR key='health.items'
			OR key='health.intake.water_reminder' OR key='health.intake.water_import' OR key='health.archive'
			OR key='health.training_chat' OR key='health.main_chat'
			OR key IN ('assistant.tasks', 'assistant.runs')
			OR left(key,length('health.workout.receipt.'))='health.workout.receipt.'`); err != nil {
			return err
		}
		statements := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO health_intake(id,kind,amount,at,note,seq,created_at,deleted_at) VALUES
				('11111111-1111-5111-8111-111111111111','water',250.0,'2026-12-20T01:03:04Z','tea',42,'2026-12-20T02:03:04Z',NULL),
				('22222222-2222-5222-8222-222222222222','protein',30.7,'2026-12-19T12:00:00Z','',9,'2026-12-19T12:01:00Z','2026-12-20T00:00:00Z')`, nil},
			{`INSERT INTO health_strength_exercises(id,name,aliases,primary_muscles,equipment,weight_rule,catalog_key,created_at,updated_at,deleted_at) VALUES
				('bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb','Bench Press','{bench}','{chest}','barbell','with_bar','catalog.bench','2026-12-01T09:00:00Z','2026-12-01T09:00:00Z',NULL),
				('cccccccc-cccc-5ccc-8ccc-cccccccccccc','Deleted Row','{}','{}','','','','2026-12-01T09:00:00Z','2026-12-02T09:00:00Z','2026-12-02T09:00:00Z')`, nil},
			{`INSERT INTO health_strength_workouts(id,start_at,end_at,report,created_at) VALUES
				('aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa','2026-12-01T09:00:00Z','2026-12-01T10:00:00Z',
				'{"id":"aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa","heart_rate":[{"minute":0,"bpm":121}]}','2026-12-01T09:00:00Z')`, nil},
			{`INSERT INTO health_strength_sets(id,exercise_id,weight,reps,warmup,at,workout_id,draft_id,seq,created_at,deleted_at) VALUES
				('dddddddd-dddd-5ddd-8ddd-dddddddddddd','bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb',42.37,8,false,'2026-12-01T09:00:00Z','aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa',NULL,77,'2026-12-01T09:00:00Z',NULL),
				('eeeeeeee-eeee-5eee-8eee-eeeeeeeeeeee','cccccccc-cccc-5ccc-8ccc-cccccccccccc',10,5,true,'2026-12-01T09:00:00Z',NULL,NULL,78,'2026-12-01T09:00:00Z','2026-12-02T09:00:00Z')`, nil},
			{`INSERT INTO health_strength_drafts(id,kind,status,revision,body,plan_day,conversation,machine_id,card_id,card_version,created_at,updated_at) VALUES
				('11111111-1111-5111-8111-111111111111','plan','open',2,'{"sets":[]}'::jsonb,'2026-12-24','conv','machine','card-1',2,'2026-12-23T01:00:00Z','2026-12-23T01:00:00Z')`, nil},
			{`INSERT INTO health_tells(id,client_id,created_at,source,text,status,attempts,error,new_session_id,machine_id,session_id,updated_at) VALUES
				('tell-e2e','client-e2e','2026-12-22T08:00:00Z','shortcut','pending text','received',2,'','','machine-old','session-old','2026-12-22T08:00:00Z')`, nil},
			{`INSERT INTO health_archive_streams(id,device_model,os_version,app_version,time_zone,created_at,last_batch_at) VALUES
				('phone-1','iPhone','26.2','2.0','Asia/Shanghai','2026-12-20T04:00:00Z','2026-12-20T04:00:00Z')`, nil},
			{`INSERT INTO health_archive_sources(id,digest,bundle_id,name,version) VALUES(7,'\x01'::bytea,'com.example.health','Watch','11')`, nil},
			{`INSERT INTO health_archive_devices(id,digest,name,model,hardware,product_type) VALUES(9,'\x02'::bytea,'Watch','Watch7,1','h','Watch')`, nil},
			{`INSERT INTO health_archive_batches(batch_id,stream_id,type,trigger,result,received_at) VALUES
				('batch-1','phone-1','HKQuantityTypeIdentifierHeartRate','background_delivery',
				'{"batch":"batch-1","inserted":1,"seq_max":101,"reconcile":"none"}','2026-12-20T04:00:00Z')`, nil},
			{`INSERT INTO health_archive_progress(stream_id,type,kind,phase,generation,anchor,samples,reconcile,last_batch_at) VALUES
				('phone-1','HKQuantityTypeIdentifierHeartRate','quantity','incremental',3,'anchor-token',44,'swept','2026-12-20T04:00:00Z')`, nil},
		}
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
				return fmt.Errorf("seed legacy: %w", err)
			}
		}
		largeMetadata, _ := json.Marshal(map[string]any{"HKDeviceManufacturer": "Apple", "large": strings.Repeat("x", 40000)})
		if _, err := tx.Exec(ctx, `INSERT INTO health_archive_samples(uuid,seq,revision,type,kind,start_at,end_at,tz,tz_source,
			value,unit,source_id,device_id,metadata,extra,associations,stream_id,generation,received_at,deleted_at,delete_reason)
			VALUES('aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa',101,9,'HKQuantityTypeIdentifierHeartRate','quantity',
			'2026-12-20T03:00:00Z','2026-12-20T03:00:00Z','Asia/Shanghai','sample',72,'count/min',7,9,
			$1::json,'{"note":"preserved"}'::json,'[]'::json,'phone-1',3,'2026-12-20T04:00:00Z',NULL,'')`, largeMetadata); err != nil {
			return err
		}
		settings := []struct {
			key   string
			value string
		}{
			{"health.intake", `{"water":{"goal_ml":2200,"cup_ml":250,"remind":true,"start":"09:00","end":"21:00","interval_minutes":30,"weekends":true,"stop_when_done":true},"protein":{"goal_g":70}}`},
			{"health.items", `{"items":["water","protein"],"revision":3}`},
			{"health.intake.water_reminder", `{"last":"2026-12-20T01:00:00Z","snooze":"0001-01-01T00:00:00Z","reason":"held"}`},
			{"health.intake.water_import", `{"at":"2026-12-01T00:00:00Z","records":12,"version":"1.4.0"}`},
			{"health.archive", `{"enabled":true,"revision":2}`},
			{"health.workout.receipt.aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa", `true`},
			{"health.training_chat", `{"machine_id":"machine-old","session_id":"session-training"}`},
			{"health.main_chat", `{"machine_id":"machine-old","session_id":"session-main"}`},
		}
		for _, setting := range settings {
			if _, err := tx.Exec(ctx, `INSERT INTO settings(key,value) VALUES($1,$2::jsonb)`, setting.key, setting.value); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// ResetMigration starts a clean migration and releases the synthetic installation on cleanup.
func ResetMigration(t *testing.T, database *db.DB, pluginID, spaceID string) {
	t.Helper()
	ctx := context.Background()
	err := database.Transaction(ctx, func(tx pgx.Tx) error {
		statements := []string{
			`DELETE FROM health_migration_batches`,
			`DELETE FROM health_migration_runs`,
			`DELETE FROM extension_record_batches WHERE space_id=$1`,
			`DELETE FROM extension_record_heads WHERE space_id=$1`,
			`DELETE FROM extension_storage_spaces WHERE id=$1`,
			`DELETE FROM plugins WHERE id=$1`,
			`DELETE FROM schema_migrations WHERE version=-3 AND part='upgrade:manager'`,
			`ALTER TABLE health_authority DISABLE TRIGGER health_authority_row_guard`,
			`DELETE FROM health_authority`,
			`INSERT INTO health_authority(singleton,state,epoch) VALUES(1,'LEGACY',1)`,
			`ALTER TABLE health_authority ENABLE TRIGGER health_authority_row_guard`,
			`TRUNCATE TABLE health_intake, health_strength_sets, health_strength_exercises, health_strength_workouts,
				health_strength_drafts, health_tells, health_archive_samples, health_archive_batches,
				health_archive_progress, health_archive_streams, health_archive_sources, health_archive_devices CASCADE`,
			`DELETE FROM settings WHERE key='health.intake' OR key='health.items'
				OR key='health.intake.water_reminder' OR key='health.intake.water_import' OR key='health.archive'
				OR key='health.training_chat' OR key='health.main_chat'
				OR key IN ('assistant.tasks', 'assistant.runs')
				OR left(key,length('health.workout.receipt.'))='health.workout.receipt.'`,
		}
		for _, statement := range statements {
			var args []any
			if strings.Contains(statement, "FROM plugins") {
				args = []any{pluginID}
			} else if strings.Contains(statement, "$1") {
				args = []any{spaceID}
			}
			if _, err := tx.Exec(ctx, statement, args...); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("reset migration e2e: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = database.Transaction(ctx, func(tx pgx.Tx) error {
			_, _ = tx.Exec(ctx, `DELETE FROM health_migration_batches`)
			_, _ = tx.Exec(ctx, `DELETE FROM health_migration_runs`)
			_, _ = tx.Exec(ctx, `DELETE FROM extension_record_heads WHERE space_id=$1`, spaceID)
			_, _ = tx.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE id=$1`, spaceID)
			_, _ = tx.Exec(ctx, `DELETE FROM plugins WHERE id=$1`, pluginID)
			return nil
		})
	})
}
