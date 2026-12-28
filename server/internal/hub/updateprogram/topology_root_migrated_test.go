package updateprogram_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update/updatetest"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func TestControlledTopologyRecognizesLegacyAndMissingDumpInInstallation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("controlled topology fixture needs a Unix Hub")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("disposable PostgreSQL is required")
	}
	hubURL, dropHub, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropHub)
	if hubURL == base {
		t.Skip("requires permission to create disposable databases")
	}
	managerURL, dropManager, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropManager)
	d, err := db.Open(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	configDir := t.TempDir()
	services := updateprogram.Finder{}
	target := func() (string, error) { return filepath.Join(configDir, "personad"), nil }
	var edgeStatus func() (hubedge.Msg, error)
	policy, err := installupgrade.ParseHubPolicy([]byte(`{"format":1,"hub_from_generation":1}`))
	if err != nil {
		t.Fatal(err)
	}
	active, err := db.Attach(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	inspect := func() (installupgrade.CutoverPlan, string) {
		databases, err := updateprogram.InspectHubDatabases(t.Context(), &updateprogram.DatabaseConfig{
			Dir: configDir, DatabaseURL: hubURL, AssistantStartsBuiltin: true,
		}, active, policy)
		if err != nil {
			t.Fatal(err)
		}
		return databases.Plan(), updateprogram.BreakingTopology(t.Context(), databases.Plan(), databases.Split(), updateprogram.TopologyDeps{
			EdgeStatus: edgeStatus, Target: target, Services: services,
			InstallRoot: filepath.Join(configDir, "update"), DatabaseURL: hubURL, ConfigDir: configDir,
			Assistant: updateprogram.AssistantTopologyConfig{StartsBuiltin: true},
		})
	}
	if plan, why := inspect(); plan.Empty() || why != "upgrade_split_database" {
		t.Fatalf("legacy installation: matched=%t reason=%q", !plan.Empty(), why)
	}
	parsed, err := url.Parse(managerURL)
	if err != nil {
		t.Fatal(err)
	}
	manager := managerconf.OwnDatabase{URL: managerURL, Name: parsed.Path[1:], Moved: time.Now()}
	if err := managerconf.WriteOwnDatabase(configDir, manager); err != nil {
		t.Fatal(err)
	}
	d, err = db.Open(t.Context(), managerURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.MarkMovedIn(t.Context(), "fresh install"); err != nil {
		d.Close()
		t.Fatal(err)
	}
	d.Close()
	t.Setenv("PATH", t.TempDir())
	if plan, why := inspect(); plan.Empty() || why != "upgrade_install_pg_dump" {
		t.Fatalf("missing dump tool: matched=%t reason=%q", !plan.Empty(), why)
	}
	edgeStatus = func() (hubedge.Msg, error) { return hubedge.Status(hub.ControlPath()) }
	t.Setenv("PERSONA_HOME", topologyShortTempDir(t))
	if err := os.MkdirAll(filepath.Dir(hub.ControlPath()), 0700); err != nil {
		t.Fatal(err)
	}
	edge, err := net.Listen("unix", hub.ControlPath())
	if err != nil {
		t.Fatal(err)
	}
	defer edge.Close()
	for _, tc := range []struct {
		version int
		reason  string
	}{
		{0, "upgrade_restart_edge"},
		{1, "upgrade_restart_edge"},
		{2, "upgrade_install_pg_dump"},
		{3, "upgrade_install_pg_dump"},
	} {
		done := make(chan error, 1)
		go func() {
			conn, err := edge.Accept()
			if err == nil {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				_, err = bufio.NewReader(conn).ReadString('\n')
				if err == nil {
					err = json.NewEncoder(conn).Encode(hubedge.Msg{T: hubedge.MsgStatus, Proto: hubedge.Proto,
						RecoveryGate: true, Controlled: true, CutoverProto: tc.version})
				}
			}
			done <- err
		}()
		if plan, why := inspect(); plan.Empty() || why != tc.reason {
			t.Fatalf("Edge cutover version %d: matched=%t reason=%q, want %q", tc.version, !plan.Empty(), why, tc.reason)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestControlledTopologyRefusesServiceSharingHubProgram(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Edge-supported hosts")
	}
	root := t.TempDir()
	target := filepath.Join(root, "shared program", "personad")
	find := updateprogram.NewFinder(root, []updateprogram.UnitScope{updateprogram.NewUnitScope(false, root)}, nil)
	unit := filepath.Join(root, "node.service")
	for _, test := range []struct {
		program, command string
		exclusive        bool
	}{
		{target, "node --attach", false},
		{target, "node --stdio", false},
		{target, "hub run", true},
		{filepath.Join(root, "persona-node"), "node --attach", true},
	} {
		if err := os.WriteFile(unit, fmt.Appendf(nil, "[Service]\nExecStart=%q %s\n", test.program, test.command), 0600); err != nil {
			t.Fatal(err)
		}
		if got := updateprogram.ExclusiveHubProgram(t.Context(), find, target); got != test.exclusive {
			t.Fatalf("%s %s, exclusive = %t", test.program, test.command, got)
		}
	}
	writeTopologyService(t, root, "node.plist", fmt.Sprintf(`<plist><dict><key>ProgramArguments</key><array>
		<string>%s</string><string>node</string><string>--attach</string></array></dict></plist>`, target))
	if updateprogram.ExclusiveHubProgram(t.Context(), updateprogram.NewFinder(root, nil, []string{root}), target) {
		t.Fatal("launchd node shares the Hub program")
	}
}

func TestControlledTopologyRunningNode(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Edge-supported hosts")
	}
	target := updateprogram.ResolvePath(updatetest.ProgramSource(t, "personad", "", "", `package main
import ("fmt"; "io"; "os"; "os/exec")
func main() {
	if os.Args[1] == "assistant" {
		cmd := exec.Command(os.Getenv("TEST_NODE"), "node", os.Getenv("TEST_MODE"))
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil { panic(err) }
		return
	}
	fmt.Println("ready")
	io.Copy(io.Discard, os.Stdin)
}`))
	manager := filepath.Join(filepath.Dir(target), "persona-manager")
	if err := os.Link(target, manager); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, parent, mode string
		exclusive          bool
	}{
		{"assistant", target, "--stdio", true},
		{"split manager", manager, "--stdio", true},
		{"external stdio", "", "--stdio", false},
		{"resident", "", "--attach", false},
		{"resident under assistant", target, "--attach", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, target, "node", test.mode)
			if test.parent != "" {
				cmd = exec.CommandContext(ctx, test.parent, "assistant")
				cmd.Env = append(os.Environ(), "TEST_NODE="+target, "TEST_MODE="+test.mode)
			}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				stdin.Close()
				if err := cmd.Wait(); err != nil {
					t.Error(err)
				}
			}()
			if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("node readiness: %q, %v", line, err)
			}
			if got := updateprogram.ExclusiveHubProgram(ctx, updateprogram.Finder{}, target); got != test.exclusive {
				t.Fatalf("exclusive = %t, want %t", got, test.exclusive)
			}
		})
	}
}

func writeTopologyService(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func topologyShortTempDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return t.TempDir()
	}
	dir, err := os.MkdirTemp("/tmp", "ph")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// TestControlledTopologyBlocksUnusableDumpClientBeforeDowntime verifies that a
// pg_dump found on PATH but unable to use zstd fails the dump probe before any
// writer is stopped or backup directory is created.
func TestControlledTopologyBlocksUnusableDumpClientBeforeDowntime(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("controlled topology fixture needs a Unix Hub")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("disposable PostgreSQL is required")
	}
	hubURL, dropHub, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropHub)
	dbHandle, err := db.Open(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	dbHandle.Close()
	configDir := t.TempDir()
	managerURL, dropManager, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropManager)
	managerParsed, err := url.Parse(managerURL)
	if err != nil {
		t.Fatal(err)
	}
	manager := managerconf.OwnDatabase{URL: managerURL, Name: managerParsed.Path[1:], Moved: time.Now()}
	if err := managerconf.WriteOwnDatabase(configDir, manager); err != nil {
		t.Fatal(err)
	}
	managerDB, err := db.Open(t.Context(), managerURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	if err := managerDB.MarkMovedIn(t.Context(), "fresh install"); err != nil {
		managerDB.Close()
		t.Fatal(err)
	}
	managerDB.Close()
	policy, err := installupgrade.ParseHubPolicy([]byte(`{"format":1,"hub_from_generation":1}`))
	if err != nil {
		t.Fatal(err)
	}
	active, err := db.Attach(t.Context(), hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	databases, err := updateprogram.InspectHubDatabases(t.Context(), &updateprogram.DatabaseConfig{
		Dir: configDir, DatabaseURL: hubURL, AssistantStartsBuiltin: true,
	}, active, policy)
	if err != nil {
		t.Fatal(err)
	}
	if databases.Plan().Empty() {
		t.Fatal("expected a controlled Hub cutover plan")
	}

	tools := t.TempDir()
	marker := filepath.Join(tools, "dump-called")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
for arg in "$@"; do
  case "$arg" in
    --compress=zstd*) echo "compression algorithm zstd is unsupported" >&2; exit 1 ;;
  esac
done
exit 0
`, marker)
	if err := os.WriteFile(filepath.Join(tools, "pg_dump"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools)

	why := updateprogram.BreakingTopology(t.Context(), databases.Plan(), databases.Split(), updateprogram.TopologyDeps{
		EdgeStatus: func() (hubedge.Msg, error) {
			return hubedge.Msg{CutoverProto: updateprogram.RequiredCutoverProto}, nil
		},
		Target:      func() (string, error) { return filepath.Join(configDir, "personad"), nil },
		Services:    updateprogram.Finder{},
		InstallRoot: filepath.Join(configDir, "update"),
		DatabaseURL: hubURL,
		ConfigDir:   configDir,
		Assistant:   updateprogram.AssistantTopologyConfig{StartsBuiltin: true},
	})
	if why != "upgrade_install_pg_dump" {
		t.Fatalf("unusable dump client reason = %q, want upgrade_install_pg_dump", why)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("dump probe did not invoke pg_dump: %v", err)
	}
	backupRoot := updateprogram.InstallState(filepath.Join(configDir, "update")).BackupRoot()
	if _, err := os.Stat(backupRoot); !os.IsNotExist(err) {
		t.Fatalf("preflight created the backup root %s: %v", backupRoot, err)
	}
	// The topology check is read-only: the database remains writable, so writers were never stopped.
	conn, err := pgx.Connect(t.Context(), hubURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	if _, err := conn.Exec(t.Context(), "CREATE TABLE preflight_write_probe (id int)"); err != nil {
		t.Fatalf("database is not writable after preflight: %v", err)
	}
}

// TestControlledTopologySkipsDumpProbeForOrdinaryUpgrade ensures the client
// probe only runs when a controlled database cutover actually matches.
func TestControlledTopologySkipsDumpProbeForOrdinaryUpgrade(t *testing.T) {
	tools := t.TempDir()
	marker := filepath.Join(tools, "dump-called")
	script := fmt.Sprintf(`#!/bin/sh
echo called > %q
exit 0
`, marker)
	if err := os.WriteFile(filepath.Join(tools, "pg_dump"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools)
	why := updateprogram.BreakingTopology(context.Background(), installupgrade.CutoverPlan{}, false,
		updateprogram.TopologyDeps{InstallRoot: t.TempDir()})
	if why != "" {
		t.Fatalf("ordinary upgrade was gated: %q", why)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("pg_dump probe ran for an ordinary upgrade")
	}
}
