package hub

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

const (
	cutoverPrevious = "persona-cutover-drill-build-1"
	cutoverNext     = "persona-cutover-drill-build-2"
	cutoverToken    = "cutover-drill-access"
	cutoverFixture  = "PERSONA_CUTOVER_DRILL_CANDIDATE"
	cutoverPolicy   = "PERSONA_CUTOVER_DRILL_POLICY"
)

func referenceBuild(stamp string) update.Build {
	if stamp == cutoverNext {
		b := update.Make("v2.0.0", update.Release, "202611021501", "")
		b.Commit = strings.Repeat("a", 40)
		return b
	}
	b := update.Make("v1.0.0", update.Release, "202611021500", "")
	b.Commit = strings.Repeat("a", 40)
	return b
}

// runCutoverFixture dispatches the stamped previous program and the candidate's launcher. Both run the actual Hub
// and Edge entry points. The child uses the database compatibility and installation gates of a built-in Manager.
func runCutoverFixture() (int, bool) {
	if len(os.Args) < 2 {
		return 0, false
	}
	version := os.Getenv(cutoverFixture)
	if version != cutoverNext && !isDrillPreviousProgram() {
		return 0, false
	}
	build := referenceBuild(version)
	var err error
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	hubCutoverRegistry, hubCutoverPolicy = referenceSplitRegistry, func() (json.RawMessage, error) { return []byte(os.Getenv(cutoverPolicy)), nil }
	hubCutoverCompatibility = referenceSplitCompatibility
	assistantCommand = func(ctx context.Context) (*exec.Cmd, error) {
		program, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return exec.CommandContext(ctx, program, "assistant"), nil
	}
	switch os.Args[1] {
	case "version":
		fmt.Printf("%s\nchannel %s, build %d\n", build.Version, build.Channel, build.Number)
	case "hub":
		switch os.Args[2] {
		case "preflight":
			err = installupgrade.ServeHubPreflightWithRegistry(ctx, os.Stdin, os.Stdout, build.Number,
				[]byte(os.Getenv(cutoverPolicy)), referenceSplitRegistry(), referenceSplitCompatibility)
		case "run":
			err = Serve(ctx, build)
		case "slot":
			err = RunSlot(ctx, build)
		default:
			err = errors.New("unknown reference Hub command")
		}
	case "assistant":
		err = runReferenceManager(ctx, stop, build)
	case "update-watch":
		var p update.Pending
		ok, loadErr := update.Load(os.Args[2], &p)
		if loadErr != nil || !ok {
			err = loadErr
			break
		}
		state := installState(filepath.Dir(os.Args[2]))
		err = update.Watch(ctx, &http.Client{Timeout: time.Second}, p, os.Args[2], time.Now().Add(30*time.Second),
			100*time.Millisecond, func() error { return state.CheckRollback(p.ControlledAttempt) }, func() error {
				return state.RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) })
			},
			func() error { return errors.New("the candidate failed to confirm in the reference drill") })
	default:
		err = errors.New("unknown reference program command")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, true
	}
	return 0, true
}

func isDrillPreviousProgram() bool {
	program, err := os.Open(os.Args[0])
	if err != nil {
		return false
	}
	defer program.Close()
	var stamp [len(cutoverPrevious)]byte
	if _, err := program.Seek(-int64(len(stamp)), io.SeekEnd); err != nil {
		return false
	}
	_, err = io.ReadFull(program, stamp[:])
	return err == nil && string(stamp[:]) == cutoverPrevious
}

// A breaking consumer declares an additive prerequisite, the transform, and an assertion. All three tables and
// the generation receipt change in the same transaction. Only the candidate composes these test units.
func referenceSplitRegistry() installupgrade.Registry {
	var registry installupgrade.Registry
	for _, spec := range []struct {
		track         db.MigrationTrack
		prerequisites []string
	}{{db.HubMigrationTrack(), nil}, {db.ManagerMigrationTrack(), []string{"0428_manager_moved.sql"}}} {
		unit := installupgrade.NewMigrationUnit(db.ControlledMigration{
			Track: spec.track, ID: "split-drill-entries", FromGeneration: db.CurrentCompatibility(spec.track).Write.Max,
			RequiredMigrations: spec.prerequisites,
			Transform: func(ctx context.Context, sql db.MigrationSQL) error {
				_, err := sql.Exec(ctx, `CREATE TABLE upgrade_drill_headers (id int PRIMARY KEY);
					CREATE TABLE upgrade_drill_bodies (id int PRIMARY KEY REFERENCES upgrade_drill_headers, body text NOT NULL);
					INSERT INTO upgrade_drill_headers SELECT id FROM upgrade_drill_entries;
					INSERT INTO upgrade_drill_bodies SELECT id, body FROM upgrade_drill_entries;
					DROP TABLE upgrade_drill_entries`)
				return err
			},
			Assert: func(ctx context.Context, sql db.MigrationSQL) error {
				var count int
				if err := sql.QueryRow(ctx, `SELECT count(*) FROM upgrade_drill_headers JOIN upgrade_drill_bodies USING (id)`).Scan(&count); err != nil {
					return err
				}
				if count == 0 || (spec.track == db.ManagerMigrationTrack() && os.Getenv("PERSONA_CUTOVER_DRILL_ASSERT") == "fail") {
					return errors.New("split-table assertion failed")
				}
				return nil
			},
		}, true)
		if err := registry.RegisterMigration(unit); err != nil {
			panic(err)
		}
	}
	return registry
}

func referenceSplitCompatibility(track db.MigrationTrack) db.CompatibilityPolicy {
	p := db.CurrentCompatibility(track)
	p.Read.Max, p.Write.Max = p.Read.Max+1, p.Write.Max+1
	if track == db.ManagerMigrationTrack() {
		p.Read.Min, p.Write.Min = 2, 2
	}
	return p
}

func runReferenceManager(ctx context.Context, stop context.CancelFunc, build update.Build) error {
	stdin := bufio.NewReader(os.Stdin)
	token, err := stdin.ReadString('\n')
	if err != nil {
		return err
	}
	cfg, err := runningHubConfig()
	if err != nil {
		return err
	}
	if err := installupgrade.InstallStateAt(cfg.dir).AdmitBuiltin(build.Number); err != nil {
		return err
	}
	target, err := controlledDatabaseTarget(cfg, "manager")
	if err != nil {
		return err
	}
	compatibility := db.CurrentCompatibility(db.ManagerMigrationTrack())
	table := "upgrade_drill_entries"
	if build.Version == "v2.0.0" {
		compatibility = referenceSplitCompatibility(db.ManagerMigrationTrack())
		table = "upgrade_drill_bodies"
	}
	d, err := db.Open(ctx, target.URL, db.ManagerSet, db.WithMigrationCompatibility(compatibility))
	if err != nil {
		return err
	}
	defer d.Close()
	var data string
	if err := d.QueryRow(ctx, "SELECT string_agg(body, ',' ORDER BY id) FROM "+table).Scan(&data); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cfg.dir, "manager-"+build.Version), []byte(data), 0o600); err != nil {
		return err
	}
	go func() { _, _ = io.Copy(io.Discard, stdin); stop() }()
	client := &bus.Client{Hub: managerconf.LocalHubURL(cfg.Listen), Token: strings.TrimSpace(token), HelloMethod: busHello,
		HelloParams: func() any { return busManagerHello{ID: busAssistant, Version: build.Version, Deploy: "child"} }}
	if err := client.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	if table == "upgrade_drill_entries" {
		// This write happens on shutdown, after the old Hub accepted the update and closed admission.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return d.Transaction(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO upgrade_drill_entries VALUES (2, 'last') ON CONFLICT DO NOTHING`)
			return err
		})
	}
	return nil
}

type drillManifest struct {
	FromVersion string             `json:"from_version"`
	ToVersion   string             `json:"to_version"`
	Files       []backup.FileEntry `json:"files"`
	Previous    []string           `json:"previous_programs"`
	Databases   []struct {
		Part     string `json:"part"`
		Identity string `json:"identity"`
		Parked   string `json:"parked_database"`
		From     int64  `json:"from_generation"`
		To       int64  `json:"to_generation"`
		Park     string `json:"park_command"`
		Restore  string `json:"restore_command"`
	} `json:"databases"`
}

func TestReferenceHubBuiltinSplitTableCutover(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the process fixture stamps ELF executables")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required for the PostgreSQL recovery drill")
	}
	if err := backup.CheckControlledClients(); err != nil {
		t.Skipf("the PostgreSQL client tools are required: %v", err)
	}
	requireDrillClients(t, base)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	previous := append(binary, cutoverPrevious...)

	for _, tc := range []struct {
		name                                string
		hub, dumpFails, assertFails, noEdge bool
	}{
		{name: "completed"},
		{name: "completed_without_edge", noEdge: true},
		{name: "backup_failure_rolls_back", dumpFails: true},
		{name: "assertion_failure_leaves_commit_unknown", assertFails: true},
		{name: "committed_restore_starts_previous_program", hub: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Publishing a launcher keeps the release fixture small even when the test program has race instrumentation.
			// The launcher execs the candidate Hub in the same process that the real Edge or Watchdog starts.
			launcher := []byte("#!/bin/sh\nexport " + cutoverFixture + "=" + cutoverNext + " GORACE=atexit_sleep_ms=0\nexport " +
				cutoverPolicy + "='" + drillRequirements(tc.hub) + "'\nexec '" + strings.ReplaceAll(exe, "'", "'\"'\"'") + "' \"$@\"\n")
			digest := fmt.Sprintf("%x", sha256.Sum256(launcher))
			runSplitTableDrill(t, base, previous, gz(launcher), digest, tc.hub, tc.dumpFails, tc.assertFails, tc.noEdge)
		})
	}
}

func requireDrillClients(t *testing.T, base string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var pgMajor int
	if err := conn.QueryRow(t.Context(), "SELECT current_setting('server_version_num')::int / 10000").Scan(&pgMajor); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "pg_dump", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	var dumpMajor int
	if _, err := fmt.Sscanf(string(out), "pg_dump (PostgreSQL) %d", &dumpMajor); err != nil || dumpMajor < pgMajor {
		t.Skipf("drill needs pg_dump for PostgreSQL %d or newer, found %q", pgMajor, strings.TrimSpace(string(out)))
	}
}

func runSplitTableDrill(t *testing.T, base string, previous, compressed []byte, digest string, includeHub, dumpFails, assertFails, noEdge bool) {
	t.Helper()
	policy := db.CurrentCompatibility(db.HubMigrationTrack())
	policy.Write.Min = policy.Write.Max
	hubURL, hubID := drillDatabase(t, base, db.HubSet, db.WithMigrationCompatibility(policy))
	managerURL, managerID := drillDatabase(t, base, db.ManagerSet)
	root, err := os.MkdirTemp("", "cutover-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	target := filepath.Join(root, "bin", "personad")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, previous, 0o700); err != nil {
		t.Fatal(err)
	}
	address := drillAddress(t)
	source := drillPublisher(t, includeHub, compressed, digest)
	config, err := json.Marshal(map[string]any{
		"listen": address, "public_url": "http://" + address, "token": cutoverToken, "database_url": hubURL,
		"update": map[string]any{"url": source + "/dl"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hub.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, managerconf.SecretKey), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := managerconf.WriteOwnDatabase(root, managerconf.OwnDatabase{Name: db.DatabaseName(managerURL), Moved: time.Now()}); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + root, "PERSONA_HOME=" + root, "PATH=" + os.Getenv("PATH"), "GORACE=atexit_sleep_ms=0"}
	if noEdge {
		env = append(env, "PERSONA_HUB_EDGE=0")
	}
	if dumpFails {
		bindir := filepath.Join(root, "blocked-dump")
		if err := os.Mkdir(bindir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bindir, "pg_dump"), []byte("#!/bin/sh\nexit 17\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		env[2] = "PATH=" + bindir + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	if assertFails {
		env = append(env, "PERSONA_CUTOVER_DRILL_ASSERT=fail")
	}
	client := &http.Client{Timeout: updateRequestLimit + 10*time.Second}
	httpBase := "http://" + address
	run := startDrillProgram(t, target, env)
	waitDrillBuild(t, client, httpBase, referenceBuild(cutoverPrevious).Number, true)
	waitDrillFile(t, filepath.Join(root, "manager-v1.0.0"), "first")
	drillRequest(t, client, httpBase+"/api/v1/hub/update/check", `{}`)
	drillRequest(t, client, httpBase+"/api/v1/hub/update", `{"now":true}`)
	state := installupgrade.InstallStateAt(root)
	if dumpFails {
		waitDrill(t, func() bool {
			_, err := os.Stat(update.RolledBackPath(filepath.Join(root, "update")))
			if err == nil {
				return true
			}
			raw, _ := readDrillGET(client, httpBase+"/api/v1/hub/update")
			return bytes.Contains(raw, []byte(`"rolled_back"`))
		})
		waitDrillBuild(t, client, httpBase, referenceBuild(cutoverPrevious).Number, true)
		waitDrillFile(t, filepath.Join(root, "manager-v1.0.0"), "first,last")
		if status, err := state.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
			t.Fatalf("rollback left an active intent: %s %v", status.Phase(), err)
		}
		if manifests, _ := filepath.Glob(filepath.Join(state.BackupRoot(), "*", "manifest.json")); len(manifests) != 0 {
			t.Fatalf("published %d incomplete archives", len(manifests))
		}
		return
	}

	if !includeHub && !assertFails {
		waitDrillBuild(t, client, httpBase, referenceBuild(cutoverNext).Number, true)
		waitDrillFile(t, filepath.Join(root, "manager-v2.0.0"), "first,last")
		if status, err := state.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
			t.Fatalf("confirmation left an active intent: %s %v", status.Phase(), err)
		}
		manifest, _ := readDrillManifest(t, state.BackupRoot())
		checkDrillDatabases(t, manifest, map[string]string{"manager": managerID})
		d, err := db.Attach(t.Context(), managerURL, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		ledger, err := db.ReadMigrationLedger(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		receipt, ok := ledger.Receipt(db.ManagerMigrationTrack(), "split-drill-entries")
		if !ok || receipt.Generation != 2 {
			t.Fatalf("receipt = %+v, %t", receipt, ok)
		}
		return
	}

	run.waitExit(t)
	status, err := state.Inspect()
	wantPhase := installupgrade.Committed()
	if assertFails {
		wantPhase = installupgrade.CommitUnknown()
	}
	if err != nil || status.Phase() != wantPhase {
		t.Fatalf("expected %s, got %s: %v", wantPhase, status.Phase(), err)
	}
	if verdict, err := state.ClaimRollback(status.AttemptID()); err != nil || verdict != installupgrade.RollbackBlocked() {
		t.Fatalf("old program rollback was permitted: %v %v", verdict, err)
	}
	manifest, destination := readDrillManifest(t, state.BackupRoot())
	expected := map[string]string{"manager": managerID}
	if includeHub {
		expected["hub"] = hubID
	}
	checkDrillDatabases(t, manifest, expected)
	if assertFails {
		checkDrillOldRows(t, managerURL)
		return
	}

	// Try the previous Hub while the fence is still active. It must refuse before opening or serving its database.
	refused := exec.CommandContext(t.Context(), target+".prev", "hub", "run")
	refused.Env = append(env, "PERSONA_HUB_EDGE=0")
	if out, err := refused.CombinedOutput(); err == nil || !bytes.Contains(out, []byte(installupgrade.ErrInstallState.Error())) {
		t.Fatalf("previous program accepted before restore: %v %s", err, out)
	}
	restoreDrill(t, base, root, target, destination, manifest)
	assertDrillShutdownEvent(t, hubURL)
	checkDrillOldRows(t, managerURL)
	if err := os.Remove(filepath.Join(root, "manager-v1.0.0")); err != nil {
		t.Fatal(err)
	}
	startDrillProgram(t, target, env)
	waitDrillBuild(t, client, httpBase, referenceBuild(cutoverPrevious).Number, true)
	waitDrillFile(t, filepath.Join(root, "manager-v1.0.0"), "first,last")
}

func drillRequirements(includeHub bool) string {
	if includeHub {
		return fmt.Sprintf(`{"format":1,"hub_from_generation":%d,"manager_from_generation":1}`, db.CurrentCompatibility(db.HubMigrationTrack()).Write.Max)
	}
	return `{"format":1,"manager_from_generation":1}`
}

func drillPublisher(t *testing.T, includeHub bool, compressed []byte, digest string) string {
	t.Helper()
	build := referenceBuild(cutoverNext)
	requirements := drillRequirements(includeHub)
	file := update.File{Name: "personad-linux-" + runtime.GOARCH + ".gz", Size: int64(len(compressed)),
		SHA256: fmt.Sprintf("%x", sha256.Sum256(compressed)), BinarySHA256: digest}
	file.Served = update.ThisEdition.Served(file.Name)
	m := update.Manifest{Version: build.Version, Build: build.Number, Commit: build.Commit, Protocol: proto.Protocol,
		Edition: update.ThisEdition.Marker(), Released: time.Now().UTC(), HubPreflight: json.RawMessage(requirements),
		Files: map[string]update.File{"linux-" + runtime.GOARCH: file}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testFeedPath():
			_ = json.NewEncoder(w).Encode(m)
		case "/dl/" + file.Remote():
			_, _ = w.Write(compressed)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func drillDatabase(t *testing.T, base string, set db.Sets, options ...db.OpenOption) (string, string) {
	t.Helper()
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if dsn == base {
		t.Skip("the recovery drill requires permission to create and rename disposable databases")
	}
	d, err := db.Open(t.Context(), dsn, set, options...)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	identity, err := d.Identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if set == db.ManagerSet {
		if err := d.MarkMovedIn(t.Context(), "fresh install"); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `CREATE TABLE upgrade_drill_entries (id int PRIMARY KEY, body text NOT NULL);
			INSERT INTO upgrade_drill_entries VALUES (1, 'first')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return dsn, identity
}

func readDrillManifest(t *testing.T, root string) (drillManifest, string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, "*", "manifest.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected one complete manifest, got %v: %v", matches, err)
	}
	var m drillManifest
	raw, err := os.ReadFile(matches[0])
	if err != nil || json.Unmarshal(raw, &m) != nil {
		t.Fatalf("read recovery manifest: %v", err)
	}
	destination := filepath.Dir(matches[0])
	if info, err := os.Stat(matches[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("manifest permissions: %v %v", info, err)
	}
	for _, dir := range []string{root, destination} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("backup directory permissions: %v %v", info, err)
		}
	}
	for _, file := range m.Files {
		path := filepath.Join(destination, file.Path)
		info, err := os.Stat(path)
		mode := os.FileMode(0o600)
		if strings.HasPrefix(file.Path, "programs/") {
			mode = 0o700
		}
		if err != nil || info.Mode().Perm() != mode || file.Mode != uint32(mode) {
			t.Fatalf("backup material permissions: %s: %v %v", file.Path, info, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != file.SHA256 {
			t.Fatalf("backup material checksum: %s %v", file.Path, err)
		}
	}
	if m.FromVersion != "v1.0.0" || m.ToVersion != "v2.0.0" {
		t.Fatalf("manifest versions = %s -> %s", m.FromVersion, m.ToVersion)
	}
	return m, destination
}

func checkDrillDatabases(t *testing.T, m drillManifest, want map[string]string) {
	t.Helper()
	got := make(map[string]string)
	from := map[string]int64{"hub": db.CurrentCompatibility(db.HubMigrationTrack()).Write.Max, "manager": 1}
	for _, d := range m.Databases {
		if d.From != from[d.Part] || d.To != d.From+1 {
			t.Fatalf("bad generation transition for %s: %d -> %d", d.Part, d.From, d.To)
		}
		got[d.Part] = d.Identity
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("manifest covers %v, want %v", got, want)
	}
}

func restoreDrill(t *testing.T, base, root, target, destination string, m drillManifest) {
	t.Helper()
	for _, d := range m.Databases {
		for _, command := range []string{d.Park, d.Restore} {
			out, err := exec.CommandContext(t.Context(), "sh", "-c", command).CombinedOutput()
			if err != nil {
				t.Fatalf("manifest restore for %s: %v\n%s", d.Part, err, out)
			}
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, err := pgx.Connect(ctx, base)
			if err == nil {
				_, err = conn.Exec(ctx, "DROP DATABASE "+pgx.Identifier{d.Parked}.Sanitize())
				conn.Close(ctx)
			}
			if err != nil {
				t.Errorf("clean up parked drill database: %v", err)
			}
		})
	}
	for _, f := range m.Files {
		if runtimeFile, ok := strings.CutPrefix(f.Path, "runtime/"); ok {
			data, err := os.ReadFile(filepath.Join(destination, f.Path))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, runtimeFile), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(m.Previous) != 1 || filepath.Dir(m.Previous[0]) != filepath.Join(destination, "programs") {
		t.Fatalf("unexpected previous program paths: %v", m.Previous)
	}
	if err := update.Restore(target, m.Previous[0]); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"controlled-upgrade/attempt.json", "update/pending.json"} {
		if err := os.Rename(filepath.Join(root, name), filepath.Join(destination, filepath.Base(name))); err != nil {
			t.Fatal(err)
		}
	}
}

func assertDrillShutdownEvent(t *testing.T, hubURL string) {
	t.Helper()
	d, err := db.Attach(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var eventLog savedEventLog
	ok, err := d.Setting(t.Context(), eventLogKey, &eventLog)
	if !ok || err != nil {
		t.Fatalf("old Hub shutdown event log missing from restored snapshot: %t %v", ok, err)
	}
	for _, entry := range eventLog.Events {
		if bytes.Contains(entry.Body, []byte(`"backing_up"`)) {
			if bytes.Contains(entry.Body, []byte(hubURL)) || bytes.Contains(entry.Body, []byte(cutoverToken)) ||
				bytes.Contains(entry.Body, []byte("manifest.json")) || bytes.Contains(entry.Body, []byte("controlled-upgrade")) {
				t.Fatal("private data leaked into the progress event")
			}
			return
		}
	}
	t.Fatal("no controlled progress was saved before the old Hub stopped")
}

func checkDrillOldRows(t *testing.T, managerURL string) {
	t.Helper()
	d, err := db.Open(t.Context(), managerURL, db.ManagerSet)
	if err != nil {
		t.Fatalf("previous Manager compatibility gate: %v", err)
	}
	defer d.Close()
	var data string
	if err := d.QueryRow(t.Context(), `SELECT string_agg(body, ',' ORDER BY id) FROM upgrade_drill_entries`).Scan(&data); err != nil || data != "first,last" {
		t.Fatalf("predecessor data = %q: %v", data, err)
	}
}

// drillAddress is a free loopback address for the reference Hub, which binds it only after its config is written. A port
// from 127.0.0.1:0 is in the kernel's ephemeral range, which every :0 listener and outgoing connection of the tests
// beside this one draws from: under the canary's load one took it first and the Hub exited at once ("bind: address
// already in use", #28050). A port below that range, chosen at random and checked free, is left to fixed-port listeners.
func drillAddress(t *testing.T) string {
	t.Helper()
	low, high := 10000, 32767 // below Linux's default ephemeral range (32768-60999) and macOS's (49152-65535)
	if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range"); err == nil {
		if f := strings.Fields(string(b)); len(f) == 2 {
			if first, err := strconv.Atoi(f[0]); err == nil && first-1 > low {
				high = min(high, first-1)
			}
		}
	}
	for range 100 {
		address := fmt.Sprintf("127.0.0.1:%d", low+rand.IntN(high-low+1))
		if listener, err := net.Listen("tcp", address); err == nil {
			listener.Close()
			return address
		}
	}
	t.Fatal("no free loopback port below the ephemeral range")
	return ""
}

type drillProgram struct {
	stopped <-chan struct{}
}

func startDrillProgram(t *testing.T, program string, env []string) drillProgram {
	t.Helper()
	output, err := os.CreateTemp(t.TempDir(), "reference-hub-*.log")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "hub", "run")
	cmd.Env, cmd.Stdout, cmd.Stderr = env, output, output
	err = cmd.Start()
	output.Close()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(12 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			log, _ := os.ReadFile(output.Name())
			t.Logf("reference Hub log:\n%s", log)
		}
	})
	return drillProgram{done}
}

func (p drillProgram) waitExit(t *testing.T) {
	t.Helper()
	select {
	case <-p.stopped:
	case <-time.After(20 * time.Second):
		t.Fatal("Hub remained up after failing the committed cutover")
	}
}

func waitDrill(t *testing.T, predicate func() bool) {
	t.Helper()
	deadline := time.NewTimer(25 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if predicate() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("timed out waiting for the recovery drill")
		case <-tick.C:
		}
	}
}

func waitDrillBuild(t *testing.T, client *http.Client, address string, build int64, confirmed bool) {
	t.Helper()
	waitDrill(t, func() bool {
		raw, err := readDrillGET(client, address+"/api/v1/health")
		var health update.Health
		return err == nil && json.Unmarshal(raw, &health) == nil && health.Build == build && health.Update.Confirmed == confirmed
	})
}

func waitDrillFile(t *testing.T, path, want string) {
	t.Helper()
	waitDrill(t, func() bool { data, err := os.ReadFile(path); return err == nil && string(data) == want })
}

func readDrillGET(client *http.Client, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+cutoverToken)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return io.ReadAll(res.Body)
}

func drillRequest(t *testing.T, client *http.Client, url, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+cutoverToken)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("controlled update request: %d %s", res.StatusCode, raw)
	}
}
