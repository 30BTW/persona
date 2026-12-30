//go:build !node_shard || node_assistant

package node

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Reaping idle candidates after releasing n.mu must not kill a process that was replaced, became active, or is held
// under assistantLife during the sweep window (for example while another conversation runs compactIdle).
func TestSweepAssistantsDoesNotReapAfterConcurrentActivity(t *testing.T) {
	const (
		compactID = "11111111-1111-4111-8111-111111111111"
		idleID    = "22222222-2222-4222-8222-222222222222"
	)
	for _, tc := range []struct {
		name  string
		inter func(t *testing.T, n *Node, idleProc *nodeassistant.Process) (wantProc *nodeassistant.Process, wantStdin *reapHookStdin, cleanup func())
	}{
		{
			name: "process replaced mid-sweep",
			inter: func(t *testing.T, n *Node, idleProc *nodeassistant.Process) (*nodeassistant.Process, *reapHookStdin, func()) {
				replacement, replIn := reapTestProc(idleID, 0)
				replacement.HoldTurn()
				n.mu.Lock()
				n.processes.Register(idleID, "", replacement)
				n.mu.Unlock()
				return replacement, replIn, func() {}
			},
		},
		{
			name: "same process became busy mid-sweep",
			inter: func(t *testing.T, n *Node, idleProc *nodeassistant.Process) (*nodeassistant.Process, *reapHookStdin, func()) {
				idleProc.HoldTurn()
				idleProc.Active()
				return idleProc, nowOf(idleProc).Stdin.(*reapHookStdin), func() {}
			},
		},
		{
			name: "assistantLife held mid-sweep",
			inter: func(t *testing.T, n *Node, idleProc *nodeassistant.Process) (*nodeassistant.Process, *reapHookStdin, func()) {
				unlock := n.assistantExec().Life().Take(idleID)
				return idleProc, nowOf(idleProc).Stdin.(*reapHookStdin), unlock
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			n.state.put(compactID, sessionState{IsMain: true})
			pCompact, compactIn := reapTestProc(compactID, nodeassistant.IdleTimeout+time.Minute, atCompactSize)

			pIdle, idleIn := reapTestProc(idleID, nodeassistant.IdleTimeout+time.Minute)
			var wantProc *nodeassistant.Process
			var wantIn *reapHookStdin
			var cleanup func()
			hookRan := false
			compactIn.onWrite = func() {
				hookRan = true
				wantProc, wantIn, cleanup = tc.inter(t, n, pIdle)
			}

			n.mu.Lock()
			n.processes.Register(compactID, "", pCompact)
			n.processes.Register(idleID, "", pIdle)
			n.mu.Unlock()
			n.sweepAssistants()
			if cleanup != nil {
				cleanup()
			}
			if !hookRan {
				t.Fatal("compactIdle write hook did not run during sweep")
			}

			n.mu.Lock()
			got := n.processes.Session(idleID)
			n.mu.Unlock()
			if got != wantProc {
				t.Fatalf("the process directory[%s] = %p, want %p", idleID, got, wantProc)
			}
			if closes, _ := wantIn.counts(); closes != 0 {
				t.Fatalf("active/replaced process was stopped (closes=%d)", closes)
			}
			if wantProc == pIdle {
				if closes, _ := idleIn.counts(); closes != 0 {
					t.Fatalf("idle process was stopped unexpectedly (closes=%d)", closes)
				}
			}
		})
	}
}

// atCompactSize: idle, the process is compacted.
func atCompactSize(v *procNow) { v.Context, v.CompactIdleAt = 100000, 100000 }

func TestSweepAndCompactIdleRespectRecoveriesHooksAndWorkingState(t *testing.T) {
	const sid = "44444444-4444-4444-8444-444444444444"

	t.Run("sweep keeps process with active recovery", func(t *testing.T) {
		n := assistantNode(t)
		p, in := reapTestProc(sid, nodeassistant.IdleTimeout+time.Minute)
		n.mu.Lock()
		n.processes.Register(sid, "", p)
		n.recoveryReg().Replace(map[string]*assistantTurnRecovery{sid: {proc: p}})
		n.mu.Unlock()
		n.sweepAssistants()

		n.mu.Lock()
		got := n.processes.Session(sid)
		rec := n.recoveryReg().Lookup(sid)
		n.mu.Unlock()
		if got != p || rec == nil {
			t.Fatalf("process or recovery dropped during active recovery: proc=%v rec=%v", got != nil, rec != nil)
		}
		if closes, _ := in.counts(); closes != 0 {
			t.Fatalf("closes=%d, want 0", closes)
		}
	})
	t.Run("sweep keeps process with active hook flight", func(t *testing.T) {
		n := assistantNode(t)
		p, in := reapTestProc(sid, nodeassistant.IdleTimeout+time.Minute)
		n.mu.Lock()
		n.processes.Register(sid, "", p)
		n.mu.Unlock()
		leave := n.hookFlights.enter(sid)
		defer leave()

		n.sweepAssistants()
		n.mu.Lock()
		got := n.processes.Session(sid)
		n.mu.Unlock()
		if got != p {
			t.Fatal("process dropped while hook flight was active")
		}
		if closes, _ := in.counts(); closes != 0 {
			t.Fatalf("closes=%d, want 0", closes)
		}
	})

	for _, tc := range []struct {
		name string
		set  func(n *Node, p *nodeassistant.Process) func()
	}{
		{name: "queued input", set: func(_ *Node, p *nodeassistant.Process) func() {
			holdsInput(t, p, true, agentexec.ProcessInput{})
			return func() {}
		}},
		{name: "pending control", set: func(_ *Node, p *nodeassistant.Process) func() {
			return pendingControl(t, p)
		}},
		{name: "background task", set: func(n *Node, p *nodeassistant.Process) func() {
			feedAssistant(n, p, tasksLine("bg-1"))
			return func() {}
		}},
		{name: "active recovery", set: func(n *Node, p *nodeassistant.Process) func() {
			n.mu.Lock()
			n.recoveryReg().Replace(map[string]*assistantTurnRecovery{p.ID(): {proc: p}})
			n.mu.Unlock()
			return func() {}
		}},
		{name: "active hook flight", set: func(n *Node, p *nodeassistant.Process) func() {
			return n.hookFlights.enter(p.ID())
		}},
	} {
		t.Run("compactIdle skips "+tc.name, func(t *testing.T) {
			n := assistantNode(t)
			p, in := reapTestProc(sid, nodeassistant.IdleTimeout+time.Minute, atCompactSize)
			n.mu.Lock()
			n.processes.Register(sid, "", p)
			n.mu.Unlock()
			cleanup := tc.set(n, p)
			defer cleanup()
			_, before := in.counts()
			n.compactIdle(p)

			if _, writes := in.counts(); writes != before {
				t.Fatalf("compactIdle wrote %d message(s) during %s, want 0", writes-before, tc.name)
			}
		})
	}
}

// One conversation has two provisional keys while an old generation exits and a new one is already published. Whichever
// key the sweep reads first, a cancel directive stops the current generation and reports the conversation once.
func TestStopLossSweepStopsTheCurrentOfTwoKeyedGenerations(t *testing.T) {
	const id = "33333333-3333-4333-8333-333333333333"
	for range 30 { // the keyed table is a map: both reading orders come up
		n := assistantNode(t)
		old := testProc(agentexec.ProcessStart{ID: id, Agent: "codex", Launcher: "codex-work"})
		current := testProc(agentexec.ProcessStart{ID: id, Agent: "codex", Launcher: "codex-work"})
		n.processes.Register(id, "proc-old", old)
		n.processes.Register(id, "proc-new", current)
		n.stopLoss.ApplySync(proto.StopLossSnapshot{Revision: 1, Directives: []proto.StopLossDirective{{
			ID: "sl-1", Scope: proto.StopLossScopeLauncher, Target: "codex-work",
			Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 1,
		}}})
		if got := n.interruptStopLossMatches(); !slices.Equal(got, []string{id}) {
			t.Fatalf("interrupted %v, want the conversation once", got)
		}
		if !current.Stopped() || old.Stopped() {
			t.Fatalf("current stopped %t, exiting generation stopped %t", current.Stopped(), old.Stopped())
		}
	}
}
