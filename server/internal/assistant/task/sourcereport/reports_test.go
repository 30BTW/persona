package sourcereport

import (
	"testing"
	"time"
)

type scheduledTimer struct {
	wait time.Duration
	fire func()
}

func TestSupersededSourceTimerLeavesEarlierPlan(t *testing.T) {
	clock := time.Unix(100, 0)
	var timers []scheduledTimer
	var fires int
	r := Reports{}

	// Register a late timer, then an earlier one for the same id.
	r.Schedule("todo-1", 10*time.Second, func() time.Time { return clock },
		func(wait time.Duration, f func()) { timers = append(timers, scheduledTimer{wait: wait, fire: f}) },
		func(string) { fires++ })
	r.Schedule("todo-1", 5*time.Second, func() time.Time { return clock },
		func(wait time.Duration, f func()) { timers = append(timers, scheduledTimer{wait: wait, fire: f}) },
		func(string) { fires++ })

	if len(timers) != 2 {
		t.Fatalf("scheduled %d timers, want 2", len(timers))
	}
	if timers[1].wait != 5*time.Second {
		t.Fatalf("second wait = %v, want the earlier 5s plan", timers[1].wait)
	}

	// The stale late callback must not send.
	timers[0].fire()
	if fires != 0 {
		t.Fatalf("superseded source timer fired: %d reports, want none", fires)
	}

	// The current earlier callback sends exactly once.
	timers[1].fire()
	if fires != 1 {
		t.Fatalf("current timer fired %d reports, want exactly one", fires)
	}
}

func TestWaitFloorKeepsLargest(t *testing.T) {
	r := Reports{}
	r.NoteWait("id", time.Second)
	if got := r.WaitFloor("id", 2*time.Second); got != 2*time.Second {
		t.Fatalf("WaitFloor = %v, want 2s", got)
	}
	if got := r.WaitFloor("id", 500*time.Millisecond); got != time.Second {
		t.Fatalf("WaitFloor = %v, want remembered 1s", got)
	}
	r.ForgetWait("id")
	if got := r.WaitFloor("id", 500*time.Millisecond); got != 500*time.Millisecond {
		t.Fatalf("WaitFloor after forget = %v, want 500ms", got)
	}
}
