//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// multiScopeReviewTask creates a supervised task and drives its agent to pending review.
func multiScopeReviewTask(t *testing.T, title, prompt string, doneWhen []string, lastText string) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, nil)
	f.judge = `{"verdict":"done","reason":"done"}`
	taskSpec := map[string]any{
		"title":          title,
		"prompt":         prompt,
		"machine":        "box",
		"cwd":            "/code/app",
		"readonly":       true,
		"why":            "codebase is on box",
		"done_when":      doneWhen,
		"expect_minutes": 30,
	}
	raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{taskSpec}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.toolTaskPlan(context.Background(), "conv1", raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "agent linked", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, lastText, 0)
	waitFor(t, "pending review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	return s, f, todoNow(s, todo.ID)
}

func TestAcceptLeavesBriefScopeToSupervisor(t *testing.T) {
	const brief = "Scope:\n1. Ship the webhook fix\n2. Review alarm rules"
	const criterion = "Webhook fix shipped"
	s, _, todo := multiScopeReviewTask(t, "Webhook fix", brief, []string{criterion}, "Webhook fix shipped")
	raw := reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted,
		"note":    "The webhook fix shipped. Alarm rules were left untouched.",
		"checks":  []ReviewCheck{{Criterion: criterion, Met: true, Evidence: "Verified the webhook"}},
	})
	if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", raw); err != nil {
		t.Fatalf("review with explicit criteria refused based on scope prose: %v", err)
	}
	if cur := todoNow(s, todo.ID); cur.DoneAt == nil || cur.Supervision.State != reviewAccepted {
		t.Fatalf("acceptance did not close the task: %+v", cur.Supervision)
	}
}

func TestAcceptScopeGuardPromptAndToolGuidance(t *testing.T) {
	instructions := prompts.RenderSupervisionInstructions()
	if !strings.Contains(instructions, "uncovered brief scope") || !strings.Contains(instructions, "linked follow-up to-do") {
		t.Fatalf("supervision_instructions.md should state uncovered brief scope card-or-follow-up rule")
	}
	desc := prompts.Tool("task_review", "en").Description
	if !strings.Contains(strings.ToLower(desc), "uncovered scope") || !strings.Contains(desc, "needs_user") ||
		!strings.Contains(desc, "deferred_scope") || !strings.Contains(desc, "follow_up_todo_id") {
		t.Fatalf("task_review.md should state uncovered scope card-or-follow-up rule:\n%s", desc)
	}
}
