//go:build unix

package managerupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
	"github.com/nwverse/persona/server/internal/upgrade/cutovertrace"
	"pgregory.net/rapid"
)

const managerDrill = "PERSONA_TEST_MANAGER_CUTOVER"
const candidateStamp = "standalone-manager-reference-candidate"

var referenceProcessStart = time.Now()

// The deadlines of the releases before the launcher's wait grew to ten minutes.
const (
	releasedLauncherWait   = 5 * time.Minute
	releasedCandidateLimit = 4*time.Minute + 30*time.Second
)

// A launcher of either release outlasts a candidate of either release, with the reserve for its startup. One that gave
// up first could leave a candidate past its commit boundary with nobody waiting for it.
func TestLauncherOutlastsTheCandidate(t *testing.T) {
	if controlledStartupWait != hubedge.ControlledActivateWait {
		t.Errorf("the launcher waits %s, the Hub %s", controlledStartupWait, hubedge.ControlledActivateWait)
	}
	const fullLimit = 9*time.Minute + 30*time.Second
	for _, pair := range []struct {
		name                      string
		launcher, candidate, want time.Duration
	}{
		{"old launcher, old candidate", releasedLauncherWait, releasedCandidateLimit, releasedCandidateLimit},
		{"old launcher, new candidate", releasedLauncherWait, packageCutoverLimit(""), releasedCandidateLimit},
		{"silent ten-minute launcher", 10 * time.Minute, packageCutoverLimit(""), releasedCandidateLimit},
		{"new launcher, old candidate", controlledStartupWait, releasedCandidateLimit, releasedCandidateLimit},
		{"new launcher, new candidate", controlledStartupWait, packageCutoverLimit(controlledStartupWait.String()), fullLimit},
		{"malformed wait", releasedLauncherWait, packageCutoverLimit("oops"), releasedCandidateLimit},
		{"zero wait", releasedLauncherWait, packageCutoverLimit("0s"), releasedCandidateLimit},
		{"negative wait", releasedLauncherWait, packageCutoverLimit("-1m"), releasedCandidateLimit},
		{"five-minute wait", releasedLauncherWait, packageCutoverLimit("5m"), releasedCandidateLimit},
		{"shorter wait", 7 * time.Minute, packageCutoverLimit("7m"), 6*time.Minute + 30*time.Second},
		{"longer wait", 12 * time.Minute, packageCutoverLimit("12m"), fullLimit},
	} {
		if pair.candidate != pair.want {
			t.Errorf("%s: candidate limit %s, want %s", pair.name, pair.candidate, pair.want)
		}
		if spare := pair.launcher - pair.candidate; spare < upgrade.CutoverStartupReserve {
			t.Errorf("%s: %s to spare, want at least %s", pair.name, spare, upgrade.CutoverStartupReserve)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		wait := time.Duration(rapid.Int64Range(1, int64(2*controlledStartupWait)).Draw(t, "wait"))
		announced := wait.String()
		if rapid.Bool().Draw(t, "malformed") {
			announced = "?" + rapid.String().Draw(t, "suffix")
			wait = releasedLauncherWait
		}
		if limit := packageCutoverLimit(announced); min(wait, controlledStartupWait)-limit < 30*time.Second {
			t.Fatalf("announcement %q: wait %s, candidate limit %s", announced, wait, limit)
		}
	})
}

func referenceManagerTarget(candidate bool) devicewire.DevelopmentTarget {
	if candidate {
		return devicewire.DevelopmentBuild(strings.Repeat("b", 40), "web-dev-bbbbbbbbbbbb-202611230908", 202611230908)
	}
	return devicewire.DevelopmentBuild(strings.Repeat("a", 40), "web-dev-aaaaaaaaaaaa-202611230907", 202611230907)
}

func init() {
	scenario := os.Getenv(managerDrill)
	if scenario == "chain" && len(os.Args) == 6 && os.Args[2] == "update" {
		configureReferenceManager(scenario, true)
		if err := Main(context.Background(), update.Build{}, os.Args[3:], os.Stdout); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	if len(os.Args) != 5 || os.Args[1] != "manager" || os.Args[2] != "run" || os.Args[3] != "--dir" || scenario == "" {
		return
	}
	if scenario == "guardian" {
		dir := os.Args[4]
		p, err := ReadPlan(activePath(Plan{Dir: dir}))
		if err != nil {
			panic(err)
		}
		var conf struct {
			URL string `json:"database_url"`
		}
		if ok, err := update.Load(filepath.Join(dir, "manager.json"), &conf); !ok || err != nil {
			panic("missing Manager config")
		}
		configureReferenceManager("chain", true)
		build := update.Build{Version: p.Version, Commit: p.Source, Number: 202611080101, Channel: update.Release}
		if ok, err := AdmitManagerStartup(context.Background(), dir, build, conf.URL); !ok || err != nil {
			panic(fmt.Sprintf("guardian startup: %v", err))
		}
		os.Exit(0)
	}
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	f, err := os.Open(exe)
	if err != nil {
		panic(err)
	}
	_, err = f.Seek(-int64(len(candidateStamp)), io.SeekEnd)
	if err != nil {
		panic(err)
	}
	stamp, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		panic(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runReferenceManager(ctx, os.Args[4], scenario, string(stamp) == candidateStamp); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func referenceManagerRegistry(scenario string) upgrade.Registry {
	var registry upgrade.Registry
	unit := db.ControlledMigration{
		Track: db.ManagerMigrationTrack(), ID: "reference_manager_split", FromGeneration: 1,
		Transform: func(ctx context.Context, tx db.MigrationSQL) error {
			// Real workers and the launchd candidate set their deadline between process start and this migration.
			at, ok := ctx.Deadline()
			drill := os.Getenv(managerDrill)
			limit := releasedCandidateLimit
			if drill != "" && drill != "chain" {
				limit = controlledStartupWait - upgrade.CutoverStartupReserve
			}
			if !ok || time.Until(at) > limit || drill != "" && at.Before(referenceProcessStart.Add(limit)) {
				return fmt.Errorf("candidate deadline %v, expected a %s cutover limit", at, limit)
			}
			_, err := tx.Exec(ctx, `CREATE TABLE reference_details (id int PRIMARY KEY REFERENCES reference_entries(id), label text NOT NULL);
				INSERT INTO reference_details SELECT id, label FROM reference_entries;
				ALTER TABLE reference_entries DROP COLUMN label`)
			return err
		},
		Assert: func(ctx context.Context, tx db.MigrationSQL) error {
			if scenario == "commit_unknown" {
				return errors.New("fixture assertion failure after may_commit")
			}
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM reference_details`).Scan(&n); err != nil || n != 2 {
				return fmt.Errorf("split has %d rows, expected both shutdown and initial rows: %v", n, err)
			}
			return nil
		},
	}
	if err := registry.RegisterMigration(upgrade.NewMigrationUnit(unit, true)); err != nil {
		panic(err)
	}
	if scenario == "chain" {
		finish := db.ControlledMigration{
			Track: db.ManagerMigrationTrack(), ID: "reference_manager_finish", FromGeneration: 2,
			Transform: func(ctx context.Context, tx db.MigrationSQL) error {
				_, err := tx.Exec(ctx, `ALTER TABLE reference_details ADD COLUMN ready boolean NOT NULL DEFAULT true`)
				return err
			},
			Assert: func(ctx context.Context, tx db.MigrationSQL) error {
				var separate bool
				err := tx.QueryRow(ctx, `SELECT xmin::text <> pg_current_xact_id()::text FROM schema_migrations
					WHERE part = 'upgrade:manager' AND version = -2`).Scan(&separate)
				if err == nil && !separate {
					return errors.New("Manager steps shared one transaction")
				}
				return err
			},
		}
		if err := registry.RegisterMigration(upgrade.NewMigrationUnit(finish, true)); err != nil {
			panic(err)
		}
	}
	return registry
}

func useReferenceManager(t *testing.T, scenario string) {
	t.Helper()
	policy, registry, compatibility := standalonePublishedPolicy, standaloneRegistry, standaloneCompatibility
	t.Cleanup(func() {
		standalonePublishedPolicy, standaloneRegistry, standaloneCompatibility = policy, registry, compatibility
	})
	configureReferenceManager(scenario, true)
}

func configureReferenceManager(scenario string, candidate bool) {
	standalonePublishedPolicy = func() (json.RawMessage, error) {
		if scenario == "chain" {
			return json.RawMessage(`{"format":1,"manager_from_generation":2}`), nil
		}
		return json.RawMessage(`{"format":1,"manager_from_generation":1}`), nil
	}
	standaloneRegistry = func() upgrade.Registry { return referenceManagerRegistry(scenario) }
	if candidate && scenario != "candidate_window_refused" {
		standaloneCompatibility = func(track db.MigrationTrack) db.CompatibilityPolicy {
			p := referenceManagerCompatibility(track)
			if scenario == "chain" {
				p.Read = db.GenerationRange{Min: 3, Max: 3}
				p.Write = p.Read
			}
			return p
		}
	}
}

func referenceManagerCompatibility(track db.MigrationTrack) db.CompatibilityPolicy {
	p := db.CurrentCompatibility(track)
	p.Read = db.GenerationRange{Min: 2, Max: 2}
	p.Write = p.Read
	return p
}

func runReferenceManager(ctx context.Context, dir, scenario string, candidate bool) error {
	if candidate && os.Getenv(launcherWaitEnv) != controlledStartupWait.String() {
		return fmt.Errorf("candidate did not receive the launcher's %s wait", controlledStartupWait)
	}
	// The chain drill models an earlier launcher that passed its identity but did not announce a wait.
	if candidate && scenario == "chain" {
		if err := os.Unsetenv(launcherWaitEnv); err != nil {
			return err
		}
	}
	target := referenceManagerTarget(candidate)
	build := developmentBuild(&DevelopmentImage{Target: target})
	configureReferenceManager(scenario, candidate)
	return RunDevelopment(ctx, dir, build, os.Stderr, func(ctx context.Context) error {
		raw, err := os.ReadFile(filepath.Join(dir, "manager.json"))
		if err != nil {
			return err
		}
		var cfg struct {
			DatabaseURL string `json:"database_url"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return err
		}
		if _, err := AdmitManagerStartup(ctx, dir, build, cfg.DatabaseURL); err != nil {
			return err
		}
		if candidate && scenario == "post_commit_startup_failure" {
			return errors.New("fixture startup failure after PostgreSQL committed")
		}
		policy := db.CurrentCompatibility(db.ManagerMigrationTrack())
		sql := `SELECT string_agg(label, ',' ORDER BY id) FROM reference_entries`
		if candidate {
			policy = standaloneCompatibility(db.ManagerMigrationTrack())
			sql = `SELECT string_agg(d.label, ',' ORDER BY e.id) FROM reference_entries e JOIN reference_details d USING (id)`
		}
		if err := db.RequireMigrationCompatibility(ctx, cfg.DatabaseURL, policy); err != nil {
			return err
		}
		conn, err := pgx.Connect(ctx, cfg.DatabaseURL)
		if err != nil {
			return err
		}
		defer conn.Close(context.Background())
		var next DevelopmentImage
		offer := filepath.Join(dir, "fixture-offer.json")
		if found, err := update.Load(offer, &next); err != nil {
			return err
		} else if found && !candidate {
			active, err := db.Attach(ctx, cfg.DatabaseURL, db.ManagerSet)
			if err != nil {
				return err
			}
			admitted, err := next.PreflightStandalone(ctx, dir, active)
			active.Close()
			if err != nil {
				return err
			}
			if admitted {
				if err := os.Remove(offer); err != nil {
					return err
				}
				// The shutdown write must be in the stopped snapshot, including when the old DB is restored.
				if _, err := conn.Exec(ctx, `INSERT INTO reference_entries VALUES (2, 'second', 'shutdown') ON CONFLICT DO NOTHING`); err != nil {
					return err
				}
				return &next
			}
		}
		var data string
		if err := conn.QueryRow(ctx, sql).Scan(&data); err != nil {
			return err
		}
		role := "previous"
		if candidate {
			role = "candidate"
		}
		if err := update.Save(filepath.Join(dir, "served-"+role+".json"), data); err != nil {
			return err
		}
		if candidate {
			if err := DevelopmentReady(dir, build, target); err != nil {
				return err
			}
			<-ctx.Done()
		}
		return nil
	})
}

func TestDevelopmentRetryBackoff(t *testing.T) {
	now := time.Unix(0, 0).UTC()
	var retry developmentRetry
	delays := []time.Duration{20 * time.Second, 2 * time.Minute, 12 * time.Minute, 72 * time.Minute, 6 * time.Hour, 6 * time.Hour}
	for n, want := range delays {
		retry = retry.next("a", retryAfterStop, now)
		if got := retry.Until.Sub(now); got != want {
			t.Fatalf("stop %d: delay %v, want %v", n+1, got, want)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 10000).Draw(t, "previous failures")
		r := developmentRetry{SHA256: "a", PostStopFailures: n}
		first := r.next("a", retryAfterStop, now)
		second := first.next("a", retryAfterStop, now)
		if second.Until.Before(first.Until) || second.Until.Sub(now) > 6*time.Hour || second.PostStopFailures != n+2 {
			t.Fatalf("backoff after %d failures: %+v then %+v", n, first, second)
		}
		other := second.next("b", retryAfterStop, now)
		if other.SHA256 != "b" || other.PostStopFailures != 1 || other.Until.Sub(now) != 20*time.Second {
			t.Fatalf("new digest inherited backoff: %+v", other)
		}
	})
}

func TestDevelopmentRetryCompatibility(t *testing.T) {
	type oldRetry struct {
		SHA256 string    `json:"sha256"`
		Until  time.Time `json:"until"`
	}
	old := oldRetry{SHA256: strings.Repeat("a", 64), Until: time.Unix(100, 0).UTC()}
	current := developmentRetry{SHA256: old.SHA256, Until: old.Until, PostStopFailures: 3}
	t.Run("old reads new", func(t *testing.T) {
		path := developmentRetryPath(t.TempDir())
		if err := update.Save(path, current); err != nil {
			t.Fatal(err)
		}
		var got oldRetry
		if ok, err := update.Load(path, &got); !ok || err != nil || got != old {
			t.Fatalf("old reader got %+v, %v", got, err)
		}
	})
	t.Run("new reads old", func(t *testing.T) {
		path := developmentRetryPath(t.TempDir())
		if err := update.Save(path, old); err != nil {
			t.Fatal(err)
		}
		var got developmentRetry
		want := developmentRetry{SHA256: old.SHA256, Until: old.Until}
		if ok, err := update.Load(path, &got); !ok || err != nil || got != want {
			t.Fatalf("new reader got %+v, %v", got, err)
		}
	})
}

func requireDevelopmentRetry(t *testing.T, dir, digest string, failures int, start time.Time, delay time.Duration) developmentRetry {
	t.Helper()
	var retry developmentRetry
	if ok, err := update.Load(developmentRetryPath(dir), &retry); !ok || err != nil ||
		retry.SHA256 != digest || retry.PostStopFailures != failures || !time.Now().Before(retry.Until) ||
		retry.Until.Before(start.Add(delay)) || retry.Until.After(time.Now().Add(delay)) {
		t.Fatalf("retry after %d stops, want delay %v, got %+v, %v", failures, delay, retry, err)
	}
	return retry
}

func TestReferenceStandaloneManagerSplitTableRecovery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the reference process fixture stamps ELF executables")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires a disposable PostgreSQL cluster")
	}
	requireManagerDrillClients(t, base)
	t.Setenv(launcherWaitEnv, "5m") // The launcher must replace an inherited value.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(t.TempDir(), "candidate")
	if err := copyExclusive(exe, next); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(next, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(candidateStamp)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"complete", "chain", "precommit_backup_failure", "external_writer", "candidate_window_refused", "post_commit_startup_failure", "commit_unknown"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(managerDrill, name)
			t.Setenv("GORACE", "atexit_sleep_ms=0")
			workingPath := os.Getenv("PATH")
			if name == "precommit_backup_failure" {
				tools := t.TempDir()
				// The metadata-only preflight probe must succeed so the failure still happens at the real backup,
				// after writers stop; the full dump then fails.
				script := "#!/bin/sh\nfor arg in \"$@\"; do\n  case \"$arg\" in\n    --exclude-schema=*) exit 0 ;;\n  esac\ndone\nexit 17\n"
				if err := os.WriteFile(filepath.Join(tools, "pg_dump"), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", tools+string(os.PathListSeparator)+workingPath)
			}
			dir := t.TempDir()
			url := prepareManagerDrillDB(t, base)
			var writer *pgx.Conn
			if name == "external_writer" {
				writer, err = pgx.Connect(t.Context(), url)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Close(t.Context())
			}
			if err := update.Save(filepath.Join(dir, "manager.json"), map[string]string{"id": "work", "database_url": url}); err != nil {
				t.Fatal(err)
			}
			key := filepath.Join(dir, managerconf.SecretKey)
			if err := os.WriteFile(key, []byte("reference key"), 0600); err != nil {
				t.Fatal(err)
			}
			// The host's Hub is still confirming. The Manager's package trial is authorized by its own journal.
			hubHome := t.TempDir()
			t.Setenv("PERSONA_HOME", hubHome)
			pending := update.PendingPath(filepath.Join(hubHome, "update"))
			if err := os.MkdirAll(filepath.Dir(pending), 0700); err != nil {
				t.Fatal(err)
			}
			if err := update.Save(pending, update.Pending{ControlledReady: true, ToBuild: referenceManagerTarget(true).Build}); err != nil {
				t.Fatal(err)
			}
			systemd := update.Build{Version: "service", Number: 1}
			previous := stageReferenceManager(t, dir, exe, false)
			candidate := stageReferenceManager(t, dir, next, true)
			declaration := json.RawMessage(`{"format":1,"manager_from_generation":1}`)
			if name == "chain" {
				declaration = json.RawMessage(`{"format":1,"manager_from_generation":2}`)
			}
			candidate.FromGeneration, err = ManagerCutoverGeneration(declaration)
			if err != nil {
				t.Fatal(err)
			}
			s := developmentState{Launcher: "service/1/", Current: previous}
			if err := update.Save(developmentStatePath(dir), s); err != nil {
				t.Fatal(err)
			}
			if err := update.Save(filepath.Join(dir, "fixture-offer.json"), candidate); err != nil {
				t.Fatal(err)
			}
			run := func(ctx context.Context) error {
				return RunDevelopment(ctx, dir, systemd, os.Stderr, func(context.Context) error {
					return errors.New("the installed launcher must only supervise the selected workers")
				})
			}
			state := managerInstallState(dir)
			trace := cutovertrace.Open("mgr_ref_" + name)
			defer trace.Close()
			switch name {
			case "complete", "chain":
				verifyReferenceCandidate(t, dir, true, run)
				if name == "chain" {
					assertManagerChain(t, state, url)
				}
				trace.CheckpointSeed(cutovertrace.State{
					Site: "Solo", Phase: "resolved", Image: "new", Run: "end", Receipt: "none",
				})
				verifyReferenceCandidate(t, dir, false, run)
				// A later startup failure must not turn the launcher or the generation-1 worker into a fallback.
				if err := os.Remove(candidate.binary(dir)); err != nil {
					t.Fatal(err)
				}
				if err := run(t.Context()); !errors.Is(err, upgrade.ErrInstallState) {
					t.Fatalf("damaged compatible worker restored an incompatible program: %v", err)
				}
			case "precommit_backup_failure", "external_writer", "candidate_window_refused":
				start := time.Now()
				if err := run(t.Context()); err != nil {
					t.Fatal(err)
				}
				requireReferenceServing(t, dir, "previous")
				if status, err := state.Inspect(); err != nil || status.Phase() != upgrade.NoAttempt() {
					t.Fatalf("pre-commit failure did not resolve rollback: %v, %v", status.Phase(), err)
				}
				trace.CheckpointSeed(cutovertrace.State{
					Site: "Solo", Phase: "resolved", Image: "old", Run: "end", Receipt: "rollback",
				})
				if tried, err := DevelopmentTried(dir, candidate.Target); tried || err != nil {
					t.Fatalf("pre-commit failure blacklisted the candidate: tried=%t err=%v", tried, err)
				}
				if name == "candidate_window_refused" {
					break // the previous Manager is serving on the original database
				}
				retry := requireDevelopmentRetry(t, dir, candidate.SHA256, 1, start, 20*time.Second)
				offer := filepath.Join(dir, "fixture-offer.json")
				if name == "precommit_backup_failure" {
					// Restart the supervisor with the same offer and the backup still broken.
					retry.Until = time.Now().Add(-time.Second)
					if err := update.Save(developmentRetryPath(dir), retry); err != nil {
						t.Fatal(err)
					}
					if err := update.Save(offer, candidate); err != nil {
						t.Fatal(err)
					}
					start = time.Now()
					if err := run(t.Context()); err != nil {
						t.Fatal(err)
					}
					retry = requireDevelopmentRetry(t, dir, candidate.SHA256, 2, start, 2*time.Minute)
					if tried, err := DevelopmentTried(dir, candidate.Target); tried || err != nil {
						t.Fatalf("repeated failure blacklisted the candidate: tried=%t err=%v", tried, err)
					}
				}
				t.Setenv("PATH", workingPath)
				if writer != nil {
					if err := writer.Close(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				if err := update.Save(offer, candidate); err != nil {
					t.Fatal(err)
				}
				if err := run(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(offer); err != nil {
					t.Fatalf("the next poll stopped the previous Manager for the same digest: %v", err)
				}
				retry.Until = time.Now().Add(-time.Second)
				if err := update.Save(developmentRetryPath(dir), retry); err != nil {
					t.Fatal(err)
				}
				verifyReferenceCandidate(t, dir, true, run)
			default:
				if err := run(t.Context()); !errors.Is(err, upgrade.ErrInstallState) {
					t.Fatalf("post-boundary trial: %v", err)
				}
				phase := upgrade.RecoveryBlocked()
				if name == "commit_unknown" {
					phase = upgrade.CommitUnknown()
				}
				status, err := state.Inspect()
				if err != nil || status.Phase() != phase {
					t.Fatalf("state %v, error %v, want %v", status.Phase(), err, phase)
				}
				trace.CheckpointSeed(cutovertrace.State{
					Site: "Solo", Phase: phase.String(), Run: "off",
				})
				if tried, err := DevelopmentTried(dir, candidate.Target); !tried || err != nil {
					t.Fatalf("failed post-fence trial was not recorded: tried=%t err=%v", tried, err)
				}
				if err := run(t.Context()); !errors.Is(err, upgrade.ErrInstallState) {
					t.Fatalf("restarted supervisor bypassed recovery: %v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "served-previous.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("previous worker ran while fenced: %v", err)
				}
				restoreReferenceManager(t, base, dir, state, status, previous.binary(dir))
				if err := run(t.Context()); err != nil {
					t.Fatal(err)
				}
				requireReferenceServing(t, dir, "previous")
			}
			if _, err := os.Stat(pending); err != nil {
				t.Fatalf("Manager touched the Hub's marker: %v", err)
			}
		})
	}
}

func prepareManagerDrillDB(t *testing.T, base string) string {
	t.Helper()
	url, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if url == base {
		t.Skip("requires a role that can create and rename disposable databases")
	}
	database, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `CREATE TABLE reference_entries (id int PRIMARY KEY, body text NOT NULL, label text NOT NULL);
			INSERT INTO reference_entries VALUES (1, 'first', 'initial')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return url
}

func stageReferenceManager(t *testing.T, dir, path string, candidate bool) *DevelopmentImage {
	t.Helper()
	image, err := StageDevelopment(dir, path, referenceManagerTarget(candidate))
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func requireManagerDrillClients(t *testing.T, base string) {
	t.Helper()
	if err := backup.CheckControlledClients(); err != nil {
		t.Skipf("requires PostgreSQL client tools: %v", err)
	}
	conn, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var server int
	if err := conn.QueryRow(t.Context(), `SELECT current_setting('server_version_num')::int / 10000`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "pg_dump", "--version").Output()
	var client int
	if _, scan := fmt.Sscanf(string(out), "pg_dump (PostgreSQL) %d", &client); err != nil || scan != nil || client < server {
		t.Skipf("requires pg_dump for PostgreSQL %d or newer", server)
	}
}

func requireReferenceServing(t *testing.T, dir, role string) {
	t.Helper()
	var data string
	path := filepath.Join(dir, "served-"+role+".json")
	if found, err := update.Load(path, &data); err != nil || !found || data != "initial,shutdown" {
		t.Fatalf("%s served %q, found %v, error %v", role, data, found, err)
	}
}

func verifyReferenceCandidate(t *testing.T, dir string, promote bool, run func(context.Context) error) {
	t.Helper()
	path := filepath.Join(dir, "served-candidate.json")
	if !promote {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		var s developmentState
		_, err := update.Load(developmentStatePath(dir), &s)
		_, statErr := os.Stat(path)
		if err == nil && s.RequiresCurrent && s.Current != nil && s.Current.Target == referenceManagerTarget(true) && statErr == nil {
			status, err := managerInstallState(dir).Inspect()
			if err == nil && status.Phase() == upgrade.NoAttempt() {
				break
			}
		}
		select {
		case err := <-done:
			t.Fatalf("candidate did not serve: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	requireReferenceServing(t, dir, "candidate")
	cancel()
	<-done
}

func restoreReferenceManager(t *testing.T, base, dir string, state upgrade.InstallState, status upgrade.InstallStatus, previous string) {
	t.Helper()
	root, _, _ := status.Intent().RecoveryMaterial()
	var manifest struct {
		Programs  []struct{ Path, Target string }
		Files     []backup.FileEntry `json:"files"`
		Databases []struct {
			Part    string `json:"part"`
			Parked  string `json:"parked_database"`
			Park    string `json:"park_command"`
			Restore string `json:"restore_command"`
		} `json:"databases"`
	}
	b, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &manifest); err != nil || len(manifest.Programs) != 1 || manifest.Programs[0].Target != previous ||
		len(manifest.Databases) != 1 || manifest.Databases[0].Part != "manager" || !strings.Contains(manifest.Databases[0].Restore, "pg_restore") {
		t.Fatalf("invalid standalone recovery manifest: %v", err)
	}
	d := manifest.Databases[0]
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if conn, err := pgx.Connect(ctx, base); err == nil {
			_, _ = conn.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{d.Parked}.Sanitize())
			_ = conn.Close(ctx)
		}
	})
	for _, command := range []string{d.Park, d.Restore} {
		out, err := exec.CommandContext(t.Context(), "sh", "-c", command).CombinedOutput()
		if err != nil {
			t.Fatalf("manifest restore step failed: %v, %s", err, out)
		}
	}
	key := filepath.Join(dir, managerconf.SecretKey)
	if err := os.WriteFile(key, []byte("unusable key"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, entry := range manifest.Files {
		name, local := strings.CutPrefix(entry.Path, "runtime/")
		if !local {
			continue
		}
		source := filepath.Join(root, entry.Path)
		sum, err := hashFile(source)
		if err != nil || sum != entry.SHA256 {
			t.Fatalf("bad recovery material %s: %v", name, err)
		}
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if restored, err := os.ReadFile(key); err != nil || string(restored) != "reference key" {
		t.Fatalf("manifest did not restore the previous key: %v", err)
	}
	program := filepath.Join(root, manifest.Programs[0].Path)
	before, err := hashFile(previous)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("later build"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := update.Restore(previous, program); err != nil {
		t.Fatal(err)
	}
	if after, err := hashFile(previous); err != nil || after != before {
		t.Fatalf("snapshot did not restore the previous worker: %v", err)
	}
	evidence := t.TempDir()
	if err := os.Rename(state.DiagnosticPath(), filepath.Join(evidence, "attempt.json")); err != nil {
		t.Fatal(err)
	}
}
