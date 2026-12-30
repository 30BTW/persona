package managerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/healthhost"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

const (
	claimTestSpace   = "health-claim-managerhost-0001"
	claimTestInstall = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	claimTestWorkout = "aaaaaaaa-aaaa-5aaa-8aaa-aaaaaaaaaaaa"
)

type claimTestTarget struct {
	installation healthhost.MigrationInstallation
}

func (i claimTestTarget) InspectHealthMigrationTarget(context.Context) (healthhost.MigrationInstallation, error) {
	return i.installation, nil
}

type claimTestDrain struct{}

func (claimTestDrain) DrainLegacyHealth(context.Context) error          { return nil }
func (claimTestDrain) ResumeLegacyHealth(context.Context) error         { return nil }
func (claimTestDrain) StartClaimedHealth(context.Context, string) error { return nil }

// claimTestConverter is the production converter with a fault put behind it.
type claimTestConverter struct {
	healthhost.MigrationConverter
	fault func(db.HealthLegacyPage, []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error)
}

func (c claimTestConverter) ConvertHealthLegacy(ctx context.Context, target db.HealthMigrationTarget, page db.HealthLegacyPage) ([]db.HealthMigrationSeedOp, error) {
	ops, err := c.MigrationConverter.ConvertHealthLegacy(ctx, target, page)
	if err != nil || c.fault == nil {
		return ops, err
	}
	return c.fault(page, ops)
}

type claimTest struct {
	*testing.T
	db        *db.DB
	target    db.HealthMigrationTarget
	converter claimTestConverter
	available int64
	starts    int    // how often the package's program was started
	binary    string // the package's program
}

func newClaimTest(t *testing.T) *claimTest {
	t.Helper()
	address := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if address == "" {
		t.Skip("real package-owned Postgres is required")
	}
	database, err := db.Open(t.Context(), address, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "health")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".")
	build.Dir, build.Env = "../../../../extensions/health", append(os.Environ(), "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the Health extension: %v\n%s", err, out)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	f := &claimTest{T: t, db: database, available: 1 << 40, binary: binary}
	f.exec(`INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,state)
		VALUES('health-migration-detached-space',NULL,'',NULL,'{}') ON CONFLICT (id) DO NOTHING`)
	f.exec(`INSERT INTO plugins(id,source,version,manifest,granted,enabled,public_id,package_digest,installed_at,updated_at)
		VALUES('health','installed','0.1.0','{}','{"storage":{"records":[]}}',true,'health','sha256:package',$1,$1)`, at)
	f.exec(`INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,runtime,state)
		VALUES($1,'health','health',$2,'','{}')`, claimTestSpace, at)
	if f.target, err = database.ReadMigrationTarget(t.Context(), "health", "health", healthhost.ProviderID, claimTestInstall, at); err != nil {
		t.Fatal(err)
	}
	lease, err := database.TakeoverManagerWriterLease(t.Context(), "health-claim-managerhost", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	database.SetWriterLease(lease)
	t.Cleanup(func() { database.SetWriterLease(nil) })
	if err := database.EnableHealthAuthority(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.converter.MigrationConverter = &healthMigrationConverter{
		start: func(ctx context.Context, target db.HealthMigrationTarget) (healthMigrationProcess, error) {
			f.starts++
			process, err := (&extmgr.Manager{}).StartOfflineMigrationConverter(ctx, target, binary, filepath.Dir(binary))
			if err != nil {
				return nil, err
			}
			return process, nil
		},
	}
	t.Cleanup(func() { _ = f.converter.Close() })
	return f
}

func (f *claimTest) exec(sql string, args ...any) {
	f.Helper()
	if err := f.db.Transaction(f.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(f.Context(), sql, args...)
		return err
	}); err != nil {
		f.Fatalf("%s: %v", sql, err)
	}
}

func (f *claimTest) count(sql string) (n int64) {
	f.Helper()
	if err := f.db.Transaction(f.Context(), func(tx pgx.Tx) error { return tx.QueryRow(f.Context(), sql).Scan(&n) }); err != nil {
		f.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (f *claimTest) installation() healthhost.MigrationInstallation {
	return healthhost.MigrationInstallation{Target: f.target, Official: true, Signed: true, GrantsComplete: true,
		ContributionsComplete: true, ConverterSupported: true}
}

func (f *claimTest) service(options ...healthhost.MigrationOption) *healthhost.MigrationService {
	return f.serviceOf(f.installation(), options...)
}

func (f *claimTest) serviceOf(installation healthhost.MigrationInstallation, options ...healthhost.MigrationOption) *healthhost.MigrationService {
	f.Helper()
	service, err := healthhost.NewMigrationService("health-claim-managerhost", f.db, claimTestTarget{installation}, f.converter,
		claimTestDrain{}, append(options, healthhost.WithMigrationTriggerEnabled())...)
	if err != nil {
		f.Fatal(err)
	}
	return service
}

func (f *claimTest) preflight(service *healthhost.MigrationService) (healthhost.MigrationPreflightReport, error) {
	f.Helper()
	authority, err := f.db.HealthAuthoritySnapshot(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	return service.Preflight(f.Context(), healthhost.MigrationPreflightInput{Epoch: authority.Epoch, AvailableBytes: f.available,
		Backup: healthhost.MigrationBackupEvidence{ID: "backup", Digest: "sha256:backup", Verified: true, Protected: true}})
}

// freeze runs the owner's preflight and confirmation and returns the frozen migration.
func (f *claimTest) freeze(service *healthhost.MigrationService) string {
	f.Helper()
	report, err := f.preflight(service)
	if err != nil {
		f.Fatalf("preflight: %v %v", err, report.FailedChecks)
	}
	id, err := healthhost.NewMigrationID()
	if err != nil {
		f.Fatal(err)
	}
	if _, err := service.FreezeAndBegin(f.Context(), report, claimTestConfirmation(report), id); err != nil {
		f.Fatalf("freeze: %v", err)
	}
	return id
}

func claimTestConfirmation(report healthhost.MigrationPreflightReport) healthhost.MigrationConfirmation {
	return healthhost.MigrationConfirmation{Token: strings.Repeat("0123456789abcdef", 2), OwnerAssurance: "owner-confirmed", ManagerID: report.ManagerID,
		Epoch: report.Epoch, SpaceID: report.Target.SpaceID, InstallationGeneration: report.Target.InstallationGeneration,
		PackageDigest: report.Target.PackageDigest, GrantsDigest: report.GrantsDigest,
		FormatVersion: healthhost.MigrationFormatVersion, PreflightDigest: report.Digest}
}

func (f *claimTest) wantAuthority(state string) {
	f.Helper()
	authority, err := f.db.HealthAuthoritySnapshot(f.Context())
	if err != nil || authority.State != state {
		f.Fatalf("authority = %s, %v; want %s", authority.State, err, state)
	}
}

// report is a workout whose JSON is over the 96 KiB one record holds, as a long hike uploads it.
func claimTestReport(id string, minutes int) string {
	points := make([]map[string]any, minutes)
	for i := range points {
		points[i] = map[string]any{"minute": i, "bpm": 100 + float64(i%97)/7}
	}
	raw, _ := json.Marshal(map[string]any{"id": id, "activity": "Hiking <long>", "heart_rate": points})
	return string(raw)
}

// seed writes at least one row of every legacy table and setting, samples archive rows with noteBytes of metadata each,
// and two workouts of that many minutes.
func (f *claimTest) seed(samples, noteBytes, minutes int) {
	f.Helper()
	strength, running := claimTestReport(claimTestWorkout, minutes), claimTestReport("bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb", minutes)
	f.exec(`INSERT INTO health_intake(id,kind,amount,at,note,deleted_at) VALUES
		('11111111-1111-5111-8111-111111111111','water',250.5,'2026-12-20T01:03:04Z','tea',NULL),
		('22222222-2222-5222-8222-222222222222','protein',30.7,'2026-12-19T12:00:00Z','','2026-12-20T00:00:00Z')`)
	f.exec(`INSERT INTO health_strength_exercises(id,name) VALUES('bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb','Bench Press')`)
	f.exec(`INSERT INTO health_strength_workouts(id,start_at,end_at,report) VALUES
		($1::uuid,'2026-12-01T09:00:00Z','2026-12-01T10:00:00Z',$2::jsonb)`, claimTestWorkout, strength)
	f.exec(`INSERT INTO health_strength_sets(id,exercise_id,weight,reps,at,workout_id,draft_id) VALUES
		('dddddddd-dddd-5ddd-8ddd-dddddddddddd','bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb',42.37,8,'2026-12-01T09:00:00Z',
			$1::uuid,'22222222-1111-5111-8111-111111111111')`, claimTestWorkout)
	f.exec(`INSERT INTO health_strength_drafts(id,kind,status,revision,body,conversation,machine_id,card_id,card_version,created_at,updated_at,settled_at)
		VALUES('22222222-1111-5111-8111-111111111111','sets','saved',2,
			'{"sets":[],"settled":{"action":"save","client_msg_id":"msg-1","version":2,"at":"2026-12-01T10:00:00Z"}}','conv','machine','card-1',2,now(),now(),now()),
			('22222222-3333-5111-8111-111111111111','sets','discarded',1,'{"sets":[]}','conv','machine','card-2',1,now(),now(),now())`)
	f.exec(`INSERT INTO health_tells(id,client_id,created_at,text,status) VALUES('tell-b','client-b','2026-12-22T08:00:00Z','b','received'),
		('tell-a','client-a','2026-12-22T08:00:00Z','','delivered'), ('tell-c','client-c','2026-12-21T08:00:00Z','c','failed')`)
	f.exec(`INSERT INTO health_archive_streams(id,device_model) VALUES('phone-1','iPhone')`)
	f.exec(`INSERT INTO health_archive_sources(id,digest,bundle_id,name,version) VALUES(7,'\x01','com.example.health','Watch','11'),(8,'\x03','com.example.unused','Old','1')`)
	f.exec(`INSERT INTO health_archive_devices(id,digest,name,model,hardware,product_type) VALUES(9,'\x02','Watch','Watch7,1','h','Watch')`)
	f.exec(`INSERT INTO health_archive_batches(batch_id,stream_id,type,result) VALUES('batch-1','phone-1','heart_rate','{"inserted":1,"seq_max":1}')`)
	f.exec(`INSERT INTO health_archive_progress(stream_id,type,kind,phase,samples) VALUES('phone-1','heart_rate','quantity','incremental',44)`)
	f.exec(`INSERT INTO health_archive_samples(uuid,seq,type,kind,start_at,end_at,value,unit,source_id,device_id,metadata,associations,stream_id,deleted_at,delete_reason)
		SELECT gen_random_uuid()::text, nextval('health_archive_seq'), 'heart_rate','quantity','2026-12-20T03:00:00Z','2026-12-20T03:00:00Z',
			60+i/7.0,'count/min',7,CASE WHEN i%2=0 THEN 9 END, json_build_object('note','<&>'||repeat('n',$2::int)),
			CASE WHEN i=1 THEN '[{"uuid":"u","type":"heart_rate"}]'::json END,'phone-1',
			CASE WHEN i%20=0 THEN now() END, CASE WHEN i%20=0 THEN 'healthkit' ELSE '' END FROM generate_series(1,$1::int) i`, samples, noteBytes)
	task, _ := json.Marshal([]map[string]any{{"id": "workout-bbbbbbbb-bbbb-5bbb-8bbb-bbbbbbbbbbbb", "created_at": "2026-12-23T12:00:00Z",
		"prompt": "Workout measurements:\n" + running}})
	for key, value := range map[string]string{"health.items": `{"items":["water"],"revision":3}`, "health.archive": `{"enabled":true,"revision":2}`,
		"health.workout.receipt." + claimTestWorkout: "true", "assistant.tasks": string(task)} {
		f.exec(`INSERT INTO settings(key,value) VALUES($1,$2::jsonb)`, key, value)
	}
}

// More than one 64 MiB frame of samples and reports over the record limit are claimed whole, across a failed page and
// an interrupted import. Nothing owns the data before the last step.
func TestHealthClaimOfLargeSource(t *testing.T) {
	f := newClaimTest(t)
	f.seed(20_000, 3_500, 6_000)
	if size := f.count(`SELECT sum(length(to_jsonb(s)::text)) FROM health_archive_samples s`); size <= 64<<20 {
		t.Fatalf("source is only %d bytes", size)
	}
	id := f.freeze(f.service())

	broken := errors.New("converter died")
	pages := 0
	f.converter.fault = func(_ db.HealthLegacyPage, ops []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error) {
		if pages++; pages == 7 {
			return nil, broken
		}
		return ops, nil
	}
	if err := f.service().Import(t.Context(), id); !errors.Is(err, broken) {
		t.Fatalf("import with a failing page = %v", err)
	}
	f.wantAuthority(db.HealthAuthorityFrozen)
	if n := f.count(`SELECT count(*) FROM extension_records`); n != 0 {
		t.Fatalf("a failed conversion left %d records", n)
	}
	f.converter.fault = nil

	if err := f.service(healthhost.WithMigrationBatchLimit(40)).Import(t.Context(), id); !errors.Is(err, healthhost.ErrMigrationPaused) {
		t.Fatalf("bounded import = %v", err)
	}
	_ = f.converter.Close() // the process does not outlive the interruption
	partial := f.count(`SELECT count(*) FROM extension_records`)
	service := f.service()
	if _, err := service.Resume(t.Context(), id); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := service.Import(t.Context(), id); err != nil {
		t.Fatalf("import: %v", err)
	}
	f.wantAuthority(db.HealthAuthorityFrozen)
	readback, err := service.Verify(t.Context(), id)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if _, _, err := service.Claim(t.Context(), id, healthhost.MigrationVerificationDigest(readback)); err != nil {
		t.Fatalf("claim: %v", err)
	}
	f.wantAuthority(db.HealthAuthorityClaimed)
	samples := f.count(`SELECT count(*) FROM extension_records WHERE collection='archive_samples'`)
	if partial == 0 || partial >= readback.RecordCount || samples != 20_000 {
		t.Fatalf("partial=%d records=%d samples=%d", partial, readback.RecordCount, samples)
	}
	if n := f.count(`SELECT count(*) FROM extension_records WHERE collection='devices_workout_parts'`); n < 4 {
		t.Fatalf("two large reports are in %d parts", n)
	}
	if n := f.count(`SELECT max(octet_length(value_bytes)) FROM extension_records`); n > 96<<10 {
		t.Fatalf("a record of %d bytes is over the limit", n)
	}
}

// The converter works while nothing of the source read is open: with a single connection in the pool, that connection is
// free during every page.
func TestHealthClaimConvertsWithoutHoldingAConnection(t *testing.T) {
	f := newClaimTest(t)
	f.seed(20, 100, 10)
	id := f.freeze(f.service())
	if err := f.db.LimitPoolForTest(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	pages := 0
	f.converter.fault = func(_ db.HealthLegacyPage, ops []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error) {
		pages++
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if _, err := f.db.HealthAuthoritySnapshot(ctx); err != nil {
			return nil, fmt.Errorf("the pool is taken while page %d is converted: %w", pages, err)
		}
		return ops, nil
	}
	service := f.service()
	if err := service.Import(t.Context(), id); err != nil {
		t.Fatalf("import: %v", err)
	}
	imported := pages
	if _, err := service.Verify(t.Context(), id); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if imported == 0 || pages != 2*imported {
		t.Fatalf("%d pages converted by the import, %d with the verification", imported, pages)
	}
}

// A source that is no longer the confirmed one is found before the converter sees any of it.
func TestHealthClaimConvertsNothingOfAChangedSource(t *testing.T) {
	f := newClaimTest(t)
	f.seed(20, 100, 10)
	id := f.freeze(f.service())
	f.exec(`UPDATE settings SET value='[]' WHERE key='assistant.tasks'`) // workout evidence, which a freeze does not close
	pages := 0
	f.converter.fault = func(_ db.HealthLegacyPage, ops []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error) {
		pages++
		return ops, nil
	}
	if err := f.service().Import(t.Context(), id); !errors.Is(err, db.ErrHealthMigrationConflict) || pages != 0 {
		t.Fatalf("import of a changed source = %v after %d converted pages", err, pages)
	}
}

// hold takes a table lock in a transaction of its own. The channel closes when it has it; release gives it back.
func (f *claimTest) hold(lock string) (held chan struct{}, release func()) {
	held, done := make(chan struct{}), make(chan struct{})
	go func() {
		_ = f.db.Transaction(f.Context(), func(tx pgx.Tx) error {
			if _, err := tx.Exec(f.Context(), "LOCK TABLE "+lock); err != nil {
				return err
			}
			close(held)
			select {
			case <-done:
			case <-f.Context().Done():
			}
			return nil
		})
	}()
	return held, sync.OnceFunc(func() { close(done) })
}

// waitsFor returns when someone waits for a lock on table.
func (f *claimTest) waitsFor(table string) {
	f.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.After(20 * time.Second); f.count(`SELECT count(*) FROM pg_locks WHERE NOT granted AND relation='`+table+`'::regclass`) == 0; {
		select {
		case <-tick.C:
		case <-deadline:
			f.Fatalf("nothing waits for %s", table)
		}
	}
}

// The commit decides. The claim is a success when its caller goes away before it is read back, and when it cannot be read
// back at all.
func TestHealthClaimStandsOnceCommitted(t *testing.T) {
	for name, gone := range map[string]bool{"the caller has gone": true, "it cannot be read back": false} {
		t.Run(name, func(t *testing.T) {
			f := newClaimTest(t)
			f.seed(1, 1, 1)
			wait := time.Minute
			if !gone {
				wait = time.Second
			}
			service := f.service(healthhost.WithMigrationDrainTimeout(wait))
			id := f.freeze(service)
			if err := service.Import(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			readback, err := service.Verify(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			// The claim stops before its commit until another transaction queues for the ownership, which gets it at the
			// commit and so holds up the readback.
			held, commit := f.hold("health_migration_runs IN SHARE MODE")
			<-held
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			type result struct {
				authority db.HealthAuthority
				first     bool
				err       error
			}
			results := make(chan result, 1)
			go func() {
				var r result
				r.authority, r.first, r.err = service.Claim(ctx, id, healthhost.MigrationVerificationDigest(readback))
				results <- r
			}()
			f.waitsFor("health_migration_runs")
			held, read := f.hold("health_authority IN ACCESS EXCLUSIVE MODE")
			defer read()
			f.waitsFor("health_authority")
			commit()
			<-held
			f.waitsFor("health_authority")
			var r result
			if gone {
				leave()
				select {
				case r = <-results:
				case <-time.After(300 * time.Millisecond): // long enough for a canceled read to come back
					read()
					r = <-results
				}
			} else {
				r = <-results
			}
			if r.err != nil || !r.first || r.authority.State != db.HealthAuthorityClaimed || r.authority.Epoch != 3 { // frozen as 2
				t.Fatalf("claim = %+v, first=%v, %v", r.authority, r.first, r.err)
			}
			if read := r.authority.Target.SpaceID != ""; read != gone {
				t.Fatalf("read back: %v, want %v", read, gone)
			}
			read()
			f.wantAuthority(db.HealthAuthorityClaimed)
		})
	}
}

// A converter that always leaves out or changes the same thing agrees with itself. The source tables do not agree.
func TestHealthClaimFindsWhatTheConverterLeavesOut(t *testing.T) {
	f := newClaimTest(t)
	f.seed(20, 60_000, 6_000) // each note is over the 32 KiB a sample holds itself, and in two parts
	drop := func(match func(collection, key string) bool) func(db.HealthMigrationSeedOp) (db.HealthMigrationSeedOp, bool) {
		return func(op db.HealthMigrationSeedOp) (db.HealthMigrationSeedOp, bool) {
			return op, !match(op.Collection, op.Key)
		}
	}
	faults := map[string]func(db.HealthMigrationSeedOp) (db.HealthMigrationSeedOp, bool){
		"one entry":       drop(func(c, k string) bool { return c == "entries" && strings.HasPrefix(k, "1111") }),
		"stream":          drop(func(_, k string) bool { return strings.HasPrefix(k, "stream_") }),
		"type progress":   drop(func(_, k string) bool { return strings.HasPrefix(k, "progress_") }),
		"source":          drop(func(_, k string) bool { return strings.HasPrefix(k, "src_") }),
		"device":          drop(func(_, k string) bool { return strings.HasPrefix(k, "dev_") }),
		"one tell":        drop(func(_, k string) bool { return k == "tell-a" }),
		"saved items":     drop(func(c, k string) bool { return c == "state" && k == "items" }),
		"workout receipt": drop(func(c, k string) bool { return c == "devices_workouts" && strings.HasSuffix(k, claimTestWorkout) }),
		"one report part": drop(func(c, k string) bool { return c == "devices_workout_parts" && strings.HasSuffix(k, "_1") }),
		"one sample part": drop(func(c, k string) bool { return c == "archive_parts" && strings.HasSuffix(k, "_000001") }),
		"strength report": drop(func(c, k string) bool { return c == "strength_workouts" && strings.HasSuffix(k, "_000001") }),
		"changed weight": func(op db.HealthMigrationSeedOp) (db.HealthMigrationSeedOp, bool) {
			if op.Collection == "strength_sets" {
				op.Value = bytes.Replace(op.Value, []byte(`"weight_hundredths":4237`), []byte(`"weight_hundredths":4238`), 1)
			}
			return op, true
		},
		"revived sample": func(op db.HealthMigrationSeedOp) (db.HealthMigrationSeedOp, bool) {
			if op.Collection == "archive_samples" {
				op.Value = bytes.Replace(op.Value, []byte(`"op":"delete"`), []byte(`"op":"upsert"`), 1)
			}
			return op, true
		},
	}
	for name, change := range map[string][2]string{"sample unit": {`"unit":"count/min"`, `"unit":"count/s"`}, "sample time": {`"legacy_times":{"start":"2026-12-20T03:00:00Z"`, `"legacy_times":{"start":"2026-12-20T03:00:00.000001Z"`},
		"delete reason": {`"reason":"healthkit"`, `"reason":"reconcile"`}, "associations": {`"associations":[`, `"associations":[{"uuid":"v","type":"heart_rate"},`}} {
		faults["changed "+name] = func(op db.HealthMigrationSeedOp) (db.HealthMigrationSeedOp, bool) {
			if op.Collection == "archive_samples" {
				op.Value = bytes.Replace(op.Value, []byte(change[0]), []byte(change[1]), 1)
			}
			return op, true
		}
	}
	for _, collection := range []string{"strength_exercises", "strength_sets", "strength_workouts", "strength_drafts", "strength_receipts", "devices_clients",
		"archive_samples", "archive_observations", "archive_parts", "archive_batches", "archive_settings"} {
		faults["all "+collection] = drop(func(c, _ string) bool { return c == collection })
	}
	for name, fault := range faults {
		hits := 0
		f.converter.fault = func(_ db.HealthLegacyPage, ops []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error) {
			var out []db.HealthMigrationSeedOp
			for _, op := range ops {
				changed, keep := fault(op)
				if !keep || !bytes.Equal(changed.Value, op.Value) {
					hits++
				}
				if keep {
					out = append(out, changed)
				}
			}
			return out, nil
		}
		service := f.service()
		id := f.freeze(service)
		if err := service.Import(t.Context(), id); err != nil {
			t.Fatalf("%s: import: %v", name, err)
		}
		_, err := service.Verify(t.Context(), id)
		if hits == 0 {
			t.Fatalf("%s: the fault never happened", name)
		}
		if !errors.Is(err, db.ErrHealthMigrationVerification) {
			t.Errorf("%s went unnoticed: %v", name, err)
		}
		f.wantAuthority(db.HealthAuthorityFrozen)
		if _, err := service.Abort(t.Context(), id); err != nil {
			t.Fatalf("%s: abort: %v", name, err)
		}
	}
	f.converter.fault = nil
	service := f.service()
	id := f.freeze(service)
	if err := service.Import(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Verify(t.Context(), id); err != nil {
		t.Fatalf("an intact import does not verify: %v", err)
	}
}

// A package from before pages is refused while the old data still belongs to the Hub, and cannot resume a freeze.
func TestHealthClaimRefusesAPackageWithoutPages(t *testing.T) {
	f := newClaimTest(t)
	f.seed(1, 1, 1)
	id := f.freeze(f.service())
	f.converter.fault = func(db.HealthLegacyPage, []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error) {
		return nil, healthhost.ErrMigrationConverter
	}
	if _, err := f.service().Resume(t.Context(), id); !errors.Is(err, healthhost.ErrMigrationConverter) {
		t.Fatalf("resume = %v", err)
	}
	if _, err := f.service().Abort(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	report, err := f.preflight(f.service())
	if !errors.Is(err, healthhost.ErrMigrationPreflight) || len(report.FailedChecks) != 1 || report.FailedChecks[0] != "source_and_converter_format" {
		t.Fatalf("preflight = %v %v", report.FailedChecks, err)
	}
	f.wantAuthority(db.HealthAuthorityLegacy)
}

// The program of a package that did not pass the owner's checks is never started, not even to ask what it supports.
func TestHealthClaimStartsOnlyACheckedPackage(t *testing.T) {
	f := newClaimTest(t)
	for check, spoil := range map[string]func(*healthhost.MigrationInstallation){
		"official_signed_local_package":      func(in *healthhost.MigrationInstallation) { in.Official = false },
		"official_signed_local_package ":     func(in *healthhost.MigrationInstallation) { in.Signed = false },
		"record_remote_nil":                  func(in *healthhost.MigrationInstallation) { in.Remote = true },
		"pinned_installation_space_grants":   func(in *healthhost.MigrationInstallation) { in.GrantsComplete = false },
		"recordstore_grants":                 func(in *healthhost.MigrationInstallation) { in.ContributionsComplete = false },
		"pinned_installation_space_grants  ": func(in *healthhost.MigrationInstallation) { in.Target.Extension = "other" },
		"official_signed_local_package   ":   func(in *healthhost.MigrationInstallation) { in.Problem = "broken" },
	} {
		installation := f.installation()
		spoil(&installation)
		report, err := f.preflight(f.serviceOf(installation))
		if !errors.Is(err, healthhost.ErrMigrationPreflight) || !slices.Contains(report.FailedChecks, strings.TrimSpace(check)) ||
			slices.Contains(report.FailedChecks, "source_and_converter_format") {
			t.Errorf("%s: failed checks = %v, %v", check, report.FailedChecks, err)
		}
		if f.starts != 0 {
			t.Fatalf("%s: the program was started", check)
		}
	}
	if _, err := f.preflight(f.service()); err != nil || f.starts != 1 {
		t.Fatalf("a checked package: %d starts, %v", f.starts, err)
	}

	// One that passed but did not start may still support the format: the owner is told to check again, not to update.
	f.converter.fault = func(db.HealthLegacyPage, []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error) {
		return nil, healthhost.MigrationConverterStopped(errors.New("busy"))
	}
	if report, _ := f.preflight(f.service()); !slices.Equal(report.FailedChecks, []string{"converter_started"}) {
		t.Fatalf("a program that did not start fails %v", report.FailedChecks)
	}
}

func TestHealthClaimPreflightRejectsInsufficientCapacity(t *testing.T) {
	f := newClaimTest(t)
	f.seed(1, 1, 1)
	f.available = 1
	if report, err := f.preflight(f.service()); err == nil || report.OK || !slices.Contains(report.FailedChecks, "capacity") {
		t.Fatalf("one available byte: %v, %v", report.FailedChecks, err)
	}
}

// Records that do not fit the extension's space are refused before the first one is written, and can be undone.
func TestHealthClaimRefusesMoreThanTheSpaceHolds(t *testing.T) {
	f := newClaimTest(t)
	f.seed(1, 1, 1)
	value := []byte(`"` + strings.Repeat("v", 96<<10-2) + `"`)
	f.converter.fault = func(page db.HealthLegacyPage, ops []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error) {
		if page.Domain == "archive" {
			for i := range 1 << 30 / len(value) {
				key := fmt.Sprintf("part_%064d", i)
				ops = append(ops, db.HealthMigrationSeedOp{Collection: "archive_parts", Key: key, SortKey: []byte(key), Value: value})
			}
		}
		return ops, nil
	}
	service := f.service()
	id := f.freeze(service)
	if err := service.Import(t.Context(), id); !errors.Is(err, extension.ErrStorageQuota) {
		t.Fatalf("import = %v", err)
	}
	if n := f.count(`SELECT (SELECT count(*) FROM health_migration_batches) + (SELECT count(*) FROM extension_records)`); n != 0 {
		t.Fatalf("%d batches and records were written first", n)
	}
	f.wantAuthority(db.HealthAuthorityFrozen)
	if _, err := service.Abort(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	f.wantAuthority(db.HealthAuthorityLegacy)
}

// Who never recorded anything claims without a backup, and nothing is made up for them. Claiming twice changes nothing.
func TestHealthClaimOfEmptySource(t *testing.T) {
	f := newClaimTest(t)
	service := f.service()
	report, err := service.Preflight(t.Context(), healthhost.MigrationPreflightInput{Epoch: 1, AvailableBytes: 1 << 40})
	if err != nil || !report.OK || !report.EmptySource || report.SourceRows != 0 || f.starts != 1 {
		t.Fatalf("preflight: %+v, %d starts, %v", report, f.starts, err)
	}
	f.converter.fault = func(db.HealthLegacyPage, []db.HealthMigrationSeedOp) ([]db.HealthMigrationSeedOp, error) {
		return nil, nil
	}
	service = f.service()
	id, err := healthhost.NewMigrationID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.FreezeAndBegin(t.Context(), report, claimTestConfirmation(report), id); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	if err := service.Import(t.Context(), id); err != nil {
		t.Fatalf("import: %v", err)
	}
	readback, err := service.Verify(t.Context(), id)
	if err != nil || readback.RecordCount != 0 || len(readback.Domains) == 0 {
		t.Fatalf("verify: %+v, %v", readback, err)
	}
	for range 2 {
		authority, _, err := service.Claim(t.Context(), id, healthhost.MigrationVerificationDigest(readback))
		if err != nil || authority.State != db.HealthAuthorityClaimed || authority.Epoch != 3 {
			t.Fatalf("claim: %+v, %v", authority, err)
		}
	}
	reopened, err := db.Open(t.Context(), os.Getenv("PERSONA_TEST_DATABASE_URL"), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.CheckHealthAuthorityStartup(t.Context()); err != nil {
		t.Fatalf("the claim does not survive a start: %v", err)
	}
	if after, err := f.db.HealthAuthoritySnapshot(t.Context()); err != nil || after.Epoch != 3 || f.count(`SELECT count(*) FROM extension_records`) != 0 {
		t.Fatalf("authority %+v, %v", after, err)
	}
}
