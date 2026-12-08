//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Not-ready skips are neutral even between genuine failures, and the distinction survives storage in any locale.
// With no main conversation configured, the streak still reaches the owner as a push.
func TestNotReadySkipsNeitherCountNorEndAStreak(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			st := scheduleStore(t)
			f := newFakeHub()
			f.hello.Locale = string(lang)
			s := newServiceOn(t, f, st)
			setTasks(s, schedule.Task{ID: "p", Title: "Patrol", Repeat: schedule.RepeatDaily, Time: "02:00", Enabled: true})
			outcome(s, "p", schedule.RunFailed, "API Error: 503")
			outcome(s, "p", schedule.RunSkipped, "missed")
			for _, why := range []error{errNotReady, fmt.Errorf("readiness: %w", errNotReady), errNotReady, errNotReady} {
				if err := s.schedule().SkipRun(schedule.ScheduleRun{Kind: "routine", RefID: "p"}, why); !errors.Is(err, errNotReady) {
					t.Fatal(err)
				}
				if p := f.pushed(); len(p) != 0 {
					t.Fatalf("not-ready skips must not turn two failures into a streak notification: %+v", p)
				}
			}
			s = newServiceOn(t, f, st)
			sc := s.schedule().LoadSchedule(context.Background())
			sc.Mu.Lock()
			n, _, told, in := schedule.RunStreak(sc.Runs, "p", sc.Runs[len(sc.Runs)-1].ID)
			sc.Mu.Unlock()
			if n != 2 || told || in {
				t.Fatalf("after restart only two real failures count: n=%d told=%v in=%v", n, told, in)
			}
			_ = s.schedule().SkipRun(schedule.ScheduleRun{Kind: "routine", RefID: "p"}, schedule.ErrTaskBusy)
			if r := lastRunOf(t, s, "p"); r.NotReady || !r.StreakTold {
				t.Fatalf("an ordinary skip still completes the streak: %+v", r)
			}
			if p := f.pushed(); len(p) != 1 || p[0].Title != i18n.T(lang, "assistant-schedule.streak", i18n.Args{"name": "Patrol", "count": 3}) {
				t.Fatalf("three genuine failures are still told once: %+v", p)
			}
		})
	}
}

// scheduleStore hands each test a database without the settings an earlier test in the process saved: a main
// conversation left behind sent TestNotReadySkipsNeitherCountNorEndAStreak's streak to the relay instead of the push
// it checks, whenever schedule_ready_test.go ran first (#15278).
func TestScheduleStoreForgetsEarlierSettings(t *testing.T) {
	first := scheduleStore(t)
	f := newFakeHub()
	f.settings = &Settings{Timezone: "UTC", Main: "main-left-behind"}
	newServiceOn(t, f, first)
	s := newServiceOn(t, newFakeHub(), scheduleStore(t))
	if got := s.settings(context.Background()).Main; got != "" {
		t.Fatalf("a fresh schedule store kept an earlier test's main conversation %q", got)
	}
}

// outcome records one run of task ref as it ends (recordRun is where the history and the streak are kept).
func outcome(h *Service, ref, status, why string) {
	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: ref, Title: ref, Status: status, Error: why})
}

// Ordinary streak notices follow the scheduled failure route: the originating supervisor, leader, or main
// conversation hears them without an owner push or card-ledger entry. The run history still tells one streak once,
// ends it on success, and lets a later streak report again.
func TestScheduleStreakRoutesToSupervisorLeaderOrMain(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	tasks := []struct {
		task schedule.Task
		to   string
	}{
		{schedule.Task{ID: "rt_supervised", Title: "Supervised patrol", Repeat: schedule.RepeatDaily, Enabled: true, MachineID: "mac", SessionID: "worker-1"}, "lead1"},
		{schedule.Task{ID: "rt_leader", Title: "Leader patrol", Repeat: schedule.RepeatDaily, Enabled: true, MachineID: "server", SessionID: "lead1"}, "lead1"},
		{schedule.Task{ID: "rt_main", Title: "Main patrol", Repeat: schedule.RepeatDaily, Enabled: true}, "conv1"},
	}
	all := make([]schedule.Task, 0, len(tasks))
	for _, tc := range tasks {
		all = append(all, tc.task)
	}
	setTasks(e.s, all...)
	for _, tc := range tasks {
		for range schedule.StreakLimit {
			outcome(e.s, tc.task.ID, schedule.RunFailed, "dispatch timeout")
		}
		if !hasRelayFrom(e.s, tc.to, cardScheduleStreak, "task="+tc.task.ID+" ") {
			t.Fatalf("%s did not reach %s: %+v", tc.task.ID, tc.to, laterFor(e.s, tc.to))
		}
		if r := lastRunOf(t, e.s, tc.task.ID); !r.StreakTold {
			t.Fatalf("%s did not retain StreakTold in its run history: %+v", tc.task.ID, r)
		}
	}

	// A fourth failure in the same streak adds no notice. After a success, a new streak reports once more.
	outcome(e.s, "rt_supervised", schedule.RunFailed, "still failing")
	count := func() int {
		n := 0
		for _, m := range laterFor(e.s, "lead1") {
			if m.From == cardScheduleStreak && strings.Contains(m.Text, "task=rt_supervised ") {
				n++
			}
		}
		return n
	}
	if n := count(); n != 1 {
		t.Fatalf("one consecutive-failure streak produced %d notices, want 1", n)
	}
	outcome(e.s, "rt_supervised", schedule.RunOK, "")
	for range schedule.StreakLimit {
		outcome(e.s, "rt_supervised", schedule.RunFailed, "renewed failure")
	}
	if n := count(); n != 2 {
		t.Fatalf("a new streak after recovery produced %d total notices, want 2", n)
	}
	if r := lastRunOf(t, e.s, "rt_supervised"); !r.StreakTold {
		t.Fatalf("the new streak did not retain StreakTold: %+v", r)
	}
	if p := e.f.pushed(); len(p) != 0 {
		t.Fatalf("ordinary schedule streaks still pushed to the owner: %+v", p)
	}
	if c := cardsToday(t, e.s)[cardScheduleStreak]; c.N != 0 {
		t.Fatalf("schedule_streak ledger = %+v, want 0", c)
	}
}

// An owner-subscribed briefing retains its existing owner-push fallback even when a main conversation exists.
func TestScheduleStreakOwnerBriefingFallbackStillPushes(t *testing.T) {
	for _, briefing := range []struct {
		name   string
		facts  bool
		report bool
	}{{"facts", true, false}, {"report", false, true}} {
		t.Run(briefing.name, func(t *testing.T) {
			s, f := newQuietService(t)
			setTasks(s, schedule.Task{ID: "rt_brief", Title: "Morning briefing", Repeat: schedule.RepeatDaily, Enabled: true,
				Facts: briefing.facts, Report: briefing.report})
			for range schedule.StreakLimit {
				outcome(s, "rt_brief", schedule.RunFailed, "machine offline")
			}
			if p := f.pushed(); len(p) != 1 || !strings.Contains(p[0].Body, "machine offline") {
				t.Fatalf("owner-subscribed briefing streak did not retain its fallback push: %+v", p)
			}
			if hasRelayFrom(s, "conv1", cardScheduleStreak, "task=rt_brief ") {
				t.Fatal("owner-subscribed briefing streak was rerouted to main")
			}
		})
	}
}

// The user's ask (#4658): a repeating task that keeps failing or being skipped was only a line in the run history.
// At streakLimit runs in a row that did not go through, the user gets one push naming the task, the count and the
// last reason; nothing more until it goes through once.
func TestARepeatingTaskThatKeepsNotGoingThroughIsToldOnce(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h, schedule.Task{ID: "p", Title: "夜间巡检", Prompt: "巡检", Repeat: schedule.RepeatDaily, Time: "02:00", Enabled: true})

	outcome(h, "p", schedule.RunFailed, "API Error: 503")
	outcome(h, "p", schedule.RunSkipped, "Persona 停机，错过了时间")
	if p := n.pushed(); len(p) != 0 {
		t.Fatalf("two in a row is still the history's business: %+v", p)
	}

	outcome(h, "p", schedule.RunFailed, "API Error: 503 upstream attempt budget is exhausted")
	p := n.pushed()
	if len(p) != 1 || !strings.Contains(p[0].Title, "夜间巡检") || !strings.Contains(p[0].Title, "3") ||
		!strings.Contains(p[0].Body, "API Error: 503 upstream attempt budget is exhausted") {
		t.Fatalf("one push naming the task, how many and the last reason: %+v", p)
	}

	// A fourth and a fifth: no second push. The streak only grows until a run goes through.
	outcome(h, "p", schedule.RunFailed, "x")
	outcome(h, "p", schedule.RunSkipped, "y")
	if p := n.pushed(); len(p) != 1 {
		t.Fatalf("nothing more until it goes through: %+v", p)
	}

	// Its automatic retry: one that fails too is the same failure over again and tells nothing, and one that went
	// through ends the streak (the task worked) and tells nothing either.
	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Status: schedule.RunFailed, Retried: true, Error: "retry"})
	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Status: schedule.RunOK, Retried: true})
	if p := n.pushed(); len(p) != 1 {
		t.Fatalf("a retry is quiet whichever way it went: %+v", p)
	}

	// Going through once ends it: three more in a row is news again.
	outcome(h, "p", schedule.RunOK, "")
	if p := n.pushed(); len(p) != 1 {
		t.Fatalf("a run that went through is quiet: %+v", p)
	}
	outcome(h, "p", schedule.RunFailed, "a")
	outcome(h, "p", schedule.RunFailed, "b")
	outcome(h, "p", schedule.RunFailed, "c")
	if p := n.pushed(); len(p) != 2 || !strings.Contains(p[1].Body, "c") {
		t.Fatalf("after a success the next three in a row are told again: %+v", p)
	}
}

// Only the runs that were meant to happen count: "Run now" is answered in the app (and a failure of it there), and a
// one-off is not a repeating task (its failure is pushed and retried by the run itself).
func TestAnEndTimeDoesNotCountTowardTheStreak(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h, schedule.Task{ID: "p", Title: "夜间巡检", Prompt: "巡检", Repeat: schedule.RepeatDaily, Time: "02:00", Enabled: false})
	reason := i18n.T(i18n.Default, "assistant-schedule.until")
	for range schedule.StreakLimit - 1 {
		h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Title: "夜间巡检", Status: schedule.RunSkipped, Error: "missed"})
	}
	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Title: "夜间巡检", Status: schedule.RunSkipped, Error: reason, Ended: true})
	if p := n.pushed(); len(p) != 0 {
		t.Fatalf("reaching the end time is not a missed run: %+v", p)
	}
	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Title: "夜间巡检", Status: schedule.RunSkipped, Error: "missed again"})
	if p := n.pushed(); len(p) != 0 {
		t.Fatalf("the end time should have ended the streak, one skip after it is not three: %+v", p)
	}
}

func TestOnlyRepeatingTasksAndTheirScheduledRunsCountTowardsTheStreak(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h,
		schedule.Task{ID: "p", Title: "夜间巡检", Prompt: "巡检", Repeat: schedule.RepeatDaily, Time: "02:00", Enabled: true},
		schedule.Task{ID: "f", Title: "提醒", Prompt: "提醒", Repeat: schedule.RepeatOnce, Enabled: true})

	for i := 0; i < schedule.StreakLimit; i++ {
		h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Title: "夜间巡检", Status: schedule.RunFailed, Error: "manual", Manual: true})
		h.schedule().RecordRun(schedule.ScheduleRun{Kind: "followup", RefID: "f", Title: "提醒", Status: schedule.RunFailed, Error: "one-off"})
	}
	if p := n.pushed(); len(p) != 0 {
		t.Fatalf("立即运行 and one-off runs are not a streak: %+v", p)
	}
	outcome(h, "p", schedule.RunFailed, "scheduled")
	if p := n.pushed(); len(p) != 0 {
		t.Fatalf("one scheduled failure is not a streak either: %+v", p)
	}
}

// A task skipped night after night because its conversation is still on the last run is a streak like any other: a
// last run stuck working is not pushed anywhere else (#4506 only tells a wait on the user), so the user is told once.
// And an automatic retry that went through ends the streak: the task worked.
func TestABusyStreakIsToldAndARetryThatWorkedEndsIt(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h, schedule.Task{ID: "p", Title: "夜间巡检", Prompt: "巡检", Repeat: schedule.RepeatDaily, Time: "02:00", Enabled: true})
	for i := 0; i < schedule.StreakLimit; i++ {
		h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Title: "夜间巡检", Status: schedule.RunSkipped, Error: "上一轮还在运行，这次跳过",
			MachineID: "server", SessionID: "s1"})
	}
	if p := n.pushed(); len(p) != 1 {
		t.Fatalf("three busy skips in a row are told once: %+v", p)
	}
	h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Status: schedule.RunOK, Retried: true})
	outcome(h, "p", schedule.RunFailed, "a")
	outcome(h, "p", schedule.RunFailed, "b")
	if p := n.pushed(); len(p) != 1 {
		t.Fatalf("a retry that went through ended the streak, two more is not three: %+v", p)
	}
}

// Runs are recorded when they start and turned failed when their turn ends, so the count can jump past streakLimit
// (#4785): two failures; the third is sent and recorded ok; the fourth is skipped (the conversation is still on the
// third); then the third's turn ends in an error. That is four in a row at once, never exactly three: told then, and
// once only.
func TestAStreakThatJumpsPastTheLimitIsStillToldOnce(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h, schedule.Task{ID: "p", Title: "值守", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})

	outcome(h, "p", schedule.RunFailed, "API Error: 503")
	outcome(h, "p", schedule.RunFailed, "API Error: 503")
	third := h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Title: "值守", Status: schedule.RunOK})
	outcome(h, "p", schedule.RunSkipped, "上一轮还在运行，这次跳过")
	if p := n.pushed(); len(p) != 0 {
		t.Fatalf("the third went through as far as anyone knows: %+v", p)
	}

	if !h.schedule().UpdateRun(schedule.ScheduleRun{ID: third, RefID: "p"}, schedule.RunFailed, "API Error: 529 overloaded") {
		t.Error("updateRun says the streak notice went out")
	}
	p := n.pushed()
	if len(p) != 1 || !strings.Contains(p[0].Title, "值守") || !strings.Contains(p[0].Body, "529") {
		t.Fatalf("four in a row is told, with the reason of the run that made it: %+v", p)
	}

	// The same streak growing on is not told again.
	outcome(h, "p", schedule.RunFailed, "x")
	outcome(h, "p", schedule.RunSkipped, "y")
	if p := n.pushed(); len(p) != 1 {
		t.Fatalf("one streak, one notice: %+v", p)
	}
	// A run that goes through ends it; the next three in a row are a new streak, told again.
	outcome(h, "p", schedule.RunOK, "")
	outcome(h, "p", schedule.RunFailed, "a")
	outcome(h, "p", schedule.RunFailed, "b")
	outcome(h, "p", schedule.RunFailed, "c")
	if p := n.pushed(); len(p) != 2 || !strings.Contains(p[1].Body, "c") {
		t.Fatalf("a new streak is told once more: %+v", p)
	}
}

// In a muted conversation the streak notice stays quiet like the conversation's other pushes, but the run's own
// "Scheduled task failed" still goes out, as it did before the streak notice (#4785): it is not left out for a notice that
// was never sent.
func TestAFailureInAMutedConversationIsStillPushed(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	h.runRetry = time.Hour // the retry: not within this test (nothing here would end its turn; its watcher would poll on)
	h.schedule().SetTurnPoll(20 * time.Millisecond)
	h.fleet.mutes = &Pins{Spaces: []string{}, Sessions: []string{"server/s1"}}
	n.items = []proto.Item{{Role: "assistant", Kind: "text", Text: "API Error: 503 upstream attempt budget is exhausted"}}
	setTasks(h, schedule.Task{ID: "p", Title: "值守", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30, At: time.Now().Add(-time.Minute),
		Enabled: true, MachineID: "server", CreatedBy: "assistant"})
	for i := 0; i < schedule.StreakLimit-1; i++ {
		h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "p", Title: "值守", Status: schedule.RunFailed, Error: "API Error: 503",
			MachineID: "server", SessionID: "s1"})
	}

	n.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true,
		Cwd: "/home/me/.persona/assistant"})
	from := n.callCount()
	if _, err := runNow(t, h, "p"); err != nil {
		t.Fatal(err)
	}
	// The turn ends after the first poll saw it working.
	waitFor(t, "the watcher to read the turn working", func() bool { return n.watcherReadAfter(from, "s1") != "" })
	n.mu.Lock()
	for i := range n.sessions["server"] {
		n.sessions["server"][i].Status, n.sessions["server"][i].State = proto.StatusOffline, proto.StateIdle
	}
	n.mu.Unlock()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if slices.ContainsFunc(n.pushed(), func(p Notification) bool { return p.Title == "定时任务失败：值守" }) {
			if p := n.pushed(); slices.ContainsFunc(p, func(p Notification) bool { return strings.Contains(p.Title, "没跑成") }) {
				t.Fatalf("the streak notice stays quiet in a muted conversation: %+v", p)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the third failure in a row was not pushed at all: %+v", n.pushed())
}

// A streak already over the limit when the hub was upgraded was told by #4670's code, which marked nothing (#4881).
// Its next failure is not a new streak: no second notice. A run that goes through still starts one that is told.
func TestAStreakToldBeforeMarksExistedIsNotToldAgain(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	sc := setTasks(h, schedule.Task{ID: "p", Title: "值守", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})
	sc.Mu.Lock()
	for i := range schedule.StreakLimit + 1 { // the history as the old code left it: told at the third, no StreakTold
		sc.Runs = append(sc.Runs, schedule.ScheduleRun{ID: "run_old" + string(rune('a'+i)), Kind: "routine", RefID: "p", Title: "值守",
			Status: schedule.RunFailed, Error: "API Error: 503"})
	}
	sc.Mu.Unlock()

	outcome(h, "p", schedule.RunFailed, "API Error: 503")
	if p := n.pushed(); len(p) != 0 {
		t.Fatalf("the fifth in a row of a streak told before the upgrade: %+v", p)
	}
	outcome(h, "p", schedule.RunOK, "")
	for range schedule.StreakLimit {
		outcome(h, "p", schedule.RunFailed, "again")
	}
	if p := n.pushed(); len(p) != 1 || !strings.Contains(p[0].Body, "again") {
		t.Fatalf("a new streak after a run that went through is told: %+v", p)
	}
}

// The history keeps maxRuns runs for all tasks together (#4881): a task that keeps failing outlives the run that told
// its streak. The streak was over the limit before each of those runs, so it is not told again.
func TestAStreakWhoseToldRunFellOutOfTheHistoryIsNotToldAgain(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	sc := setTasks(h, schedule.Task{ID: "p", Title: "值守", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true})

	for range schedule.StreakLimit {
		outcome(h, "p", schedule.RunFailed, "API Error: 503")
	}
	if p := n.pushed(); len(p) != 1 {
		t.Fatalf("three in a row are told: %+v", p)
	}
	for range schedule.MaxRuns {
		outcome(h, "p", schedule.RunFailed, "API Error: 503")
	}
	if p := n.pushed(); len(p) != 1 {
		t.Fatalf("the same streak is told once, its mark gone or not: %d pushes", len(p))
	}
	sc.Mu.Lock()
	marked := slices.ContainsFunc(sc.Runs, func(r schedule.ScheduleRun) bool { return r.StreakTold })
	kept := len(sc.Runs)
	sc.Mu.Unlock()
	if marked || kept != schedule.MaxRuns {
		t.Fatalf("the told run is out of the %d kept (marked %v, kept %d)", schedule.MaxRuns, marked, kept)
	}
}
