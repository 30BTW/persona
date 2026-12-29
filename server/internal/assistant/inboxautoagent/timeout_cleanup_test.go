package inboxautoagent

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestTimeoutTurnInteractionResolutionAndReject(t *testing.T) {
	for _, kind := range []string{proto.IxPermission, proto.IxPlan, proto.IxScreen, proto.IxQuestion, proto.IxElicitation} {
		res, ok := TimeoutTurnInteractionResolution(kind)
		if !ok {
			t.Fatalf("expected resolution for kind %q", kind)
		}
		if res.AnsweredBy != proto.AnsweredByAssistant || res.Reason != "inbox_turn_timeout" {
			t.Fatalf("kind %q: got AnsweredBy=%q Reason=%q", kind, res.AnsweredBy, res.Reason)
		}
		if res.Allow != nil && *res.Allow {
			t.Fatalf("SECURITY VIOLATION: kind %q must never auto-allow", kind)
		}
		if res.Approve != nil && *res.Approve {
			t.Fatalf("SECURITY VIOLATION: kind %q must never auto-approve", kind)
		}
	}
	if _, ok := TimeoutTurnInteractionResolution("unknown_kind"); ok {
		t.Fatal("unknown interaction kind must not synthesize a resolution")
	}

	pending := []proto.Interaction{
		{ID: "ix-1", MachineID: "m1", SessionID: "twin-1", Kind: proto.IxPermission},
		{ID: "ix-2", MachineID: "m1", SessionID: "twin-1", Kind: proto.IxQuestion},
		{ID: "ix-other-sess", MachineID: "m1", SessionID: "twin-2", Kind: proto.IxPermission},
		{ID: "ix-other-machine", MachineID: "m2", SessionID: "twin-1", Kind: proto.IxPermission},
	}
	resolved := map[string]proto.Resolution{}
	ok := RejectTimedOutTurnInteractions(pending, "m1", "twin-1",
		func(a, b string) bool { return a == b },
		func(id string, res proto.Resolution) error {
			resolved[id] = res
			return nil
		})
	if !ok {
		t.Fatal("expected rejected=true")
	}
	if len(resolved) != 2 || resolved["ix-1"].Allow == nil || *resolved["ix-1"].Allow || !resolved["ix-2"].Dismiss {
		t.Fatalf("unexpected resolved map: %+v", resolved)
	}
	if _, bad := resolved["ix-other-sess"]; bad {
		t.Fatal("rejected interaction belonging to another session")
	}
	if _, bad := resolved["ix-other-machine"]; bad {
		t.Fatal("rejected interaction belonging to another machine")
	}
}

func TestRunTimeoutTurnCleanups(t *testing.T) {
	t.Run("interrupts blocked Assistant twin session and deduplicates targets", func(t *testing.T) {
		plans := []TimeoutTurnTarget{
			NewTimeoutTurnTarget("item-1", "turn-1", "m1", "twin-1"),
			NewTimeoutTurnTarget("item-1", "turn-1", "m1", "twin-1"), // duplicate in same sweep
		}
		var rejected, interrupted []string
		RunTimeoutTurnCleanups(plans, func() string { return "m1" }, true,
			func(sid string) bool { return sid == "main" },
			func(itemID, turn, machine, session string) bool { return true },
			func(machine, session string) bool {
				rejected = append(rejected, machine+"/"+session)
				return true
			},
			func(machine, session string) (proto.Session, bool, bool) {
				// Real Inbox twin sessions carry Assistant: true; timeout cleanup must NOT skip them.
				return proto.Session{
					MachineID:           machine,
					SessionID:           session,
					Assistant:           true,
					Status:              proto.StatusBlocked,
					PendingInteractions: 1,
				}, true, true
			},
			func(machine, session string, sess proto.Session) {
				interrupted = append(interrupted, machine+"/"+session)
			})
		if !slices.Equal(rejected, []string{"m1/twin-1"}) {
			t.Fatalf("rejected = %v, want [m1/twin-1]", rejected)
		}
		if !slices.Equal(interrupted, []string{"m1/twin-1"}) {
			t.Fatalf("interrupted = %v, want [m1/twin-1]", interrupted)
		}
	})

	t.Run("skips interrupt when session already idle or done", func(t *testing.T) {
		for _, status := range []string{proto.StatusIdle, proto.StatusDone} {
			var interrupted []string
			RunTimeoutTurnCleanups([]TimeoutTurnTarget{NewTimeoutTurnTarget("item-1", "turn-1", "m1", "twin-1")},
				func() string { return "m1" }, true, nil,
				func(string, string, string, string) bool { return true },
				func(string, string) bool { return false },
				func(m, sid string) (proto.Session, bool, bool) {
					return proto.Session{MachineID: m, SessionID: sid, Assistant: true, Status: status}, true, true
				},
				func(m, sid string, _ proto.Session) { interrupted = append(interrupted, sid) })
			if len(interrupted) != 0 {
				t.Fatalf("status=%s must not interrupt: %v", status, interrupted)
			}
		}
	})

	t.Run("never touches protected supervisor sessions", func(t *testing.T) {
		var rejected, interrupted []string
		RunTimeoutTurnCleanups([]TimeoutTurnTarget{NewTimeoutTurnTarget("item-1", "turn-1", "m1", "conv-main")},
			func() string { return "m1" }, true,
			func(sid string) bool { return sid == "conv-main" },
			func(string, string, string, string) bool { return true },
			func(m, sid string) bool { rejected = append(rejected, sid); return true },
			func(m, sid string) (proto.Session, bool, bool) {
				return proto.Session{MachineID: m, SessionID: sid, Assistant: true, Status: proto.StatusBlocked}, true, true
			},
			func(m, sid string, _ proto.Session) { interrupted = append(interrupted, sid) })
		if len(rejected) != 0 || len(interrupted) != 0 {
			t.Fatalf("protected session was touched: rejected=%v interrupted=%v", rejected, interrupted)
		}
	})

	t.Run("rechecks stillTimedOut before reject and before interrupt", func(t *testing.T) {
		// Case 1: already retried before reject -> neither reject nor interrupt runs.
		var rejected, interrupted int
		RunTimeoutTurnCleanups([]TimeoutTurnTarget{NewTimeoutTurnTarget("item-1", "turn-1", "m1", "twin-1")},
			func() string { return "m1" }, true, nil,
			func(string, string, string, string) bool { return false },
			func(string, string) bool { rejected++; return true },
			func(m, sid string) (proto.Session, bool, bool) {
				return proto.Session{MachineID: m, SessionID: sid, Assistant: true, Status: proto.StatusBlocked}, true, true
			},
			func(string, string, proto.Session) { interrupted++ })
		if rejected != 0 || interrupted != 0 {
			t.Fatalf("stale target ran cleanup: rejected=%d interrupted=%d", rejected, interrupted)
		}

		// Case 2: user clicked Retry while probeSession was in flight -> reject ran, interrupt must abort!
		calls := 0
		RunTimeoutTurnCleanups([]TimeoutTurnTarget{NewTimeoutTurnTarget("item-1", "turn-1", "m1", "twin-1")},
			func() string { return "m1" }, true, nil,
			func(string, string, string, string) bool {
				calls++
				return calls == 1 // true before reject, false before interrupt
			},
			func(string, string) bool { rejected++; return true },
			func(m, sid string) (proto.Session, bool, bool) {
				return proto.Session{MachineID: m, SessionID: sid, Assistant: true, Status: proto.StatusWorking}, true, true
			},
			func(string, string, proto.Session) { interrupted++ })
		if rejected != 1 || interrupted != 0 {
			t.Fatalf("post-probe Retry race was not stopped: rejected=%d interrupted=%d", rejected, interrupted)
		}
	})
}

func TestRapidTimeoutTurnCleanupInvariants(t *testing.T) {
	statuses := []string{proto.StatusWorking, proto.StatusBlocked, proto.StatusIdle, proto.StatusDone, proto.StatusUnknown}
	rapid.Check(t, func(rt *rapid.T) {
		protected := rapid.Bool().Draw(rt, "protected")
		stillBefore := rapid.Bool().Draw(rt, "still_before")
		stillAfter := rapid.Bool().Draw(rt, "still_after")
		hasHub := rapid.Bool().Draw(rt, "has_hub")
		found := rapid.Bool().Draw(rt, "found")
		reachable := rapid.Bool().Draw(rt, "reachable")
		assistantFlag := rapid.Bool().Draw(rt, "assistant")
		status := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "status")]
		pendingCount := rapid.IntRange(0, 2).Draw(rt, "pending_interactions")
		hadReject := rapid.Bool().Draw(rt, "had_reject")

		checkCalls := 0
		var rejectCount, interruptCount int
		plan := NewTimeoutTurnTarget("item-1", "turn-1", "m1", fmt.Sprintf("twin-%v", assistantFlag))
		RunTimeoutTurnCleanups([]TimeoutTurnTarget{plan}, func() string { return "m1" }, hasHub,
			func(string) bool { return protected },
			func(string, string, string, string) bool {
				checkCalls++
				if checkCalls == 1 {
					return stillBefore
				}
				return stillAfter
			},
			func(string, string) bool {
				rejectCount++
				return hadReject
			},
			func(m, sid string) (proto.Session, bool, bool) {
				return proto.Session{
					MachineID:           m,
					SessionID:           sid,
					Assistant:           assistantFlag,
					Status:              status,
					PendingInteractions: pendingCount,
				}, found, reachable
			},
			func(string, string, proto.Session) { interruptCount++ })

		wantReject := !protected && stillBefore
		if (rejectCount == 1) != wantReject {
			rt.Fatalf("rejectCount=%d wantReject=%v", rejectCount, wantReject)
		}
		busy := status == proto.StatusWorking || status == proto.StatusBlocked || pendingCount > 0
		wantInterrupt := wantReject && hasHub && found && reachable && stillAfter &&
			(busy || (hadReject && status == proto.StatusUnknown))
		if (interruptCount == 1) != wantInterrupt {
			rt.Fatalf("interruptCount=%d wantInterrupt=%v (assistant=%v status=%s pending=%d hadReject=%v)",
				interruptCount, wantInterrupt, assistantFlag, status, pendingCount, hadReject)
		}
	})
}
