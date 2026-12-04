//go:build !assistant_shard || assistant_task

package assistant

import (
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"
	"time"
)

func TestFollowupDispatchSeparation(t *testing.T) {
	for _, state := range []string{"idle", "archived", "full", "compactable", "independent", "invented evidence", "recently done", "stopped"} {
		t.Run(state, func(t *testing.T) {
			s, f, _ := briefService(t, "Continue the original work")
			todo, err := s.createTodo(t.Context(), "Fix the landscape crash on login", "", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			const sid = "original01"
			if err := s.linkTodoAgent(t.Context(), todo.ID, "box", sid, "login", "/code/app", "claude"); err != nil {
				t.Fatal(err)
			}
			c := proto.Session{SessionID: sid, MachineID: "box", Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude"}
			switch state {
			case "archived":
				c.Archived = true
			case "full":
				c.Agent = "pi"
				c.ContextTokens = 199000
				c.ContextWindow = 200000
			case "compactable":
				c.ContextTokens = 199000
				c.ContextWindow = 200000
			}
			if state == "recently done" {
				now := time.Now()
				s.todos.mu.Lock()
				s.todos.todos[todo.ID].DoneAt = &now
				s.todos.todos[todo.ID].Agents[0].ReleasedAt = &now
				s.todos.mu.Unlock()
			}
			if state == "stopped" {
				c = stoppedBoxAgent(sid)
			}
			f.setSessions("box", c)
			f.mu.Lock()
			f.dispatchMatch = similarityReply
			if state == "independent" {
				f.dispatchSeparation = `{"separate":true,"evidence":"Independent validation on a clean checkout"}`
			}
			if state == "invented evidence" {
				f.dispatchSeparation = `{"separate":true,"evidence":"not present in reason"}`
			}
			f.mu.Unlock()
			reason := "Already deployed and awaiting user_check; these are new requirements"
			if state == "independent" {
				reason = "Independent validation on a clean checkout"
			}
			got, refused := tool(t, s, "task_plan", briefTask(map[string]any{
				"title": "Reproduce the landscape login crash", "prompt": "Reproduce the landscape login crash", "owner_step": "outward",
				"distinct_from": []TaskDistinctFrom{{TodoID: todo.ID, Reason: reason}},
			}))
			wantRefusal := state == "idle" || state == "compactable" || state == "invented evidence" || state == "recently done" || state == "stopped"
			if refused != wantRefusal {
				t.Fatalf("refused=%t want=%t: %s", refused, wantRefusal, got)
			}
			if refused {
				for _, word := range []string{todo.ID, sid, "task_scope", "agent_send", "resume=true"} {
					if !strings.Contains(got, word) {
						t.Fatalf("missing %s: %s", word, got)
					}
				}
				if todoCount(s) != 1 || len(f.started()) != 0 {
					t.Fatal("refusal dispatched work")
				}
			}
		})
	}
}

func TestUserCheckScopeExpansionRestartsOriginalTask(t *testing.T) {
	s, _, todo := acceptedForUserCheck(t)
	old := askOf(s, todo.ID)
	if old == nil {
		t.Fatal("no personal verification")
	}
	criteria := append([]string{}, todo.Supervision.DoneWhen...)
	criteria = append(criteria, "The chart also includes the new comparison")
	got, refused := tool(t, s, "task_scope", map[string]any{"todo_id": todo.ID, "change": "Include the new comparison", "why": "The owner added a requirement", "done_when": criteria})
	if refused {
		t.Fatal(got)
	}
	cur := todoNow(s, todo.ID)
	if cur.DoneAt != nil || cur.Supervision.state(cur) == reviewUserCheck || cur.ReopenedAt == nil || len(cur.Supervision.DoneWhen) != len(criteria) {
		t.Fatalf("scope did not restart work: %+v", cur)
	}
	if len(cur.Agents) != len(todo.Agents) || cur.Agents[0].SessionID != todo.Agents[0].SessionID {
		t.Fatal("original Agent changed")
	}
	if result, err := s.acceptTry(t.Context(), todo.ID, old.MessageID); err != nil || result.taken {
		t.Fatalf("old Pass remains usable: %+v %v", result, err)
	}
}

func TestGoldenDispatchSeparation(t *testing.T) {
	golden(t, "dispatch_separation", prompts.RenderDispatchSeparation())
}
