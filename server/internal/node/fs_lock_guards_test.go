package node

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

func TestDiscoverCodexSkipsBlockedHomeAndFindsHealthySocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		n.codices.scan = func() []codexProcess { return nil }
		n.codices.checked = func() ([]codexProcess, bool) { return nil, true }

		slowRoot, err := os.MkdirTemp("/tmp", "cxs-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(slowRoot) })
		healthyRoot, err := os.MkdirTemp("/tmp", "cxh-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(healthyRoot) })

		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		healthyHome := canonicalCodexHome(filepath.Join(healthyRoot, ".codex"), n.home)
		for _, home := range []string{slowHome, healthyHome} {
			ctrl := filepath.Join(home, "app-server-control")
			if err := os.MkdirAll(ctrl, 0o700); err != nil {
				t.Fatal(err)
			}
			listenCodexControlSocket(t, filepath.Join(ctrl, "app-server-control.sock"))
		}
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome, healthyHome}})
		// Finish a cold healthy scan that outlasts discovery's per-home budget.
		entered, finishHealthy := blockCodexGlobsFor(t, n, healthyHome, &codexAppDBGlob)
		n.indexCodexHome(healthyHome, time.Time{})
		<-entered
		synctest.Sleep(2 * codexhome.DefaultScanWait)
		finishHealthy()
		if !n.codexHomeReadable(healthyHome, time.Time{}) {
			t.Fatal("healthy Codex home did not finish indexing")
		}
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		n.discoverCodex()
		if !n.codexHomeStalled(slowHome) {
			t.Fatal("discovery did not pass a still-blocked home")
		}

		servers := n.codexInventory().Servers
		if slices.ContainsFunc(servers, func(s proto.CodexServer) bool { return s.Home == slowHome }) {
			t.Fatalf("discoverCodex probed blocked home socket despite unreadable index: %+v", servers)
		}
		if !slices.ContainsFunc(servers, func(s proto.CodexServer) bool { return s.Home == healthyHome }) {
			t.Fatalf("discoverCodex missed healthy home socket: %+v", servers)
		}
	})
}

func TestCodexUsageMeterSkipsBlockedHome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		now := time.Now().UTC()
		rolloutDir := filepath.Join(n.codexHome(), "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
		if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
			t.Fatal(err)
		}
		healthyRollout := filepath.Join(rolloutDir, "rollout-2026-12-03T00-00-00-e1000000-0000-4000-8000-000000000001.jsonl")
		if err := os.WriteFile(healthyRollout, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
		slowDir := filepath.Join(slowHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
		if err := os.MkdirAll(slowDir, 0o700); err != nil {
			t.Fatal(err)
		}
		slowRollout := filepath.Join(slowDir, "rollout-2026-12-03T00-00-00-e1000000-0000-4000-8000-000000000002.jsonl")
		if err := os.WriteFile(slowRollout, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		paths := testSource(n, tokenuse.Codex).Paths(now.Add(-time.Hour))
		if !slices.Contains(paths, healthyRollout) {
			t.Fatalf("codexUsage.paths missed healthy rollout %q: %v", healthyRollout, paths)
		}
		if slices.Contains(paths, slowRollout) {
			t.Fatalf("codexUsage.paths walked blocked home rollout %q: %v", slowRollout, paths)
		}
	})
}
