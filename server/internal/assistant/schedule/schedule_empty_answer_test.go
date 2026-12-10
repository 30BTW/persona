package schedule

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// emptyAnswerHost turns the transient harness into a fake empty-answer host (#26235): every turn the task sends
// ends with nothing from the model (no reply, no tool call) unless reply is set.
type emptyAnswerHost struct {
	*transientTestHost
	base interface {
		SetSessions(string, ...proto.Session)
	}
	turns atomic.Int32
	reply atomic.Value // string: "" answers with nothing
}

const emptyTaskPrompt = "Check status"

// endTurn makes the conversation's latest turn the task's prompt followed by nothing (or by reply), ended.
func (e *emptyAnswerHost) endTurn() {
	n := e.turns.Add(1)
	items := []proto.Item{{ID: fmt.Sprintf("ask-%d", n), Role: "user", Kind: proto.KindText, Text: emptyTaskPrompt}}
	if reply, _ := e.reply.Load().(string); reply != "" {
		items = append(items, proto.Item{ID: fmt.Sprintf("reply-%d", n), Role: "assistant", Kind: proto.KindText, Text: reply})
	}
	items = append(items, proto.Item{ID: fmt.Sprintf("end-%d", n), Role: "assistant", Kind: "turn_duration"})
	e.setItems(items...)
	e.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
}

func newEmptyAnswerHarness(t *testing.T, runCtx context.Context, task Task) (*Component, *emptyAnswerHost) {
	t.Helper()
	now := time.Now().UTC()
	c, h, base := newTransientHarness(t, task.ID, runCtx, proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now})
	c.SetTurnPoll(time.Second)
	e := &emptyAnswerHost{transientTestHost: h, base: base}
	e.reply.Store("")
	h.onSend = func(int, map[string]any) error {
		e.endTurn() // the automatic retry's turn ends the same way
		return nil
	}
	c.sched.Tasks = []Task{task}
	return c, e
}

func emptyTestTask(now time.Time) Task {
	return Task{ID: "job", Title: "Routine", Prompt: emptyTaskPrompt, Repeat: RepeatInterval, EveryMinutes: 60,
		Enabled: true, MachineID: "mac", SessionID: "chat-1", LastRun: now, At: now.Add(time.Hour)}
}

// watchOneRun watches the task's run whose turn ends as the host says, then lets any automatic retry play out.
func watchOneRun(t *testing.T, c *Component, e *emptyAnswerHost, task Task) {
	t.Helper()
	now := time.Now().UTC()
	run := ScheduleRun{ID: fmt.Sprintf("run_%d", now.UnixNano()), Kind: "routine", RefID: task.ID, Title: task.Title,
		Due: now, At: now, Of: now, Status: RunOK, MachineID: "mac", SessionID: "chat-1"}
	c.sched.Mu.Lock()
	c.sched.Runs = append(c.sched.Runs, run)
	c.sched.Tasks[0].LastRun = now
	c.sched.Mu.Unlock()
	e.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
		Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now})
	go c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "mac", Online: true})
	synctest.Wait()
	<-time.After(2 * time.Second)
	synctest.Wait()
	e.endTurn()
	<-time.After(10 * time.Minute) // past the fixed replay (RunRetryDelay) and its own turn
	synctest.Wait()
}

// releaseByPromptEdit stands for the owner's meaningful edit: the stored task's prompt changes.
func releaseByPromptEdit(c *Component) {
	c.sched.Mu.Lock()
	c.sched.Tasks[0].Prompt += " and say why"
	c.sched.Mu.Unlock()
}

func (c *Component) testTask() Task {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	return c.sched.Tasks[0]
}

func TestEmptyAnswersBackOffThenStopAutomaticRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		task := emptyTestTask(time.Now().UTC())
		c, e := newEmptyAnswerHarness(t, runCtx, task)

		// One occurrence: its empty answer keeps the existing bounded retry (one replay), which comes back empty too.
		watchOneRun(t, c, e, task)
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("automatic retries after the first empty answer = %d, want the one bounded replay", len(times))
		}
		got := c.testTask()
		if got.EmptyAnswerFails != 2 || !schedulebackoff.Active(got.EmptyAnswerUntil, time.Now()) {
			t.Fatalf("after two empty answers: fails %d, backoff until %v; want 2 and an armed backoff", got.EmptyAnswerFails, got.EmptyAnswerUntil)
		}
		if got.DeterministicFails != 0 || !got.FailureBackoffUntil.IsZero() {
			t.Fatalf("empty answers armed the deterministic backoff: %d, %v", got.DeterministicFails, got.FailureBackoffUntil)
		}
		// The task is due by its cadence, but the backoff holds it; a plain tick neither runs it nor clears the streak.
		c.sched.Mu.Lock()
		c.sched.Tasks[0].At = time.Now().Add(-time.Minute)
		c.sched.Mu.Unlock()
		c.RunDue(context.Background(), time.Now())
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("a tick dispatched the task during its empty-answer backoff (%d sends)", len(times))
		}
		if got := c.testTask(); got.EmptyAnswerFails != 2 {
			t.Fatalf("a tick changed the streak to %d", got.EmptyAnswerFails)
		}
		if next := c.NextDue(context.Background(), time.Now()); !next.Equal(got.EmptyAnswerUntil) {
			t.Fatalf("next due %v, want the backoff deadline %v", next, got.EmptyAnswerUntil)
		}

		// The next occurrence comes back empty again: the cap stops automatic runs without a replay, with one notice.
		pushesBefore := len(e.pushList())
		watchOneRun(t, c, e, c.testTask())
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("an automatic retry went out after the cap (%d sends)", len(times))
		}
		got = c.testTask()
		paused := i18n.T(e.Lang(context.Background()), "assistant-schedule.empty_answer_paused", i18n.Args{"n": schedulebackoff.EmptyAnswerCap})
		if got.EmptyAnswerFails != schedulebackoff.EmptyAnswerCap || got.LastError != paused {
			t.Fatalf("at the cap: fails %d, last error %q; want %d and %q", got.EmptyAnswerFails, got.LastError, schedulebackoff.EmptyAnswerCap, paused)
		}
		pushes := e.pushList()[pushesBefore:]
		if len(pushes) != 1 || !strings.Contains(pushes[0].Body, paused) {
			t.Fatalf("notices at the cap = %+v, want one saying it paused", pushes)
		}
		// Long past any backoff, ticks still do not run it; the view shows no next run.
		later := time.Now().Add(48 * time.Hour)
		c.RunDue(context.Background(), later)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("a tick dispatched the capped task (%d sends)", len(times))
		}
		if next := c.NextDue(context.Background(), later); !next.IsZero() {
			t.Fatalf("next due %v for a capped task, want none", next)
		}
		// Control: once the owner changes what it runs, the same tick dispatches it.
		releaseByPromptEdit(c)
		c.RunDue(context.Background(), later)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 2 {
			t.Fatalf("the edited task was not dispatched (%d sends)", len(times))
		}
		// TasksView shows the same next run (none) through nextAfterEmptyHold.
		if next := got.nextAfterEmptyHold(got.Next(later, time.UTC), later); !next.IsZero() {
			t.Fatalf("the view would show a next run %v for the capped task", next)
		}
		cancel()
		synctest.Wait()
	})
}

func TestEmptyAnswerThenSuccessClearsTheStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		task := emptyTestTask(time.Now().UTC())
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		// A transient empty answer: the run comes back empty, its bounded replay answers.
		e.transientTestHost.onSend = func(int, map[string]any) error {
			e.reply.Store("All good")
			e.endTurn()
			return nil
		}
		watchOneRun(t, c, e, task)
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("bounded replay sends = %d, want 1", len(times))
		}
		if got := c.testTask(); got.EmptyAnswerFails != 0 || !got.EmptyAnswerUntil.IsZero() || got.LastStatus != RunOK {
			t.Fatalf("after the replay succeeded: fails %d, until %v, status %q; want a cleared streak", got.EmptyAnswerFails, got.EmptyAnswerUntil, got.LastStatus)
		}
		cancel()
		synctest.Wait()
	})
}

func TestEmptyAnswerCapStopsAConsumedOneOffRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.Repeat, task.EveryMinutes, task.At, task.Enabled = RepeatOnce, 0, now, false // consumed when it was dispatched
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap-1, now, task.emptyInput()
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		watchOneRun(t, c, e, task)
		if times, _ := e.sendRecords(); len(times) != 0 {
			t.Fatalf("the capped one-off sent %d automatic retries, want none", len(times))
		}
		got := c.testTask()
		if got.EmptyAnswerFails != schedulebackoff.EmptyAnswerCap {
			t.Fatalf("one-off streak %d, want %d", got.EmptyAnswerFails, schedulebackoff.EmptyAnswerCap)
		}
		// Any later automatic retry of it (a recovered durable wait included) is refused too.
		if _, ok := c.RetryStillDue(context.Background(), task.ID, ScheduleRun{RefID: task.ID, At: now.Add(-time.Hour), Status: RunFailed}); ok {
			t.Fatal("a capped, consumed one-off's retry is still due")
		}
		cancel()
		synctest.Wait()
	})
}

func TestEmptyAnswerStreakSurvivesReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.At = now.Add(-time.Minute) // due
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now.Add(-time.Hour), task.emptyInput()
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		c.sched.Mu.Lock()
		if err := c.SaveLocked(&c.sched, []Task{task}); err != nil {
			c.sched.Mu.Unlock()
			t.Fatal(err)
		}
		c.sched.Mu.Unlock()

		// A restarted manager reads the schedule back from the store.
		again := New(e.transientTestHost)
		loaded := again.LoadSchedule(context.Background())
		loaded.Mu.Lock()
		if len(loaded.Tasks) != 1 {
			loaded.Mu.Unlock()
			t.Fatalf("reloaded %d tasks", len(loaded.Tasks))
		}
		got := loaded.Tasks[0]
		loaded.Mu.Unlock()
		if got.EmptyAnswerFails != task.EmptyAnswerFails || !got.EmptyAnswerUntil.Equal(task.EmptyAnswerUntil) || got.EmptyAnswerInput != task.EmptyAnswerInput {
			t.Fatalf("reloaded streak = (%d, %v, %q), want (%d, %v, %q)", got.EmptyAnswerFails, got.EmptyAnswerUntil, got.EmptyAnswerInput,
				task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput)
		}
		e.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now})
		again.RunDue(context.Background(), now)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 0 {
			t.Fatalf("the reloaded capped task was dispatched (%d sends)", len(times))
		}
		// Control: once the owner changes what it runs, the same tick dispatches it.
		releaseByPromptEdit(again)
		again.RunDue(context.Background(), now)
		synctest.Wait()
		if times, _ := e.sendRecords(); len(times) != 1 {
			t.Fatalf("the edited task was not dispatched (%d sends)", len(times))
		}
		cancel()
		synctest.Wait()
	})
}

func TestEmptyAnswerStreakClearsOnlyOnOwnerAction(t *testing.T) {
	now := time.Now().UTC()
	capped := emptyTestTask(now)
	capped.EmptyAnswerFails, capped.EmptyAnswerUntil, capped.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now, capped.emptyInput()

	// Bookkeeping a run or a tick changes (its time, its status, its own conversation) keeps the task held.
	ticked := capped
	ticked.Started(now.Add(time.Hour))
	ticked.ended(RunSkipped, "x", now.Add(time.Hour))
	ticked.RunSessionID, ticked.At, ticked.Title = "chat-2", now.Add(2*time.Hour), "Renamed"
	if held, _ := ticked.emptyHold(now.Add(time.Hour)); !held {
		t.Fatal("run bookkeeping or a rename released the capped task")
	}
	// A meaningful change of what it runs releases it.
	for name, edit := range map[string]func(*Task){
		"prompt":  func(t *Task) { t.Prompt = "Check status and say why" },
		"model":   func(t *Task) { t.Model, t.ModelRevision = "other", 2 },
		"machine": func(t *Task) { t.ExecutionMachineID = "mini" },
	} {
		changed := capped
		edit(&changed)
		if held, backoff := changed.emptyHold(now); held || backoff {
			t.Fatalf("a %s change did not release the capped task", name)
		}
	}
	// Switching it back on is the owner's explicit retry.
	off := capped
	off.Enabled = false
	on := off
	on.Enabled = true
	DisabledTransition(off, &on, now)
	if on.EmptyAnswerFails != 0 || !on.EmptyAnswerUntil.IsZero() {
		t.Fatalf("re-enable kept the streak: %d, %v", on.EmptyAnswerFails, on.EmptyAnswerUntil)
	}
}

func TestRunNowClearsTheEmptyAnswerStreak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		now := time.Now().UTC()
		task := emptyTestTask(now)
		task.EmptyAnswerFails, task.EmptyAnswerUntil, task.EmptyAnswerInput = schedulebackoff.EmptyAnswerCap, now, task.emptyInput()
		c, e := newEmptyAnswerHarness(t, runCtx, task)
		e.reply.Store("All good")
		if _, err := c.RunTaskNow(context.Background(), task.ID, now); err != nil {
			t.Fatal(err)
		}
		if got := c.testTask(); got.EmptyAnswerFails != 0 || !got.EmptyAnswerUntil.IsZero() || got.EmptyAnswerInput != "" {
			t.Fatalf("Run now kept the streak: (%d, %v, %q)", got.EmptyAnswerFails, got.EmptyAnswerUntil, got.EmptyAnswerInput)
		}
		cancel()
		synctest.Wait()
	})
}
