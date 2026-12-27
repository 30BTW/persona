package node

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCursorHooksRespectTheOptOut(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", "")
	n := &Node{home: home, dir: dir, bin: "/opt/personad"}
	// Disabled (no history, no Cursor launcher): ensureCursorHooks does not touch ~/.cursor/hooks.json.
	n.ensureCursorHooks()
	if _, err := os.Stat(n.cursorHooksFile()); !os.IsNotExist(err) {
		t.Fatal("wrote the hooks while Cursor was disabled")
	}

	// Enabled, but opted out: neither ensureCursorHooks nor ensureCursorHooksForLaunch writes hooks.json.
	n.cursor.on.Store(true)
	if err := os.WriteFile(filepath.Join(dir, cursor.ECursorHooksOffFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n.ensureCursorHooks()
	n.ensureCursorHooksForLaunch()
	if _, err := os.Stat(n.cursorHooksFile()); !os.IsNotExist(err) {
		t.Fatal("wrote the hooks with the opt-out file there")
	}
	if err := os.Remove(filepath.Join(dir, cursor.ECursorHooksOffFile)); err != nil {
		t.Fatal(err)
	}
	n.ensureCursorHooks()
	if st, _ := cursor.ECursorHooksState(n.cursorHooksFile(), cursor.ECursorHooksWanted(n.bin, n.dir, n.home)); st != "installed" {
		t.Fatalf("state = %s", st)
	}
}

// A persona-node beside personad runs the hooks only when it is the same build: the one an earlier deploy left on the
// hub's computer does not know --cursor.
func TestCursorHooksUsePersonaNodeOnlyOfTheSameBuild(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	personad, node := filepath.Join(bin, "personad"), filepath.Join(bin, "persona-node")
	for _, p := range []string{personad, node} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	builds := map[string]string{personad: "v2", node: "v1"}
	t.Cleanup(setCursorHookBuildForTest(func(_ context.Context, p string) (string, error) { return builds[p], nil }))
	t.Setenv("PERSONA_SPLIT_PROGRAMS", "")

	if got := cursor.ECursorHookBin(personad, dir, dir); got != personad {
		t.Fatalf("another build: hooks run %s", got)
	}
	builds[node] = "v2"
	if got := cursor.ECursorHookBin(personad, dir, dir); got != node {
		t.Fatalf("same build: hooks run %s", got)
	}
	if got := cursor.ECursorHookBin(node, dir, dir); got != node {
		t.Fatalf("persona-node itself: hooks run %s", got)
	}
}

// Node startup (Serve) must not write ~/.cursor/hooks.json or block on cursorHookBin's version probe simply because
// Cursor is installed on the machine.
func TestCursorHooksNotInstalledOnServeWhenDisabled(t *testing.T) {
	home := shortHome(t)
	dir := filepath.Join(home, ".persona")
	t.Setenv("PERSONA_HOME", dir)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	t.Setenv("PERSONA_SPLIT_PROGRAMS", "")
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	personad, personaNode := filepath.Join(binDir, "personad"), filepath.Join(binDir, "persona-node")
	for _, p := range []string{personad, personaNode} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var buildCalls atomic.Int32
	t.Cleanup(setCursorHookBuildForTest(func(ctx context.Context, _ string) (string, error) {
		buildCalls.Add(1)
		<-ctx.Done()
		return "", ctx.Err()
	}))

	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.bin = personad
	t.Cleanup(n.starts.close)
	t.Cleanup(n.cursor.hooksWait.Wait)
	n.logger.SetOutput(io.Discard)

	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	hub := rpc.New("h", h2nW)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	serveDone := make(chan error, 1)
	go func() { serveDone <- n.Serve(ctx, h2nR, n2hW, nil) }()
	go func() { _ = hub.Serve(ctx, n2hR) }()

	cctx, ccancel := context.WithTimeout(ctx, 2*time.Second)
	defer ccancel()
	var info proto.NodeInfo
	if err := hub.Call(cctx, "node.info", map[string]any{}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}

	cancel()
	_ = h2nW.Close()
	_ = n2hW.Close()
	<-serveDone

	if buildCalls.Load() != 0 {
		t.Fatalf("Serve called cursorHookBuild %d time(s), want 0", buildCalls.Load())
	}
	if _, err := os.Stat(n.cursorHooksFile()); !os.IsNotExist(err) {
		t.Fatalf("Serve wrote %s even though Cursor was disabled", n.cursorHooksFile())
	}
}

// Cursor hooks are installed asynchronously when Cursor is enabled (history turned on or a Cursor launcher
// configured), and synchronously right before launch via ensureCursorHooksForLaunch.
func TestCursorHooksInstallOnEnableOrLaunchOnly(t *testing.T) {
	setup := func(t *testing.T) (*Node, string, string) {
		t.Helper()
		n, home := testNode(t)
		t.Setenv("PERSONA_CURSOR_HOME", "")
		t.Setenv("PERSONA_SPLIT_PROGRAMS", "")
		if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
			t.Fatal(err)
		}
		binDir := filepath.Join(n.dir, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		personad, personaNode := filepath.Join(binDir, "personad"), filepath.Join(binDir, "persona-node")
		for _, p := range []string{personad, personaNode} {
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		n.bin = personad
		return n, personad, personaNode
	}

	t.Run("history enabled installs asynchronously without blocking caller", func(t *testing.T) {
		n, _, _ := setup(t)
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		restoreHookBuild := setCursorHookBuildForTest(func(_ context.Context, _ string) (string, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			return "v1", nil
		})
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
			n.cursor.hooksWait.Wait()
			restoreHookBuild()
		})

		done := make(chan struct{})
		go func() {
			n.setCursorHistory(true)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("setCursorHistory(true) blocked on cursorHookBuild")
		}
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("background hook installation did not start")
		}
		close(release)
		n.cursor.hooksWait.Wait()

		if st, err := cursor.ECursorHooksState(n.cursorHooksFile(), cursor.ECursorHooksWanted(n.bin, n.dir, n.home)); err != nil || st != "installed" {
			t.Fatalf("hooks state after history enable = %q, %v", st, err)
		}
	})

	t.Run("configured Cursor launcher installs hooks, non-Cursor launchers do not", func(t *testing.T) {
		n, _, _ := setup(t)
		t.Cleanup(setCursorHookBuildForTest(func(_ context.Context, _ string) (string, error) { return "v1", nil }))

		n.setCatalog([]proto.ManagedLauncher{{Name: "claude-gw", Agent: "claude"}, {Name: "codex-gw", Agent: "codex"}})
		n.cursor.hooksWait.Wait()
		if _, err := os.Stat(n.cursorHooksFile()); !os.IsNotExist(err) {
			t.Fatal("non-Cursor catalog installed Cursor hooks")
		}

		n.setCatalog([]proto.ManagedLauncher{{Name: "work-cursor", Agent: cursorAgent}})
		n.cursor.hooksWait.Wait()
		if st, err := cursor.ECursorHooksState(n.cursorHooksFile(), cursor.ECursorHooksWanted(n.bin, n.dir, n.home)); err != nil || st != "installed" {
			t.Fatalf("hooks state after Cursor catalog = %q, %v", st, err)
		}

		if err := os.Remove(n.cursorHooksFile()); err != nil {
			t.Fatal(err)
		}
		n.setManaged([]proto.ManagedLauncher{{Name: "legacy-cursor", Agent: cursorAgent}})
		n.cursor.hooksWait.Wait()
		if st, err := cursor.ECursorHooksState(n.cursorHooksFile(), cursor.ECursorHooksWanted(n.bin, n.dir, n.home)); err != nil || st != "installed" {
			t.Fatalf("hooks state after Cursor managed launchers = %q, %v", st, err)
		}
	})

	t.Run("ensureCursorHooksForLaunch installs even when history and managed launchers are off", func(t *testing.T) {
		n, _, _ := setup(t)
		t.Cleanup(setCursorHookBuildForTest(func(_ context.Context, _ string) (string, error) { return "v1", nil }))

		n.ensureCursorHooksForLaunch()
		if st, err := cursor.ECursorHooksState(n.cursorHooksFile(), cursor.ECursorHooksWanted(n.bin, n.dir, n.home)); err != nil || st != "installed" {
			t.Fatalf("hooks state after launch install = %q, %v", st, err)
		}
	})
}
