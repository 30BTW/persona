package cardroute

import (
	"reflect"
	"testing"
	"time"
)

func TestAskInitialValues(t *testing.T) {
	now := time.Now()
	r := Ask("todo-1", "home", []string{"home", "lead"}, []string{"lead", "main"}, now)
	if r.Todo() != "todo-1" || r.At() != "lead" || r.MachineAt() != "home" {
		t.Fatalf("ask initial = %q/%q/%q", r.Todo(), r.At(), r.MachineAt())
	}
	if !r.Held().Equal(now) || !r.RoutedAt().Equal(now) || !r.Since().Equal(now) {
		t.Fatal("timing must start at now")
	}
	if r.OnChain() || r.Parked() || r.ShownInTurn() {
		t.Fatal("ask route must start unchained, unparked, not shown")
	}
}

func TestInternalKeepsStandaloneWindow(t *testing.T) {
	now := time.Now()
	until := now.Add(time.Hour)
	r := Internal("", "srv", "reviewer", until, now)
	if r.At() != "reviewer" || r.MachineAt() != "srv" || !r.StandaloneUntil().Equal(until) {
		t.Fatal("internal route wrong")
	}
}

func TestChainCarriesTasksAndWork(t *testing.T) {
	now := time.Now()
	r := Chain("home", []string{"m1", "m2"}, []string{"conv-a", "agent-b"}, []string{"", "task-9"}, "work-1", now)
	if !r.OnChain() || r.Work() != "work-1" || r.At() != "conv-a" {
		t.Fatal("chain initial wrong")
	}
	task, ok := r.TaskAtStep()
	if !ok || task != "" {
		t.Fatalf("conversation rung task=%q ok=%v", task, ok)
	}
	r.Step()
	// advance to the agent rung
	r.Advance(now.Add(time.Minute))
	task, ok = r.TaskAtStep()
	if !ok || task != "task-9" {
		t.Fatalf("agent rung task=%q ok=%v", task, ok)
	}
}

func TestRestoredQuestionMayHaveRung(t *testing.T) {
	now := time.Now()
	q := Restored("t", "h", []string{"h"}, []string{"lead"}, true, now)
	if !q.MaybeTold() {
		t.Fatal("restored question must be maybeTold")
	}
	a := Restored("t", "h", []string{"h"}, []string{"lead"}, false, now)
	if a.MaybeTold() {
		t.Fatal("restored approval must not be maybeTold")
	}
}

func TestAdvanceResetsRungMarkers(t *testing.T) {
	now := time.Now()
	r := Ask("t", "h", []string{"h", "h2"}, []string{"a", "b"}, now)
	r.delivered = true
	r.wakeInFlight = true
	r.deliveryFailedAt = now
	next := r.Advance(now.Add(time.Minute))
	if next != "b" || r.Delivered() || r.WakeInFlight() {
		t.Fatalf("advance did not reset markers: next=%q delivered=%v wake=%v", next, r.Delivered(), r.WakeInFlight())
	}
	if !r.Held().Equal(now.Add(time.Minute)) {
		t.Fatal("held must restart at advance time")
	}
	// The failed marker is not cleared; it is bound to the old held and therefore no longer equals the new one.
	if r.DeliveryFailedAt().Equal(r.Held()) {
		t.Fatal("delivery failure marker must not bind the new rung")
	}
}

func TestParkAtSupervisorResetsToRungZero(t *testing.T) {
	now := time.Now()
	r := Ask("t", "h", []string{"h", "h2"}, []string{"a", "b"}, now)
	r.step = 1
	r.ParkAtSupervisor(now.Add(time.Minute))
	if r.At() != "a" || !r.Parked() || !r.Reminded() || r.Reminders() != 1 || r.Step() != 0 {
		t.Fatalf("park wrong: at=%q parked=%v reminded=%v n=%d step=%d", r.At(), r.Parked(), r.Reminded(), r.Reminders(), r.Step())
	}
}

func TestNoteParkedReminderCaps(t *testing.T) {
	now := time.Now()
	r := Ask("t", "h", []string{"h"}, []string{"a"}, now)
	r.ParkAtSupervisor(now) // reminders = 1
	if !r.NoteParkedReminder(now.Add(time.Minute), 3) || r.Reminders() != 2 {
		t.Fatal("second reminder should count")
	}
	if !r.NoteParkedReminder(now.Add(2*time.Minute), 3) || r.Reminders() != 3 {
		t.Fatal("third reminder should count")
	}
	if r.NoteParkedReminder(now.Add(3*time.Minute), 3) || r.Reminders() != 3 {
		t.Fatal("reminder cap must stop counting")
	}
}

func TestClimbChainAtMainParksAndCaps(t *testing.T) {
	now := time.Now()
	r := Chain("h", []string{"h", "h"}, []string{"a", "main"}, nil, "", now)
	to, _, step := r.ClimbChain(now, 3)
	if to != "main" || step != 1 || !r.OnChain() {
		t.Fatalf("first climb should reach main: %q step=%d", to, step)
	}
	if r.Parked() {
		t.Fatal("reaching main is not yet parked")
	}
	to, _, _ = r.ClimbChain(now.Add(time.Minute), 3)
	if to != "main" || !r.Parked() || r.Reminders() != 1 {
		t.Fatalf("at main should park and remind: to=%q parked=%v n=%d", to, r.Parked(), r.Reminders())
	}
	for i := 2; i <= 3; i++ {
		to, _, _ = r.ClimbChain(now.Add(time.Duration(i)*time.Minute), 3)
		if to != "main" {
			t.Fatalf("parked reminder %d should still deliver at main", i)
		}
	}
	to, _, _ = r.ClimbChain(now.Add(4*time.Minute), 3)
	if to != "" {
		t.Fatal("past cap must deliver nothing")
	}
}

func TestShownInTurnUndoRoundTrip(t *testing.T) {
	at := time.Now()
	r := Ask("t", "h", []string{"h"}, []string{"a"}, at)
	prevSince, prevInTurn, ok := r.BeginShownInTurn("a", at, at, true)
	if !ok {
		t.Fatal("show should apply")
	}
	if !r.ShownInTurn() || !r.Delivered() || !r.WakeInFlight() {
		t.Fatal("shown state wrong")
	}
	if r.InTurn().IsZero() || !r.InTurn().Equal(at) {
		t.Fatal("inTurn must equal held")
	}
	if !r.UndoShownInTurn("a", at, prevSince, prevInTurn, true) {
		t.Fatal("undo should apply")
	}
	if r.Delivered() || r.ShownInTurn() || !r.Since().Equal(at) {
		t.Fatal("undo must restore previous since/inTurn and clear delivered")
	}
}

// A card answered or expired while its wake was in flight stays shown, but the wake is over: a marker left behind would
// hold the supervisor's digest back for good.
func TestUndoShownInTurnEndsTheWakeOfAClosedCard(t *testing.T) {
	at := time.Now()
	r := Ask("t", "h", []string{"h"}, []string{"a"}, at)
	prevSince, prevInTurn, ok := r.BeginShownInTurn("a", at, at, true)
	if !ok || !r.WakeInFlight() {
		t.Fatal("show should start the wake")
	}
	if r.UndoShownInTurn("a", at, prevSince, prevInTurn, false) || !r.Delivered() || r.WakeInFlight() {
		t.Fatalf("closed card: delivered=%v wake in flight=%v, want true, false", r.Delivered(), r.WakeInFlight())
	}
}

func TestUndoShownInTurnRejectsChangedOccurrence(t *testing.T) {
	at := time.Now()
	r := Ask("t", "h", []string{"h"}, []string{"a"}, at)
	if _, _, ok := r.BeginShownInTurn("a", at, at, false); !ok {
		t.Fatal("show should apply")
	}
	// A newer rung/occurrence: held moved.
	r2 := r
	r2.held = at.Add(time.Minute)
	if r2.UndoShownInTurn("a", at, at, time.Time{}, true) {
		t.Fatal("undo must not apply when inTurn no longer matches at")
	}
	// The same occurrence but a rung the route no longer waits at cannot undo.
	if r.UndoShownInTurn("other", at, at, time.Time{}, true) {
		t.Fatal("undo must not apply on a different rung")
	}
}

func TestBindsWakeOccurrence(t *testing.T) {
	at := time.Now()
	r := Ask("t", "h", []string{"h"}, []string{"a"}, at)
	if !r.BindsWake("a", at, true, at.Add(time.Minute)) {
		t.Fatal("supervisory wake must bind held")
	}
	if r.BindsWake("a", at.Add(time.Second), true, at.Add(time.Minute)) {
		t.Fatal("supervisory wake must not bind a different held")
	}
	// non-supervisory binds routedAt and the standalone window.
	rs := Internal("", "h", "a", at.Add(time.Hour), at)
	if !rs.BindsWake("a", at, false, at.Add(time.Minute)) {
		t.Fatal("non-supervisory wake must bind routedAt within window")
	}
	if rs.BindsWake("a", at, false, at.Add(2*time.Hour)) {
		t.Fatal("non-supervisory wake outside standalone window must not bind")
	}
	if rs.BindsWake("other", at, false, at.Add(time.Minute)) {
		t.Fatal("wrong rung must not bind")
	}
}

func TestRestoreOnlyWhileTheRouteIsAsTheMoveLeftIt(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		since func(*Route)
		back  bool
	}{
		"nothing since":          {func(*Route) {}, true},
		"its hold paused":        {func(r *Route) { r.PauseHold(now.Add(time.Minute)) }, true},
		"it was delivered":       {func(r *Route) { r.MarkDeliveredFor("t", "c") }, false},
		"moved on":               {func(r *Route) { r.MoveRung("d", "h") }, false},
		"a new stay there":       {func(r *Route) { r.Retarget("c", "other", now.Add(time.Minute)) }, false},
		"parked and reminded":    {func(r *Route) { r.ParkAtSupervisor(now) }, false},
		"bound to another to-do": {func(r *Route) { r.BindTodo("other") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := Ask("t", "h", []string{"h", "h2"}, []string{"a", "b"}, now)
			r.reminders, r.parked = 2, true
			before := r.Snapshot()
			r.MoveRung("c", "h3")
			left := r.Snapshot()
			tc.since(r)
			want := r.Snapshot()
			if tc.back {
				want = before
			}
			if got := r.Restore(before, left); got != tc.back || !reflect.DeepEqual(r.Snapshot(), want) {
				t.Fatalf("restored %v to %+v, want %v and %+v", got, r.Snapshot(), tc.back, want)
			}
		})
	}
}

func TestSnapshotIsIndependentOfLaterSliceMutation(t *testing.T) {
	now := time.Now()
	r := Chain("h", []string{"m"}, []string{"a"}, []string{"task"}, "w", now)
	snap := r.Snapshot()
	r.ladder[0] = "changed"
	r.machines[0] = "changed-m"
	r.tasks[0] = "changed-task"
	got := snap.value
	if got.ladder[0] != "a" || got.machines[0] != "m" || got.tasks[0] != "task" {
		t.Fatal("snapshot must copy slices")
	}
}

func TestClimbTaskLadderExtendsAndAdvances(t *testing.T) {
	now := time.Now()
	r := Ask("t", "h", []string{"h"}, []string{"a"}, now)
	r.tasks = []string{""}
	step := r.ClimbTaskLadder([]string{"space", "main"}, []string{"ms", "mm"}, now.Add(time.Minute))
	if step != 1 || r.At() != "space" || r.Len() != 3 {
		t.Fatalf("climb task ladder step=%d at=%q len=%d", step, r.At(), r.Len())
	}
	if r.MachineAt() != "ms" {
		t.Fatal("new rung machine wrong")
	}
}

func TestRestoreAllowsStandalonePauseOnly(t *testing.T) {
	now := time.Now()
	r := Internal("", "h", "a", now.Add(5*time.Minute), now)
	r.MarkBounded()
	before := r.Snapshot()
	r.MoveRung("b", "h")
	left := r.Snapshot()
	if !r.PauseStandalone(now.Add(2*time.Minute), time.Hour, now.Add(2*time.Hour), 2*time.Minute) {
		t.Fatal("PauseStandalone should pause a bounded standalone route")
	}
	if !r.Restore(before, left) {
		t.Fatal("Restore must accept PauseStandalone clock shift")
	}

	r2 := Internal("", "h", "a", now.Add(5*time.Minute), now)
	r2.MarkBounded()
	before2 := r2.Snapshot()
	r2.MoveRung("b", "h")
	left2 := r2.Snapshot()
	r2.BecomeStandalone(now.Add(time.Minute))
	if r2.Restore(before2, left2) {
		t.Fatal("Restore must reject explicit BecomeStandalone release")
	}
}

func TestBindsWakeUsesExtendedStandaloneUntilAndMonotonicSince(t *testing.T) {
	now := time.Now()
	r := Internal("", "h", "a", now.Add(5*time.Minute), now)
	r.MarkBounded()

	// Pause at +2m extends effective deadline from +5m to +7m.
	if !r.PauseStandalone(now.Add(2*time.Minute), time.Hour, now.Add(2*time.Hour), 2*time.Minute) {
		t.Fatal("PauseStandalone at +2m should pause")
	}
	if !r.BindsWake("a", now, false, now.Add(6*time.Minute)) {
		t.Fatal("BindsWake must stay valid during extended pause window (+6m < +7m)")
	}
	if r.BindsWake("a", now, false, now.Add(7*time.Minute)) {
		t.Fatal("BindsWake must expire at extended deadline (+7m)")
	}

	// Out-of-order (+1m) and duplicate (+2m) ticks must not rewind since or inflate hold.
	if !r.PauseStandalone(now.Add(time.Minute), time.Hour, now.Add(2*time.Hour), 2*time.Minute) {
		t.Fatal("out-of-order PauseStandalone should be idempotent")
	}
	if !r.PauseStandalone(now.Add(2*time.Minute), time.Hour, now.Add(2*time.Hour), 2*time.Minute) {
		t.Fatal("duplicate PauseStandalone should be idempotent")
	}
	if !r.PauseStandalone(now.Add(3*time.Minute), time.Hour, now.Add(2*time.Hour), 2*time.Minute) {
		t.Fatal("PauseStandalone at +3m should extend by 1m to +8m")
	}
	if want := now.Add(8 * time.Minute); !r.StandaloneUntil().Equal(want) {
		t.Fatalf("StandaloneUntil after 2m->1m->2m->3m = %v, want %v", r.StandaloneUntil(), want)
	}
}
