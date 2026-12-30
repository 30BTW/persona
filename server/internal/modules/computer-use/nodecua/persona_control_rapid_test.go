package nodecua

// persona_control_rapid_test.go is the rapid property suite for the arbiter: deterministic pseudo-random sequences
// of valid and invalid steps must never violate the eight safety invariants. It mirrors the TLA+ model's Next relation
// and complements the fixed trace scenarios.

import (
	"math/rand"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRapidArbiterInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(0x1A2B3C4D))
	for iter := 0; iter < 400; iter++ {
		a := newArbiter()
		epoch := int64(0)
		approval := int64(1)
		protected := false
		for step := 0; step < 60; step++ {
			switch rng.Intn(12) {
			case 0: // acquire (sometimes protected)
				protected = rng.Intn(4) == 0
				a.SetProtected(protected)
				rev := approval
				if rng.Intn(5) == 0 {
					rev = 0 // invalid approval
				}
				d := a.Acquire("a", controlTarget{App: "com.example.app", PID: 1, WindowID: 1}, rev)
				if d.Accepted {
					epoch = d.LeaseEpoch
					approval = rev
				} else {
					epoch = 0
				}
			case 1: // key down
				key := []string{"cmd", "shift"}[rng.Intn(2)]
				a.KeyDown(epoch, key)
			case 2: // key up
				key := []string{"cmd", "shift"}[rng.Intn(2)]
				a.KeyUp(epoch, key)
			case 3: // button down
				a.ButtonDown(epoch, "left")
			case 4: // button up
				a.ButtonUp(epoch, "left")
			case 5: // begin action
				rev := approval
				if rng.Intn(4) == 0 {
					rev++ // stale approval
				}
				a.BeginAction(epoch, rev, 0, controlTarget{App: "com.example.app", PID: 1, WindowID: 1},
					"com.example.app", 1, 1, proto.PersonaControlAction{Op: "click", Ref: "e"})
			case 6: // human preempt
				d := a.HumanPreempt()
				if d.SafeRelease && len(a.HeldOrNil()) > 0 {
					t.Fatalf("iter %d: held after preempt", iter)
				}
				epoch = 0
			case 7: // release
				a.Release(epoch)
				epoch = 0
			case 8: // crash
				a.Crash()
				epoch = 0
			case 9: // reconnect old epoch
				a.Reconnect(epoch)
				epoch = 0
			case 10: // enqueue / cancel
				if rng.Intn(2) == 0 {
					a.Enqueue(epoch, approval, 0, proto.PersonaControlAction{Op: "click"})
				} else {
					a.CancelQueue(epoch)
				}
			case 11: // dequeue
				a.Dequeue()
			}
			if bad := a.CheckInvariants(); len(bad) != 0 {
				t.Fatalf("iter %d step %d: invariants %v", iter, step, bad)
			}
		}
	}
}

// HeldOrNil returns the Agent-held modifiers/buttons concatenated for the test assertion.
func (a *arbiter) HeldOrNil() []string {
	m, b := a.Held()
	return append(append([]string{}, m...), b...)
}
