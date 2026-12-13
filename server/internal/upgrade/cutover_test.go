package upgrade_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func TestCutoverAllowsOnlyOneCandidateToCommit(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("controlled backup space checks require Linux or macOS")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required")
	}
	if err := backup.CheckControlledClients(); err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	url, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	if url == base {
		t.Skip("controlled migration requires an isolated database")
	}
	d, err := db.Open(ctx, url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	track := db.HubMigrationTrack()
	var plan upgrade.CutoverPlan
	err = selectTransition(ctx, &plan, d, track)
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	var transforms atomic.Int32
	var registry upgrade.Registry
	if err := registry.RegisterMigration(upgrade.NewMigrationUnit(db.ControlledMigration{
		Track: track, ID: "single-commit", FromGeneration: db.BaselineGeneration,
		Transform: func(ctx context.Context, sql db.MigrationSQL) error {
			transforms.Add(1)
			_, err := sql.Exec(ctx, "CREATE TABLE upgrade_drill_receipt (id int PRIMARY KEY)")
			return err
		},
		Assert: func(context.Context, db.MigrationSQL) error { return nil },
	}, true)); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	state := upgrade.InstallStateAt(home)
	candidate := upgrade.NewCandidateID()
	archivePath := state.BackupPath(candidate, time.Now())
	programs := []update.Swapped{
		cutoverPreimage(t, home, "personad"), cutoverPreimage(t, home, "persona-hub"),
		{Target: filepath.Join(home, "persona-manager")},
	}
	intent, err := upgrade.NewSwitchIntent(candidate, archivePath, plan.Parts(), []string{programs[0].Prev, programs[1].Prev})
	if err != nil {
		t.Fatal(err)
	}
	id, err := state.Begin(intent.WithCutover(plan, 2))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.MarkMayCommit(id); !errors.Is(err, upgrade.ErrInstallTransition) {
		t.Fatalf("issued commit permission before backup: %v", err)
	}
	if err := state.MarkQuiesced(id); err != nil {
		t.Fatal(err)
	}
	if !state.DrainBuiltin() || state.AdmitBuiltin(1) == nil || state.AdmitBuiltin(2) == nil {
		t.Fatal("a built-in Manager could start while the cutover still needs stopped writers")
	}
	target, err := backup.ControlledTarget(track.String(), url)
	if err != nil {
		t.Fatal(err)
	}
	archive := backup.NewControlledBackup(home, "v1", "v2", nil, i18n.En)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			errs <- state.ExecuteCutover(ctx, id, registry, generationTwo, []backup.Target{target}, archive, programs, nil, nil, t.Logf)
		}()
	}
	first, second := <-errs, <-errs
	if second == nil {
		first, second = second, first
	}
	if first != nil && strings.Contains(first.Error(), "aborting because of server version mismatch") {
		t.Skip("pg_dump must support the disposable PostgreSQL version")
	}
	if first != nil || !errors.Is(second, upgrade.ErrInstallTransition) || transforms.Load() != 1 {
		t.Fatalf("concurrent attempts: %v, %v, %d transforms", first, second, transforms.Load())
	}
	status, err := state.Inspect()
	if err != nil || status.Phase() != upgrade.Committed() {
		t.Fatalf("cutover did not record one commit: %v, %v", status.Phase(), err)
	}
	if state.DrainBuiltin() || state.AdmitBuiltin(1) == nil || state.AdmitBuiltin(2) != nil {
		t.Fatal("only the committed built-in Manager build should be admitted during confirmation")
	}
	var manifest struct {
		Programs []struct{ Path, Target string }
		Files    []backup.FileEntry
	}
	if raw, err := os.ReadFile(filepath.Join(archivePath, "manifest.json")); err != nil || json.Unmarshal(raw, &manifest) != nil {
		t.Fatalf("read paired recovery manifest: %v", err)
	}
	if len(manifest.Programs) != len(programs) {
		t.Fatalf("program recovery inventory: %+v", manifest.Programs)
	}
	for i, entry := range manifest.Programs {
		program := programs[i]
		if entry.Target != program.Target || (entry.Path == "") != (program.Prev == "") {
			t.Fatalf("program recovery entry: %+v", entry)
		}
		if entry.Path == "" {
			continue
		}
		if err := os.WriteFile(program.Prev, []byte("later build"), 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(archivePath, entry.Path))
		if err != nil || string(data) != filepath.Base(program.Target) {
			t.Fatalf("snapshot program %q: %q, %v", entry.Path, data, err)
		}
		if !slices.ContainsFunc(manifest.Files, func(f backup.FileEntry) bool {
			return f.Path == entry.Path && f.SHA256 == fmt.Sprintf("%x", sha256.Sum256(data)) && f.Mode == 0o700
		}) {
			t.Fatalf("snapshot program %s has no verified executable payload", entry.Path)
		}
	}
}

func cutoverPreimage(t *testing.T, home, name string) update.Swapped {
	t.Helper()
	target := filepath.Join(home, name)
	if err := os.WriteFile(target+".prev", []byte(name), 0o700); err != nil {
		t.Fatal(err)
	}
	return update.Swapped{Target: target, Prev: target + ".prev"}
}

func selectTransition(ctx context.Context, plan *upgrade.CutoverPlan, d *db.DB, track db.MigrationTrack) error {
	ledger, err := db.ReadMigrationLedger(ctx, d)
	if err != nil {
		return err
	}
	return plan.Select(ctx, d, ledger, track, db.BaselineGeneration)
}

func generationTwo(track db.MigrationTrack) db.CompatibilityPolicy {
	p := db.CurrentCompatibility(track)
	p.Read = db.GenerationRange{Min: 2, Max: 2}
	p.Write = p.Read
	return p
}

func TestTwoDatabaseCutoverFailures(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("controlled backup space checks require Linux or macOS")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required")
	}
	if err := backup.CheckControlledClients(); err != nil {
		t.Skip(err)
	}
	managerFailed := errors.New("manager assertion failed")
	for _, tc := range []struct {
		name        string
		dumpFail    bool
		shortBudget bool
		badWindow   bool
		milestone   bool
		hubOnly     bool
	}{
		{name: "manager assertion after hub commit"},
		{name: "second dump before commit permission", dumpFail: true},
		{name: "completed backup with insufficient commit time", shortBudget: true},
		{name: "candidate cannot write one target generation", badWindow: true},
		{name: "Manager target generation missing a startup milestone", milestone: true},
		{name: "unchanged Manager missing a startup milestone", milestone: true, hubOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.dumpFail {
				t.Parallel()
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			hub, manager := db.HubMigrationTrack(), db.ManagerMigrationTrack()
			var plan upgrade.CutoverPlan
			var registry upgrade.Registry
			targets := map[string]backup.Target{}
			const unitID = "two-database-cutover"
			for _, spec := range []struct {
				track db.MigrationTrack
				sets  db.Sets
			}{
				{hub, db.HubSet},
				{manager, db.ManagerSet},
			} {
				dsn, dropped, err := dbtest.Own(ctx, base)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(dropped)
				if dsn == base {
					t.Skip("controlled migration requires isolated databases")
				}
				d, err := db.Open(ctx, dsn, spec.sets)
				if err != nil {
					t.Fatal(err)
				}
				if !tc.hubOnly || spec.track == hub {
					err = selectTransition(ctx, &plan, d, spec.track)
				}
				d.Close()
				if err != nil {
					t.Fatal(err)
				}
				target, err := backup.ControlledTarget(spec.track.String(), dsn)
				if err != nil {
					t.Fatal(err)
				}
				targets[spec.track.String()] = target
				if err := registry.RegisterMigration(upgrade.NewMigrationUnit(db.ControlledMigration{
					Track: spec.track, ID: unitID, FromGeneration: db.BaselineGeneration,
					Transform: func(ctx context.Context, sql db.MigrationSQL) error {
						_, err := sql.Exec(ctx, "CREATE TABLE upgrade_cutover_result (id int PRIMARY KEY)")
						return err
					},
					Assert: func(context.Context, db.MigrationSQL) error {
						if spec.track == manager {
							return managerFailed
						}
						return nil
					},
				}, true)); err != nil {
					t.Fatal(err)
				}
			}

			home := t.TempDir()
			state := upgrade.InstallStateAt(home)
			candidate := upgrade.NewCandidateID()
			destination := state.BackupPath(candidate, time.Now())
			program := cutoverPreimage(t, home, "personad")
			intent, err := upgrade.NewSwitchIntent(candidate, destination, plan.Parts(), []string{program.Prev})
			if err != nil {
				t.Fatal(err)
			}
			id, err := state.Begin(intent.WithCutover(plan, 2))
			if err != nil {
				t.Fatal(err)
			}
			if err := state.MarkQuiesced(id); err != nil {
				t.Fatal(err)
			}

			const dumpFailure = "fixture: second database dump failed"
			if tc.dumpFail {
				realDump, err := exec.LookPath("pg_dump")
				if err != nil {
					t.Fatal(err)
				}
				bin := t.TempDir()
				script := "#!/bin/sh\n" +
					"if [ \"$PGDATABASE\" = \"$PERSONA_TEST_FAILED_DUMP_DATABASE\" ]; then\n" +
					"  echo '" + dumpFailure + "' >&2\n  exit 17\nfi\n" +
					"exec \"$PERSONA_TEST_REAL_PG_DUMP\" \"$@\"\n"
				if err := os.WriteFile(filepath.Join(bin, "pg_dump"), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PERSONA_TEST_REAL_PG_DUMP", realDump)
				t.Setenv("PERSONA_TEST_FAILED_DUMP_DATABASE", targets[manager.String()].Database)
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			}

			var completedDumps []int
			var backupBeforeCommit map[string][]byte
			active := []backup.Target{targets[hub.String()], targets[manager.String()]}
			archive := backup.NewControlledBackup(home, "v1", "v2", nil, i18n.En)
			cutoverCtx := ctx
			if tc.shortBudget {
				var cancelCutover context.CancelFunc
				cutoverCtx, cancelCutover = context.WithTimeout(ctx, 25*time.Second)
				defer cancelCutover()
			}
			compatibility := func(track db.MigrationTrack) db.CompatibilityPolicy {
				p := generationTwo(track)
				if track == manager {
					if tc.badWindow || tc.hubOnly {
						p = db.CurrentCompatibility(track)
					}
					if tc.milestone {
						p.RequiredMigrations = []string{"9999_required_startup_milestone.sql"}
					}
				}
				return p
			}
			executeErr := state.ExecuteCutover(cutoverCtx, id, registry, compatibility, active, archive, []update.Swapped{program}, func(percent int) {
				completedDumps = append(completedDumps, percent)
			}, func() { backupBeforeCommit = readCutoverBackup(t, destination) }, t.Logf)

			status, err := state.Inspect()
			if err != nil {
				t.Fatal(err)
			}
			hubGeneration := int64(db.BaselineGeneration)
			switch {
			case tc.badWindow || tc.milestone:
				if !errors.Is(executeErr, db.ErrUnsupportedGeneration) || status.Phase() != upgrade.Quiesced() || backupBeforeCommit != nil {
					t.Fatalf("incompatible candidate reached commit: %v, phase %s", executeErr, status.Phase())
				}
				if tc.milestone && !strings.Contains(executeErr.Error(), "9999_required_startup_milestone.sql") {
					t.Fatalf("missing milestone was not diagnosed: %v", executeErr)
				}
			case tc.shortBudget:
				if !errors.Is(executeErr, context.DeadlineExceeded) || cutoverCtx.Err() != nil || status.Phase() != upgrade.Quiesced() {
					t.Fatalf("short budget returned %v at phase %s, want pre-commit failure with time remaining", executeErr, status.Phase())
				}
				if backupBeforeCommit != nil || !slices.Contains(completedDumps, 100) {
					t.Fatalf("short budget must stop between a completed backup and commit, progress %v", completedDumps)
				}
				restored := false
				err := state.RollbackPrograms(id.String(), func() error { restored = true; return nil })
				if err != nil || !restored {
					t.Fatalf("pre-commit failure prevented rollback: restored=%t err=%v", restored, err)
				}
			case tc.dumpFail:
				if executeErr == nil || !strings.Contains(executeErr.Error(), dumpFailure) || len(completedDumps) != 1 {
					t.Fatalf("did not fail on the second dump: %v, backup progress %v", executeErr, completedDumps)
				}
				if backupBeforeCommit != nil || status.Phase() != upgrade.Quiesced() {
					t.Fatalf("failed backup granted commit permission: phase %s", status.Phase())
				}
				if _, err := os.Stat(filepath.Join(destination, "manifest.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed backup published its manifest: %v", err)
				}
			default:
				if !errors.Is(executeErr, managerFailed) || status.Phase() != upgrade.CommitUnknown() {
					t.Fatalf("manager failure returned %v at phase %s, want commit_unknown", executeErr, status.Phase())
				}
				hubGeneration++
				if backupBeforeCommit == nil {
					t.Fatal("no recovery backup before commit")
				}
				for name, data := range readCutoverBackup(t, destination) {
					if !bytes.Equal(data, backupBeforeCommit[name]) {
						t.Errorf("manager failure changed %s", name)
					}
				}
				restored := false
				err := state.RollbackPrograms(id.String(), func() error { restored = true; return nil })
				if !errors.Is(err, upgrade.ErrInstallState) || restored {
					t.Fatalf("partial commit allowed program rollback: restored=%t err=%v", restored, err)
				}
				if err := state.AdmitBuiltin(1); !errors.Is(err, upgrade.ErrInstallState) {
					t.Fatalf("old built-in Manager was not fenced: %v", err)
				}
				previous := db.GenerationRange{Min: 1, Max: 1}
				d, err := db.Open(ctx, targets[hub.String()].URL, db.HubSet, db.WithMigrationCompatibility(db.CompatibilityPolicy{Track: hub, Read: previous, Write: previous}))
				if err == nil {
					d.Close()
				}
				if !errors.Is(err, db.ErrUnsupportedGeneration) {
					t.Fatalf("the previous Hub can open the committed database: %v", err)
				}
			}
			assertCutoverGeneration(t, ctx, targets[hub.String()], hub, db.HubSet, hubGeneration)
			assertCutoverGeneration(t, ctx, targets[manager.String()], manager, db.ManagerSet, db.BaselineGeneration)
		})
	}
}

func readCutoverBackup(t *testing.T, directory string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for _, name := range []string{"manifest.json", "db-1.dump", "db-2.dump", "db-1-restore.env", "db-2-restore.env"} {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil || len(data) == 0 {
			t.Fatalf("recovery file %s is missing or empty: %v", name, err)
		}
		files[name] = data
	}
	return files
}

func assertCutoverGeneration(t *testing.T, ctx context.Context, target backup.Target, track db.MigrationTrack, sets db.Sets, want int64) {
	t.Helper()
	d, err := db.Attach(ctx, target.URL, sets)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ledger, err := db.ReadMigrationLedger(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if got := ledger.Generation(track); got != want {
		t.Errorf("%s generation = %d, want %d", track, got, want)
	}
	wantTable := want > db.BaselineGeneration
	var hasTable bool
	if err := d.QueryRow(ctx, "SELECT to_regclass('upgrade_cutover_result') IS NOT NULL").Scan(&hasTable); err != nil || hasTable != wantTable {
		t.Errorf("%s transformed table exists = %t, want %t (%v)", track, hasTable, wantTable, err)
	}
}
