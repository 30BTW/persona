//go:build unix

package managerupdate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func TestLaunchdManagerCutoverRollbackVerdict(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	requireManagerDrillClients(t, base)
	policy := standalonePublishedPolicy
	t.Cleanup(func() { standalonePublishedPolicy = policy })
	standalonePublishedPolicy = func() (json.RawMessage, error) {
		return json.RawMessage(`{"format":1,"manager_from_generation":1}`), nil
	}
	for _, phase := range []string{"unacknowledged", "quiesced", "may_commit", "committed"} {
		t.Run(phase, func(t *testing.T) {
			c, p := fixture(t)
			url := prepareManagerDrillDB(t, base)
			if err := writeJSON(filepath.Join(p.Dir, "manager.json"), map[string]string{"id": p.ManagerID, "database_url": url}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p.Binary, []byte("#!/bin/sh\nprintf 'v1.0.0\\nchannel release, build 1\\n'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p.Binary, 0700); err != nil {
				t.Fatal(err)
			}
			var err error
			p.ConfigSHA256, err = hashFile(filepath.Join(p.Dir, "manager.json"))
			if err != nil {
				t.Fatal(err)
			}
			p.PreviousSHA256, err = hashFile(p.Binary)
			if err != nil {
				t.Fatal(err)
			}
			prepare(t, p)
			state := managerInstallState(p.Dir)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			loaded, oldRestarts, stops := true, 0, 0
			override := c.Command
			c.Command = func(ctx context.Context, command string, args ...string) ([]byte, error) {
				if command != "/bin/launchctl" {
					return override(ctx, command, args...)
				}
				switch args[0] {
				case "print":
					if !loaded {
						return nil, errors.New("fixture launchd job is unloaded")
					}
				case "bootout":
					loaded = false
					stops++
					if stops == 1 {
						status, err := state.Inspect()
						if err != nil || status.Phase() != upgrade.Prepared() {
							t.Fatalf("first launchd stop before switch intent: %v, %v", status.Phase(), err)
						}
						if phase == "unacknowledged" {
							cancel()
							return nil, nil
						}
						conn, err := pgx.Connect(ctx, url)
						if err != nil {
							t.Fatal(err)
						}
						_, err = conn.Exec(ctx, `INSERT INTO reference_entries VALUES (2, 'second', 'shutdown')`)
						if err := errors.Join(err, conn.Close(ctx)); err != nil {
							t.Fatal(err)
						}
						return nil, state.MarkQuiesced(status.AttemptID())
					}
					return nil, nil
				case "bootstrap":
					sum, err := hashFile(p.Binary)
					if err != nil {
						t.Fatal(err)
					}
					if sum == p.PreviousSHA256 {
						oldRestarts++
						loaded = true
						status, err := state.Inspect()
						if err != nil || status.Phase() != upgrade.NoAttempt() {
							t.Fatalf("previous program started before rollback resolved: %v, %v", status.Phase(), err)
						}
						return nil, nil
					}
					if sum != p.BinarySHA256 || loaded {
						t.Fatal("candidate replaced a live service or did not match the verified image")
					}
					if phase != "quiesced" {
						status, err := state.Inspect()
						if err != nil || status.Phase() != upgrade.Quiesced() {
							t.Fatalf("candidate boot status: %v, %v", status.Phase(), err)
						}
						archive, err := backup.NewManagerControlledBackup(p.Dir, "v1.0.0", p.Version, developmentStatePath(p.Dir), i18n.En)
						if err != nil {
							t.Fatal(err)
						}
						target, err := backup.ControlledTarget(db.ManagerMigrationTrack().String(), url)
						if err != nil {
							t.Fatal(err)
						}
						var atCommit func()
						if phase == "may_commit" {
							atCommit = func() {
								// The independently running watchdog can lose its candidate as soon as commit
								// permission is published. Its actual rollback entry must respect that fence.
								r, err := c.rollback(ctx, p, errors.New("fixture guardian interrupted"))
								if err != nil || r.Phase != "recovery_blocked" || oldRestarts != 0 {
									t.Fatalf("may_commit rollback: receipt %s, restarts %d, error %v", r.Phase, oldRestarts, err)
								}
							}
						}
						if err := state.ExecuteCutover(ctx, status.AttemptID(), referenceManagerRegistry("complete"), standalonePublishedPolicy, referenceManagerCompatibility, []backup.Target{target}, archive, []update.Swapped{{Target: p.Binary, Prev: filepath.Join(txDir(p), "previous")}}, nil, atCommit, nil); err != nil {
							t.Fatal(err)
						}
						loaded = true
					}
					return nil, errors.New("fixture candidate failed to start serving")
				case "kickstart":
					t.Fatal("controlled update used the unchanged ordinary restart path")
				}
				return override(ctx, command, args...)
			}
			r, err := c.Run(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			sum, err := hashFile(p.Binary)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "unacknowledged" || phase == "quiesced" {
				if r.Phase != "rollback" || sum != p.PreviousSHA256 || oldRestarts != 1 || !loaded {
					t.Fatalf("pre-commit rollback: phase %s, old restarts %d, loaded %v", r.Phase, oldRestarts, loaded)
				}
			} else {
				if r.Phase != "recovery_blocked" || sum != p.BinarySHA256 || oldRestarts != 0 || loaded {
					t.Fatalf("post-boundary guard: phase %s, old restarts %d, loaded %v", r.Phase, oldRestarts, loaded)
				}
				if _, err := os.Stat(activePath(p)); err != nil {
					t.Fatal("recovery released the active transaction", err)
				}
				status, err := state.Inspect()
				if err != nil || status.Phase() != upgrade.RecoveryBlocked() {
					t.Fatalf("committed startup failure: %v, %v", status.Phase(), err)
				}
				root, _, _ := status.Intent().RecoveryMaterial()
				if _, err := os.Stat(filepath.Join(root, "manifest.json")); err != nil {
					t.Fatal(err)
				}
				if r, err := c.Run(t.Context(), p); err != nil || r.Phase != "recovery_blocked" || oldRestarts != 0 {
					t.Fatalf("restart of launchd guardian: receipt %s, restarts %d, error %v", r.Phase, oldRestarts, err)
				}
			}
		})
	}
}

func TestDevelopmentCutoverIgnoresAnOrdinaryPackage(t *testing.T) {
	if got, err := ManagerCutoverGeneration(nil); got != 0 || err != nil {
		t.Fatalf("absent package declaration selected a migration: %d, %v", got, err)
	}
	dir := t.TempDir()
	plan, _, err := selectManagerCutover(t.Context(), dir, 0, "")
	if err != nil || !plan.Empty() {
		t.Fatalf("ordinary package reached the database or provisioning: %v", err)
	}
	if ok, err := update.Load(developmentStatePath(dir), new(developmentState)); ok || err != nil {
		t.Fatalf("ordinary package wrote upgrade state: %v, %v", ok, err)
	}
}

func TestManagerCutoverBindsTheServingDatabase(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	requireManagerDrillClients(t, base)
	dir := t.TempDir()
	configured := prepareManagerDrillDB(t, base)
	if err := writeJSON(filepath.Join(dir, "manager.json"), map[string]string{"database_url": configured}); err != nil {
		t.Fatal(err)
	}
	actual, err := db.Attach(t.Context(), prepareManagerDrillDB(t, base), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer actual.Close()
	identity, err := actual.Identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if plan, _, err := selectManagerCutover(t.Context(), dir, 1, identity); err == nil || !plan.Empty() {
		t.Fatalf("package selected a different configured database: %v", err)
	}
	plan, _, err := selectManagerCutover(t.Context(), dir, 1, "")
	if err != nil || plan.Empty() {
		t.Fatalf("guardian selection: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prior, next := update.Build{Version: "previous", Number: 1}, update.Build{Version: "next", Number: 2, Commit: strings.Repeat("b", 40)}
	if _, err := beginManagerCutover(dir, plan, next, prior.Version, exe, strings.Repeat("a", 64), update.Swapped{Target: exe, Prev: exe}); err != nil {
		t.Fatal(err)
	}
	if ack, err := ObserveManagerShutdown(dir, prior, actual); err == nil || ack != nil {
		t.Fatalf("guardian accepted a different active database: %v", err)
	}
	correct, err := db.Attach(t.Context(), configured, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := ObserveManagerShutdown(dir, prior, correct)
	correct.Close()
	if err != nil || ack == nil {
		t.Fatalf("guardian refused the actual database: %v", err)
	}
	state := managerInstallState(dir)
	if status, err := state.Inspect(); err != nil || status.Phase() != upgrade.Prepared() {
		t.Fatalf("observing the writer acknowledged prematurely: %v, %v", status.Phase(), err)
	}
	if err := ack(); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneManagerPreflightBeforeStoppingWriters(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	requireManagerDrillClients(t, base)
	dir := t.TempDir()
	url := prepareManagerDrillDB(t, base)
	if err := writeJSON(filepath.Join(dir, "manager.json"), map[string]string{"database_url": url}); err != nil {
		t.Fatal(err)
	}
	active, err := db.Attach(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	runSQL := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	image := DevelopmentImage{FromGeneration: 1, SHA256: strings.Repeat("a", 64)}
	if err := image.preflightStandalone(t.Context(), dir, active); err != nil {
		t.Fatalf("online preflight rejected its own serving connection: %v", err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	if ok, err := image.PreflightStandalone(t.Context(), dir, active); ok || err == nil || !strings.Contains(err.Error(), "pg_dump") {
		t.Fatalf("missing backup tool was admitted: %v", err)
	}
	t.Setenv("PATH", path)
	if ok, err := image.PreflightStandalone(t.Context(), dir, active); ok || err != nil {
		t.Fatalf("same digest was admitted during its online backoff: %t, %v", ok, err)
	}
	image.SHA256 = strings.Repeat("b", 64)
	if ok, err := image.PreflightStandalone(t.Context(), dir, active); !ok || err != nil {
		t.Fatalf("a different digest was held: %t, %v", ok, err)
	}
	root := managerInstallState(dir).BackupRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := image.preflightStandalone(t.Context(), dir, active); err == nil || !strings.Contains(err.Error(), "space or permissions") {
		t.Fatalf("non-private backup directory was admitted: %v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	runSQL(`CREATE SUBSCRIPTION manager_fixture CONNECTION 'host=127.0.0.1 port=1'
		PUBLICATION manager_fixture WITH (connect = false, slot_name = 'manager_fixture')`)
	defer runSQL(`DROP SUBSCRIPTION manager_fixture`)
	defer runSQL(`ALTER SUBSCRIPTION manager_fixture SET (slot_name = NONE)`)
	runSQL(`ALTER SUBSCRIPTION manager_fixture ENABLE`)
	err = image.preflightStandalone(t.Context(), dir, active)
	runSQL(`ALTER SUBSCRIPTION manager_fixture DISABLE`)
	if err == nil || !strings.Contains(err.Error(), "logical replication") {
		t.Fatalf("enabled logical subscription was admitted: %v", err)
	}
	if err := image.preflightStandalone(t.Context(), dir, active); err != nil {
		t.Fatalf("repaired environment refused the same candidate: %v", err)
	}
	if status, err := managerInstallState(dir).Inspect(); err != nil || status.Phase() != upgrade.NoAttempt() {
		t.Fatalf("online preflight opened a cutover attempt: %s, %v", status.Phase(), err)
	}
	target, err := backup.ControlledTarget("manager", url)
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.QuiescedDatabase(t.Context(), target, target.Database, false); err == nil || !strings.Contains(err.Error(), "other connection") {
		t.Fatalf("stopped backup accepted an online Manager: %v", err)
	}
}

func TestInterruptedControlledGuardianRequiresARecordedRestore(t *testing.T) {
	for _, phase := range []string{"applied", "previous_restored"} {
		t.Run(phase, func(t *testing.T) {
			c, p := fixture(t)
			prepare(t, p)
			if err := copyExclusive(p.Binary, filepath.Join(txDir(p), "previous")); err != nil {
				t.Fatal(err)
			}
			if phase == "applied" {
				if err := replaceImage(c.Exe, p.Binary); err != nil {
					t.Fatal(err)
				}
			}
			saved := receipt(p, phase, nil)
			saved.Controlled = true
			if err := writeJSON(activePath(p), p); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(txDir(p), "receipt.json"), saved); err != nil {
				t.Fatal(err)
			}
			boots := 0
			command := c.Command
			c.Command = func(ctx context.Context, cmd string, args ...string) ([]byte, error) {
				if cmd == "/bin/launchctl" && (args[0] == "bootstrap" || args[0] == "kickstart") {
					boots++
				}
				return command(ctx, cmd, args...)
			}
			r, err := c.Run(t.Context(), p)
			sum, hashErr := hashFile(p.Binary)
			if err != nil || hashErr != nil {
				t.Fatalf("inspect guardian: %v, %v", err, hashErr)
			}
			if phase == "applied" {
				if r.Phase != "recovery_blocked" || boots != 0 || sum != p.BinarySHA256 {
					t.Fatalf("lost journal granted rollback: %s, %d boots", r.Phase, boots)
				}
			} else if r.Phase != "rollback" || boots != 1 || sum != p.PreviousSHA256 {
				t.Fatalf("recorded pre-commit restoration did not resume: %s, %d boots", r.Phase, boots)
			}
		})
	}
}
