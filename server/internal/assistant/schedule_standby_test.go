//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

// countingHub is the fake hub counting its hellos: each turn of scheduleLoop asks for one.
type countingHub struct {
	*fakeHub
	hellos atomic.Int32
}

func (h *countingHub) Hello(ctx context.Context) (Hello, error) {
	h.hellos.Add(1)
	return h.fakeHub.Hello(ctx)
}

// A mesh member leaves its tasks to the center (docs/server/mesh.md), so a one-off already past stays past: the loop must
// still sleep, not wake every 50 ms for as long as the hub is a member. The loop runs its 1.5 s in a synctest bubble, in
// virtual time. So a loop that never blocks would hang to the binary's timeout, and the wake-up channel its first read
// makes is the bubble's: a goroutine outside the bubble that wakes this schedule (WakeSchedule) would crash the binary.
func TestStandbyScheduleLoopDoesNotSpinOnAPastTask(t *testing.T) {
	f := newFakeHub().withMachine()
	f.hello.Assistant.Standby = true
	h := &countingHub{fakeHub: f}
	s := withSettings(t, f, New(Options{Hub: h, Logf: testLogf(t)}))
	synctest.Test(t, func(t *testing.T) {
		setTasks(s, schedule.Task{ID: "fu_1", Repeat: schedule.RepeatOnce, At: time.Now().Add(-time.Minute), Prompt: "x", Enabled: true})

		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		s.schedule().ScheduleLoop(ctx)

		if n := h.hellos.Load(); n > 3 {
			t.Fatalf("the standby loop woke %d times in 1.5 s; it should sleep until the idle wake-up", n)
		}
		if got, _ := taskByID(s, "fu_1"); !got.Enabled || !got.LastRun.IsZero() {
			t.Fatalf("a member hub does not run the task: %+v", got)
		}
	})
}
