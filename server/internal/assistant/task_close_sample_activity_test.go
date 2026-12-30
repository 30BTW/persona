//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPassingJudgeCheckCannotCloseAnActiveTask(t *testing.T) {
	ctx := context.Background()
	st := &reviewActivityStore{DB: todoTestDB(t)}
	s, f, todo := newSupervisedServiceOn(t, overrideDB(st.DB, st))
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	sampleAt(t, s, 0)
	agent := todo.Agents[0]
	items := turnPage("sampled-review", "The result is checked.", true)
	row := turnRow(proto.StatusDone, 3, "The result is checked.")
	row.MachineID, row.SessionID = agent.MachineID, agent.SessionID
	f.setSessions(agent.MachineID, row)
	listRows(s, agent.MachineID, []proto.Session{row})
	end, _ := turnEndOf(items)
	work := time.Now().UTC()
	s.tasks.turns.Take(ctx, todo.ID, todo.ReopenedAt, row, items, end, true, work, turns.Done, "", "", nil)
	var checks []turns.AutoCheckItem
	for _, criterion := range todo.Supervision.DoneWhen {
		checks = append(checks, turns.AutoCheckItem{
			ReviewCheck: ReviewCheck{Criterion: criterion, Met: true, Evidence: "Checked"},
			Checkable:   true,
		})
	}
	check := turns.TaskDoneCheck{Verdict: verdictDone, Reason: "Checked",
		AutoCheck: &turns.TaskAutoCheck{Delivery: "live", Checks: checks}}
	s.applyTaskDone(ctx, todo, work, true, check, nil)
	after := todoNow(s, todo.ID)
	if after.DoneAt != nil || after.Supervision.State != todobook.ReviewPending || len(after.Supervision.Reviews) != 0 {
		t.Fatalf("passing checks must leave the task open for its supervisor: %+v", after)
	}
	s.rememberSessionActivity(ctx, agent.MachineID, agent.SessionID)
	if _, err := reviewErr(s, todo.ID, map[string]any{
		"verdict": "accepted", "checks": completeReviewChecks(todo),
	}); err == nil {
		t.Fatal("the supervisor accepted after a recent owner message")
	}
	if current := todoNow(s, todo.ID); current.DoneAt != nil || len(current.Supervision.Reviews) != 0 {
		t.Fatalf("refused review changed the task: %+v", current)
	}
}
