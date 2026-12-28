package schedule

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScheduledQuestionDispatch(t *testing.T) {
	ctx := t.Context()
	c, host, _ := newTransientHarness(t, "job", ctx)
	task := Task{ID: "job", Title: "Patrol", Enabled: true, Repeat: RepeatInterval, RunMachineID: "mac", RunSessionID: "chat-1"}
	r, items := priorRunFixture(time.Now().UTC())
	c.sched.Tasks = []Task{task}
	c.noteRunRound(r.MachineID, r.SessionID, task.ID, "", r.ID, r.At, task)
	if !c.QuestionRound(ctx, r.MachineID, r.SessionID) {
		t.Fatal("live context would rotate a second batch")
	}
	host.setItems(items[:1]...)
	if c.QuestionCheckRun(ctx, r.MachineID, r.SessionID) != r.ID {
		t.Fatal("unbound input")
	}
	host.setItems(items[3:]...)
	if c.QuestionCheckRun(ctx, r.MachineID, r.SessionID) != "" {
		t.Fatal("ordinary input claimed the scheduled check")
	}
	c.sourceChecks.selectBatch = func(context.Context, string, string) prompts.Snapshot {
		return prompts.Snapshot{Asked: []prompts.SnapshotAsked{
			{TodoID: "todo_ask_mine", Mine: true, NeedsRecheck: true},
			{TodoID: "todo_ask_older", NeedsRecheck: true},
			{TodoID: "todo_ask_skip"},
		}}
	}
	params := TaskResumeParamsFor(task, "Check status", TaskExecution{}, false)
	r.QuestionChecks = c.attachQuestionChecks(ctx, task, params)
	sent := params["text"].(string)
	if !strings.HasPrefix(sent, "Check status") || strings.Count(sent, "todo_ask_mine") != 1 || strings.Count(sent, "todo_ask_older") != 1 || strings.Contains(sent, "todo_ask_skip") {
		t.Fatalf("wrong input: %s", sent)
	}
	var watch, restored ScheduledRunDispatch
	watch.SetWatching(r, "mac", r.ID, false, "", 0)
	buf, err := json.Marshal(watch)
	if err != nil || json.Unmarshal(buf, &restored) != nil || restored.QuestionChecks != (checkBatch{"todo_ask_mine", "todo_ask_older"}) {
		t.Fatal("watch lost dispatched checks")
	}
	public, err := json.Marshal(historyResponse([]ScheduleRun{r}))
	if err != nil || strings.Contains(string(public), "todo_ask") {
		t.Fatal("internal checks leaked into run history")
	}
	for _, change := range []func(*Task){
		func(t *Task) { t.Visitor = true }, func(t *Task) { t.Repeat = RepeatOnce },
		func(t *Task) { t.PageID = "page" }, func(t *Task) { t.Space = "space" },
		func(t *Task) { t.SessionID = "external" }, func(t *Task) { t.FreshEachRun = true },
	} {
		other := task
		change(&other)
		if c.attachQuestionChecks(ctx, other, params) != (checkBatch{}) {
			t.Fatal("unrelated task was assigned checks")
		}
	}
}

func TestScheduledQuestionReceipts(t *testing.T) {
	for _, path := range []string{"watch", "reconnect", "prior"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, h, r := recoveredStateFixture(t, true, true)
				task := c.sched.Tasks[0]
				if path == "prior" {
					var items []proto.Item
					r, items = priorRunFixture(time.Now().UTC().Add(-3 * time.Hour))
					h.setItems(items...)
				}
				r.QuestionChecks = checkBatch{"todo_ask_pending"}
				c.sourceChecks.confirmed = func(context.Context, ScheduleRun) bool { return false }
				c.sched.Runs = []ScheduleRun{r}
				if path == "watch" {
					c.SetTurnPoll(time.Millisecond)
					r.Phase = assistantwire.ScheduleAccepted
					c.sched.Runs[0] = r
					c.WatchScheduledRun(r, task, assistantwire.Device{ID: r.MachineID, Name: "mac", Online: true}, ScheduledRunWatch{rebuilt: true})
				} else {
					c.ReconcileRun(t.Context(), r.MachineID, r.SessionID)
				}
				synctest.Wait()
				got := c.sched.Runs[0]
				if got.Phase != assistantwire.ScheduleFailed || got.Status != RunFailed || got.Error == "" || c.sched.Tasks[0].StateNote != nil {
					t.Fatalf("missing receipt accepted: %s / %s (%s)", got.Phase, got.Status, got.Error)
				}
				if sends, _ := h.sendRecords(); len(sends) != 0 {
					t.Fatalf("replayed a completed turn %d times", len(sends))
				}
			})
		})
	}
}
