package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestMatchesWorkspaceWindowsAndUnixPaths(t *testing.T) {
	const winRoot = `E:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`
	for _, tc := range []struct {
		name string
		cwd  string
		root string
		want bool
	}{
		{name: "exact windows root", cwd: winRoot, root: winRoot, want: true},
		{name: "windows case and trailing slash", cwd: `e:\ai_data\personahome\workspace\task-todo_ea038e7951b00201\`, root: winRoot, want: true},
		{name: "windows forward slashes", cwd: `E:/AI_Data/PersonaHome/workspace/task-todo_ea038e7951b00201`, root: winRoot, want: true},
		{name: "windows verbatim extended root", cwd: `\\?\E:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`, root: winRoot, want: true},
		{name: "windows verbatim extended subdir", cwd: `\\?\e:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201\server\internal`, root: winRoot, want: true},
		{name: "windows extended root vs normal cwd", cwd: winRoot + `\pkg`, root: `\\?\` + winRoot, want: true},
		{name: "windows UNC verbatim prefix", cwd: `\\?\UNC\fileserver\share\workspace\task-1\sub`, root: `\\fileserver\share\workspace\task-1`, want: true},
		{name: "windows sibling prefix must not match", cwd: winRoot + `_other`, root: winRoot, want: false},
		{name: "windows parent must not match", cwd: `E:\AI_Data\PersonaHome\workspace`, root: winRoot, want: false},
		{name: "windows different drive must not match", cwd: `D:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`, root: winRoot, want: false},
		{name: "empty cwd", cwd: "", root: winRoot, want: false},
		{name: "empty root", cwd: winRoot, root: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchesWorkspace(tc.cwd, tc.root); got != tc.want {
				t.Fatalf("MatchesWorkspace(%q, %q) = %t, want %t", tc.cwd, tc.root, got, tc.want)
			}
		})
	}

	tmp := t.TempDir()
	unixRoot := filepath.Join(tmp, "task-todo_1")
	unixSub := filepath.Join(unixRoot, "sub")
	unixSibling := filepath.Join(tmp, "task-todo_1_other")
	for _, dir := range []string{unixSub, unixSibling} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if !MatchesWorkspace(unixRoot, unixRoot) || !MatchesWorkspace(unixSub, unixRoot) {
		t.Fatal("unix root and subdir should match")
	}
	if MatchesWorkspace(unixSibling, unixRoot) {
		t.Fatal("unix sibling directory must not match")
	}
}

func TestEvaluateTerminalLaunchStoppedShortWindowAndSafety(t *testing.T) {
	const (
		winRoot       = `E:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`
		sessionID     = "01a2bbe9-30c8-7b41-b420-f5206d8896b7"
		stoppedReason = "Agent 已停止，点击继续"
	)

	baseProbes := func() TerminalStopProbe {
		return TerminalStopProbe{
			root:             winRoot,
			sessionID:        sessionID,
			confirmedStarted: true,
			explicitRelease:  true,
			stoppedReason:    stoppedReason,
			refreshHosts:     func(context.Context) error { return nil },
			restarting:       func() bool { return false },
			stateStamp: func() LaunchStateStamp {
				return NewLaunchStateStamp(true, winRoot, time.Now().UTC(), proto.StopUnknown, 0)
			},
			startingHoldAfter:    func(int64) bool { return false },
			withinStartWindow:    func(int64) bool { return true },
			codexLoaded:          func() bool { return false },
			codexAppServerActive: func() bool { return false },
			codexIdleDaemonOK:    func(context.Context, int64) bool { return false },
			sessions: func(context.Context) []proto.Session {
				return []proto.Session{{
					SessionID:      sessionID,
					SourceKind:     "codex_history",
					Status:         proto.StatusOffline,
					Cwd:            `\\?\e:\ai_data\personahome\workspace\task-todo_ea038e7951b00201`,
					ReadOnlyReason: "view-only without shared app-server",
				}}
			},
			codexStoppedProof: func(context.Context, bool) bool { return true },
			unlistedEligible:  func() bool { return false },
			claudeFileCwd:     func() (string, error) { return "", errors.New("not found") },
			unlistedCodex:     func() (bool, string, bool) { return false, "", false },
			notFoundReason:    func(error) string { return "" },
		}
	}

	t.Run("short stage explicit release succeeds for offline codex_history with non-stoppedReason and Windows verbatim cwd", func(t *testing.T) {
		p := baseProbes()
		if !EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("expected confirmed stopped codex_history launch to release during start window")
		}
	})

	t.Run("same-use retry or reclaim stays fail-closed during start window", func(t *testing.T) {
		p := baseProbes()
		p.explicitRelease = false
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("non-release caller bypassed initial start window")
		}
	})

	t.Run("unconfirmed ExpectedSessionID stays fail-closed during start window", func(t *testing.T) {
		p := baseProbes()
		p.confirmedStarted = false
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("unconfirmed launch bypassed initial start window")
		}
	})

	t.Run("live writer or incomplete scan proof vetoes release", func(t *testing.T) {
		p := baseProbes()
		p.codexStoppedProof = func(context.Context, bool) bool { return false }
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("failed stop proof released workspace")
		}
	})

	t.Run("live agent or starting hold vetoes release", func(t *testing.T) {
		p := baseProbes()
		p.startingHoldAfter = func(int64) bool { return true }
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("active start/live hold released workspace")
		}
	})

	t.Run("open app-server thread without StopCause vetoes release", func(t *testing.T) {
		p := baseProbes()
		p.codexLoaded = func() bool { return true }
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("loaded app-server session without StopCause released workspace")
		}
	})

	t.Run("working or idle session row vetoes release", func(t *testing.T) {
		for _, status := range []string{proto.StatusWorking, proto.StatusIdle, proto.StatusDone, proto.StatusBlocked} {
			p := baseProbes()
			p.sessions = func(context.Context) []proto.Session {
				return []proto.Session{{SessionID: sessionID, SourceKind: "codex_history", Status: status, Cwd: winRoot}}
			}
			if EvaluateTerminalLaunchStopped(t.Context(), p) {
				t.Fatalf("status %q released workspace", status)
			}
		}
	})

	t.Run("different workspace cwd vetoes release", func(t *testing.T) {
		p := baseProbes()
		p.sessions = func(context.Context) []proto.Session {
			return []proto.Session{{
				SessionID:  sessionID,
				SourceKind: "codex_history",
				Status:     proto.StatusOffline,
				Cwd:        winRoot + `_other`,
			}}
		}
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("sibling workspace path matched and released")
		}
	})

	t.Run("explicit StopCause releases when shared codex app-server caches idle thread, but blocks when active", func(t *testing.T) {
		stopAt := time.Now().UnixNano()
		p := baseProbes()
		p.stateStamp = func() LaunchStateStamp {
			return NewLaunchStateStamp(true, winRoot, time.Now().Add(-time.Minute), proto.StopTaskCompleted, stopAt)
		}
		p.withinStartWindow = func(int64) bool { return false }
		p.codexLoaded = func() bool { return true }
		p.codexIdleDaemonOK = func(context.Context, int64) bool { return true }
		if !EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("explicit stop with idle shared daemon should release")
		}

		p.codexAppServerActive = func() bool { return true }
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("active turn on app-server released workspace despite active turn")
		}

		p.codexAppServerActive = func() bool { return false }
		p.codexIdleDaemonOK = func(context.Context, int64) bool { return false }
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("CLI writer lock or open rollout released workspace")
		}

		p.codexIdleDaemonOK = func(context.Context, int64) bool { return true }
		p.explicitRelease = false
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("non-release caller cleared loaded shared-daemon thread")
		}
	})

	t.Run("offline unloaded codex_app_server releases on explicit release inside start window", func(t *testing.T) {
		p := baseProbes()
		p.sessions = func(context.Context) []proto.Session {
			return []proto.Session{{
				SessionID:  sessionID,
				SourceKind: "codex_app_server",
				Status:     proto.StatusOffline,
				Cwd:        `\\?\` + winRoot,
			}}
		}
		if !EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("expected offline unloaded codex_app_server launch to release during start window")
		}
		p.explicitRelease = false
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("non-release caller cleared offline codex_app_server during start window")
		}
	})

	t.Run("unlisted stopped codex session releases only on explicit release with matching cwd and no fresh open turn", func(t *testing.T) {
		p := baseProbes()
		p.withinStartWindow = func(int64) bool { return false }
		p.sessions = func(context.Context) []proto.Session { return nil }
		p.unlistedEligible = func() bool { return true }
		p.unlistedCodex = func() (bool, string, bool) { return true, `\\?\` + winRoot, false }
		if !EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("unlisted stopped codex session should release on explicit release")
		}

		p.unlistedCodex = func() (bool, string, bool) { return true, winRoot, true }
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("unlisted codex session with fresh open turn released workspace")
		}

		p.unlistedCodex = func() (bool, string, bool) { return true, winRoot, false }
		p.explicitRelease = false
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("non-release caller cleared unlisted codex session")
		}
	})

	t.Run("host inventory failure always fails closed", func(t *testing.T) {
		p := baseProbes()
		p.refreshHosts = func(context.Context) error { return errors.New("herdr disconnected") }
		if EvaluateTerminalLaunchStopped(t.Context(), p) {
			t.Fatal("host inventory error released workspace")
		}
	})
}

func TestRunStableStopProofMutatingStateFailsClosed(t *testing.T) {
	now := time.Now().UTC()
	stamp := NewLaunchStateStamp(true, "", now, proto.StopUnknown, 0)
	observe := func(ctx context.Context, fn func(context.Context) bool) bool { return fn(ctx) }
	noopRefresh := func(context.Context) error { return nil }

	if !RunStableStopProof(t.Context(), observe, func() LaunchStateStamp { return stamp }, func(context.Context) bool { return true }, noopRefresh, func(context.Context) bool { return true }) {
		t.Fatal("stable idle stop proof should pass")
	}

	// Mutating StartedAt during the probe must fail closed.
	mutated := stamp
	if RunStableStopProof(t.Context(), observe, func() LaunchStateStamp { return mutated }, func(context.Context) bool { return true }, noopRefresh, func(context.Context) bool {
		mutated = NewLaunchStateStamp(true, "", now.Add(time.Second), proto.StopUnknown, 0)
		return true
	}) {
		t.Fatal("mutated StartedAt during probe did not fail closed")
	}

	// Losing clear state on the post-probe recheck must fail closed.
	calls := 0
	if RunStableStopProof(t.Context(), observe, func() LaunchStateStamp { return stamp }, func(context.Context) bool {
		calls++
		return calls == 1
	}, noopRefresh, func(context.Context) bool { return true }) {
		t.Fatal("post-probe clear failure did not fail closed")
	}

	// Concurrent input rejected by ObserveIdle must fail closed.
	if RunStableStopProof(t.Context(), func(context.Context, func(context.Context) bool) bool { return false }, func() LaunchStateStamp { return stamp }, func(context.Context) bool { return true }, noopRefresh, func(context.Context) bool { return true }) {
		t.Fatal("ObserveIdle rejection did not fail closed")
	}
}
