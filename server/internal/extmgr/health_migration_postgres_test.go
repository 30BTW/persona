package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
)

const (
	e2ePluginID   = "health-m4-e2e-plugin"
	e2eSpaceID    = "health-m4-e2e-space-0001"
	e2eStorageKey = "health-m4-e2e-storage"
	e2eInstallID  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

type e2eInspector struct {
	target db.HealthMigrationTarget
}

func (i e2eInspector) InspectHealthMigrationTarget(context.Context) (healthhost.MigrationInstallation, error) {
	return healthhost.MigrationInstallation{
		Target: i.target, Official: true, Signed: true, GrantsComplete: true, ContributionsComplete: true,
		ConverterSupported: true,
	}, nil
}

type e2eDrain struct {
	mu                        sync.Mutex
	drained, resumed, started int
}

func (d *e2eDrain) DrainLegacyHealth(context.Context) error {
	d.mu.Lock()
	d.drained++
	d.mu.Unlock()
	return nil
}
func (d *e2eDrain) ResumeLegacyHealth(context.Context) error {
	d.mu.Lock()
	d.resumed++
	d.mu.Unlock()
	return nil
}
func (d *e2eDrain) StartClaimedHealth(context.Context) error {
	d.mu.Lock()
	d.started++
	d.mu.Unlock()
	return nil
}

type e2eFixture struct {
	t        *testing.T
	ctx      context.Context
	database *db.DB
	target   db.HealthMigrationTarget
	grants   *extension.StoragePermission
	drain    *e2eDrain
	binary   string
	dir      string
}

func newE2EFixture(t *testing.T) *e2eFixture {
	t.Helper()
	return newE2EFixtureWithRows(t, true)
}

func newE2EEmptyFixture(t *testing.T) *e2eFixture {
	t.Helper()
	return newE2EFixtureWithRows(t, false)
}

func newE2EFixtureWithRows(t *testing.T, insertRows bool) *e2eFixture {
	database := storagePostgres(t)
	ctx := t.Context()
	resetHealthMigrationE2E(t, database)

	at := time.Now().UTC().Truncate(time.Microsecond)
	grants := &extension.StoragePermission{Records: append([]string(nil), healthMigrationAllCollections...)}
	granted, _ := json.Marshal(map[string]any{"storage": grants})
	// Use the exported transaction boundary; pgx.Tx is inferred by the callback.
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO plugins(id,source,version,manifest,granted,enabled,public_id,
			package_digest,installed_at,updated_at,remote)
			VALUES($1,'installed','0.1.0','{}'::jsonb,$2::jsonb,true,'health','sha256:e2e-package',$3,$3,NULL)`,
			e2ePluginID, granted, at)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,runtime,state)
			VALUES($1,$2,$3,$4,'','{}'::jsonb)`, e2eSpaceID, e2ePluginID, e2eStorageKey, at)
		return err
	}); err != nil {
		t.Fatalf("install e2e target: %v", err)
	}
	target, err := database.ReadMigrationTarget(ctx, e2ePluginID, e2eStorageKey, healthhost.ProviderID, e2eInstallID, at)
	if err != nil {
		t.Fatal(err)
	}
	target.PackageVersion = "0.1.0"
	lease, err := database.TakeoverManagerWriterLease(ctx, "health-m4-e2e", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	database.SetWriterLease(lease)
	t.Cleanup(func() { database.SetWriterLease(nil) })
	if err := database.EnableHealthAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	if insertRows {
		insertE2ELegacyRows(t, database)
	}
	f := &e2eFixture{t: t, ctx: ctx, database: database, target: target, grants: grants,
		drain: &e2eDrain{}}
	t.Cleanup(resetHealthMigrationE2EBestEffort(database))
	return f
}

var healthMigrationAllCollections = []string{
	"entries", "operations", "state", "archive_samples", "archive_observations", "archive_progress",
	"archive_batches", "archive_settings", "archive_refs", "archive_parts", "archive_sweeps",
	"strength_exercises", "strength_sets", "strength_workouts", "strength_plans", "strength_drafts",
	"strength_receipts", "devices_tells", "devices_clients", "devices_workouts",
}

func resetHealthMigrationE2E(t *testing.T, database *db.DB) {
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
				args = []any{e2ePluginID}
			} else if strings.Contains(statement, "$1") {
				args = []any{e2eSpaceID}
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
}

func resetHealthMigrationE2EBestEffort(database *db.DB) func() {
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = database.Transaction(ctx, func(tx pgx.Tx) error {
			_, _ = tx.Exec(ctx, `DELETE FROM health_migration_batches`)
			_, _ = tx.Exec(ctx, `DELETE FROM health_migration_runs`)
			_, _ = tx.Exec(ctx, `DELETE FROM extension_record_heads WHERE space_id=$1`, e2eSpaceID)
			_, _ = tx.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE id=$1`, e2eSpaceID)
			_, _ = tx.Exec(ctx, `DELETE FROM plugins WHERE id=$1`, e2ePluginID)
			return nil
		})
	}
}

func buildE2EHealthBinary(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "health")
	buildCtx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(buildCtx, "go", "build", "-o", binary, ".")
	cmd.Dir = "../../../extensions/health"
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build official health converter: %v\n%s", err, out)
	}
	return binary, dir
}

func insertE2ELegacyRows(t *testing.T, database *db.DB) {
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

func (f *e2eFixture) service(converter healthhost.MigrationConverter, limit int) *healthhost.MigrationService {
	opts := []healthhost.MigrationOption{
		healthhost.WithMigrationTriggerEnabled(),
		healthhost.WithMigrationDrainTimeout(20 * time.Second),
		healthhost.WithMigrationBatchMaxOps(4),
	}
	if limit > 0 {
		opts = append(opts, healthhost.WithMigrationBatchLimit(limit))
	}
	service, err := healthhost.NewMigrationService("health-m4-e2e-manager", f.database,
		e2eInspector{target: f.target}, converter, f.drain, opts...)
	if err != nil {
		f.t.Fatal(err)
	}
	return service
}

func (f *e2eFixture) startConverter() *OfflineMigrationProcess {
	f.t.Helper()
	if f.binary == "" {
		f.binary, f.dir = buildE2EHealthBinary(f.t)
	}
	manager := &Manager{}
	process, err := manager.StartOfflineMigrationConverter(f.ctx, f.target, f.binary, f.dir)
	if err != nil {
		f.t.Fatalf("start real converter: %v", err)
	}
	f.t.Cleanup(func() { _ = process.Close() })
	return process
}

func (f *e2eFixture) preflight(service *healthhost.MigrationService) healthhost.MigrationPreflightReport {
	f.t.Helper()
	report, err := service.Preflight(f.ctx, healthhost.MigrationPreflightInput{
		Epoch: 1, Backup: healthhost.MigrationBackupEvidence{ID: "backup-e2e", Digest: "sha256:backup",
			Verified: true, Protected: true}, AvailableBytes: 1 << 40,
	})
	if err != nil || !report.OK {
		f.t.Fatalf("preflight: ok=%v failed=%v err=%v", report.OK, report.FailedChecks, err)
	}
	if len(report.Checks) != 11 {
		f.t.Fatalf("preflight checks = %d, want 11", len(report.Checks))
	}
	return report
}

func e2eConfirmation(report healthhost.MigrationPreflightReport) healthhost.MigrationConfirmation {
	return healthhost.MigrationConfirmation{
		Token: "0123456789abcdef0123456789abcdef", OwnerAssurance: "owner-confirmed-e2e",
		ManagerID: report.ManagerID, Epoch: report.Epoch, SpaceID: report.Target.SpaceID,
		InstallationGeneration: report.Target.InstallationGeneration, PackageDigest: report.Target.PackageDigest,
		GrantsDigest: report.GrantsDigest, FormatVersion: healthhost.MigrationFormatVersion,
		PreflightDigest: report.Digest,
	}
}

func TestHealthMigrationConcurrentDistinctBeginPreservesWinner(t *testing.T) {
	f := newE2EFixture(t)
	service := f.service(&e2eEmptyConverter{}, 0)
	report := f.preflight(service)
	confirmation := e2eConfirmation(report)
	type beginResult struct {
		id  string
		run *db.HealthMigrationRun
		err error
	}
	start := make(chan struct{})
	results := make(chan beginResult, 2)
	for range 2 {
		migrationID, err := healthhost.NewMigrationID()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			run, err := service.FreezeAndBegin(f.ctx, report, confirmation, migrationID)
			results <- beginResult{id: migrationID, run: run, err: err}
		}()
	}
	close(start)

	var winnerID, loserID string
	successes := 0
	for range 2 {
		result := <-results
		if result.err == nil {
			successes++
			winnerID = result.id
			if result.run == nil || result.run.MigrationID != winnerID {
				t.Fatalf("winner run = %+v", result.run)
			}
			continue
		}
		loserID = result.id
		if !errors.Is(result.err, db.ErrHealthAuthorityConflict) {
			t.Fatalf("loser begin error = %v, want authority conflict", result.err)
		}
	}
	if successes != 1 || winnerID == "" || loserID == "" {
		t.Fatalf("successful begins=%d winner=%q loser=%q", successes, winnerID, loserID)
	}
	authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if authority.State != db.HealthAuthorityFrozen || authority.Epoch != 2 ||
		authority.Migration.MigrationID != winnerID || authority.Target.SpaceID != e2eSpaceID {
		t.Fatalf("winner authority changed after loser: %+v", authority)
	}
	run, err := f.database.HealthMigrationRun(f.ctx, winnerID)
	if err != nil || run.Phase != db.HealthMigrationImporting || run.SnapshotDigest == [32]byte{} {
		t.Fatalf("winner run after loser = %+v, %v", run, err)
	}
	if _, err := f.database.HealthMigrationRun(f.ctx, loserID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("loser run exists or unexpected error: %v", err)
	}
	if f.drain.resumed != 0 {
		t.Fatalf("loser resumed legacy %d times, want 0", f.drain.resumed)
	}
	if _, err := f.database.AbortHealthMigrationBegin(f.ctx, authority.Epoch, loserID, true); !errors.Is(err, db.ErrHealthMigrationConflict) {
		t.Fatalf("forced loser abort error = %v, want conflict", err)
	}
	unchanged, err := f.database.HealthAuthoritySnapshot(f.ctx)
	if err != nil || unchanged.State != db.HealthAuthorityFrozen || unchanged.Epoch != authority.Epoch ||
		unchanged.Migration.MigrationID != winnerID {
		t.Fatalf("forced loser abort changed authority: %+v, %v", unchanged, err)
	}
	if _, err := f.database.AbortHealthMigration(f.ctx, winnerID, authority.Epoch); err != nil {
		t.Fatalf("cleanup winner abort: %v", err)
	}
}

func TestHealthMigrationRealPluginTaskOnlyWorkout(t *testing.T) {
	f := newE2EFixture(t)
	const workoutID = "bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb"
	report := `{"id":"` + workoutID + `","activity":"Running","duration":321}`
	tasks, _ := json.Marshal([]map[string]any{{
		"id": "workout-" + workoutID, "workout_id": workoutID, "space": "health",
		"created_at": "2026-12-23T12:00:00Z",
		"prompt":     "Workout measurements:\n" + report,
	}})
	runs, _ := json.Marshal([]map[string]any{{
		"id": "run-task-only", "ref_id": "workout-" + workoutID,
		"at": "2026-12-23T12:01:00Z", "summary": "run evidence only",
	}})
	if err := f.database.Transaction(f.ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.ctx, `INSERT INTO settings(key,value) VALUES('assistant.tasks',$1::jsonb)`, tasks); err != nil {
			return err
		}
		_, err := tx.Exec(f.ctx, `INSERT INTO settings(key,value) VALUES('assistant.runs',$1::jsonb)`, runs)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	service := f.service(&rebuildingE2EConverter{f: f}, 0)
	preflight := f.preflight(service)
	migrationID, _ := healthhost.NewMigrationID()
	if _, err := service.FreezeAndBegin(f.ctx, preflight, e2eConfirmation(preflight), migrationID); err != nil {
		t.Fatalf("freeze/begin: %v", err)
	}
	if err := service.Import(f.ctx, migrationID); err != nil {
		t.Fatalf("import: %v", err)
	}
	verified, err := service.Verify(f.ctx, migrationID)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	for _, domain := range verified.Domains {
		if !domain.Match {
			t.Fatalf("domain %s did not match: %+v", domain.Domain, domain)
		}
	}
	var raw []byte
	if err := f.database.Transaction(f.ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(f.ctx, `SELECT value_bytes FROM extension_records
			WHERE space_id=$1 AND collection='devices_workouts' AND record_key=$2`,
			e2eSpaceID, "workout:"+workoutID).Scan(&raw)
	}); err != nil {
		t.Fatalf("read task-only workout record: %v", err)
	}
	var record struct {
		TaskID         string          `json:"task_id"`
		AcceptedAt     time.Time       `json:"accepted_at"`
		TaskEvidence   bool            `json:"task_evidence"`
		LegacyAccepted bool            `json:"legacy_accepted"`
		LegacyReport   json.RawMessage `json:"legacy_report"`
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.TaskID != "workout-"+workoutID || !record.TaskEvidence || record.LegacyAccepted ||
		!record.AcceptedAt.Equal(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("task-only record evidence = %+v", record)
	}
	var reportValue map[string]any
	if err := json.Unmarshal(record.LegacyReport, &reportValue); err != nil || reportValue["activity"] != "Running" {
		t.Fatalf("task-only record report = %s, %v", record.LegacyReport, err)
	}
}

func TestHealthMigrationRealPluginAbortAndMismatch(t *testing.T) {
	f := newE2EFixture(t)
	service := f.service(&rebuildingE2EConverter{f: f}, 0)
	report := f.preflight(service)
	migrationID, _ := healthhost.NewMigrationID()
	if _, err := service.FreezeAndBegin(f.ctx, report, e2eConfirmation(report), migrationID); err != nil {
		t.Fatalf("freeze/begin: %v", err)
	}
	if err := service.Import(f.ctx, migrationID); err != nil {
		t.Fatalf("import: %v", err)
	}

	var original []byte
	if err := f.database.Transaction(f.ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(f.ctx, `SELECT value_bytes FROM extension_records
			WHERE space_id=$1 AND collection='state' AND record_key='items'`, e2eSpaceID).Scan(&original)
	}); err != nil {
		t.Fatalf("read original items record: %v", err)
	}
	if err := f.database.Transaction(f.ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(f.ctx, `UPDATE extension_records SET value_bytes=convert_to('{"items":["tampered"]}','UTF8')
			WHERE space_id=$1 AND collection='state' AND record_key='items'`, e2eSpaceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Verify(f.ctx, migrationID); !errors.Is(err, db.ErrHealthMigrationVerification) {
		t.Fatalf("mismatch verify error = %v", err)
	}
	manifest, err := service.Recovery(f.ctx, migrationID)
	if err != nil || manifest.FailureStage == "" {
		t.Fatalf("recovery manifest = %+v, %v", manifest, err)
	}
	if _, err := service.Abort(f.ctx, migrationID); !errors.Is(err, db.ErrHealthMigrationVerification) {
		t.Fatalf("abort with tampered target should refuse, got %v", err)
	}
	if err := f.database.Transaction(f.ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(f.ctx, `UPDATE extension_records SET value_bytes=$2
			WHERE space_id=$1 AND collection='state' AND record_key='items'`, e2eSpaceID, original)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	aborted, err := service.Abort(f.ctx, migrationID)
	if err != nil || !aborted.Cleaned {
		t.Fatalf("abort after restoring exact target: %+v, %v", aborted, err)
	}
	authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != db.HealthAuthorityLegacy {
		t.Fatalf("authority after abort = %+v, %v", authority, err)
	}
	if f.drain.resumed != 1 {
		t.Fatalf("legacy resume calls = %d", f.drain.resumed)
	}
}

func TestHealthMigrationRealPluginCrashResumeVerifyClaimAndSeq(t *testing.T) {
	f := newE2EFixture(t)
	converter1 := &rebuildingE2EConverter{f: f}
	service1 := f.service(converter1, 1)
	report := f.preflight(service1)
	migrationID, _ := healthhost.NewMigrationID()
	if _, err := service1.FreezeAndBegin(f.ctx, report, e2eConfirmation(report), migrationID); err != nil {
		t.Fatalf("freeze/begin: %v", err)
	}
	intruder := extension.StorageScope{Plugin: e2ePluginID, PublicID: "health", Run: "must-not-start",
		InstalledAt: f.target.InstalledAt, UpdatedAt: f.target.UpdatedAt, Granted: f.grants, Start: true}
	if _, err := f.database.ExtensionStorage(f.ctx, intruder, json.RawMessage(`{}`),
		func(data json.RawMessage, previous string) (json.RawMessage, any, bool, error) {
			return data, nil, false, nil
		}); !errors.Is(err, db.ErrHealthMigrationWriteClosed) {
		t.Fatalf("ordinary target write during FROZEN = %v, want migration fence", err)
	}
	if err := service1.Import(f.ctx, migrationID); !errors.Is(err, healthhost.ErrMigrationPaused) {
		t.Fatalf("first bounded import = %v, want paused", err)
	}
	_ = converter1.Close()
	service2 := f.service(&rebuildingE2EConverter{f: f}, 0)
	if err := service2.Import(f.ctx, migrationID); err != nil {
		t.Fatalf("resume import with new process: %v", err)
	}
	readback, err := service2.Verify(f.ctx, migrationID)
	if err != nil {
		t.Fatalf("independent verify: %v", err)
	}
	seen := map[string]bool{}
	for _, domain := range readback.Domains {
		if !domain.Match {
			t.Fatalf("domain mismatch: %+v", domain)
		}
		seen[domain.Domain] = true
	}
	for _, domain := range []string{"intake", "strength_exercises", "strength_sets", "drafts", "archive_samples",
		"archive_content", "tells", "workouts", "settings"} {
		if !seen[domain] {
			t.Fatalf("verification domain %s missing; got %v", domain, seen)
		}
	}
	for _, head := range readback.Heads {
		switch head.Collection {
		case "entries":
			if head.HighSeq != 42 {
				t.Fatalf("entries high seq = %d, want 42", head.HighSeq)
			}
		case "strength_sets":
			if head.HighSeq != 78 {
				t.Fatalf("sets high seq = %d, want 78", head.HighSeq)
			}
		case "archive_samples":
			if head.HighSeq != 101 {
				t.Fatalf("archive high seq = %d, want 101", head.HighSeq)
			}
		}
	}
	verificationDigest := healthhost.MigrationVerificationDigest(readback)
	if _, err := service2.Claim(f.ctx, migrationID, verificationDigest); err != nil {
		t.Fatalf("claim: %v", err)
	}
	authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State == db.HealthAuthorityClaimed && authority.Target.SpaceID != e2eSpaceID {
		t.Fatalf("authority = %+v, %v", authority, err)
	}
	if f.drain.started != 1 {
		t.Fatalf("claimed runtime starts = %d", f.drain.started)
	}

	// Bind a normal run and commit through the ordinary public RecordStore path.
	startScope := extension.StorageScope{Plugin: e2ePluginID, PublicID: "health", Run: "run-claimed",
		InstalledAt: f.target.InstalledAt, UpdatedAt: f.target.UpdatedAt, Granted: f.grants, Start: true}
	if _, err := f.database.ExtensionStorage(f.ctx, startScope, json.RawMessage(`{}`), func(data json.RawMessage, previous string) (json.RawMessage, any, bool, error) {
		return data, nil, false, nil
	}); err != nil {
		t.Fatalf("bind claimed runtime: %v", err)
	}
	scope := startScope
	scope.Start = false
	plan, err := storage.PlanRecordBatch(storage.NewRequestID(time.Now()), []extension.RecordGuard{
		{Collection: "entries", ExpectedHighSeq: 42},
	}, []extension.RecordOperation{{
		Op: extension.RecordOpPut, Collection: "entries", Key: "33333333-3333-5333-8333-333333333333",
		Expected: 0, SortKey: []byte("post-claim"), Data: []byte(`{"amount_tenths":100}`),
	}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < plan.PartCount; i++ {
		request, err := plan.Part(i)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.database.ExtensionRecordsCommitPart(f.ctx, scope, request); err != nil {
			t.Fatalf("ordinary post-claim commit part %d: %v", i, err)
		}
	}
	scan, err := f.database.ExtensionRecordsScan(f.ctx, scope, extension.RecordScanQuery{
		Collection: "entries", Order: extension.RecordScanSeqAsc, Limit: 10,
	})
	if err != nil || scan.HighSeq != 43 {
		t.Fatalf("post-claim high seq = %d, err=%v; want 43", scan.HighSeq, err)
	}
	usage, err := f.database.ExtensionRecordUsage(f.ctx, e2eSpaceID)
	if err != nil || usage.Rows == 0 {
		t.Fatalf("usage = %+v, %v", usage, err)
	}
}

type e2eEmptyConverter struct{}

func (c *e2eEmptyConverter) ConvertHealthLegacy(context.Context, db.HealthMigrationTarget, db.HealthLegacyPage) ([]healthhost.MigrationRecordOp, error) {
	return nil, nil
}

func (c *e2eEmptyConverter) Close() error { return nil }

type postgresHealthClaimStore struct {
	*db.DB
	target db.HealthMigrationTarget
}

func (s *postgresHealthClaimStore) ExtensionStorageSpaceID(
	context.Context, string, time.Time) (string, bool, error) {
	return s.target.SpaceID, true, nil
}

func (s *postgresHealthClaimStore) ReadMigrationTarget(_ context.Context, _, _, _, _ string,
	_ time.Time) (db.HealthMigrationTarget, error) {
	return s.target, nil
}

type rebuildingE2EConverter struct {
	f       *e2eFixture
	mu      sync.Mutex
	process *OfflineMigrationProcess
}

func (c *rebuildingE2EConverter) ConvertHealthLegacy(ctx context.Context, _ db.HealthMigrationTarget, page db.HealthLegacyPage) ([]healthhost.MigrationRecordOp, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.process == nil {
		c.process = c.f.startConverter()
	}
	process := c.process
	result, err := process.ConvertMigrationPage(ctx, page.Domain, page.Rows)
	if err != nil {
		_ = process.Close()
		c.process = nil
	}
	return result, err
}

func (c *rebuildingE2EConverter) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.process == nil {
		return nil
	}
	err := c.process.Close()
	c.process = nil
	return err
}

func newPostgresClaimRouteManager(t *testing.T, f *e2eFixture) (*Manager, string) {
	t.Helper()
	h, _, _, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy, func(record *extension.Record) {
		record.StorageID = f.target.StorageKey
		record.InstalledAt = f.target.InstalledAt
		record.UpdatedAt = f.target.InstalledAt
		record.PackageDigest = f.target.PackageDigest
	})
	h.opts.ManagerID = "health-m4-e2e-manager"
	h.opts.ClaimedModule = healthhost.ClaimedModule(f.database)
	h.opts.Store = f.database
	h.store = &postgresHealthClaimStore{DB: f.database, target: f.target}
	h.healthClaimFreeBytes = func() (int64, error) { return 1 << 40, nil }
	return h, token
}

func TestHealthClaimAPIResumesInterruptedFrozenRun(t *testing.T) {
	f := newE2EFixture(t)
	converter1 := &rebuildingE2EConverter{f: f}
	first := f.service(converter1, 1)
	report := f.preflight(first)
	migrationID, err := healthhost.NewMigrationID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.FreezeAndBegin(f.ctx, report, e2eConfirmation(report), migrationID); err != nil {
		t.Fatalf("freeze/begin: %v", err)
	}
	if err := first.Import(f.ctx, migrationID); !errors.Is(err, healthhost.ErrMigrationPaused) {
		t.Fatalf("interrupted import = %v, want paused", err)
	}
	_ = converter1.Close()

	h, token := newPostgresClaimRouteManager(t, f)
	h.opts.ClaimMigration = f.service(&rebuildingE2EConverter{f: f}, 0)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "/resume")

	code, out := call(t, handler, http.MethodPost, path, token,
		fmt.Sprintf(`{"migration_id":%q}`, migrationID))
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("resume code=%d body=%v", code, out)
	}
	claim, ok := out["claim"].(map[string]any)
	if !ok {
		t.Fatalf("missing claim body: %v", out)
	}
	if claim["state"] != db.HealthAuthorityClaimed || claim["claim_available"] != false {
		t.Fatalf("resume claim state/availability = %v", claim)
	}
	run, ok := claim["run"].(map[string]any)
	if !ok || run["phase"] != db.HealthMigrationClaimed || run["migration_id"] != migrationID {
		t.Fatalf("latest run = %v", claim["run"])
	}
	authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != db.HealthAuthorityClaimed || authority.Epoch != 3 {
		t.Fatalf("authority after API resume = %+v err=%v", authority, err)
	}
	if f.drain.started != 1 {
		t.Fatalf("claimed runtime starts = %d, want 1", f.drain.started)
	}
}

func TestHealthClaimAPIResumesRunWhenSnapshotMissing(t *testing.T) {
	f := newE2EFixture(t)
	if _, _, err := f.database.FreezeHealthMigration(f.ctx, 1, f.target); err != nil {
		t.Fatalf("freeze before begin: %v", err)
	}
	source, err := f.database.SnapshotHealthLegacySource(f.ctx, 2, db.HealthLegacyWaterState{})
	if err != nil {
		t.Fatalf("snapshot frozen source: %v", err)
	}
	migrationID, err := healthhost.NewMigrationID()
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.database.BeginHealthMigration(f.ctx, db.HealthMigrationBegin{
		MigrationID: migrationID, ManagerID: "health-m4-e2e-manager", Epoch: 2, Target: f.target,
		ApprovedCollections: append([]string(nil), healthMigrationAllCollections...),
		ConfirmationDigest:  [32]byte{1}, PreflightDigest: [32]byte{2}, SourceDigest: source.Digest,
		BackupID: "backup-e2e", BackupDigest: "sha256:backup",
	})
	if err != nil {
		t.Fatalf("begin without snapshot: %v", err)
	}
	if run.HasSnapshot() {
		t.Fatal("test setup must leave the run without a snapshot")
	}

	h, token := newPostgresClaimRouteManager(t, f)
	h.opts.ClaimMigration = f.service(&rebuildingE2EConverter{f: f}, 0)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "/resume")

	code, out := call(t, handler, http.MethodPost, path, token,
		fmt.Sprintf(`{"migration_id":%q}`, migrationID))
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("resume missing snapshot code=%d body=%v", code, out)
	}
	repaired, err := f.database.HealthMigrationRun(f.ctx, migrationID)
	if err != nil {
		t.Fatalf("read repaired run: %v", err)
	}
	if !repaired.HasSnapshot() || repaired.SnapshotDigest != source.Digest {
		t.Fatalf("snapshot was not repaired from bound source: %+v", repaired)
	}
	if repaired.Phase != db.HealthMigrationClaimed {
		t.Fatalf("repaired run phase = %s, want CLAIMED", repaired.Phase)
	}
	authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != db.HealthAuthorityClaimed || authority.Epoch != 3 {
		t.Fatalf("authority after repaired resume = %+v err=%v", authority, err)
	}
}

func TestHealthClaimAPIAbortsFrozenAuthorityWithoutRun(t *testing.T) {
	f := newE2EFixture(t)
	if _, _, err := f.database.FreezeHealthMigration(f.ctx, 1, f.target); err != nil {
		t.Fatalf("freeze without begin: %v", err)
	}

	h, token := newPostgresClaimRouteManager(t, f)
	h.opts.ClaimMigration = f.service(&rebuildingE2EConverter{f: f}, 0)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "/abort")

	code, out := call(t, handler, http.MethodPost, path, token, `{}`)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("authority-only abort code=%d body=%v", code, out)
	}
	authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State != db.HealthAuthorityLegacy || authority.Epoch != 3 {
		t.Fatalf("authority after rollback = %+v err=%v", authority, err)
	}
	if f.drain.resumed != 1 {
		t.Fatalf("legacy resume calls = %d, want 1", f.drain.resumed)
	}
}
