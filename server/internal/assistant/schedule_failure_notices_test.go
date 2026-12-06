//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func failureNoticeTask() Task {
	return Task{ID: "p", Title: "Patrol", Repeat: repeatInterval, EveryMinutes: 30, Enabled: true, MachineID: "server"}
}

func failureNoticeRun(at time.Time, text string) ScheduleRun {
	return ScheduleRun{ID: "run_" + randomHex(6), RefID: "p", Title: "Patrol", Status: runFailed, Error: text, At: at, of: at}
}

func successNoticeRun(at time.Time) ScheduleRun {
	return ScheduleRun{ID: "run_" + randomHex(6), RefID: "p", Title: "Patrol", Status: runOK, At: at, of: at}
}

func newFailureNoticeService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	s := newStorelessService(t, f)
	setTasks(s, failureNoticeTask())
	return s, f
}

func TestFailureNoticesCoalesceTheSameNormalizedError(t *testing.T) {
	s, f := newFailureNoticeService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	first := "API Error: 503 request_id=abc123 at 2026-11-27T16:39:16Z after 1.2s"
	s.settleFailureNoticeFailure(ctx, failureNoticeTask(), failureNoticeRun(now, first), first, false)
	if p := f.pushed(); len(p) != 1 || p[0].Body != first {
		t.Fatalf("the first failure is told with its raw error: %+v", p)
	}
	for i, text := range []string{
		"API Error: 503 request_id=def456 at 2026-11-28T01:02:03.456+08:00 after 350ms",
		"api error: 503 request_id=ghi789 at 2026-11-29T04:05:06Z after 2m",
	} {
		run := failureNoticeRun(now.Add(time.Duration(i+2)*time.Minute), text)
		s.settleFailureNoticeFailure(ctx, failureNoticeTask(), run, text, false)
	}
	if p := f.pushed(); len(p) != 1 {
		t.Fatalf("the same normalized error was pushed again: %+v", p)
	}
	sc := s.loadSchedule(ctx)
	sc.mu.Lock()
	seq := sc.failureNotices.Sequences[failureNoticeKey(failureNoticeTask())]
	sc.mu.Unlock()
	if seq == nil || seq.Count != 3 || seq.Total != 3 || !seq.Alerted {
		t.Fatalf("the sequence counted every run without another push: %+v", seq)
	}
}

// The book is saved as jsonb, which refuses \u0000 anywhere in a document (22P05): a key joined with NUL kept every
// save failing on Postgres while an in-memory store took it (#18174).
func TestFailureNoticeBookIsJSONBSafe(t *testing.T) {
	s, _ := newFailureNoticeService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	todoTask := failureNoticeTask()
	todoTask.ID, todoTask.TodoID = "q", "todo_q"
	setTasks(s, failureNoticeTask(), todoTask)
	for _, task := range []Task{failureNoticeTask(), todoTask} {
		s.settleFailureNoticeFailure(ctx, task, failureNoticeRun(now, "API Error: 503"), "API Error: 503", false)
	}
	sc := s.loadSchedule(ctx)
	sc.mu.Lock()
	raw, err := json.Marshal(sc.failureNotices)
	keys := len(sc.failureNotices.Sequences)
	sc.mu.Unlock()
	if err != nil || keys != 2 || strings.Contains(string(raw), `\u0000`) {
		t.Fatalf("the saved book must be jsonb-safe with one sequence per task (%d): %s, %v", keys, raw, err)
	}
}

func TestFailureAndRecoveryNoticesUseTheTaskOriginSession(t *testing.T) {
	s, _ := newQuietService(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead-origin"} })
	ctx := context.Background()
	now := time.Now().UTC()
	task := failureNoticeTask()
	task.SessionID = "lead-origin"
	run := failureNoticeRun(now, "API Error: 503")
	run.SessionID = "task-own"
	s.settleFailureNoticeFailure(ctx, task, run, run.Error, false)
	if !hasRelayFrom(s, "lead-origin", cardScheduleFailed, "Patrol") {
		t.Fatalf("the failure did not return to the task origin: lead=%+v main=%+v",
			laterFor(s, "lead-origin"), laterFor(s, "conv1"))
	}
	if hasRelayFrom(s, "conv1", cardScheduleFailed, "Patrol") {
		t.Fatalf("the failure was routed by the run's own conversation: %+v", laterFor(s, "conv1"))
	}

	success := successNoticeRun(now.Add(time.Minute))
	success.SessionID = "task-own"
	s.settleFailureNoticeSuccess(ctx, task, success)
	if !hasRelayFrom(s, "lead-origin", cardScheduleRecovered, "Patrol") {
		t.Fatalf("the recovery did not return to the task origin: lead=%+v main=%+v",
			laterFor(s, "lead-origin"), laterFor(s, "conv1"))
	}
	if hasRelayFrom(s, "conv1", cardScheduleRecovered, "Patrol") {
		t.Fatalf("the recovery was routed by the run's own conversation: %+v", laterFor(s, "conv1"))
	}
}

func TestFailureAndRecoveryNoticesUseTheTaskOriginMachine(t *testing.T) {
	s, _ := newQuietService(t)
	putTodo(s, Todo{
		ID: "todo-origin", Title: "Patrol", Origin: "origin-session",
		Agents:      []TodoAgent{{MachineID: "source-box", SessionID: "origin-session"}},
		Supervision: &Supervision{Supervisor: "supervisor"},
	})
	ctx := context.Background()
	now := time.Now().UTC()
	task := failureNoticeTask()
	task.MachineID, task.SessionID = "source-box", "origin-session"
	run := failureNoticeRun(now, "API Error: 503")
	run.MachineID, run.SessionID = "run-box", "run-session"
	s.settleFailureNoticeFailure(ctx, task, run, run.Error, false)
	if !hasRelayFrom(s, "supervisor", cardScheduleFailed, "Patrol") {
		t.Fatalf("the failure used the run machine instead of the origin machine: supervisor=%+v main=%+v",
			laterFor(s, "supervisor"), laterFor(s, "conv1"))
	}
	if hasRelayFrom(s, "conv1", cardScheduleFailed, "Patrol") {
		t.Fatalf("the failure fell back to main: %+v", laterFor(s, "conv1"))
	}

	success := successNoticeRun(now.Add(time.Minute))
	success.MachineID, success.SessionID = "run-box", "run-session"
	s.settleFailureNoticeSuccess(ctx, task, success)
	if !hasRelayFrom(s, "supervisor", cardScheduleRecovered, "Patrol") {
		t.Fatalf("the recovery used the run machine instead of the origin machine: supervisor=%+v main=%+v",
			laterFor(s, "supervisor"), laterFor(s, "conv1"))
	}
	if hasRelayFrom(s, "conv1", cardScheduleRecovered, "Patrol") {
		t.Fatalf("the recovery fell back to main: %+v", laterFor(s, "conv1"))
	}
}

func TestScheduleFailurePushRedactsTaskName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts bool
		src   string
	}{
		{name: "owner failure", src: cardScheduleFailed},
		{name: "default push", facts: true, src: cardBriefFallback},
		{name: "recovery", src: cardScheduleRecovered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.setLocale(string(i18n.En))
			s := newStorelessService(t, f)
			setSettings(t, s, func(v *Settings) { v.Main = "" })
			task := Task{ID: "p", Title: "private diagnosis", Prompt: "go", Repeat: repeatInterval,
				EveryMinutes: 30, Enabled: true, Facts: tc.facts, Space: "unknown-sensitive"}
			run := ScheduleRun{ID: "run", RefID: "p", Title: task.Title, Status: runFailed,
				SessionID: "run-session", MachineID: "server"}
			if tc.src == cardScheduleRecovered {
				s.deliverScheduleFailure(t.Context(), task, run, nil, "raw title", "body", tc.src)
			} else {
				s.notifyScheduleFailed(t.Context(), task, run, nil, "body")
			}
			p := f.pushed()
			if len(p) != 1 {
				t.Fatalf("push count = %d: %+v", len(p), p)
			}
			if strings.Contains(p[0].Title, task.Title) {
				t.Fatalf("the push title leaked the task name: %q", p[0].Title)
			}
			safeName := i18n.T(i18n.En, "assistant-health.sensitive_notice_title")
			want := i18n.T(i18n.En, "assistant-schedule.run_failed", i18n.Args{"name": safeName})
			if tc.src == cardScheduleRecovered {
				want = i18n.T(i18n.En, "assistant-schedule.run_recovered", i18n.Args{"name": safeName})
			}
			if p[0].Title != want {
				t.Fatalf("push title = %q, want %q", p[0].Title, want)
			}
		})
	}
}

func TestRunTaskFailureNoticeKeepsOriginAcrossDispatchMutations(t *testing.T) {
	for _, tc := range []struct {
		name  string
		task  Task
		extra []Task
		cfg   func(*Settings)
	}{
		{
			name: "fresh run",
			task: Task{ID: "p", Title: "Patrol", Prompt: "go", Repeat: repeatInterval, EveryMinutes: 30,
				Enabled: true, MachineID: "source-box", SessionID: "origin-session", FreshEachRun: true, Space: "missing-space"},
		},
		{
			name: "quiet conversation",
			task: Task{ID: "p", Title: "Patrol", Prompt: "go", Repeat: repeatInterval, EveryMinutes: 30,
				Enabled: true, MachineID: "source-box", SessionID: "origin-session", Space: "missing-space"},
			extra: []Task{{ID: "quiet", Title: "Quiet", Prompt: "go", Repeat: repeatInterval, EveryMinutes: 30,
				Enabled: true, Push: pushAsked, RunSessionID: "origin-session"}},
		},
		{
			name: "pre-dispatch with an unmutated source",
			task: Task{ID: "p", Title: "Patrol", Prompt: "go", Repeat: repeatInterval, EveryMinutes: 30,
				Enabled: true, MachineID: "source-box", SessionID: "origin-session", Space: "missing-space"},
		},
		{
			name: "former main handover",
			task: Task{ID: "p", Title: "Patrol", Prompt: "go", Repeat: repeatInterval, EveryMinutes: 30,
				Enabled: true, MachineID: "source-box", SessionID: "origin-session", Space: "missing-space"},
			cfg: func(v *Settings) {
				v.Former = []FormerMain{{SessionID: "origin-session"}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newQuietService(t)
			setSettings(t, s, func(v *Settings) {
				v.Main = "wrong-main"
				if tc.cfg != nil {
					tc.cfg(v)
				}
			})
			putTodo(s, Todo{
				ID: "todo-origin", Title: "Patrol", Origin: "origin-session",
				Agents:      []TodoAgent{{MachineID: "source-box", SessionID: "origin-session"}},
				Supervision: &Supervision{Supervisor: "supervisor"},
			})
			tasks := append([]Task{tc.task}, tc.extra...)
			setTasks(s, tasks...)
			task, _ := taskByID(s, "p")
			now := time.Now()
			if _, err := s.runTask(task, now, now, false, false); err == nil {
				t.Fatal("the configured failure reported success")
			}
			if !hasRelayFrom(s, "supervisor", cardScheduleFailed, "Patrol") {
				t.Fatalf("the failure lost the origin after %s: supervisor=%+v wrong-main=%+v",
					tc.name, laterFor(s, "supervisor"), laterFor(s, "wrong-main"))
			}
			if hasRelayFrom(s, "wrong-main", cardScheduleFailed, "Patrol") {
				t.Fatalf("the failure fell back to main after %s: %+v", tc.name, laterFor(s, "wrong-main"))
			}
		})
	}
}

func TestFailureNoticePendingKeepsOriginAcrossCoalescingAndRestart(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	st := &memStore{}
	s := newServiceOn(t, f, st)
	setSettings(t, s, func(v *Settings) { v.Main = "" })
	now := time.Now().UTC()
	s.failureNoticeNow = func() time.Time { return now }
	task := failureNoticeTask()
	task.MachineID, task.SessionID = "source-box", "origin-session"
	run := failureNoticeRun(now, "API Error: 503")
	run.MachineID, run.SessionID = "run-box", "run-session"
	f.failNotify = 1
	s.settleFailureNoticeFailure(t.Context(), task, run, run.Error, false)
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("the first delivery unexpectedly succeeded: %+v", p)
	}

	second := failureNoticeRun(now.Add(time.Minute), "API Error: 503 request_id=second")
	second.MachineID, second.SessionID = "run-box", "run-session"
	s.settleFailureNoticeFailure(t.Context(), task, second, second.Error, false)
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("the coalesced retry delivered before its backoff: %+v", p)
	}

	restarted := newServiceOn(t, f, st)
	putTodo(restarted, Todo{
		ID: "todo-origin", Title: "Patrol", Origin: "origin-session",
		Agents:      []TodoAgent{{MachineID: "source-box", SessionID: "origin-session"}},
		Supervision: &Supervision{Supervisor: "supervisor"},
	})
	setSettings(t, restarted, func(v *Settings) { v.Main = "wrong-main" })
	restarted.sweepFailureNotices(t.Context(), now.Add(failureNoticeMaxDelay))
	if !hasRelayFrom(restarted, "supervisor", cardScheduleFailed, "Patrol") {
		t.Fatalf("the restarted pending notice lost the origin machine: supervisor=%+v wrong-main=%+v",
			laterFor(restarted, "supervisor"), laterFor(restarted, "wrong-main"))
	}
	if hasRelayFrom(restarted, "wrong-main", cardScheduleFailed, "Patrol") {
		t.Fatalf("the restarted pending notice fell back to main: %+v", laterFor(restarted, "wrong-main"))
	}
}

func TestFailureNoticeHeldOutcomeSurvivesRestart(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	st := &memStore{}
	s := newServiceOn(t, f, st)
	ctx := context.Background()
	now := time.Now().UTC()
	task := failureNoticeTask()
	task.MachineID, task.SessionID = "source-box", "origin-session"

	earlier := failureNoticeRun(now.Add(-time.Minute), "API Error: 503 earlier")
	earlier.MachineID, earlier.SessionID = "run-box", "run-session"
	s.registerFailureNoticeRun(task, earlier)

	ready := failureNoticeRun(now, "API Error: 529 ready")
	ready.MachineID, ready.SessionID = "run-box", "run-session"
	s.settleFailureNoticeFailure(ctx, task, ready, ready.Error, false)

	restarted := newServiceOn(t, f, st)
	sc := restarted.loadSchedule(ctx)
	var got failureNoticeOutcome
	found := false
	sc.mu.Lock()
	for _, o := range sc.failureNotices.Outcomes[failureNoticeKey(task)] {
		if o.Run.ID == ready.ID {
			got, found = o, true
			break
		}
	}
	sc.mu.Unlock()
	if !found || !got.Ready || got.Status != runFailed || got.Error != ready.Error ||
		got.OriginMachineID != "source-box" || got.OriginSessionID != "origin-session" {
		t.Fatalf("a held ready outcome was not persisted across restart: found=%v outcome=%+v", found, got)
	}
}

func TestFailureNoticePendingBackoffHeldOutcomeSurvivesRestart(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	st := &memStore{}
	s := newServiceOn(t, f, st)
	ctx := context.Background()
	now := time.Now().UTC()
	s.failureNoticeNow = func() time.Time { return now }
	task := failureNoticeTask()
	task.MachineID, task.SessionID = "source-box", "origin-session"

	first := failureNoticeRun(now, "API Error: 503 first")
	first.MachineID, first.SessionID = "run-box", "run-session"
	f.failNotify = 1
	s.settleFailureNoticeFailure(ctx, task, first, first.Error, false)
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("the first delivery unexpectedly succeeded: %+v", p)
	}

	ready := failureNoticeRun(now.Add(time.Minute), "API Error: 529 changed")
	ready.MachineID, ready.SessionID = "run-box", "run-session"
	s.settleFailureNoticeFailure(ctx, task, ready, ready.Error, false)

	restarted := newServiceOn(t, f, st)
	sc := restarted.loadSchedule(ctx)
	var got failureNoticeOutcome
	found := false
	sc.mu.Lock()
	for _, o := range sc.failureNotices.Outcomes[failureNoticeKey(task)] {
		if o.Run.ID == ready.ID {
			got, found = o, true
			break
		}
	}
	sc.mu.Unlock()
	if !found || !got.Ready || got.Status != runFailed || got.Error != ready.Error ||
		got.OriginMachineID != "source-box" || got.OriginSessionID != "origin-session" {
		t.Fatalf("a changed outcome held behind notice backoff was not persisted: found=%v outcome=%+v", found, got)
	}
}

func TestFailureNoticesReportAChangedErrorWithCounts(t *testing.T) {
	s, f := newFailureNoticeService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i, text := range []string{"API Error: 503 model m-20250929", "API Error: 503 model m-20250929"} {
		s.settleFailureNoticeFailure(ctx, failureNoticeTask(), failureNoticeRun(now.Add(time.Duration(i)*time.Minute), text), text, false)
	}
	if p := f.pushed(); len(p) != 1 {
		t.Fatalf("two same-error failures pushed %d times: %+v", len(p), p)
	}
	changed := "API Error: 529 overflow after 12s"
	s.settleFailureNoticeFailure(ctx, failureNoticeTask(), failureNoticeRun(now.Add(3*time.Minute), changed), changed, false)
	p := f.pushed()
	if len(p) != 2 {
		t.Fatalf("a changed error did not alert: %+v", p)
	}
	wantPrefix := i18n.T(i18n.En, "assistant-schedule.run_failed_changed", i18n.Args{"previous": 2, "total": 3})
	if !strings.HasPrefix(p[1].Body, wantPrefix) || !strings.Contains(p[1].Body, changed) {
		t.Fatalf("changed notice counts/total or raw error: %q, want prefix %q", p[1].Body, wantPrefix)
	}
}

func TestFailureNoticesSendOneRecoveryAfterAnAlertedSequence(t *testing.T) {
	s, f := newFailureNoticeService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i, text := range []string{
		"API Error: 503 request_id=a at 2026-11-27T16:39:16Z",
		"API Error: 503 request_id=b at 2026-11-27T16:40:16Z",
		"API Error: 529 overloaded",
	} {
		s.settleFailureNoticeFailure(ctx, failureNoticeTask(), failureNoticeRun(now.Add(time.Duration(i)*time.Minute), text), text, false)
	}
	if p := f.pushed(); len(p) != 2 {
		t.Fatalf("two fingerprints should be two failure alerts: %+v", p)
	}
	s.settleFailureNoticeSuccess(ctx, failureNoticeTask(), successNoticeRun(now.Add(4*time.Minute)))
	p := f.pushed()
	if len(p) != 3 || p[2].Title != i18n.T(i18n.En, "assistant-schedule.run_recovered", i18n.Args{"name": "Patrol"}) ||
		p[2].Body != i18n.T(i18n.En, "assistant-schedule.run_recovered_body", i18n.Args{"count": 3}) {
		t.Fatalf("recovery notice: %+v", p)
	}
	s.settleFailureNoticeSuccess(ctx, failureNoticeTask(), successNoticeRun(now.Add(5*time.Minute)))
	if p := f.pushed(); len(p) != 3 {
		t.Fatalf("a second success repeated the recovery: %+v", p)
	}
	// A new failure after recovery starts a new sequence.
	again := "API Error: 500 again"
	s.settleFailureNoticeFailure(ctx, failureNoticeTask(), failureNoticeRun(now.Add(6*time.Minute), again), again, false)
	if p := f.pushed(); len(p) != 4 {
		t.Fatalf("a failure after recovery was not told: %+v", p)
	}
}

func TestFailureNoticesDoNotRecoverAnUnalertedFailure(t *testing.T) {
	s, f := newFailureNoticeService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.failNotify = 100
	text := "API Error: 503 upstream is away"
	s.settleFailureNoticeFailure(ctx, failureNoticeTask(), failureNoticeRun(now, text), text, false)
	for i := 0; i < failureNoticeMaxAttempts; i++ {
		now = now.Add(failureNoticeMaxDelay)
		s.sweepFailureNotices(ctx, now)
	}
	s.settleFailureNoticeSuccess(ctx, failureNoticeTask(), successNoticeRun(now.Add(time.Minute)))
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("an unalerted failure produced a recovery: %+v", p)
	}
}

func TestFailureNoticeDeliveryRetriesWithBackoff(t *testing.T) {
	s, f := newFailureNoticeService(t)
	now := time.Now().UTC()
	s.failureNoticeNow = func() time.Time { return now }
	ctx := context.Background()
	f.failNotify = 2
	text := "API Error: 503"
	s.settleFailureNoticeFailure(ctx, failureNoticeTask(), failureNoticeRun(now, text), text, false)
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("the first failed delivery pushed: %+v", p)
	}
	sc := s.loadSchedule(ctx)
	sc.mu.Lock()
	pending := sc.failureNotices.Sequences[failureNoticeKey(failureNoticeTask())].Pending[0]
	sc.mu.Unlock()
	if pending.Attempts != 1 || pending.NextAt.Sub(now) != failureNoticeSweepInterval {
		t.Fatalf("first failure backoff: %+v", pending)
	}
	s.sweepFailureNotices(ctx, now.Add(failureNoticeSweepInterval-time.Second))
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("a retry went before its backoff: %+v", p)
	}
	now = now.Add(failureNoticeSweepInterval)
	s.sweepFailureNotices(ctx, now)
	sc = s.loadSchedule(ctx)
	sc.mu.Lock()
	pending = sc.failureNotices.Sequences[failureNoticeKey(failureNoticeTask())].Pending[0]
	sc.mu.Unlock()
	if pending.Attempts != 2 || pending.NextAt.Sub(now) != 2*failureNoticeSweepInterval {
		t.Fatalf("second failure backoff: %+v", pending)
	}
	now = pending.NextAt
	s.sweepFailureNotices(ctx, now)
	if p := f.pushed(); len(p) != 1 || p[0].Body != text {
		t.Fatalf("the third attempt delivered: %+v", p)
	}
}

func TestFailureNoticeOutOfOrderWatchersSettleInStartOrder(t *testing.T) {
	s, f := newFailureNoticeService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	task := failureNoticeTask()
	first := failureNoticeRun(now, "API Error: 503 first")
	second := failureNoticeRun(now.Add(time.Minute), "API Error: 529 second")
	s.registerFailureNoticeRun(task, first)
	s.registerFailureNoticeRun(task, second)
	// The later run ends first; it must not alert ahead of the earlier one.
	s.settleFailureNoticeFailure(ctx, task, second, second.Error, false)
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("a later run alerted before an earlier run settled: %+v", p)
	}
	// The earlier run ends: its alert goes first, and the later changed error waits for the next sweep.
	s.settleFailureNoticeFailure(ctx, task, first, first.Error, false)
	p := f.pushed()
	if len(p) != 1 || p[0].Body != first.Error {
		t.Fatalf("first settled run did not alert first: %+v", p)
	}
	s.sweepFailureNotices(ctx, now.Add(2*time.Minute))
	p = f.pushed()
	if len(p) != 2 || !strings.Contains(p[1].Body, second.Error) ||
		!strings.HasPrefix(p[1].Body, i18n.T(i18n.En, "assistant-schedule.run_failed_changed", i18n.Args{"previous": 1, "total": 2})) {
		t.Fatalf("the changed later error: %+v", p)
	}
}

func TestFailureNoticeNeedsYouAndBusySkipsDoNotRecover(t *testing.T) {
	s, f := newFailureNoticeService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	text := "API Error: 503"
	s.settleFailureNoticeFailure(ctx, failureNoticeTask(), failureNoticeRun(now, text), text, false)
	if p := f.pushed(); len(p) != 1 {
		t.Fatalf("failure alert: %+v", p)
	}
	s.settleFailureNoticeNeutral(failureNoticeTask(), ScheduleRun{ID: "run_needs", RefID: "p", Status: runOK, At: now.Add(time.Minute), of: now.Add(time.Minute)})
	s.recordRun(ScheduleRun{Kind: "routine", RefID: "p", Title: "Patrol", Status: runSkipped, Error: "busy", At: now.Add(2 * time.Minute)})
	if p := f.pushed(); len(p) != 1 {
		t.Fatalf("NeedsYou or a busy skip fabricated a recovery: %+v", p)
	}
	s.settleFailureNoticeSuccess(ctx, failureNoticeTask(), successNoticeRun(now.Add(3*time.Minute)))
	if p := f.pushed(); len(p) != 2 || !strings.Contains(p[1].Title, "running again") {
		t.Fatalf("the real success did not recover: %+v", p)
	}
}

func TestFailureNoticeConfirmsPreDispatchFailureOnce(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	s := newStorelessService(t, f)
	s.runRetry = 10 * time.Millisecond
	f.failAssistant = errors.New("machine is offline")
	setTasks(s, Task{ID: "p", Title: "Patrol", Prompt: "go", Repeat: repeatInterval, EveryMinutes: 30,
		At: time.Now().Add(-time.Minute), Enabled: true, MachineID: "server"})
	for i := 0; i < 2; i++ {
		if _, err := runNow(t, s, "p"); err == nil {
			t.Fatal("the pre-dispatch failure reported success")
		}
	}
	want := i18n.T(i18n.En, "assistant-schedule.run_failed", i18n.Args{"name": "Patrol"})
	n := 0
	for _, p := range f.pushed() {
		if p.Title == want {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("confirmed pre-dispatch failures were told %d times, want 1: %+v", n, f.pushed())
	}
}

func TestPreDispatchFailureCoveredByTheStreakDoesNotDuplicate(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	s := newStorelessService(t, f)
	s.runRetry = time.Millisecond
	f.failAssistant = errors.New("machine is offline")
	task := Task{ID: "p", Title: "Patrol", Prompt: "go", Repeat: repeatInterval, EveryMinutes: 30,
		At: time.Now().Add(-time.Minute), Enabled: true, MachineID: "server"}
	setTasks(s, task)
	for i := 0; i < streakLimit-1; i++ {
		s.recordRun(ScheduleRun{Kind: "routine", RefID: "p", Title: "Patrol", Status: runFailed, Error: "machine is offline",
			At: time.Now().Add(-time.Duration(i+1) * time.Minute)})
	}
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("the first two failures are the history's business: %+v", p)
	}
	if _, err := runNow(t, s, "p"); err == nil {
		t.Fatal("the pre-dispatch failure reported success")
	}
	p := f.pushed()
	streakTitle := i18n.T(i18n.En, "assistant-schedule.streak", i18n.Args{"name": "Patrol", "count": streakLimit})
	if len(p) != 1 || p[0].Title != streakTitle {
		t.Fatalf("the third failure got both a streak and a generic failure notice: %+v", p)
	}
}

func TestFailureNoticesSurviveARestart(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	st := scheduleStore(t)
	s := newServiceOn(t, f, st)
	setTasks(s, failureNoticeTask())
	now := time.Now().UTC()
	text := "API Error: 503 request_id=a"
	s.settleFailureNoticeFailure(context.Background(), failureNoticeTask(), failureNoticeRun(now, text), text, false)
	if p := f.pushed(); len(p) != 1 {
		t.Fatalf("first failure: %+v", p)
	}
	restarted := newServiceOn(t, f, st)
	same := "API Error: 503 request_id=b"
	restarted.settleFailureNoticeFailure(context.Background(), failureNoticeTask(),
		failureNoticeRun(now.Add(time.Minute), same), same, false)
	if p := f.pushed(); len(p) != 1 {
		t.Fatalf("the same fingerprint alerted again after a restart: %+v", p)
	}
	restarted.settleFailureNoticeSuccess(context.Background(), failureNoticeTask(), successNoticeRun(now.Add(2*time.Minute)))
	if p := f.pushed(); len(p) != 2 || !strings.Contains(p[1].Title, "running again") {
		t.Fatalf("recovery after restart: %+v", p)
	}
}

func TestFailureFingerprintKeepsModelSuffixesAndStatusCodes(t *testing.T) {
	same := [][2]string{
		{"API Error: 503 request_id=abc123 at 2026-11-27T16:39:16Z after 1.2s", "api error: 503 request_id=def456 at 2026-11-28T01:02:03Z after 350ms"},
		{"failed call 1234567890123", "failed call 9876543210987"},
		{"hash deadbeefdeadbeefdeadbeef", "hash cafebabecafebabecafebabe"},
		{"conversation_id=abc123", "conversation_id=xyz789"},
	}
	for _, pair := range same {
		if failureFingerprint(pair[0]) != failureFingerprint(pair[1]) {
			t.Fatalf("volatile text changed the fingerprint: %q vs %q", pair[0], pair[1])
		}
	}
	different := [][2]string{
		{"API Error: 503 model m-20250929", "API Error: 503 model m-20250930"},
		{"API Error: 429", "API Error: 503"},
		{"model gpt-5.2", "model gpt-5.3"},
	}
	for _, pair := range different {
		if failureFingerprint(pair[0]) == failureFingerprint(pair[1]) {
			t.Fatalf("meaningful text was folded: %q vs %q", pair[0], pair[1])
		}
	}
}

func TestFailureNoticeStoreReadFailureDoesNotHideTheSchedule(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setLocale(string(i18n.En))
	st := &failureNoticeReadFailStore{memStore: &memStore{}}
	s := newServiceOn(t, f, st)
	sc := s.loadSchedule(context.Background())
	sc.mu.Lock()
	loaded := sc.loaded
	seqs, outcomes := sc.failureNotices.Sequences, sc.failureNotices.Outcomes
	sc.mu.Unlock()
	if !loaded {
		t.Fatal("the schedule was not loaded")
	}
	if _, hasTask := taskByID(s, "morning"); !hasTask {
		t.Fatal("an unreadable failure-notice book hid the schedule")
	}
	if seqs == nil || outcomes == nil {
		t.Fatalf("the empty book was not initialized: %+v", sc.failureNotices)
	}
}

type failureNoticeReadFailStore struct {
	*memStore
}

func (s *failureNoticeReadFailStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == failureNoticesKey {
		return false, errors.New("failure notices are unreadable")
	}
	return s.memStore.Setting(ctx, key, out)
}

func TestTierUnreadableCatalogStaysUnknown(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	f.launcherList = []proto.Launcher{{Name: "fast"}, {Name: "claude"}}
	putTierProfiles(t, s, "economy", map[string]models.ModelTier{
		"dev": {Launcher: "fast", Model: "m0", Candidates: []models.TierCandidate{{Launcher: "fast", Model: "m0"}, {Launcher: "claude", Model: "m1"}}},
	}, nil)
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return nil, errors.New("model list unavailable")
	})
	pick, err := s.models().PickTierCandidate(context.Background(), "dev", models.TierFacts{Machine: "server"})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Candidate != 0 || pick.Checks[0].ModelRejected {
		t.Fatalf("an unreadable catalog became proof of removal: %+v", pick)
	}
}
