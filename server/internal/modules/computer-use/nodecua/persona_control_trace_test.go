package nodecua

// persona_control_trace_test.go exports deterministic JSONL traces of the real Go arbiter for the TLA+ refinement
// lane (spec/formal/inputarbiter). It writes only when PERSONA_CONTROL_TRACE_DIR is set, so ordinary `go test` runs
// stay hermetic. The verify_formal_inputarbiter.sh script regenerates the corpus into a temp dir and diffs it with
// the committed traces byte-for-byte.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// traceScenario is one ordered script of arbiter steps.
type traceScenario struct {
	name string
	run  func(a *arbiter)
}

func controlTraceScenarios() []traceScenario {
	return []traceScenario{
		{
			name: "01_single_owner",
			run: func(a *arbiter) {
				target := controlTarget{App: "com.example.app", PID: 10, WindowID: 1}
				a.Acquire("agent-a", target, 3)
				a.Acquire("agent-b", target, 3) // lease_busy, state unchanged
				a.Acquire("agent-a", target, 3) // idempotent renew
				a.Release(1)
			},
		},
		{
			name: "02_preempt_rejects_old_epoch",
			run: func(a *arbiter) {
				a.Acquire("a", controlTarget{App: "x", PID: 1}, 1)
				a.KeyDown(1, "cmd")
				a.HumanPreempt()
				a.BeginAction(1, 1, 0, controlTarget{App: "x", PID: 1}, "x", 1, 0,
					protoAction("click", "e1"))
			},
		},
		{
			name: "03_key_down_key_up_pairing",
			run: func(a *arbiter) {
				a.Acquire("a", controlTarget{App: "x"}, 1)
				a.KeyDown(1, "shift")
				a.KeyUp(1, "shift")
				a.ButtonDown(1, "left")
				a.ButtonUp(1, "left")
			},
		},
		{
			name: "04_release_safe",
			run: func(a *arbiter) {
				a.Acquire("a", controlTarget{App: "x"}, 1)
				a.ButtonDown(1, "left")
				a.Release(1)
			},
		},
		{
			name: "04b_crash_safe",
			run: func(a *arbiter) {
				a.Acquire("a", controlTarget{App: "x"}, 1)
				a.KeyDown(1, "cmd")
				a.Crash()
			},
		},
		{
			name: "05_approval_revision_consistent",
			run: func(a *arbiter) {
				d := a.Acquire("a", controlTarget{App: "x", PID: 7, WindowID: 9}, 5)
				a.SetTreeRevision(12)
				a.BeginAction(d.LeaseEpoch, 4, 12, controlTarget{}, "x", 7, 9, protoAction("click", "e1"))
				a.BeginAction(d.LeaseEpoch, 5, 12, controlTarget{}, "x", 7, 9, protoAction("click", "e1"))
			},
		},
		{
			name: "06_protected_app_denied",
			run: func(a *arbiter) {
				a.SetProtected(true)
				a.Acquire("a", controlTarget{App: "System Settings"}, 1)
			},
		},
		{
			name: "07_reconnect_no_restore",
			run: func(a *arbiter) {
				d := a.Acquire("a", controlTarget{App: "x"}, 1)
				a.Reconnect(d.LeaseEpoch)
				a.BeginAction(d.LeaseEpoch, 1, 0, controlTarget{App: "x"}, "x", 0, 0,
					protoAction("press", "return"))
				a.Acquire("a", controlTarget{App: "x"}, 2)
			},
		},
		{
			name: "08_bounded_queue_cancel_no_replay",
			run: func(a *arbiter) {
				d := a.Acquire("a", controlTarget{App: "x"}, 1)
				act := protoAction("click", "")
				for i := 0; i < controlQueueCapacity; i++ {
					a.Enqueue(d.LeaseEpoch, 1, 0, act)
				}
				a.Enqueue(d.LeaseEpoch, 1, 0, act) // full
				a.CancelQueue(d.LeaseEpoch)
				a.Dequeue()
				a.Enqueue(d.LeaseEpoch, 1, 0, act) // canceled
			},
		},
		{
			name: "09_protected_refusal_revokes_held_input",
			run: func(a *arbiter) {
				target := controlTarget{App: "com.example.app", PID: 10, WindowID: 1}
				a.Acquire("session-a", target, 1)
				a.KeyDown(1, "cmd")
				a.ButtonDown(1, "left")
				a.SetProtected(true)
				a.Acquire("session-b", target, 1)
			},
		},
		{
			name: "10_refusal_not_found_same_owner_revokes",
			run: func(a *arbiter) {
				target := controlTarget{App: "com.example.app", PID: 10, WindowID: 1}
				a.Acquire("session-a", target, 1)
				a.KeyDown(1, "cmd")
				a.ButtonDown(1, "left")
				a.RefuseOpenLease("session-a", controlCodeTargetNotFound)
			},
		},
		{
			name: "11_refusal_ambiguous_same_owner_revokes",
			run: func(a *arbiter) {
				target := controlTarget{App: "com.example.app", PID: 10, WindowID: 1}
				a.Acquire("session-a", target, 1)
				a.KeyDown(1, "cmd")
				a.ButtonDown(1, "left")
				a.RefuseOpenLease("session-a", controlCodeAmbiguousTarget)
			},
		},
		{
			name: "12_refusal_other_owner_preserves",
			run: func(a *arbiter) {
				target := controlTarget{App: "com.example.app", PID: 10, WindowID: 1}
				a.Acquire("session-a", target, 1)
				a.KeyDown(1, "cmd")
				a.ButtonDown(1, "left")
				a.RefuseOpenLease("session-b", controlCodeTargetNotFound)
				a.RefuseOpenLease("session-b", controlCodeAmbiguousTarget)
			},
		},
		{
			name: "13_refusal_without_lease_releases_nothing",
			run: func(a *arbiter) {
				a.RefuseOpenLease("session-a", controlCodeTargetNotFound)
				a.RefuseOpenLease("session-a", controlCodeAmbiguousTarget)
			},
		},
	}
}

func protoAction(op, ref string) proto.PersonaControlAction {
	return proto.PersonaControlAction{Op: op, Ref: ref}
}

func TestPersonaControlTraceExport(t *testing.T) {
	dir := os.Getenv("PERSONA_CONTROL_TRACE_DIR")
	for _, sc := range controlTraceScenarios() {
		a := newArbiter()
		rec := &traceRecorder{}
		a.SetTrace(rec, sc.name)
		sc.run(a)
		if bad := a.CheckInvariants(); len(bad) != 0 {
			t.Fatalf("%s: invariants violated: %v", sc.name, bad)
		}
		data, err := rec.MarshalJSONL()
		if err != nil {
			t.Fatalf("%s: %v", sc.name, err)
		}
		if dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, sc.name+".jsonl")
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}
