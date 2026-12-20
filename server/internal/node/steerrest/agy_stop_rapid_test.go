package steerrest

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestAgyStop_AdapterGate_Rapid is property #7: the Node adapter that feeds
// stopAgyBackground's row into the turnfsm StopGate must preserve the
// fail-closed safety boundary across random session projections. It is the
// node-adapter half of the #32423 fix: a background-held Working row with no
// active foreground driver is the single new allow cell.
func TestAgyStop_AdapterGate_Rapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		statuses := []string{
			proto.StatusIdle, proto.StatusWorking, proto.StatusBlocked,
			proto.StatusDone, proto.StatusOffline,
		}
		row := proto.Session{
			Status:              statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "status")],
			BackgroundWorking:   rapid.Bool().Draw(rt, "bg-working"),
			BackgroundWaiting:   rapid.Bool().Draw(rt, "bg-waiting"),
			PendingInteractions: rapid.IntRange(0, 2).Draw(rt, "pending"),
		}
		turnActive := rapid.Bool().Draw(rt, "turn-active")

		d := decideAgyStop(row, turnActive)
		k := turnfsm.DecideStopBackground(agyStopEvidence(row, turnActive))
		if d != k {
			rt.Fatalf("adapter decision %+v != kernel %+v for row=%+v turnActive=%v", d, k, row, turnActive)
		}

		held := row.BackgroundWorking || row.BackgroundWaiting
		approval := row.PendingInteractions > 0
		// Independent safety oracle.
		wantAllow := true
		switch {
		case approval || row.Status == proto.StatusBlocked:
			wantAllow = false
		case row.Status == proto.StatusWorking:
			wantAllow = held && !turnActive
		}
		if d.Allowed() != wantAllow {
			rt.Fatalf("adapter Allow=%v want %v (reason=%q) row=%+v turnActive=%v",
				d.Allowed(), wantAllow, d.Reason(), row, turnActive)
		}

		// Hard guarantees for the stop path.
		if approval || row.Status == proto.StatusBlocked {
			if d.Allowed() {
				rt.Fatalf("approval/blocked session must never be stopped: %+v", row)
			}
		}
		if row.Status == proto.StatusWorking && turnActive && d.Allowed() {
			rt.Fatalf("active foreground turn must never be stopped: %+v", row)
		}
		// The #32423 allow cell is exactly background-held + no active driver.
		if row.Status == proto.StatusWorking && held && !turnActive && !approval {
			if !d.Allowed() {
				rt.Fatalf("background-held Working without active step must allow stop_background: %+v", row)
			}
		}
	})

	// Deterministic anchor matching the real node regression shape: a Working
	// row carrying only the BackgroundWaiting projection.
	if !AgyStopAllow(proto.Session{Status: proto.StatusWorking, BackgroundWaiting: true}, false) {
		t.Fatal("BackgroundWaiting Working row must be allowed")
	}
	// The pre-existing pinned shape: Working with background tasks but no held
	// projection and an unknown driver stays denied.
	if AgyStopAllow(proto.Session{Status: proto.StatusWorking}, false) {
		t.Fatal("unprojected Working row must remain fail-closed")
	}
}
