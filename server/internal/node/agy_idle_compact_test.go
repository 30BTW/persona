//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestAgyIdleAutoCompactSweepTaskAgentAndAssistant(t *testing.T) {
	base := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)

	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	sameAgyIdleThresholds(n)
	assistantID := runtimeCompactTestID
	taskID := "agy-22222222-3333-4444-5555-666666666666"
	recordtest.Put(n.state, assistantID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, ".persona", "assistant")})
	recordtest.Put(n.state, taskID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, "proj")})

	// Below token threshold (199,999) and below idle threshold (9m) must not compact.
	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 1, ContextTokens: 199_999, UpdatedAt: base},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusIdle, Rev: 1, ContextTokens: 250_000, UpdatedAt: base},
	)
	clock.set(base.Add(9 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	if sends := host.got("session.send"); len(sends) != 0 {
		t.Fatalf("unexpected compact before idle threshold: %s", sends)
	}

	// Cross both thresholds (10m idle, >= 200,000 tokens) for both sessions.
	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 2, ContextTokens: 210_000, UpdatedAt: base},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusIdle, Rev: 1, ContextTokens: 250_000, UpdatedAt: base},
	)
	clock.set(base.Add(10 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())

	waitFor(t, "both sessions receive /compact", func() bool {
		return len(host.got("session.send")) == 2
	})
	wantAssistant := map[string]bool{assistantID: true, taskID: false}
	for _, raw := range host.got("session.send") {
		p := rawMap(raw)
		id := str(p["session_id"])
		want, ok := wantAssistant[id]
		assistant, present := p["assistant"]
		if !ok || p["text"] != "/compact" || p["silent_compaction"] != true || present != want || (want && assistant != true) {
			t.Fatalf("unexpected silent compaction %s, remaining sessions %v", raw, wantAssistant)
		}
		delete(wantAssistant, id)
	}
	if len(wantAssistant) != 0 {
		t.Fatalf("missing compaction: %v", wantAssistant)
	}

	// While runtime reports working during silent compaction, Node preserves pre-compaction status.
	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusWorking, Rev: 3, ContextTokens: 210_000, UpdatedAt: clock.get()},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusWorking, Rev: 2, ContextTokens: 250_000, UpdatedAt: clock.get()},
	)
	rows := listed(t, n)
	if rows[assistantID].Status != proto.StatusDone {
		t.Fatalf("silent assistant compaction changed status to %q, want %q", rows[assistantID].Status, proto.StatusDone)
	}
	if rows[taskID].Status != proto.StatusIdle {
		t.Fatalf("silent task compaction changed status to %q, want %q", rows[taskID].Status, proto.StatusIdle)
	}

	// Settle compaction without shrinking context yet: latch must prevent duplicate sweep compaction.
	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 4, ContextTokens: 210_000, UpdatedAt: base},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusIdle, Rev: 3, ContextTokens: 50_000, UpdatedAt: clock.get()},
	)
	waitFor(t, "both compactions finished", func() bool {
		return !n.runtimes.compacting(assistantID) && !n.runtimes.compacting(taskID)
	})
	clock.set(clock.get().Add(15 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	if sends := host.got("session.send"); len(sends) != 2 {
		t.Fatalf("latched session compacted again: %s", sends)
	}

	// Task Agent dropped to 50k (rearmed), then grows back to 220k and idles 10m -> compacts again.
	growAt := clock.get()
	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 4, ContextTokens: 210_000, UpdatedAt: base},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusDone, Rev: 4, ContextTokens: 220_000, UpdatedAt: growAt},
	)
	clock.set(growAt.Add(10 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	waitFor(t, "rearmed task session compacted again", func() bool {
		return len(host.got("session.send")) == 3
	})
	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 4, ContextTokens: 210_000, UpdatedAt: base},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusDone, Rev: 5, ContextTokens: 45_000, UpdatedAt: clock.get()},
	)
	waitFor(t, "third compaction settled", func() bool {
		return !n.runtimes.compacting(taskID)
	})
}

func TestAgyIdleAutoCompactBeforeInputTaskAgentAndAssistant(t *testing.T) {
	base := time.Date(2026, 11, 27, 11, 0, 0, 0, time.UTC)

	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	sameAgyIdleThresholds(n)
	assistantID := runtimeCompactTestID
	taskID := "agy-33333333-4444-5555-6666-777777777777"
	recordtest.Put(n.state, assistantID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, ".persona", "assistant")})
	recordtest.Put(n.state, taskID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, "proj")})

	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 1, ContextTokens: 260_000, UpdatedAt: base},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusDone, Rev: 1, ContextTokens: 240_000, UpdatedAt: base},
	)

	var orderMu sync.Mutex
	var order []string
	var compactFinished bool
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method != "session.send" {
			return map[string]any{"ok": true}, nil
		}
		var p runtimeCallParams
		_ = json.Unmarshal(params, &p)
		orderMu.Lock()
		order = append(order, p.SessionID+":"+p.Text)
		if p.Text == "/compact" {
			compactFinished = false
		} else if !compactFinished {
			orderMu.Unlock()
			return nil, errors.New("input arrived before compaction settled")
		}
		orderMu.Unlock()
		if p.Text == "/compact" {
			go func(sid string) {
				orderMu.Lock()
				compactFinished = true
				orderMu.Unlock()
				cur, _, _ := n.runtimes.rowOf(sid)
				cur.Rev++
				cur.Status = proto.StatusDone
				cur.ContextTokens = 40_000
				cur.UpdatedAt = clock.get()
				otherID := assistantID
				if sid == assistantID {
					otherID = taskID
				}
				other, _, _ := n.runtimes.rowOf(otherID)
				_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{cur, other}})
			}(p.SessionID)
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()

	// Advance past 10 minutes idle and send new input to task Agent via session.send.
	clock.set(base.Add(12 * time.Minute))
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": taskID, "text": "continue task", "client_msg_id": "m-task-1",
	}); err != nil {
		t.Fatalf("task session.send: %v", err)
	}

	// Send new input to AGY assistant session via assistant.send (sendRuntimeInput holds typing.lock).
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": assistantID, "text": "hello assistant", "launcher": "agy",
	}); err != nil {
		t.Fatalf("assistant.send: %v", err)
	}

	orderMu.Lock()
	gotOrder := append([]string(nil), order...)
	orderMu.Unlock()
	wantOrder := []string{
		taskID + ":/compact",
		taskID + ":continue task",
		assistantID + ":/compact",
		assistantID + ":hello assistant",
	}
	if strings.Join(gotOrder, "|") != strings.Join(wantOrder, "|") {
		t.Fatalf("delivery order = %v, want %v", gotOrder, wantOrder)
	}

	// Sending /compact directly when over thresholds must NOT send a duplicate /compact.
	t2 := base.Add(30 * time.Minute)
	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 10, ContextTokens: 260_000, UpdatedAt: t2},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusDone, Rev: 10, ContextTokens: 260_000, UpdatedAt: t2},
	)
	clock.set(t2.Add(15 * time.Minute))
	orderMu.Lock()
	order = nil
	orderMu.Unlock()
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": taskID, "text": "/compact", "client_msg_id": "m-compact-1",
	}); err != nil {
		t.Fatalf("manual /compact: %v", err)
	}
	orderMu.Lock()
	gotManual := append([]string(nil), order...)
	orderMu.Unlock()
	if len(gotManual) != 1 || gotManual[0] != taskID+":/compact" {
		t.Fatalf("manual /compact triggered extra compaction: %v", gotManual)
	}
}

func TestAgyIdleAutoCompactWaitsForInFlightSweepBeforeAssistantInput(t *testing.T) {
	base := time.Date(2026, 11, 27, 11, 30, 0, 0, time.UTC)

	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	sameAgyIdleThresholds(n)
	assistantID := runtimeCompactTestID
	recordtest.Put(n.state, assistantID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, ".persona", "assistant")})
	pushAgyRow(t, n, host, proto.Session{
		SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base,
	})

	clock.set(base.Add(11 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	waitFor(t, "sweep started silent compaction", func() bool {
		return n.runtimes.compacting(assistantID)
	})

	done := make(chan error, 1)
	go func() {
		_, err := nodeCall(t, n, "assistant.send", map[string]any{
			"session_id": assistantID, "text": "after sweep", "launcher": "agy",
		})
		done <- err
	}()

	waitFor(t, "assistant.send waiting on in-flight silent sweep", func() bool {
		unlock, ok := n.execution().Writes().TryTake(assistantID)
		if ok {
			unlock()
			return false
		}
		return true
	})
	select {
	case err := <-done:
		t.Fatalf("assistant.send returned before silent compaction settled: %v", err)
	default:
	}

	// Settle the silent compaction; assistant.send must now succeed instead of refusing with "compacting".
	if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{
		SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 2, ContextTokens: 35_000, UpdatedAt: clock.get(),
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("assistant.send after silent sweep failed: %v", err)
	}
	sends := host.got("session.send")
	if len(sends) != 2 {
		t.Fatalf("expected 1 sweep /compact + 1 user message, got %d: %s", len(sends), sends)
	}
}

func TestAgySilentCompactionCheckpointAllowsInputWithoutSettling(t *testing.T) {
	n, companion, _ := runtimeCompactFixture(t)
	id := runtimeCompactTestID
	row, host, _ := n.runtimes.rowOf(id)
	row.Status, row.LastText = proto.StatusDone, "Business reply"
	row.UpdatedAt = time.Now().UTC().Add(-time.Hour)
	before := row.UpdatedAt
	n.runtimes.setSessions(host, []proto.Session{row})
	unlock := n.execution().Writes().Take(id)
	compact, err := n.startRuntimeCompactionLocked(t.Context(), host, id, true, true, false)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	row.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: time.Now().Add(-35 * time.Second)}
	row.Status, row.Rev, row.UpdatedAt = proto.StatusWorking, 2, row.Compaction.StartedAt
	n.runtimes.setSessions(host, []proto.Session{row})
	row.Status, row.Rev = proto.StatusDone, 3 // The checkpoint alone can look idle.
	n.runtimes.setSessions(host, []proto.Session{row})
	if err := companion.peer.Notify("session.compaction.checkpoint", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := n.agyIdleCompactBeforeInput(ctx, host, id, "follow-up", nil, true, false); err != nil {
		t.Fatalf("input still blocked after checkpoint: %v", err)
	}
	row.Status, row.Rev, row.UpdatedAt, row.LastText = proto.StatusWorking, 6, time.Now().UTC(), "Context compacted"
	n.runtimes.setSessions(host, []proto.Session{row})
	if got := listed(t, n)[id]; !n.runtimes.compacting(id) || got.Status != proto.StatusDone || !got.UpdatedAt.Equal(before) || got.LastText != "Business reply" {
		t.Fatalf("checkpoint exposed wrap-up work: %+v", got)
	}
	if err := companion.peer.Notify("session.compaction.settled", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-compact.done:
	case <-ctx.Done():
		t.Fatal("prompt completion did not settle compaction")
	}
	if got := listed(t, n)[id]; got.Status != proto.StatusDone || !got.UpdatedAt.Equal(before) || got.LastText != "Business reply" {
		t.Fatalf("settlement exposed the last working row: %+v", got)
	}
	row.Compaction, row.Status, row.Rev = nil, proto.StatusDone, 9
	n.runtimes.setSessions(host, []proto.Session{row})
	if got := listed(t, n)[id]; got.Compaction.State != proto.CompactionDone || !got.UpdatedAt.Equal(before) || got.LastText != "Business reply" {
		t.Fatalf("final compact export replaced the preview: %+v", got)
	}
}

func TestAgyIdleAutoCompactBeforeInputFailureStillDelivers(t *testing.T) {
	for _, tc := range []struct {
		code string
		want int
	}{{"compact_failed", 4}, {"usage_limit", 3}} {
		t.Run(tc.code, func(t *testing.T) {
			n, host, _ := runtimeCompactFixture(t)
			base := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
			clock := setAgyIdleClock(n, base)
			first := proto.Session{SessionID: "agy-44444444-5555-6666-7777-888888888888", Cwd: filepath.Join(n.home, "proj"),
				Status: proto.StatusDone, Rev: 1, ContextTokens: 300_000, UpdatedAt: base}
			peer := first
			peer.SessionID = "agy-55555555-aaaa-bbbb-cccc-555555555555"
			for _, row := range []proto.Session{first, peer} {
				recordtest.Put(n.state, row.SessionID, recordtest.Row{Launcher: agyAgent, Cwd: row.Cwd})
			}
			pushAgyRow(t, n, host, first, peer)
			host.mu.Lock()
			host.answer = func(method string, params json.RawMessage) (any, error) {
				var p struct{ Text string }
				if method == "session.send" && json.Unmarshal(params, &p) == nil && p.Text == "/compact" {
					return nil, &rpc.Error{Code: tc.code, Message: "temporary failure"}
				}
				return map[string]any{"ok": true}, nil
			}
			host.mu.Unlock()
			clock.set(base.Add(15 * time.Minute))
			for _, row := range []proto.Session{first, peer} {
				if _, err := nodeCall(t, n, "session.send", map[string]any{
					"session_id": row.SessionID, "text": "continue", "client_msg_id": row.SessionID,
				}); err != nil {
					t.Fatal(err)
				}
			}
			sends := host.got("session.send")
			if len(sends) != tc.want {
				t.Fatalf("expected both inputs and %d compact attempts, got %s", tc.want-2, sends)
			}
			for _, i := range []int{1, tc.want - 1} {
				var p struct{ Text string }
				if json.Unmarshal(sends[i], &p) != nil || p.Text != "continue" {
					t.Fatalf("send %d lost the user's input: %s", i, sends[i])
				}
			}
		})
	}
}

func TestAgyIdleAutoCompactGuardsAndConfiguration(t *testing.T) {
	base := time.Date(2026, 11, 27, 13, 0, 0, 0, time.UTC)

	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	h := n.runtimes.ownerOf(runtimeCompactTestID)
	managedID := runtimeCompactTestID
	manage := func(id string) {
		recordtest.Put(n.state, id, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, "proj")})
	}
	unmanagedID := "agy-55555555-6666-7777-8888-999999999999"
	recordtest.Put(n.state, managedID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, "proj")})

	readyRow := func(id string) proto.Session {
		return proto.Session{
			SessionID: id, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusDone,
			Rev: 1, ContextTokens: 250_000, UpdatedAt: base,
		}
	}

	// The connection lists both rows over the thresholds, so nothing but the guard under test can refuse them.
	pushAgyRow(t, n, host, readyRow(managedID), readyRow(unmanagedID))
	clock.set(base.Add(15 * time.Minute))
	cases := []struct {
		name  string
		setup func() (proto.Session, func())
	}{
		{"unmanaged session", func() (proto.Session, func()) {
			return readyRow(unmanagedID), func() { manage(unmanagedID) }
		}},
		{"node active ask", func() (proto.Session, func()) {
			_, leave := n.activeAsks.Enter(t.Context(), proto.Interaction{SessionID: managedID, Kind: proto.IxQuestion})
			return readyRow(managedID), func() { leave() }
		}},
		{"hub pending interaction via node.configure", func() (proto.Session, func()) {
			if _, err := nodeCall(t, n, "node.configure", map[string]any{"pending_interaction_sessions": []string{managedID}}); err != nil {
				t.Fatal(err)
			}
			return readyRow(managedID), func() {
				_, _ = nodeCall(t, n, "node.configure", map[string]any{"pending_interaction_sessions": []string{}})
			}
		}},
		{"state tasks running", func() (proto.Session, func()) {
			recordtest.Put(n.state, managedID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, "proj"), Tasks: []string{"t1"}})
			return readyRow(managedID), func() {
				recordtest.Put(n.state, managedID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, "proj")})
			}
		}},
		{"node draining for a reload", func() (proto.Session, func()) {
			previous := n.reload
			n.reload = &ResidentReload{preparing: true}
			return readyRow(managedID), func() { n.reload = previous }
		}},
		{"compaction already running", func() (proto.Session, func()) {
			c, err := n.runtimes.beginCompaction(t.Context(), h, managedID, true, false)
			if err != nil {
				t.Fatal(err)
			}
			return readyRow(managedID), func() { n.finishRuntimeCompaction(managedID, c, nil) }
		}},
		{"external terminal presence lock", func() (proto.Session, func()) {
			prev := agyPresenceLockProbe
			agyPresenceLockProbe = func(string) agyLockState { return agyLockHeld }
			return readyRow(managedID), func() { agyPresenceLockProbe = prev }
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, ready := agyIdleReadyNow(n, h, readyRow(managedID), clock.get()); !ready {
				t.Fatal("the row is not ready before the guard")
			}
			row, cleanup := tc.setup()
			_, ready := agyIdleReadyNow(n, h, row, clock.get())
			cleanup()
			if ready {
				t.Fatalf("guard %q unexpectedly allowed compaction", tc.name)
			}
			if _, ready := agyIdleReadyNow(n, h, row, clock.get()); !ready {
				t.Fatalf("the same row is not ready without guard %q", tc.name)
			}
		})
	}
	testSetKnown(

		// Custom thresholds and disable toggle via node.configure (preserving existing claude_dirs).
		n, []string{"/tmp/kept-claude-dir"})
	if _, err := nodeCall(t, n, "node.configure", map[string]any{
		"agy_idle_compaction": assistantwire.AgyIdleCompaction{Enabled: false, IdleMinutes: 5, ContextTokens: 150_000},
	}); err != nil {
		t.Fatal(err)
	}
	if n.agyIdleCompactionPolicy().Enabled {
		t.Fatal("expected policy to be disabled via node.configure")
	}
	if _, ready := agyIdleReadyNow(n, h, readyRow(managedID), clock.get()); ready {
		t.Fatal("disabled policy should block compaction")
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{
		"agy_idle_compaction": assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 5, ContextTokens: 150_000},
	}); err != nil {
		t.Fatal(err)
	}
	r := readyRow(managedID)
	r.ContextTokens = 160_000
	r.UpdatedAt = clock.get()
	pushAgyRow(t, n, host, r)
	clock.set(clock.get().Add(5 * time.Minute))
	if _, ready := agyIdleReadyNow(n, h, r, clock.get()); !ready {
		t.Fatal("custom thresholds (5m / 150k) should allow compaction at 5m / 160k")
	}
}

// An input that leaves while its compaction runs does not end it: the prompt settles later, gives its slot back and keeps
// the session from another.
func TestAgyCanceledInputLeavesItsCompactionToSettle(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	setAgyIdleClock(n, base.Add(20*time.Second))
	n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, MainCompactWindow: 400_000})
	row := proto.Session{SessionID: "agy-45454545-1111-2222-3333-444444444444", Cwd: filepath.Join(n.home, "project"), Status: proto.StatusDone,
		Rev: 1, ContextTokens: 450_000, ContextWindow: 500_000, UpdatedAt: base}
	id := row.SessionID
	recordtest.Put(n.state, id, recordtest.Row{Launcher: agyAgent, Cwd: row.Cwd, RuntimeAssistant: true})
	pushAgyRow(t, n, host, row)
	h := n.runtimes.ownerOf(id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- n.agyIdleCompactBeforeInput(ctx, h, id, "next", nil, true, false) }()
	waitFor(t, "the compaction before the input", func() bool { return n.runtimes.compacting(id) && len(host.got("session.send")) == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || n.agyIdle.InFlight() != 1 {
		t.Fatalf("canceled input = %v with %d in flight, want canceled and its compaction still running", err, n.agyIdle.InFlight())
	}
	if err := host.peer.Notify("session.compaction.settled", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the slot given back", func() bool { return n.agyIdle.InFlight() == 0 })
	if st, _ := n.agyIdle.Snapshot(id); !st.Attempted() || !st.WarmAttempt() || st.AttemptToken() != 0 {
		t.Fatalf("settled state = %+v, want its warm latch kept", st)
	}
	if err := n.agyIdleCompactBeforeInput(t.Context(), h, id, "again", nil, true, false); err != nil || len(host.got("session.send")) != 1 {
		t.Fatalf("another input: %v, sends %s, want the one compaction", err, host.got("session.send"))
	}
}

// A saved Antigravity profile runs under a runtime id of its own. An input that asks for the compaction gets it there.
func TestAgyExplicitCompactOnAManagedProfile(t *testing.T) {
	n, builtin, _ := runtimeCompactFixture(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "agy-work", "Antigravity Work", "agy-work", agyAgent
	host := dialRuntime(t, n, hello)
	row := proto.Session{
		SessionID: "agy-work-11111111-2222-4333-8444-555555555501", Cwd: filepath.Join(n.home, "project"), Status: proto.StatusIdle,
		Rev: 1, UpdatedAt: time.Now().UTC(), ContextTokens: 90_000, ContextWindow: 100_000,
		Capabilities: &proto.SessionCapabilities{Send: true, IdleCompactIfFull: true},
	}
	id := row.SessionID
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "agy-work", Cwd: row.Cwd})
	pushAgyRow(t, n, host, row)
	h := n.runtimes.ownerOf(id)
	type answer struct {
		generation string
		err        error
	}
	done := make(chan answer, 1)
	go func() {
		generation, err := n.compactIdleAgyTask(t.Context(), h, id, h.currentProfileGen(), h.closeGenOf(id))
		done <- answer{generation, err}
	}()
	waitFor(t, "compact or refusal", func() bool { return len(host.got("session.send")) != 0 || len(done) > 0 })
	if len(done) > 0 {
		t.Fatalf("refused: %+v", <-done)
	}
	sent := rawMap(host.got("session.send")[0])
	generation := str(sent["compaction_generation"])
	// Only a silent request for a session already running carries a generation (beginCompaction).
	if sent["session_id"] != id || sent["text"] != "/compact" || sent["silent_compaction"] != true || generation == "" {
		t.Fatalf("request %v, want a silent compaction of %s while it runs", sent, id)
	}
	if err := host.peer.Notify("session.compaction.settled", map[string]any{"session_id": id, "generation": generation, "checkpoint": true}); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || got.generation != generation {
		t.Fatalf("answer %+v, want generation %s", got, generation)
	}
	if len(host.got("session.send")) != 1 || len(builtin.got("session.send")) != 0 {
		t.Fatalf("sends %s, builtin %s", host.got("session.send"), builtin.got("session.send"))
	}
}

func explicitAgyFixture(t *testing.T, tokens, window int32) (*Node, *fakeRuntime, proto.Session) {
	t.Helper()
	n, host, _ := runtimeCompactFixture(t)
	row := proto.Session{
		SessionID: "agy-22222222-3333-4444-5555-666666666666", Cwd: filepath.Join(n.home, "project"),
		Status: proto.StatusIdle, Rev: 1, UpdatedAt: time.Now().UTC(),
		ContextTokens: tokens, ContextWindow: window,
		Capabilities: &proto.SessionCapabilities{Send: true, IdleCompactIfFull: true},
	}
	recordtest.Put(n.state, row.SessionID, recordtest.Row{Launcher: "agy", Cwd: row.Cwd})
	pushAgyRow(t, n, host, row)
	return n, host, row
}

func explicitAgySend(ctx context.Context, n *Node, id string) (any, error) {
	raw, _ := json.Marshal(map[string]any{"session_id": id, "text": "next", "compact_if_full": true, "require_idle_compact": true, "client_msg_id": "explicit-task"})
	return n.handle(ctx, "session.send", raw)
}

func TestTerminalAgyCompactIfFull(t *testing.T) {
	for _, route := range []string{"direct", "leased"} {
		t.Run(route, func(t *testing.T) {
			n, f, home := herdrNode(t)
			agent := agyTestAgent(agyTestPane, home, "")
			seedAgents(t, n, f, agent)
			stubAgyNativePrompt(t, n, f, agyTestPane, agyTestID)
			f.reply("agent.get", map[string]any{"agent": agent})
			params := map[string]any{"session_id": agyTestRow, "text": "wake", "compact_if_full": true, "require_idle_compact": true}
			if route == "leased" { // A terminal lease bypasses the direct work-agent handler.
				params["route"] = proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: terminalRouteID(agyTestPane)}
			}
			_, err := request(t, n, "session.send", params)
			requireAgyNotSent(t, err)

			delete(params, "require_idle_compact")
			if _, err := request(t, n, "session.send", params); err != nil {
				t.Fatal(err)
			}
			if got := f.trace("agent.prompt", "pane.send_text"); len(got) != 1 || !strings.Contains(got[0], "wake") {
				t.Fatalf("delivered %q", got)
			}
		})
	}
}

func TestAgyExplicitCompactBoundary(t *testing.T) {
	for _, window := range []int32{0, 100000} {
		n, host, row := explicitAgyFixture(t, 84999, window)
		res, err := explicitAgySend(t.Context(), n, row.SessionID)
		if err != nil || len(host.got("session.send")) != 1 || res.(map[string]any)["compacted"] != nil || !strings.Contains(string(host.got("session.send")[0]), "next") {
			t.Fatalf("window %d: %v %v sends %s", window, res, err, host.got("session.send"))
		}
	}
}

func requireAgyNotSent(t *testing.T, err error) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || deliveredOf(re) != deliveredNone || re.Code != proto.CodeCompactFailed || !(strings.Contains(err.Error(), "not sent") || strings.Contains(err.Error(), "未发送")) {
		t.Fatalf("expected undelivered compact failure, got %v", err)
	}
}

func TestAgyExplicitCompactGuards(t *testing.T) {
	for _, reason := range []string{"old", "busy", "pending", "quota", "slots", "unmanaged", "remote"} {
		t.Run(reason, func(t *testing.T) {
			n, host, row := explicitAgyFixture(t, 85000, 100000)
			id := row.SessionID
			h := n.runtimes.ownerOf(id)
			switch reason {
			case "old":
				row.Capabilities = nil
			case "busy":
				row.Status = proto.StatusWorking
			case "pending":
				n.setPendingInteractionSessions([]string{id})
			case "quota":
				scope := agyIdleQuotaScope(h, row)
				n.agyQuota.Restore(&devicewire.AgyIdleQuotas{Scopes: map[string]devicewire.AgyIdleQuota{scope: {Failures: 1, FailedAt: time.Now()}}}, nil, n.logger)
			case "slots":
				for n.agyIdle.TryAcquireSlot() {
					defer n.agyIdle.ReleaseSlot()
				}
			case "unmanaged":
				id = "agy-33333333-3333-4444-5555-666666666666"
				row.SessionID = id
			case "remote":
				h.mu.Lock()
				h.hello.Caps.RemoteAgent = true
				h.mu.Unlock()
			}
			row.Rev++
			pushAgyRow(t, n, host, row)
			_, err := explicitAgySend(t.Context(), n, id)
			requireAgyNotSent(t, err)
			if got := host.got("session.send"); len(got) != 0 {
				t.Fatalf("delivered %s", got)
			}
			// The same task still accepts an older manager's best-effort wake.
			_, err = request(t, n, "session.send", map[string]any{"session_id": id, "text": "wake", "compact_if_full": true, "client_msg_id": "wait-until:x"})
			got := host.got("session.send")
			if err != nil || len(got) != 1 || rawMap(got[0])["text"] != "wake" || rawMap(got[0])["require_idle"] != nil {
				t.Fatalf("legacy wake: %v, sends %s", err, got)
			}
		})
	}
}

// The delivery's close generation fences the compaction before it starts.
func TestAgyExplicitCompactRefusesAnotherCloseGeneration(t *testing.T) {
	n, host, row := explicitAgyFixture(t, 90000, 100000)
	h := n.runtimes.ownerOf(row.SessionID)
	gen, closeGen := h.currentProfileGen(), h.closeGenOf(row.SessionID)
	if _, err := n.compactIdleAgyTask(t.Context(), h, row.SessionID, gen, closeGen+1); rpcCode(err) != proto.CodeCompactFailed || len(host.got("session.send")) != 0 {
		t.Fatalf("another close generation: %v, sends %s", err, host.got("session.send"))
	}
	if got := n.agyIdle.InFlight(); got != 0 {
		t.Fatalf("slots in flight = %d, want 0", got)
	}
}

func TestAgyExplicitCompactGeneration(t *testing.T) {
	for _, result := range []string{"success", "missing", "close", "cancel", "failure", "pending"} {
		t.Run(result, func(t *testing.T) {
			n, host, row := explicitAgyFixture(t, 85000, 100000)
			id := row.SessionID
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 2)
			send := func() {
				res, err := explicitAgySend(ctx, n, id)
				if err == nil && result == "success" && res.(map[string]any)["compacted"] != true {
					t.Errorf("receipt %v", res)
				}
				done <- err
			}
			go send()
			waitFor(t, "compact or refusal", func() bool { return len(host.got("session.send")) != 0 || len(done) > 0 })
			if len(host.got("session.send")) == 0 {
				t.Fatal(<-done)
			}
			var p struct {
				Text       string
				Generation string `json:"compaction_generation"`
			}
			if err := json.Unmarshal(host.got("session.send")[0], &p); err != nil || p.Text != "/compact" || p.Generation == "" {
				t.Fatalf("compact %s", host.got("session.send"))
			}
			h := n.runtimes.ownerOf(id)
			if n.runtimes.settleGeneration(h, id, "", "stale", true) || n.runtimes.settleCompaction(h, id, "") {
				t.Fatal("accepted stale result")
			}
			row.Rev++
			pushAgyRow(t, n, host, row)
			if !n.runtimes.compacting(id) {
				t.Fatal("idle row released the input")
			}
			event := map[string]any{"session_id": id, "generation": p.Generation, "checkpoint": result != "missing"}
			switch result {
			case "success":
				go func() { _, err := explicitAgySend(ctx, n, id); done <- err }()
			case "cancel":
				cancel()
				requireAgyNotSent(t, <-done)
			case "close":
				n.runtimes.markClosedAtGen(h, id, 0, false)
			case "pending":
				n.setPendingInteractionSessions([]string{id})
			case "failure":
				event["error"] = "compaction interrupted"
			}
			if err := host.peer.Notify("session.compaction.settled", event); err != nil {
				t.Fatal(err)
			}
			if result == "success" {
				for range 2 {
					if err := <-done; err != nil {
						t.Fatal(err)
					}
				}
				if _, err := explicitAgySend(ctx, n, id); err != nil {
					t.Fatal(err)
				}
				got := host.got("session.send")
				var delivery struct {
					RequireIdle bool   `json:"require_idle"`
					Generation  string `json:"require_compaction_generation"`
					Text        string
				}
				if len(got) != 2 || json.Unmarshal(got[1], &delivery) != nil || !delivery.RequireIdle || delivery.Generation != p.Generation || delivery.Text != "next" {
					t.Fatalf("sends %s", got)
				}
				return
			}
			if result != "cancel" {
				requireAgyNotSent(t, <-done)
			}
			if result == "missing" || result == "failure" {
				_, err := explicitAgySend(ctx, n, id)
				requireAgyNotSent(t, err)
			}
			waitFor(t, "slot released", func() bool { return n.agyIdle.InFlight() == 0 })
			if got := host.got("session.send"); len(got) != 1 {
				t.Fatalf("sends %s", got)
			}
		})
	}
}

func TestAgyIdleAutoCompactMultiCompanionIsolationAndCleanup(t *testing.T) {
	base := time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC)

	n, host1, _ := runtimeCompactFixture(t)
	n.agyIdle.SetMaxConcurrent(3)
	clock := setAgyIdleClock(n, base)

	hello2 := assistantRuntimeHello()
	hello2["runtime"], hello2["name"], hello2["launcher"], hello2["agent"] = "agy-alt", "Antigravity Alt", "agy-alt", "agy"
	host2 := dialRuntime(t, n, hello2)

	latchedID := runtimeCompactTestID
	failedID := "agy-66666666-7777-8888-9999-aaaaaaaaaaaa"
	otherID := "agy-77777777-8888-9999-aaaa-bbbbbbbbbbbb"
	failoverID := "agy-88888888-9999-aaaa-bbbb-cccccccccccc"
	cwd1 := filepath.Join(n.home, "proj1")
	cwd2 := filepath.Join(n.home, "proj2")
	recordtest.Put(n.state, latchedID, recordtest.Row{Launcher: "agy", Cwd: cwd1})
	recordtest.Put(n.state, failedID, recordtest.Row{Launcher: "agy", Cwd: cwd1})
	recordtest.Put(n.state, otherID, recordtest.Row{Launcher: "agy-alt", Cwd: cwd2})
	recordtest.Put(n.state, failoverID, recordtest.Row{Launcher: "agy", Cwd: cwd1})

	// Fail compaction for failedID so it enters the 5-minute retry cooldown.
	host1.mu.Lock()
	host1.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.send" {
			var p runtimeCallParams
			_ = json.Unmarshal(params, &p)
			if p.SessionID == failedID && p.Text == "/compact" {
				return nil, &rpc.Error{Code: "compact_failed", Message: "temporary failure"}
			}
		}
		return map[string]any{"ok": true}, nil
	}
	host1.mu.Unlock()

	pushAgyRow(t, n, host1,
		proto.Session{SessionID: latchedID, Cwd: cwd1, Status: proto.StatusDone, Rev: 2, ContextTokens: 240_000, UpdatedAt: base},
		proto.Session{SessionID: failedID, Cwd: cwd1, Status: proto.StatusDone, Rev: 1, ContextTokens: 240_000, UpdatedAt: base},
		proto.Session{SessionID: failoverID, Cwd: cwd1, Status: proto.StatusDone, Rev: 1, ContextTokens: 240_000, UpdatedAt: base},
	)
	pushAgyRow(t, n, host2,
		proto.Session{SessionID: otherID, Cwd: cwd2, Status: proto.StatusDone, Rev: 1, ContextTokens: 100_000, UpdatedAt: base},
	)

	// Sweep compacts latchedID and failoverID (both stay >= 200k -> latched) and fails failedID (5m cooldown).
	clock.set(base.Add(12 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	waitFor(t, "host1 received initial /compact attempts", func() bool {
		return len(host1.got("session.send")) == 3
	})
	// Wait until failedID's failed attempt has recorded its 5-minute cooldown in agyIdle.
	waitFor(t, "failedID recorded failure cooldown", func() bool {
		st, ok := n.agyIdle.Snapshot(failedID)
		return ok && !st.Attempted() && !st.LastAttempt().IsZero()
	})
	// Settle latchedID and failoverID without shrinking tokens (staying >= 200k keeps attempted=true).
	pushAgyRow(t, n, host1,
		proto.Session{SessionID: latchedID, Cwd: cwd1, Status: proto.StatusDone, Rev: 3, ContextTokens: 240_000, UpdatedAt: base},
		proto.Session{SessionID: failedID, Cwd: cwd1, Status: proto.StatusDone, Rev: 1, ContextTokens: 240_000, UpdatedAt: base},
		proto.Session{SessionID: failoverID, Cwd: cwd1, Status: proto.StatusDone, Rev: 2, ContextTokens: 240_000, UpdatedAt: base},
	)
	waitFor(t, "host1 compactions settled", func() bool {
		return !n.runtimes.compacting(latchedID) && !n.runtimes.compacting(failoverID)
	})

	// 1. Companion 2 pushes its own list -> MUST NOT wipe companion 1's latch or 5-minute retry cooldown.
	//    Push a second serial runtime.sessions on host2 as an OnEvent barrier so the first observeAgySessions finishes.
	pushAgyRow(t, n, host2,
		proto.Session{SessionID: otherID, Cwd: cwd2, Status: proto.StatusDone, Rev: 2, ContextTokens: 120_000, UpdatedAt: clock.get()},
	)
	pushAgyRow(t, n, host2,
		proto.Session{SessionID: otherID, Cwd: cwd2, Status: proto.StatusDone, Rev: 3, ContextTokens: 120_000, UpdatedAt: clock.get()},
	)
	clock.set(base.Add(14 * time.Minute)) // only 2m since failedID failed (< 5m cooldown)
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	if _, ready := agyIdleReadyNow(n, n.runtimes.ownerOf(latchedID), proto.Session{SessionID: latchedID, Cwd: cwd1, Status: proto.StatusDone, Rev: 3, ContextTokens: 240_000, UpdatedAt: base}, clock.get()); ready {
		t.Fatal("companion 2 session list wiped companion 1 attempted latch")
	}
	if _, ready := agyIdleReadyNow(n, n.runtimes.ownerOf(failedID), proto.Session{SessionID: failedID, Cwd: cwd1, Status: proto.StatusDone, Rev: 1, ContextTokens: 240_000, UpdatedAt: base}, clock.get()); ready {
		t.Fatal("companion 2 session list wiped companion 1 failure cooldown")
	}
	if sends := host1.got("session.send"); len(sends) != 3 {
		t.Fatalf("companion 1 sessions unexpectedly re-compacted after companion 2 push: got %d sends", len(sends))
	}

	// 2. Non-owner companion 2 also listing host1's latchedID (offline with ContextTokens=0) must NOT reset host1's latch.
	if err := host2.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
		{SessionID: otherID, Cwd: cwd2, Status: proto.StatusDone, Rev: 4, ContextTokens: 120_000, UpdatedAt: clock.get()},
		{SessionID: latchedID, Cwd: cwd1, Status: proto.StatusOffline, Rev: 1, ContextTokens: 0, UpdatedAt: clock.get()},
		{SessionID: failoverID, Cwd: cwd1, Status: proto.StatusOffline, Rev: 2, ContextTokens: 240_000, UpdatedAt: base},
	}}); err != nil {
		t.Fatal(err)
	}
	// Serial OnEvent barrier on host2: observing rev 5 guarantees rev 4's observeAgySessions has completed.
	if err := host2.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
		{SessionID: otherID, Cwd: cwd2, Status: proto.StatusDone, Rev: 5, ContextTokens: 120_000, UpdatedAt: clock.get()},
		{SessionID: latchedID, Cwd: cwd1, Status: proto.StatusOffline, Rev: 1, ContextTokens: 0, UpdatedAt: clock.get()},
		{SessionID: failoverID, Cwd: cwd1, Status: proto.StatusOffline, Rev: 2, ContextTokens: 240_000, UpdatedAt: base},
	}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "host2 rev 5 observed", func() bool {
		got, _, ok := n.runtimes.rowOf(otherID)
		return ok && got.Rev == 5
	})
	if owner := n.runtimes.ownerOf(latchedID); owner == nil || owner.id() != "agy" {
		t.Fatalf("expected host1 (agy) to remain owner of latchedID, got %v", owner)
	}
	if _, ready := agyIdleReadyNow(n, n.runtimes.ownerOf(latchedID), proto.Session{SessionID: latchedID, Cwd: cwd1, Status: proto.StatusDone, Rev: 3, ContextTokens: 240_000, UpdatedAt: base}, clock.get()); ready {
		t.Fatal("non-owner companion reporting 0 tokens wiped owner attempted latch")
	}

	// 3. Ownership failover: host1 stops listing failoverID (and failedID), while host2 already lists failoverID.
	//    failedID (no longer owned by anyone) is pruned; failoverID (now owned by host2) keeps its attempted latch.
	pushAgyRow(t, n, host1,
		proto.Session{SessionID: latchedID, Cwd: cwd1, Status: proto.StatusDone, Rev: 4, ContextTokens: 240_000, UpdatedAt: base},
	)
	waitFor(t, "failoverID transferred to host2 and failedID pruned", func() bool {
		if n.runtimes.ownerOf(failoverID) == nil || n.runtimes.ownerOf(failoverID).id() != "agy-alt" || n.runtimes.ownerOf(failedID) != nil {
			return false
		}
		_, failedKept := n.agyIdle.Snapshot(failedID)
		return !failedKept
	})
	if _, failoverKept := n.agyIdle.Snapshot(failoverID); !failoverKept {
		t.Fatal("session handed off to another AGY companion lost its idle compaction latch")
	}
	// host2 promotes failoverID to live (StatusDone, still >= 200k tokens): latch must still hold.
	if err := host2.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
		{SessionID: otherID, Cwd: cwd2, Status: proto.StatusDone, Rev: 6, ContextTokens: 120_000, UpdatedAt: clock.get()},
		{SessionID: failoverID, Cwd: cwd1, Status: proto.StatusDone, Rev: 3, ContextTokens: 240_000, UpdatedAt: base},
	}}); err != nil {
		t.Fatal(err)
	}
	// Serial OnEvent barrier on host2: observing rev 4 guarantees rev 3's observeAgySessions has completed.
	if err := host2.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
		{SessionID: otherID, Cwd: cwd2, Status: proto.StatusDone, Rev: 7, ContextTokens: 120_000, UpdatedAt: clock.get()},
		{SessionID: failoverID, Cwd: cwd1, Status: proto.StatusDone, Rev: 4, ContextTokens: 240_000, UpdatedAt: base},
	}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "failoverID live on host2", func() bool {
		got, _, ok := n.runtimes.rowOf(failoverID)
		return ok && got.Status == proto.StatusDone && got.Rev == 4
	})
	if _, ready := agyIdleReadyNow(n, n.runtimes.ownerOf(failoverID), proto.Session{SessionID: failoverID, Cwd: cwd1, Status: proto.StatusDone, Rev: 4, ContextTokens: 240_000, UpdatedAt: base}, clock.get()); ready {
		t.Fatal("failover session unexpectedly re-compacted after ownership transfer")
	}

	// 4. Disconnecting host2 cleans up host2's unowned sessions on the next sweep (no memory leak).
	_ = host2.conn.Close()
	waitFor(t, "host2 disconnected", func() bool {
		return n.runtimes.ownerOf(otherID) == nil && n.runtimes.ownerOf(failoverID) == nil
	})
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	_, otherKept := n.agyIdle.Snapshot(otherID)
	_, failoverStillKept := n.agyIdle.Snapshot(failoverID)
	_, latchedStillKept := n.agyIdle.Snapshot(latchedID)
	if otherKept || failoverStillKept {
		t.Fatalf("disconnected companion sessions leaked after sweep: other=%v failover=%v", otherKept, failoverStillKept)
	}
	if !latchedStillKept {
		t.Fatal("connected companion session was unexpectedly pruned during sweep")
	}
}

func TestAgyIdleAutoCompactFailoverWindowReconnectStaleSnapshot(t *testing.T) {
	base := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)

	n, host1, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	cwd := filepath.Join(n.home, "proj")
	s1 := runtimeCompactTestID
	recordtest.Put(n.state, s1, recordtest.Row{Launcher: "agy", Cwd: cwd})
	pushAgyRow(t, n, host1, proto.Session{
		SessionID: s1, Cwd: cwd, Status: proto.StatusDone, Rev: 2, ContextTokens: 240_000, UpdatedAt: base,
	})
	// Serial OnEvent barrier on host1 so rev 2's observeAgySessions finishes before failover checks.
	pushAgyRow(t, n, host1, proto.Session{
		SessionID: s1, Cwd: cwd, Status: proto.StatusDone, Rev: 3, ContextTokens: 240_000, UpdatedAt: base,
	})
	h1 := n.runtimes.ownerOf(s1)
	if h1 == nil {
		t.Fatal("expected host1 to own s1")
	}

	// 1. Stale snapshot / non-owner companion must NOT revert st.host, send /compact, or poison cooldown.
	hello2 := assistantRuntimeHello()
	hello2["runtime"], hello2["name"], hello2["launcher"], hello2["agent"] = "agy-alt", "Antigravity Alt", "agy-alt", "agy"
	host2 := dialRuntime(t, n, hello2)
	clock.set(base.Add(25 * time.Minute))
	pushAgyRow(t, n, host2, proto.Session{
		SessionID: s1, Cwd: cwd, Status: proto.StatusDone, Rev: 4, ContextTokens: 240_000, UpdatedAt: base,
	})
	// Serial OnEvent barrier on host2 so rev 4's observeAgySessions finishes before pruning.
	pushAgyRow(t, n, host2, proto.Session{
		SessionID: s1, Cwd: cwd, Status: proto.StatusDone, Rev: 5, ContextTokens: 240_000, UpdatedAt: base,
	})
	h2 := n.runtimes.ownerOf(s1)
	if h2 == nil || h2 == h1 || h2.id() != "agy-alt" {
		t.Fatalf("expected host2 (agy-alt) to take over s1, got %v", h2)
	}
	// Advance past idle threshold so h1's stale row would look ready if ownership weren't checked.
	clock.set(base.Add(40 * time.Minute))
	// Stale snapshot claiming h1 owns s1 must not revert st.host from h2 back to h1.
	n.pruneAgyIdle(map[string]*runtimeConn{s1: h1})
	stAfterStaleSnap, ok := n.agyIdle.Snapshot(s1)
	if !ok || stAfterStaleSnap.Host() != h2 {
		t.Fatalf("stale snapshot reverted st.host to %v, want h2 (%v)", stAfterStaleSnap.Host(), h2)
	}
	// Non-owner h1 still has the row in h1.sessions, so h1.row(s1) is true; RunCompaction must refuse it.
	if !n.agyIdle.TryAcquireSlot() {
		t.Fatal("failed to reserve idle slot")
	}
	n.runAgyIdleCompaction(t.Context(), h1, s1, n.execution().Writes().TryTake)
	if sends := host1.got("session.send"); len(sends) != 0 {
		t.Fatalf("non-owner companion unexpectedly received /compact: %s", sends)
	}
	stAfterNonOwner, _ := n.agyIdle.Snapshot(s1)
	if stAfterNonOwner.Host() != h2 || stAfterNonOwner.Attempted() || !stAfterNonOwner.LastAttempt().IsZero() {
		t.Fatalf("non-owner RunCompaction mutated state: %+v", stAfterNonOwner)
	}

	// 2. Reconnect while replacement companion has said hello (!sessionsListed) must preserve attempted latch.
	s2 := "agy-99999999-aaaa-bbbb-cccc-dddddddddddd"
	recordtest.Put(n.state, s2, recordtest.Row{Launcher: "agy-alt", Cwd: cwd})
	hello3 := assistantRuntimeHello()
	hello3["runtime"], hello3["name"], hello3["launcher"], hello3["agent"], hello3["instance"] = "agy-reconn", "Antigravity Reconn", "agy-reconn", "agy", "inst-1"
	host3Old := dialRuntime(t, n, hello3)
	pushAgyRow(t, n, host3Old, proto.Session{
		SessionID: s2, Cwd: cwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 240_000, UpdatedAt: base,
	})
	h3Old := n.runtimes.ownerOf(s2)
	n.markAgyIdleAttempt(h3Old, s2, clock.get())
	// Replacement connection says hello with the same runtime+instance -> supersedes host3Old before pushing sessions.
	host3New := dialRuntime(t, n, hello3)
	waitFor(t, "host3Old removed while host3New has not listed sessions yet", func() bool {
		return n.runtimes.ownerOf(s2) == nil && runtimeConnClosed(h3Old)
	})
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	stReconn, ok := n.agyIdle.Snapshot(s2)
	if !ok || !stReconn.Attempted() {
		t.Fatalf("sweep wiped attempted latch while reconnecting companion had not listed sessions yet: (%+v, %v)", stReconn, ok)
	}
	// Once host3New pushes an empty list (sessionsListed=true) without s2, sweep prunes s2 cleanly.
	if err := host3New.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "host3New listed sessions", func() bool {
		return !n.runtimes.hasUnlistedAgyRuntime("agy-reconn")
	})
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	if _, s2StillKept := n.agyIdle.Snapshot(s2); s2StillKept {
		t.Fatal("stale session was not pruned after reconnecting companion listed sessions without it")
	}

	// 3. Failover window between peer.Close() and reg.remove(h): ownerOf is still non-nil -> latch must NOT be pruned.
	s3 := "agy-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	c1, c2 := net.Pipe()
	closedPeer := rpc.New("closed", c1)
	go func() { _ = closedPeer.Serve(t.Context(), c1) }()
	_ = c2.Close()
	<-closedPeer.Done()
	hClosed := n.runtimes.add(closedPeer)
	hClosed.mu.Lock()
	hClosed.acceptHello(runtimeHello{Runtime: "agy-closing", Agent: agyAgent})
	hClosed.ready = true
	hClosed.mu.Unlock()
	n.runtimes.setSessions(hClosed, []proto.Session{{SessionID: s3, Cwd: cwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 240_000}})
	n.markAgyIdleAttempt(hClosed, s3, clock.get())
	// Sweep while hClosed.peer is closed but reg.remove(hClosed) has not run yet (ownerOf(s3) == hClosed).
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	stClosing, ok := n.agyIdle.Snapshot(s3)
	if !ok || !stClosing.Attempted() {
		t.Fatalf("sweep wiped latch during peer.Close()->reg.remove failover window: (%+v, %v)", stClosing, ok)
	}
	// Also verify closed hClosed cannot execute RunCompaction.
	if !n.agyIdle.TryAcquireSlot() {
		t.Fatal("failed to reserve idle slot")
	}
	n.runAgyIdleCompaction(t.Context(), hClosed, s3, n.execution().Writes().TryTake)
	n.runtimes.remove(hClosed)
	// After remove(hClosed), s3 is truly unowned -> sweep prunes it.
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	if _, s3StillKept := n.agyIdle.Snapshot(s3); s3StillKept {
		t.Fatal("truly unowned session after remove(hClosed) was not pruned")
	}
}

// The sweep and an input share the slots: two compactions run at once, and the rest wait for the next sweep.
func TestAgyIdleSweepCapsAndReleasesSlots(t *testing.T) {
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	rows := make([]proto.Session, 4)
	for i := range rows {
		rows[i] = proto.Session{SessionID: fmt.Sprintf("agy-%d1111111-2222-3333-4444-555555555555", i+1), Cwd: filepath.Join(n.home, "proj"),
			Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base}
		recordtest.Put(n.state, rows[i].SessionID, recordtest.Row{Launcher: "agy", Cwd: rows[i].Cwd})
	}
	pushAgyRow(t, n, host, rows...)
	clock.set(base.Add(15 * time.Minute))
	compacting := func() (ids []string) {
		for _, row := range rows {
			if n.runtimes.compacting(row.SessionID) {
				ids = append(ids, row.SessionID)
			}
		}
		return ids
	}
	settle := func(failure string) {
		for _, id := range compacting() {
			if err := host.peer.Notify("session.compaction.settled", map[string]any{"session_id": id, "error": failure}); err != nil {
				t.Fatal(err)
			}
			failure = ""
		}
		waitFor(t, "slots drained", func() bool { return n.agyIdle.InFlight() == 0 })
	}
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	waitFor(t, "two compactions", func() bool { return len(host.got("session.send")) == 2 && len(compacting()) == 2 })
	for _, row := range rows {
		if n.runtimes.compacting(row.SessionID) {
			continue
		}
		if err := n.agyIdleCompactBeforeInput(t.Context(), n.runtimes.ownerOf(row.SessionID), row.SessionID, "next message", nil, false, false); err != nil {
			t.Fatalf("slot-capped pre-input returned error: %v", err)
		}
	}
	if got := n.agyIdle.InFlight(); got != 2 || len(host.got("session.send")) != 2 {
		t.Fatalf("an input went past the cap: %d in flight, sends %s", got, host.got("session.send"))
	}
	first := compacting()
	settle("Failed to read session")
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	waitFor(t, "the other two compactions", func() bool { return len(host.got("session.send")) == 4 && len(compacting()) == 2 })
	for _, id := range first {
		if n.runtimes.compacting(id) {
			t.Fatalf("%s was compacted again", id)
		}
	}
	settle("")
}

// The manager's assistant.idle_auto_compact_* values, sent with node.configure, move the assistant conversations'
// thresholds and leave the task Agents' alone; turning assistant.idle_auto_compact off stops only theirs (#17260).
func TestAgyIdleAutoCompactAssistantSettingsFromConfigure(t *testing.T) {
	base := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	h := n.runtimes.ownerOf(runtimeCompactTestID)
	assistantCwd := filepath.Join(n.home, ".persona", "assistant")
	mainID := runtimeCompactTestID
	taskID := "agy-88888888-9999-aaaa-bbbb-cccccccccccc"
	routineID := "agy-77777777-9999-aaaa-bbbb-cccccccccccc"
	projectCwd := filepath.Join(n.home, "proj")
	recordtest.Put(n.state, mainID, recordtest.Row{Launcher: "agy", Cwd: assistantCwd, IsMain: true})
	recordtest.Put(n.state, taskID, recordtest.Row{Launcher: "agy", Cwd: projectCwd})
	recordtest.Put(n.state, routineID, recordtest.Row{Launcher: "agy", Cwd: projectCwd, TaskExecution: true})
	mainRow := proto.Session{SessionID: mainID, Cwd: assistantCwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 160_000, UpdatedAt: base}
	taskRow := proto.Session{SessionID: taskID, Cwd: projectCwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 210_000, UpdatedAt: base}
	routineRow := proto.Session{SessionID: routineID, Cwd: projectCwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 210_000, UpdatedAt: base}
	pushAgyRow(t, n, host, mainRow, taskRow, routineRow)

	configure := func(p assistantwire.AgyIdleCompaction) {
		t.Helper()
		if _, err := nodeCall(t, n, "node.configure", map[string]any{"agy_idle_compaction": p}); err != nil {
			t.Fatal(err)
		}
	}
	configure(assistantwire.AgyIdleCompaction{
		Enabled: true, IdleMinutes: 10, ContextTokens: 200_000, AssistantIdleMinutes: 15, AssistantContextTokens: 150_000,
	})
	clock.set(base.Add(14 * time.Minute))
	if _, ready := agyIdleReadyNow(n, h, mainRow, clock.get()); ready {
		t.Fatal("main chat ready before its configured 15 minutes")
	}
	if _, ready := agyIdleReadyNow(n, h, taskRow, clock.get()); !ready {
		t.Fatal("task Agent should keep its own 10 minutes / 200,000 tokens")
	}
	if _, ready := agyIdleReadyNow(n, h, routineRow, clock.get()); ready {
		t.Fatal("scheduled assistant chat in a project became ready on task agent thresholds")
	}
	clock.set(base.Add(15 * time.Minute))
	if _, ready := agyIdleReadyNow(n, h, mainRow, clock.get()); !ready {
		t.Fatal("main chat should compact at its configured 15 minutes / 150,000 tokens")
	}
	n.markAgyIdleAttempt(h, mainID, clock.get())
	if _, ready := agyIdleReadyNow(n, h, routineRow, clock.get()); !ready {
		t.Fatal("scheduled assistant chat should become ready at the configured assistant thresholds")
	}

	configure(assistantwire.AgyIdleCompaction{
		Enabled: true, IdleMinutes: 10, ContextTokens: 200_000, AssistantOff: true, AssistantIdleMinutes: 15, AssistantContextTokens: 150_000,
	})
	if _, ready := agyIdleReadyNow(n, h, mainRow, clock.get()); ready {
		t.Fatal("assistant.idle_auto_compact off should stop the main chat's idle compaction")
	}
	if _, ready := agyIdleReadyNow(n, h, taskRow, clock.get()); !ready {
		t.Fatal("assistant.idle_auto_compact off should leave task Agents compacting")
	}
	// After state.load the recorded runtime role is sufficient, even without the last input's execution mode.
	recordtest.Put(n.state, routineID, recordtest.Row{Launcher: "agy", Cwd: projectCwd, RuntimeAssistant: true})
	if _, ready := agyIdleReadyNow(n, h, routineRow, clock.get()); ready {
		t.Fatal("assistant.idle_auto_compact off should stop the scheduled assistant chat's compaction")
	}

	// An older manager sends no assistant fields: assistant conversations keep the assistant's defaults.
	configure(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 10, ContextTokens: 200_000})
	if got := n.agyIdleCompactionPolicy().For(n.agyIdleAssistant(mainID)); !got.Enabled || got.IdleMinutes != 30 || got.ContextTokens != 300_000 {
		t.Fatalf("main chat thresholds from an older manager = %+v, want on, 30 minutes, 300000 tokens", got)
	}
	n.observeAgySessions(h, []proto.Session{mainRow, taskRow, routineRow})
	if st, _ := n.agyIdle.Snapshot(mainID); st.Attempted() {
		t.Fatal("raising the backstop threshold above the current context should clear its attempt latch")
	}
}

func TestAgyWarmCompactionAtTurnEndAssistantConversationsNotTasks(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	main := runtimeCompactTestID
	lead := "agy-66666666-7777-8888-9999-aaaaaaaaaaaa"
	background := "agy-77777777-8888-9999-aaaa-bbbbbbbbbbbb"
	task := "agy-88888888-9999-aaaa-bbbb-cccccccccccc"
	rows := []proto.Session{
		{SessionID: main, Status: proto.StatusWorking, ContextTokens: 399_999},
		{SessionID: lead, Status: proto.StatusWorking, ContextTokens: 400_000},
		{SessionID: background, Status: proto.StatusDone, ContextTokens: 400_000},
		{SessionID: task, Status: proto.StatusDone, ContextTokens: 400_000},
	}
	for i := range rows {
		row := &rows[i]
		row.Cwd = filepath.Join(n.home, "project", row.SessionID)
		row.Rev, row.UpdatedAt = 2, base
		recordtest.Put(n.state, row.SessionID, recordtest.Row{Launcher: "agy", Cwd: row.Cwd, RuntimeAssistant: row.SessionID != task,
			FollowsSetting: row.SessionID == lead || row.SessionID == background})
	}
	configure := func(p assistantwire.AgyIdleCompaction) {
		t.Helper()
		if _, err := nodeCall(t, n, "node.configure", map[string]any{"agy_idle_compaction": p}); err != nil {
			t.Fatal(err)
		}
	}
	policy := assistantwire.DefaultAgyIdleCompaction()
	policy.MainCompactWindow = 400_000
	policy.MainCompactSessions = []string{main, lead}
	configure(policy)
	pushAgyRow(t, n, host, rows...)
	owner := n.runtimes.ownerOf(main)
	ready := func(row proto.Session, at time.Time) bool {
		_, ok := agyIdleReadyNow(n, owner, row, at)
		return ok
	}
	if ready(rows[1], base.Add(time.Minute)) {
		t.Fatal("running leader was eligible for warm compaction")
	}
	settled := base.Add(time.Minute)
	clock.set(settled)
	for i := range rows[:2] {
		rows[i].Status, rows[i].Rev, rows[i].UpdatedAt = proto.StatusDone, 3, settled
	}
	pushAgyRow(t, n, host, rows...)
	// The leader's turn ended at its soft window: it compacts on that update, with no sweep and no idle minute (#35565).
	waitFor(t, "leader compacted at its turn's end", func() bool { return len(host.got("session.send")) == 1 && n.runtimes.compacting(lead) })
	if ready(rows[0], settled) {
		t.Fatal("warm compaction started below the context threshold")
	}
	// Usage may arrive in a later export of the same completed turn; the reaper's sweep compacts it then.
	rows[0].ContextTokens = 400_000
	pushAgyRow(t, n, host, rows...)
	for _, disabled := range []assistantwire.AgyIdleCompaction{
		{Enabled: false, MainCompactWindow: 400_000, MainCompactSessions: []string{main, lead}},
		{Enabled: true, AssistantOff: true, MainCompactWindow: 400_000, MainCompactSessions: []string{main, lead}},
		{Enabled: true, MainCompactSessions: []string{main, lead}},
		{Enabled: true}, // Older manager policy.
	} {
		configure(disabled)
		if ready(rows[0], settled) {
			t.Fatalf("warm compaction stayed eligible with policy %+v", disabled)
		}
	}
	configure(policy)
	// Any other Assistant conversation compacts between turns too (#24940); a task Agent keeps its idle thresholds.
	if !ready(rows[2], settled) {
		t.Fatal("an Assistant conversation outside main and leads was not eligible for warm compaction")
	}
	if ready(rows[3], settled) {
		t.Fatal("task Agent eligible for warm compaction")
	}
	rows[2].ContextTokens, rows[2].Rev = 399_999, 3 // below the window: the sweep below compacts main and lead only
	pushAgyRow(t, n, host, rows...)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := n.agyIdleCompactBeforeInput(ctx, owner, background, "next message", nil, true, false); err != nil || len(host.got("session.send")) != 1 {
		t.Fatalf("below-window assistant must not start a pre-input warm compaction: %v, %s", err, host.got("session.send"))
	}
	if err := n.agyIdleCompactBeforeInput(ctx, owner, task, "next message", nil, false, false); err != nil || len(host.got("session.send")) != 1 {
		t.Fatalf("task Agent must not start a pre-input warm compaction: %v, %s", err, host.got("session.send"))
	}
	n.sweepAgyIdleCompactions(t.Context(), settled)
	waitFor(t, "main and lead warm compactions", func() bool { return len(host.got("session.send")) == 2 })
	want := map[string]bool{main: true, lead: true}
	for _, raw := range host.got("session.send") {
		var p struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
			Assistant bool   `json:"assistant"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || !p.Assistant || p.Text != "/compact" || !want[p.SessionID] {
			t.Fatalf("unexpected compaction call %s (%v)", raw, err)
		}
		delete(want, p.SessionID)
		if c := n.runtimes.activeCompaction(p.SessionID); c == nil || !c.silent {
			t.Fatalf("%s compaction is not silent: %+v", p.SessionID, c)
		}
	}
	for i := range rows[:2] {
		rows[i].ContextTokens, rows[i].Rev, rows[i].UpdatedAt = 350_000, 4, settled
	}
	pushAgyRow(t, n, host, rows...)
	waitFor(t, "context below the soft threshold rearms both sessions", func() bool {
		stMain, okMain := n.agyIdle.Snapshot(main)
		stLead, okLead := n.agyIdle.Snapshot(lead)
		return n.agyIdle.InFlight() == 0 && okMain && !stMain.Attempted() && okLead && !stLead.Attempted()
	})
}

func TestAgyIdleAutoCompactPermanentUnreadableSurvivesNodeRestart(t *testing.T) {
	base := time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)
	taskID := "agy-deadbeef-1111-2222-3333-444444444444"

	// First node run: hits permanent unreadable error and persists state.
	n1, host1, _ := runtimeCompactFixture(t)
	clock1 := setAgyIdleClock(n1, base)
	n1.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000})
	var persistedMu sync.Mutex
	persistedJSON := map[string][]byte{}
	var marshalErr error
	recordtest.OnSave(n1.state, func(id string, v recordtest.Row) {
		raw, err := json.Marshal(v)
		persistedMu.Lock()
		if err != nil {
			if marshalErr == nil {
				marshalErr = err
			}
		} else {
			persistedJSON[id] = raw
		}
		persistedMu.Unlock()
	})
	cwd := filepath.Join(n1.home, "proj")
	recordtest.Put(n1.state, taskID, recordtest.Row{Launcher: "agy", Cwd: cwd})
	row := proto.Session{SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base}
	pushAgyRow(t, n1, host1, row)
	host1.mu.Lock()
	host1.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.send" {
			return nil, &rpc.Error{Code: "failed", Message: "Failed to read session " + taskID + "; retry, or load it with session/load"}
		}
		return map[string]any{"ok": true}, nil
	}
	host1.mu.Unlock()
	clock1.set(base.Add(time.Minute))
	if !n1.agyIdle.TryAcquireSlot() {
		t.Fatal("failed to reserve sweep slot on node1")
	}
	n1.runAgyIdleCompaction(t.Context(), n1.runtimes.ownerOf(taskID), taskID, n1.execution().Writes().TryTake)
	if got := len(host1.got("session.send")); got != 1 {
		t.Fatalf("node1 attempts = %d, want 1", got)
	}

	// Simulated node restart: round-trip through db.NodeSession (as hub state.put / state.load does)
	// so any missing field on db.NodeSession is caught immediately.
	n2, host2, _ := runtimeCompactFixture(t)
	clock2 := setAgyIdleClock(n2, base.Add(2*time.Hour))
	n2.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000})
	persistedMu.Lock()
	if marshalErr != nil {
		persistedMu.Unlock()
		t.Fatalf("marshal session record: %v", marshalErr)
	}
	snapshot := make(map[string][]byte, len(persistedJSON))
	for id, raw := range persistedJSON {
		snapshot[id] = raw
	}
	persistedMu.Unlock()
	loaded := map[string]recordtest.Row{}
	for id, raw := range snapshot {
		var hubRow db.NodeSession
		if err := json.Unmarshal(raw, &hubRow); err != nil {
			t.Fatalf("unmarshal db.NodeSession: %v", err)
		}
		hubOut, err := json.Marshal(hubRow)
		if err != nil {
			t.Fatalf("marshal db.NodeSession: %v", err)
		}
		var st recordtest.Row
		if err := json.Unmarshal(hubOut, &st); err != nil {
			t.Fatalf("unmarshal session record: %v", err)
		}
		loaded[id] = st
	}
	recordtest.Load(n2.state, loaded)
	pushAgyRow(t, n2, host2, row)

	// Sweep after restart must NOT spawn any compaction while UpdatedAt is unchanged.
	n2.sweepAgyIdleCompactions(t.Context(), clock2.get())
	if _, ready := agyIdleReadyNow(n2, n2.runtimes.ownerOf(taskID), row, clock2.get()); ready {
		t.Fatal("restarted node reported unreadable session ready without UpdatedAt advancing")
	}
	if got := len(host2.got("session.send")); got != 0 {
		t.Fatalf("restarted node attempts = %d, want 0", got)
	}

	// Once row.UpdatedAt advances, restarted node clears the latch and compacts again.
	movedAt := base.Add(3 * time.Hour)
	row.Rev, row.UpdatedAt = 2, movedAt
	pushAgyRow(t, n2, host2, row)
	clock2.set(movedAt.Add(2 * time.Minute))
	waitFor(t, "restarted node clears uncompactable latch after UpdatedAt advanced", func() bool {
		_, ready := agyIdleReadyNow(n2, n2.runtimes.ownerOf(taskID), row, clock2.get())
		return ready
	})
}

func TestAgyIdleAutoCompactAsyncUnreadableSettlementSkipsRetries(t *testing.T) {
	base := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)
	n, host, _ := runtimeCompactFixture(t)
	clock := setAgyIdleClock(n, base)
	n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000})
	var persistedMu sync.Mutex
	persisted := map[string]recordtest.Row{}
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) {
		persistedMu.Lock()
		persisted[id] = v
		persistedMu.Unlock()
	})

	taskID := "agy-async000-1111-2222-3333-444444444444"
	cwd := filepath.Join(n.home, "proj")
	recordtest.Put(n.state, taskID, recordtest.Row{Launcher: "agy", Cwd: cwd})
	row := proto.Session{SessionID: taskID, Cwd: cwd, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base}
	pushAgyRow(t, n, host, row)

	clock.set(base.Add(2 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	waitFor(t, "async compaction started", func() bool {
		return len(host.got("session.send")) == 1
	})

	if err := host.peer.Notify("session.compaction.settled", map[string]any{
		"session_id": taskID,
		"error":      "Failed to read session " + taskID + "; retry, or load it with session/load",
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "async compaction failure recorded and persisted", func() bool {
		st, ok := n.agyIdle.Snapshot(taskID)
		recorded := n.agyIdle.InFlight() == 0 && ok && st.Uncompactable()
		if !recorded {
			return false
		}
		persistedMu.Lock()
		saved := persisted[taskID]
		persistedMu.Unlock()
		return saved.AgyIdleUncompactable != nil && saved.AgyIdleUncompactable.RowUpdatedAt.Equal(base)
	})
	if _, ready := agyIdleReadyNow(n, n.runtimes.ownerOf(taskID), row, base.Add(24*time.Hour)); ready {
		t.Fatal("session remained ready after async unreadable compaction failure")
	}
}

func TestAgyIdleAutoCompactMaxAgeBoundsAndEdgeCases(t *testing.T) {
	// Restart recovery + sweep: only recent session compacts; multi-day dormant sessions are skipped.
	// Pre-input compaction (proactive=false) still compacts a 72h-old dormant session when explicitly resumed.
	restartNow := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	n2, host2, _ := runtimeCompactFixture(t)
	setAgyIdleClock(n2, restartNow)
	n2.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{
		Enabled:                true,
		IdleMinutes:            10,
		ContextTokens:          150_000,
		AssistantIdleMinutes:   10,
		AssistantContextTokens: 150_000,
	})
	assistantCwd2 := filepath.Join(n2.home, ".persona", "assistant")
	projCwd2 := filepath.Join(n2.home, "proj")
	freshID := "agy-88888888-1111-2222-3333-444444444444"
	dormantID := "agy-90000000-1111-2222-3333-444444444444"
	weekOldRestartID := "agy-a0000000-1111-2222-3333-444444444444"
	recordtest.Put(n2.state, freshID, recordtest.Row{Launcher: "agy", Cwd: assistantCwd2, RuntimeAssistant: true})
	recordtest.Put(n2.state, dormantID, recordtest.Row{Launcher: "agy", Cwd: assistantCwd2, RuntimeAssistant: true})
	recordtest.Put(n2.state, weekOldRestartID, recordtest.Row{Launcher: "agy", Cwd: projCwd2})
	freshRow := proto.Session{SessionID: freshID, Cwd: assistantCwd2, Status: proto.StatusDone, Rev: 1, ContextTokens: 180_000, UpdatedAt: restartNow.Add(-20 * time.Minute)}
	dormantRow := proto.Session{SessionID: dormantID, Cwd: assistantCwd2, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: restartNow.Add(-72 * time.Hour)}
	weekOldRestartRow := proto.Session{SessionID: weekOldRestartID, Cwd: projCwd2, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: restartNow.Add(-170 * time.Hour)}
	pushAgyRow(t, n2, host2, freshRow, dormantRow, weekOldRestartRow)
	n2.sweepAgyIdleCompactions(t.Context(), restartNow)
	waitFor(t, "restarted node compacts only recent session", func() bool {
		return len(host2.got("session.send")) == 1
	})
	// Settle freshID's compaction and verify no dormant session received /compact.
	freshRow.Rev = 2
	freshRow.ContextTokens = 40_000
	freshRow.UpdatedAt = restartNow
	pushAgyRow(t, n2, host2, freshRow, dormantRow, weekOldRestartRow)
	waitFor(t, "fresh compaction settled", func() bool {
		return !n2.runtimes.compacting(freshID)
	})
	if sends := host2.got("session.send"); len(sends) != 1 {
		t.Fatalf("restarted node sent %d compactions, want 1: %s", len(sends), sends)
	}
	if sent := rawMap(host2.got("session.send")[0]); sent["session_id"] != freshID || sent["text"] != "/compact" {
		t.Fatalf("unexpected sweep compaction after restart: %+v, want %s /compact", sent, freshID)
	}

	// Pre-input compaction (proactive=false) still compacts a 72h-old dormant session when explicitly resumed.
	var orderMu sync.Mutex
	var preInputOrder []string
	host2.mu.Lock()
	host2.answer = func(method string, params json.RawMessage) (any, error) {
		if method != "session.send" {
			return map[string]any{"ok": true}, nil
		}
		var p runtimeCallParams
		_ = json.Unmarshal(params, &p)
		orderMu.Lock()
		preInputOrder = append(preInputOrder, p.SessionID+":"+p.Text)
		orderMu.Unlock()
		if p.Text == "/compact" {
			go func(sid string) {
				cur, _, _ := n2.runtimes.rowOf(sid)
				cur.Rev++
				cur.Status = proto.StatusDone
				cur.ContextTokens = 40_000
				cur.UpdatedAt = restartNow
				_ = host2.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{freshRow, cur, weekOldRestartRow}})
			}(p.SessionID)
		}
		return map[string]any{"ok": true}, nil
	}
	host2.mu.Unlock()
	if _, err := nodeCall(t, n2, "assistant.send", map[string]any{
		"session_id": dormantID, "text": "resume dormant chat", "launcher": "agy",
	}); err != nil {
		t.Fatalf("assistant.send to dormant session failed: %v", err)
	}
	orderMu.Lock()
	gotOrder := append([]string(nil), preInputOrder...)
	orderMu.Unlock()
	wantOrder := []string{dormantID + ":/compact", dormantID + ":resume dormant chat"}
	if strings.Join(gotOrder, "|") != strings.Join(wantOrder, "|") {
		t.Fatalf("pre-input order for dormant session = %v, want %v", gotOrder, wantOrder)
	}
}

// An Assistant conversation at its soft window compacts when its turn ends, not in front of the next input (#35565).
// Only one close to its model's hard limit holds that input until the compaction's checkpoint.
func TestAgyAssistantCompactionOffTheSendPath(t *testing.T) {
	base := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	const id = "agy-12120000-2222-3333-4444-555555555555"
	// watched: the node saw the turn run and end; false is a restarted node's first look, and its input comes through
	// session.send, as a direct wake does. turnEnd: the turn's end compacts. held: that compaction holds the input.
	for _, tc := range []struct {
		name                   string
		tokens                 int32 // of a 1,000,000-token window, with a 400,000-token soft window
		watched, turnEnd, held bool
	}{
		{"close to the hard limit", 900_000, true, true, true},
		{"over the soft window", 450_000, true, true, false},
		{"over the soft window, input first", 450_000, false, false, false},
		{"below the soft window", 399_999, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, host, _ := runtimeCompactFixture(t)
			setAgyIdleClock(n, base.Add(15*time.Second))
			cwd := filepath.Join(n.home, ".persona", "assistant")
			recordtest.Put(n.state, id, recordtest.Row{Launcher: "agy", Cwd: cwd, IsMain: true, RuntimeAssistant: true})
			n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{Enabled: true, MainCompactWindow: 400_000, MainCompactSessions: []string{id}})
			row := proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusWorking, Rev: 1, ContextTokens: tc.tokens, ContextWindow: 1_000_000, UpdatedAt: base}
			if tc.watched {
				pushAgyRow(t, n, host, row)
			}
			row.Status, row.Rev = proto.StatusDone, 2 // the turn ends
			pushAgyRow(t, n, host, row)
			texts := func() (out []string) {
				for _, raw := range host.got("session.send") {
					var p struct{ Text string }
					_ = json.Unmarshal(raw, &p)
					out = append(out, p.Text)
				}
				return out
			}
			if tc.turnEnd {
				waitFor(t, "compaction at the turn's end", func() bool { return n.runtimes.compacting(id) && len(texts()) == 1 })
			}
			done := make(chan error, 1)
			go func() {
				method, params := "assistant.send", map[string]any{"session_id": id, "text": "quick follow-up", "launcher": "agy"}
				if !tc.watched {
					method, params = "session.send", map[string]any{"session_id": id, "text": "quick follow-up", "client_msg_id": "m-1"}
				}
				_, err := nodeCall(t, n, method, params)
				done <- err
			}()
			if tc.held {
				select {
				case err := <-done:
					t.Fatalf("the input went ahead of the compaction near the hard limit: %v, %q", err, texts())
				case <-time.After(300 * time.Millisecond):
				}
				if err := host.peer.Notify("session.compaction.checkpoint", map[string]any{"session_id": id}); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("the input waited for the compaction: %q", texts())
			}
			want := []string{"quick follow-up"}
			if tc.turnEnd {
				want = []string{"/compact", "quick follow-up"}
			}
			if got := texts(); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("sends = %q, want %q", got, want)
			}
			if tc.turnEnd && !tc.held && !n.runtimes.compacting(id) {
				t.Fatal("the input waited for the compaction to settle")
			}
			if !tc.watched { // the input's own turn ends at the soft window, and compacts then
				row.Status, row.Rev = proto.StatusWorking, 3
				pushAgyRow(t, n, host, row)
				row.Status, row.Rev = proto.StatusDone, 4
				pushAgyRow(t, n, host, row)
				waitFor(t, "compaction at the end of the input's turn", func() bool { return n.runtimes.compacting(id) && len(texts()) == 2 })
			}
		})
	}
}

// A late, typed failure on one session must also stop its peer. Metadata
// refreshes, checkpoints and lease expiry cannot release a live probe.
func TestAgyQuotaBlocksPeerDuringCooldownAndProbe(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := setAgyIdleClock(n, now)
	sameAgyIdleThresholds(n)
	first := proto.Session{SessionID: "agy-11111111-aaaa-bbbb-cccc-111111111111", Cwd: filepath.Join(n.home, "proj"),
		Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: now.Add(-time.Hour)}
	peer := first
	peer.SessionID = "agy-22222222-aaaa-bbbb-cccc-222222222222"
	for _, row := range []proto.Session{first, peer} {
		recordtest.Put(n.state, row.SessionID, recordtest.Row{Launcher: agyAgent, Cwd: row.Cwd})
	}
	pushAgyRow(t, n, host, first, peer)
	run := func(id string, want int) {
		t.Helper()
		if !n.agyIdle.TryAcquireSlot() {
			t.Fatal("no idle slot")
		}
		n.runAgyIdleCompaction(t.Context(), n.runtimes.ownerOf(id), id, n.execution().Writes().TryTake)
		if got := len(host.got("session.send")); got != want {
			t.Fatalf("at %v got %d sends, want %d", clock.get(), got, want)
		}
	}
	run(first.SessionID, 1)
	first.Rev++
	first.TurnErrorKind, first.TurnError = proto.TurnErrorUsageLimit, "Unavailable"
	pushAgyRow(t, n, host, first, peer)
	waitFor(t, "typed quota settlement", func() bool {
		return n.agyIdle.InFlight() == 0
	})
	first.Rev++
	first.UpdatedAt = now.Add(time.Second)
	first.TurnErrorKind, first.TurnError = "", ""
	pushAgyRow(t, n, host, first, peer)
	clock.set(now.Add(15*time.Minute - time.Nanosecond))
	run(peer.SessionID, 1)
	run(first.SessionID, 1)
	clock.set(now.Add(15 * time.Minute))
	run(peer.SessionID, 2)
	n.runtimes.compactionCheckpoint(n.runtimes.ownerOf(peer.SessionID), peer.SessionID)
	clock.set(now.Add(31 * time.Minute))
	run(first.SessionID, 2)
	pushAgyRow(t, n, host, first, proto.Session{SessionID: peer.SessionID, Cwd: peer.Cwd, Status: proto.StatusDone, Rev: 2})
	waitFor(t, "probe to settle", func() bool { return !n.runtimes.compacting(peer.SessionID) })
}

func TestAgyQuotaManagerAutoCompactSharesProbe(t *testing.T) {
	n, hub := runtimeNode(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := setAgyIdleClock(n, now)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"] = "agy", "Antigravity", "agy"
	host := dialRuntime(t, n, hello)
	const id = runtimeCompactTestID
	row := proto.Session{SessionID: id, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusIdle, Rev: 1}
	recordtest.Put(n.state, id, recordtest.Row{Launcher: agyAgent, Cwd: row.Cwd, IsLeader: true})
	pushAgyRow(t, n, host, row)
	scope := agyIdleQuotaScope(n.runtimes.ownerOf(id), row)
	saved := make(chan devicewire.AgyIdleQuota, 2)
	var attempted atomic.Bool
	hub.mu.Lock()
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		switch method {
		case "state.load":
			var request map[string]bool
			if json.Unmarshal(params, &request) != nil || !request["agy_idle_quotas"] {
				return nil, errors.New("quota state was not requested"), true
			}
			q := devicewire.AgyIdleQuotas{Scopes: map[string]devicewire.AgyIdleQuota{scope: {Failures: 1, FailedAt: now}}}
			return map[string]any{"agy_idle_quotas": q}, nil, true
		case devicewire.MethodSaveAgyIdleQuotas:
			if !attempted.Swap(true) {
				return nil, errors.New("quota store unavailable"), true
			}
			var update devicewire.AgyIdleQuotas
			if err := json.Unmarshal(params, &update); err != nil {
				return nil, err, true
			}
			saved <- update.Scopes[scope]
			update.Revision++
			return devicewire.SaveAgyIdleQuotasReply{Saved: true, State: update}, nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	if !n.fetchState(t.Context()) {
		t.Fatal("state.load failed")
	}
	compact := func(origin, want string, sends int) {
		t.Helper()
		_, err := nodeCall(t, n, "assistant.compact", map[string]any{"session_id": id, "compact_origin": origin})
		if refusalCode(err) != want || (want == "" && err != nil) || len(host.got("session.send")) != sends {
			t.Fatalf("origin %q: error %v, sends %d, want %q and %d", origin, err, len(host.got("session.send")), want, sends)
		}
	}
	push := func(status, failure string) {
		row.Rev++
		row.Status, row.TurnError = status, failure
		pushAgyRow(t, n, host, row)
	}
	compact("auto", "busy", 0)
	compact("", "", 1)
	push(proto.StatusDone, "")
	waitFor(t, "manual compact to finish", func() bool { return !n.runtimes.compacting(id) })
	compact("auto", "busy", 1)
	clock.set(now.Add(15 * time.Minute))
	push(proto.StatusWorking, "")
	compact("auto", "busy", 1)
	push(proto.StatusDone, "")
	compact("auto", "busy", 1) // The failed reservation must not reach the runtime.
	compact("auto", "", 2)
	if len(saved) != 1 || !(<-saved).LastStart.Equal(clock.get()) {
		t.Fatal("manager compact sent without a durable reservation")
	}
	if c := n.runtimes.activeCompaction(id); c == nil || c.checkpoint == nil {
		t.Fatal("a manager recovery probe would settle at the first checkpoint")
	}
	n.runtimes.compactionCheckpoint(n.runtimes.ownerOf(id), id)
	clock.set(now.Add(31 * time.Minute))
	if _, ok := n.agyQuota.Reserve(scope, clock.get()); ok {
		t.Fatal("another session could probe before the manager compact settled")
	}
	push(proto.StatusDone, "RESOURCE_EXHAUSTED")
	waitFor(t, "probe result to reach manager", func() bool { return len(saved) != 0 })
	if result := <-saved; result.Failures != 2 || !result.FailedAt.Equal(clock.get()) {
		t.Fatalf("probe did not extend cooldown: %+v", result)
	}
}

func TestAgyIdleCompactionPrewarmsMCPDiscovery(t *testing.T) {
	base := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	n, hub := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"] = agyAgent, "Antigravity", agyAgent
	host := dialRuntime(t, n, hello)
	clock := setAgyIdleClock(n, base)
	sameAgyIdleThresholds(n)
	assistantID, taskID := runtimeCompactTestID, "agy-33333333-4444-5555-6666-777777777777"
	recordtest.Put(n.state, assistantID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, ".persona", "assistant")})
	recordtest.Put(n.state, taskID, recordtest.Row{Launcher: "agy", Cwd: filepath.Join(n.home, "proj")})

	var mcpCalls atomic.Int32
	answerDiscovery(hub, func(q assistantwire.MCPToolsQuery) (any, error, bool) {
		mcpCalls.Add(1)
		return assistantwire.MCPToolsReply{
			Revision:       "idle-prewarm-" + q.SessionID.String(),
			Tools:          []proto.Tool{{Name: "ask_user", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
		}, nil, true
	})

	pushAgyRow(t, n, host,
		proto.Session{SessionID: assistantID, Cwd: filepath.Join(n.home, ".persona", "assistant"), Status: proto.StatusDone, Rev: 1, ContextTokens: 210_000, UpdatedAt: base},
		proto.Session{SessionID: taskID, Cwd: filepath.Join(n.home, "proj"), Status: proto.StatusIdle, Rev: 1, ContextTokens: 250_000, UpdatedAt: base},
	)
	clock.set(base.Add(10 * time.Minute))
	n.sweepAgyIdleCompactions(t.Context(), clock.get())
	waitFor(t, "both idle compactions sent", func() bool { return len(host.got("session.send")) == 2 })
	waitFor(t, "both idle compactions prewarmed MCP snapshots", func() bool {
		n.toolVisibility.Mu.Lock()
		defer n.toolVisibility.Mu.Unlock()
		return n.toolVisibility.Snapshots.Len() >= 2
	})

	before := mcpCalls.Load()
	taskGot, err := n.discoverMCP(t.Context(), assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(taskID), Assistant: false, WithVisibility: true})
	if err != nil || taskGot.Revision != "idle-prewarm-"+taskID {
		t.Fatalf("task discoverMCP = (%+v, %v)", taskGot, err)
	}
	asstGot, err := n.discoverMCP(t.Context(), assistantwire.MCPToolsQuery{
		SessionID: wireids.SessionID(assistantID), Assistant: true, WithVisibility: true, WithSOTASurface: true, WithSOTASurfaceScene: true,
		SOTAClient: &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetAntigravity, BudgetBytes: 26_000},
	})
	if err != nil || asstGot.Revision != "idle-prewarm-"+assistantID || mcpCalls.Load() != before {
		t.Fatalf("assistant discoverMCP = (%+v, %v, calls=%d -> %d)", asstGot, err, before, mcpCalls.Load())
	}
}

func (n *Node) markAgyIdleAttempt(h *runtimeConn, id string, now time.Time) {
	n.agyIdle.Begin(h, id, agy.IdleMatch{}, false, now)
}
