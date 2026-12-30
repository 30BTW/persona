package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/testkit/claimtest"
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
func (d *e2eDrain) StartClaimedHealth(context.Context, string) error {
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
	claimtest.ResetMigration(t, database, e2ePluginID, e2eSpaceID)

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
		claimtest.InsertLegacyRows(t, database)
	}
	f := &e2eFixture{t: t, ctx: ctx, database: database, target: target, grants: grants,
		drain: &e2eDrain{}}
	return f
}

var healthMigrationAllCollections = []string{
	"entries", "operations", "state", "archive_samples", "archive_observations", "archive_progress",
	"archive_batches", "archive_settings", "archive_refs", "archive_parts", "archive_sweeps",
	"strength_exercises", "strength_sets", "strength_workouts", "strength_plans", "strength_drafts",
	"strength_receipts", "devices_tells", "devices_clients", "devices_workouts",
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
	if _, first, err := service2.Claim(f.ctx, migrationID, verificationDigest); err != nil || !first {
		t.Fatalf("claim: first=%v, %v", first, err)
	}
	authority, err := f.database.HealthAuthoritySnapshot(f.ctx)
	if err != nil || authority.State == db.HealthAuthorityClaimed && authority.Target.SpaceID != e2eSpaceID {
		t.Fatalf("authority = %+v, %v", authority, err)
	}
	if guidance := service2.StartClaimed(f.ctx, "owner"); guidance != nil || f.drain.started != 1 {
		t.Fatalf("claimed runtime starts = %d, guidance %v", f.drain.started, guidance)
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

// Use the same official-market fixture as upgrades, but persist both installations
// and use the ordinary claim, uninstall, reinstall and record store transactions.
func reinstalledHealth(t *testing.T, enabled bool, previousCollections []string) (*Manager, claimtest.Space, extension.Record) {
	t.Helper()
	f := newE2EEmptyFixture(t)
	base, _, _, p := newClaimedUpgradeHarness(t, claimedUpgradeOptions{record: func(r *extension.Record) {
		r.StorageID = e2ePluginID
		r.Enabled = enabled
		r.InstalledAt = f.target.InstalledAt.Add(time.Second)
		r.UpdatedAt = r.InstalledAt
	}})
	row := p.Record
	space := claimtest.Space{DB: f.database, ID: e2eSpaceID}
	var old extension.Record
	old, f.target = space.InstallOriginal(t, p, f.target, previousCollections)
	service := f.service(&e2eEmptyConverter{}, 0)
	report := f.preflight(service)
	id, _ := healthhost.NewMigrationID()
	if _, err := service.FreezeAndBegin(f.ctx, report, e2eConfirmation(report), id); err != nil {
		t.Fatal(err)
	}
	if err := service.Import(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	verified, err := service.Verify(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Claim(f.ctx, id, healthhost.MigrationVerificationDigest(verified)); err != nil {
		t.Fatal(err)
	}
	space.Reinstall(t, old, &row)
	h := newTestManagerWithModules(t, moduleswitch.Set{})
	h.opts.Store, h.store = f.database, f.database
	h.opts.ManagerID = report.ManagerID
	h.opts.ClaimedModule = healthhost.ClaimedModule(f.database)
	h.opts.ClaimMigration = service
	h.extensions = newExtensionsWith(h.cfg.dir, nil, h.logf, h)
	h.extensions.reg = base.extensions.reg
	h.extensions.markets.byID = base.extensions.markets.byID
	h.extensions.markets.loaded = true
	h.extensions.sandboxes.noDefault = true
	return h, space, row
}

const healthRestorePath = "/api/v1/extensions/health/-/storage/restore"

func TestOrdinaryStorageStartupIsPristine(t *testing.T) {
	database := storagePostgresFixture(t)
	program, adapter, facade := storageAdapterProgram(t)
	h, proc := storageProcessManager(t, &storageFaultStore{DB: database}, program, adapter, facade)
	storageProcessID(t, proc) // Start the ordinary source adapter without writing any application data.
	claimtest.CheckFreshStorage(t, database, h.extensions.reg.SnapshotExact("fixture-storage").Record)
}

func startReinstalledHealth(t *testing.T, h *Manager, row extension.Record) {
	t.Helper()
	p := h.extensions.reg.SnapshotExact(row.ID)
	binary, _ := buildE2EHealthBinary(t)
	cmd, _ := p.Full.Runtime.Command.For(runtime.GOOS + "-" + runtime.GOARCH)
	path := filepath.Join(p.Dir, cmd)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(binary, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if hp := h.extensions.runtimeAt(row.ID); hp != nil {
			hp.stop()
		}
	})
	relay := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(relay.Close)
	h.extensions.hubRelay.url = relay.URL
	h.startExtensions(t.Context())
	waitLong(t, "reinstalled runtime", func() bool {
		hp := h.extensions.runtimeAt(row.ID)
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})
}

func TestHealthReconnectPostgres(t *testing.T) {
	h, space, row := reinstalledHealth(t, true, nil)
	before := space.Snapshot(t)
	old, err := space.DB.HealthAuthoritySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p := h.extensions.reg.SnapshotExact(row.ID)
	startReinstalledHealth(t, h, row)
	if h.moduleCallAllowed(t.Context(), p, false) {
		t.Fatal("reinstall admitted without an owner action")
	}
	claimtest.CheckFreshStorage(t, space.DB, row)
	handler := h.routes()
	base := healthClaimPath(row.ID, "")
	code, view := call(t, handler, http.MethodGet, base, h.cfg.Token, "")
	offer, ok := view["reconnect"].(map[string]any)
	if code != 200 || !ok {
		t.Fatalf("missing reconnect offer: HTTP %d", code)
	}
	if code, _ := call(t, handler, http.MethodPost, healthRestorePath, h.cfg.Token, `{"source":"other","request_id":"stale"}`); code != http.StatusConflict {
		t.Fatal("accepted an unrelated space or an out-of-date request")
	}
	body, _ := json.Marshal(offer)
	for range 2 {
		if code, out := call(t, handler, http.MethodPost, healthRestorePath, h.cfg.Token, string(body)); code != 200 {
			t.Fatalf("reconnect: HTTP %d (%v)", code, out["code"])
		}
	}

	after, err := space.DB.HealthAuthoritySnapshot(t.Context())
	if err != nil || after.Epoch != old.Epoch || after.Target.SpaceID != old.Target.SpaceID || after.Target.InstallationGeneration != row.InstalledAt.UnixMicro() ||
		after.Evidence.AuthorizationDigest != old.Evidence.AuthorizationDigest || after.Evidence.Source != old.Evidence.Source || after.Migration != old.Migration ||
		after.Evidence.PackageDigest != row.PackageDigest || after.Evidence.PackageVersion != row.Version || before != space.Snapshot(t) {
		t.Fatal("reconnect changed the claim subject, migration or records, or did not pin the new installation")
	}
	if err := space.DB.CheckHealthAuthorityStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if code, view := call(t, handler, http.MethodGet, base, h.cfg.Token, ""); code != 200 || view["reconnect"] != nil || view["reconnect_blocker"] != nil || view["claim_available"] != false {
		t.Fatal("reconnect left takeover or restore available")
	}
	checkReconnectedWrite(t, h, space, row.ID, len(row.Granted.Storage.Records))
}

func checkReconnectedWrite(t *testing.T, h *Manager, space claimtest.Space, id string, originalCollections int) {
	t.Helper()
	provider, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch(id)
	waitLong(t, "claimed writes", func() bool { return h.moduleCallAllowed(t.Context(), provider, false) })
	slot := Installation{host: h, provider: provider, epoch: epoch}
	const pathSuffix = "/assistant/health/intake"
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1"+pathSuffix, strings.NewReader(
		`{"id":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","kind":"water","amount":1,"at":"`+time.Now().UTC().Format(time.RFC3339)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Health-Compat", "1")
	answer := httptest.NewRecorder()
	if err := slot.dispatchInternalHTTP(answer, req, "/__health_compat/v1"+pathSuffix, req.Header); err != nil || answer.Code != http.StatusOK {
		t.Fatalf("real runtime write: HTTP %d, %v", answer.Code, err)
	}
	space.CheckGuestWrite(t, originalCollections)
}

// Older official packages predate the optional collection for large workout imports.
func TestHealthReconnectAdditionalStorageGrant(t *testing.T) {
	h, space, row := reinstalledHealth(t, true, healthMigrationAllCollections)
	startReinstalledHealth(t, h, row)
	if len(row.Granted.Storage.Records) != len(healthMigrationAllCollections)+1 || !row.Granted.Storage.AllowsRecord("devices_workout_parts") {
		t.Fatal("fixture must add one optional collection")
	}
	before := space.Snapshot(t)
	handler := h.routes()
	code, view := call(t, handler, http.MethodGet, healthClaimPath(row.ID, ""), h.cfg.Token, "")
	if code != http.StatusOK || view["reconnect"] == nil {
		t.Fatal("missing owner action")
	}
	body, _ := json.Marshal(view["reconnect"])
	if code, out := call(t, handler, http.MethodPost, healthClaimPath(row.ID, "/reconnect"), h.cfg.Token, string(body)); code != http.StatusOK {
		t.Fatalf("additional storage grant: HTTP %d (%v)", code, out["code"])
	}
	after, err := space.DB.HealthAuthoritySnapshot(t.Context())
	if err != nil || after.Target.InstallationGeneration != row.InstalledAt.UnixMicro() || before != space.Snapshot(t) {
		t.Fatal("added grant changed the original records or prevented reconnect", err)
	}
	checkReconnectedWrite(t, h, space, row.ID, len(healthMigrationAllCollections))
}

// Count the guest's admission probes, excluding reads by the settings UI.
type admissionStore struct {
	*db.DB
	probes atomic.Int32
}

func (s *admissionStore) ExtensionStorageSpaceID(ctx context.Context, plugin string, at time.Time) (string, bool, error) {
	id, ok, err := s.DB.ExtensionStorageSpaceID(ctx, plugin, at)
	if host.InvocationRun(ctx) != "" {
		s.probes.Add(1)
	}
	return id, ok, err
}

func TestHealthReconnectEarlierManager(t *testing.T) {
	h, space, row := reinstalledHealth(t, true, nil)
	handler := h.routes()
	status := func() map[string]any {
		code, view := call(t, handler, http.MethodGet, healthClaimPath(row.ID, ""), h.cfg.Token, "")
		if code != 200 {
			t.Fatalf("status: HTTP %d", code)
		}
		return view
	}
	space.Hide(t)
	if view := status(); view["reconnect"] != nil || view["reconnect_blocker"] != i18n.T(h.contextLang(t.Context()), "extension-storage.restore_missing") {
		t.Fatal("missing storage was offered or misreported")
	}
	space.Attach(t, row)
	store := &admissionStore{DB: space.DB}
	h.opts.Store = store
	var background atomic.Bool
	h.opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method == assistantwire.HealthStateMethod {
			background.Store(true)
		}
		return json.RawMessage(`{}`), nil
	}
	startReinstalledHealth(t, h, row)
	waitLong(t, "all five denied guest admission probes", func() bool { return store.probes.Load() == 5 })
	if background.Load() {
		t.Fatal("worker ran before the owner reconnected")
	}
	before := space.Snapshot(t)
	offer := status()["reconnect"]
	if offer == nil {
		t.Fatal("no reconnect for previously restored space")
	}
	body, _ := json.Marshal(offer)
	if code, _ := call(t, handler, http.MethodPost, healthClaimPath(row.ID, "/reconnect"), h.cfg.Token, string(body)); code != http.StatusOK {
		t.Fatalf("restore: HTTP %d", code)
	}
	if view := status(); view["reconnect"] != nil || view["reconnect_blocker"] != nil || before != space.Snapshot(t) {
		t.Fatal("restore changed records or did not resolve ownership")
	}
	waitLong(t, "background worker to request host state after reconnect", background.Load)
}

func TestHealthReconnectConcurrentOwners(t *testing.T) {
	h, space, row := reinstalledHealth(t, false, nil)
	// No package is running in this case. A restore must also work before first start.
	handler := h.routes()
	code, view := call(t, handler, http.MethodGet, healthClaimPath(row.ID, ""), h.cfg.Token, "")
	if code != 200 || view["reconnect"] == nil {
		t.Fatal("missing restore offer")
	}
	body, _ := json.Marshal(view["reconnect"])
	before := space.Snapshot(t)
	start := make(chan struct{})
	results := make(chan int, 2)
	for range 2 {
		go func() {
			<-start
			code, _ := call(t, handler, http.MethodPost, healthClaimPath(row.ID, "/reconnect"), h.cfg.Token, string(body))
			results <- code
		}()
	}
	close(start)
	first, second := <-results, <-results
	audits := space.ReconnectAudits(t, row)
	if first != 200 || second != 200 || audits != 1 || before != space.Snapshot(t) {
		t.Fatalf("concurrent restore: HTTP %d, %d, audits=%d", first, second, audits)
	}
}

func TestHealthReconnectRefusesUnverifiedInstallations(t *testing.T) {
	verified, original, _, _ := newHealthClaimRouteTest(t, "CLAIMED")
	original.ownership.Target.InstallationGeneration--
	offer, err := verified.restoreOffer(t.Context(), verified.extensions.reg.SnapshotExact(healthhost.ProviderID), original.ownership)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(offer)
	for _, tc := range []struct {
		name   string
		mutate func(*extension.Record)
	}{
		{"unofficial", func(r *extension.Record) { r.Origin = "" }},
		{"remote", func(r *extension.Record) { r.Remote = &extension.Remote{Package: true, RPCSocket: "attach.sock"} }},
		{"missing grant", func(r *extension.Record) { r.Granted.Storage.Records = r.Granted.Storage.Records[1:] }},
		{"unpinned", func(r *extension.Record) { r.PackageDigest = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, policy, _, token := newHealthClaimRouteTest(t, "CLAIMED", tc.mutate)
			policy.ownership.Target.InstallationGeneration--
			handler := h.routes()
			code, out := call(t, handler, http.MethodPost, healthClaimPath(healthhost.ProviderID, "/reconnect"), token, string(body))
			if code != http.StatusConflict || out["code"] != "restore_unverified" || out["error"] != i18n.T(h.contextLang(t.Context()), "extension-storage.restore_unverified") {
				t.Fatalf("HTTP %d: %v", code, out["code"])
			}
		})
	}
}
