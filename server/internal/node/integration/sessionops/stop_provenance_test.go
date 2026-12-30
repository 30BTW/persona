package sessionops_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// session.stop must verify that a stoppable live terminal Agent exists before calling saveStopCause(StopUser).
// Continuing a cancelled task whose predecessor already exited or belongs to a non-terminal runtime must neither
// overwrite prior stop provenance nor fail with stop_not_saved. A live terminal Agent still fails closed when
// stop provenance cannot be read back from the hub store.
func TestStopProvenanceOnlyRunsForStoppableLiveTerminalAgent(t *testing.T) {
	failStopReadback := func(n *testNode, count *atomic.Int32) {
		n.mu.Lock()
		n.stateLoadErr = func(params json.RawMessage) error {
			var q struct {
				ID string `json:"stop_session_id"`
			}
			if json.Unmarshal(params, &q) == nil && q.ID != "" {
				count.Add(1)
				return errors.New("store unavailable")
			}
			return nil
		}
		n.mu.Unlock()
	}

	t.Run("already stopped session returns stopped false without saveStopCause", func(t *testing.T) {
		const initialAt int64 = 42
		saved := map[string]any{
			claudeID: map[string]any{
				"launcher":      "codex",
				"cwd":           "/work/proj",
				"pane":          pane,
				"stop_cause":    string(proto.StopTaskCompleted),
				"stop_cause_at": initialAt,
			},
		}
		eachModeWith(t, saved, func(t *testing.T, n *testNode) {
			cwd := filepath.Join(os.Getenv("HOME"), "proj")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
			beforePuts := len(n.events("state.put"))
			var stopLoads atomic.Int32
			failStopReadback(n, &stopLoads)

			got := n.ask("session.stop", claudeID, nil)
			if got.code != "" || got.message != "" {
				t.Fatalf("session.stop on already-stopped session failed: %+v", got)
			}
			if !strings.Contains(got.result, `"stopped":false`) {
				t.Fatalf("session.stop result = %s, want stopped=false", got.result)
			}
			if stopLoads.Load() != 0 {
				t.Fatalf("non-running session.stop called state.load(stop_session_id) %d time(s)", stopLoads.Load())
			}
			if afterPuts := len(n.events("state.put")); afterPuts != beforePuts {
				t.Fatalf("non-running session.stop emitted %d state.put event(s)", afterPuts-beforePuts)
			}
			if cause := n.stopCause(claudeID); cause != string(proto.StopTaskCompleted) {
				t.Fatalf("stop_cause = %q, want %q preserved", cause, proto.StopTaskCompleted)
			}
		})
	})

	t.Run("non-terminal runtime session returns no_terminal without saveStopCause", func(t *testing.T) {
		saved := map[string]any{
			chat: map[string]any{
				"launcher":      "acme",
				"cwd":           "/work/proj",
				"stop_cause":    string(proto.StopTaskCompleted),
				"stop_cause_at": int64(77),
			},
		}
		eachModeWith(t, saved, func(t *testing.T, n *testNode) {
			acme := n.connect(closable("acme", nil))
			acme.list(chat)
			beforePuts := len(n.events("state.put"))
			var stopLoads atomic.Int32
			failStopReadback(n, &stopLoads)

			got := n.ask("session.stop", chat, nil)
			if got.code != "no_terminal" {
				t.Fatalf("session.stop on runtime session = %+v, want code no_terminal", got)
			}
			if stopLoads.Load() != 0 {
				t.Fatalf("refused runtime session.stop called state.load(stop_session_id) %d time(s)", stopLoads.Load())
			}
			if afterPuts := len(n.events("state.put")); afterPuts != beforePuts {
				t.Fatalf("refused runtime session.stop emitted %d state.put event(s)", afterPuts-beforePuts)
			}
		})
	})

	t.Run("live terminal agent still fails closed with stop_not_saved before touching terminal", func(t *testing.T) {
		n, h, cwd := claudeTerminal(t, proto.StatusIdle)
		writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
		// Seed a Persona-owned state row via state.load on restart so saveStopCause verifies persistence.
		n.restart(func(saved map[string]any) {
			saved[claudeID] = map[string]any{
				"launcher":      "claude",
				"cwd":           cwd,
				"pane":          pane,
				"stop_cause":    string(proto.StopIdle),
				"stop_cause_at": int64(1),
			}
		})
		n.configure()
		n.untilRow("live claude row after restart", claudeID, func(s proto.Session) bool {
			return s.PaneID == pane && s.Status == proto.StatusIdle
		})
		var stopLoads atomic.Int32
		failStopReadback(n, &stopLoads)

		got := n.ask("session.stop", claudeID, nil)
		if got.code != "stop_not_saved" {
			t.Fatalf("live session.stop with failing readback = %+v, want code stop_not_saved", got)
		}
		if stopLoads.Load() == 0 {
			t.Fatal("live session.stop did not verify stop provenance via state.load")
		}
		if calls := h.got(); len(calls) != 0 {
			t.Fatalf("failed stop_not_saved touched terminal: %v", calls)
		}
	})

	// Regression tests for post-saveStopCause pane binding recheck: saveStopCause waits on a hub
	// state.load RPC (up to stateLoadTimeout). If the original session exits, moves panes, or its
	// pane is taken over while saveStopCause is in flight, session.stop must never send Ctrl+C to
	// the stale pane.
	setupLiveWithBlockingReadback := func(t *testing.T, mutateDuringReadback func(h *terminal, cwd string)) (*testNode, *terminal) {
		t.Helper()
		n, h, cwd := claudeTerminal(t, proto.StatusIdle)
		writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
		n.restart(func(saved map[string]any) {
			saved[claudeID] = map[string]any{
				"launcher":      "claude",
				"cwd":           cwd,
				"pane":          pane,
				"stop_cause":    string(proto.StopIdle),
				"stop_cause_at": int64(1),
			}
		})
		n.configure()
		n.untilRow("live claude row after restart", claudeID, func(s proto.Session) bool {
			return s.PaneID == pane && s.Status == proto.StatusIdle
		})
		// Persist live state.put updates into n.saved so state.load readback succeeds with the exact
		// StopUser revision written by saveStopCause.
		n.mu.Lock()
		n.heard = func(name, params string) {
			if name != "state.put" {
				return
			}
			var put struct {
				SessionID string          `json:"session_id"`
				State     json.RawMessage `json:"state"`
			}
			if json.Unmarshal([]byte(params), &put) == nil && put.SessionID != "" {
				if n.saved == nil {
					n.saved = map[string]any{}
				}
				n.saved[put.SessionID] = put.State
			}
		}
		var once atomic.Bool
		n.stateLoadErr = func(params json.RawMessage) error {
			var q struct {
				ID string `json:"stop_session_id"`
			}
			if json.Unmarshal(params, &q) == nil && q.ID == claudeID && once.CompareAndSwap(false, true) {
				mutateDuringReadback(h, cwd)
			}
			return nil
		}
		n.mu.Unlock()
		return n, h
	}

	t.Run("pane reused by another agent during saveStopCause refuses without sending Ctrl+C", func(t *testing.T) {
		const otherClaudeID = "22222222-2222-2222-2222-222222222222"
		n, h := setupLiveWithBlockingReadback(t, func(h *terminal, cwd string) {
			h.configureClaude(otherClaudeID, proto.StatusWorking, cwd)
		})
		got := n.ask("session.stop", claudeID, nil)
		if got.code != "agent_busy" {
			t.Fatalf("pane takeover during saveStopCause = %+v, want refusal agent_busy", got)
		}
		if calls := h.got(); len(calls) != 0 {
			t.Fatalf("pane takeover during saveStopCause still touched reused pane: %v", calls)
		}
	})

	t.Run("session exits to shell during saveStopCause returns stopped false without sending Ctrl+C", func(t *testing.T) {
		n, h := setupLiveWithBlockingReadback(t, func(h *terminal, _ string) {
			h.mu.Lock()
			h.agentLeft = true
			h.mu.Unlock()
		})
		got := n.ask("session.stop", claudeID, nil)
		if got.code != "" || got.message != "" {
			t.Fatalf("session exit during saveStopCause failed: %+v", got)
		}
		if !strings.Contains(got.result, `"stopped":false`) {
			t.Fatalf("session exit during saveStopCause result = %s, want stopped=false", got.result)
		}
		if calls := h.got(); len(calls) != 0 {
			t.Fatalf("session exit during saveStopCause sent keys to shell pane: %v", calls)
		}
	})

	t.Run("session moves to another pane during saveStopCause refuses without sending Ctrl+C to old pane", func(t *testing.T) {
		n, h := setupLiveWithBlockingReadback(t, func(h *terminal, _ string) {
			h.mu.Lock()
			h.paneID = "w1:p2"
			h.mu.Unlock()
		})
		got := n.ask("session.stop", claudeID, nil)
		if got.code != "agent_busy" {
			t.Fatalf("pane move during saveStopCause = %+v, want refusal agent_busy", got)
		}
		if calls := h.got(); len(calls) != 0 {
			t.Fatalf("pane move during saveStopCause still sent keys to old pane: %v", calls)
		}
	})

	t.Run("host snapshot failure after saveStopCause refuses without sending Ctrl+C", func(t *testing.T) {
		n, h := setupLiveWithBlockingReadback(t, func(h *terminal, _ string) {
			h.mu.Lock()
			h.errors = map[string]herdrError{"session.snapshot": {Code: "unavailable", Message: "host down"}}
			h.mu.Unlock()
		})
		got := n.ask("session.stop", claudeID, nil)
		if (got.code == "" && got.message == "") || got.code == "stop_not_saved" {
			t.Fatalf("host snapshot failure after saveStopCause got unexpected reply: %+v", got)
		}
		if calls := h.got(); len(calls) != 0 {
			t.Fatalf("host snapshot failure after saveStopCause still touched terminal: %v", calls)
		}
	})
}
