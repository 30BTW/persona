//go:build !assistant_shard || assistant_supervise

package assistant

import (
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func goalParkedTodo(t *testing.T, s *Service, id string) Todo {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute)
	if _, _, err := s.updateSupervision(t.Context(), id, func(v *Supervision) bool {
		v.State = todobook.ReviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: at, Until: at.Add(time.Hour), Verdict: todobook.ReviewParked, Parks: 1})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	return todoNow(s, id)
}

func TestCodexGoalTurnDoesNotWakeParkedTask(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	todo = goalParkedTodo(t, s, todo.ID)
	s.taskWorking(t.Context(), "box", todo.Agents[0].SessionID, turns.StartRow{GoalTurn: true})
	current := todoNow(s, todo.ID)
	if current.Supervision.Parking() == nil {
		t.Fatal("a Codex goal continuation cleared the supervisor's park")
	}
}

func TestCodexGoalTurnDoesNotClearStructuredWait(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	changeStage(t, s, todo.ID, func(st *stages.TodoStage) {
		st.Phase = assistantwire.TaskPhaseWaiting
		st.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Ref: "https://example.invalid/check"}}
		st.RuntimeAt = time.Now().UTC()
	})
	s.taskWorking(t.Context(), "box", todo.Agents[0].SessionID, turns.StartRow{GoalTurn: true})
	current := todoNow(s, todo.ID)
	if current.Phase != assistantwire.TaskPhaseWaiting || current.WaitState == nil {
		t.Fatalf("a Codex goal continuation cleared the structured wait: phase=%s wait=%+v", current.Phase, current.WaitState)
	}
}

func TestOrdinaryTurnStillWakesParkedTask(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	todo = goalParkedTodo(t, s, todo.ID)
	s.taskWorking(t.Context(), "box", todo.Agents[0].SessionID, turns.StartRow{})
	if current := todoNow(s, todo.ID); current.Supervision.Parking() != nil {
		t.Fatal("an ordinary Agent turn did not end the park")
	}
}
