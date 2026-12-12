package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/db"
)

func TestSupervisedDeliveryToolsRequireReview(t *testing.T) {
	ctx := t.Context()
	database, store := openTerminalTestDB(t)
	now := time.Now().UTC()
	const task = "todo_delivery"
	const delivery = "https://gitlab.example.test/team/project/-/merge_requests/7"
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", map[string]any{"main": "owner", "tasks_kernel": true, "delivery_gate": "merged"}))
	mustSeedSetting(t, database.CreateTodo(ctx, db.TodoRow{ID: task, Title: "Deliver the change", Origin: "owner", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}))
	mustSeedSetting(t, database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: task, Supervisor: "owner", State: "pending_review", Reviews: json.RawMessage(`[]`), UpdatedAt: now}))
	if _, _, err := store.ImportTodoRepositoryLinkDetails(ctx, task, []repository.LinkInput{{URL: delivery, Role: repository.LinkRoleDelivery}}, "explicit"); err != nil {
		t.Fatal(err)
	}
	service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
	refuse := func(tool, args, want string) {
		t.Helper()
		result := service.Tool(ctx, assistant.ToolCall{Name: tool, MachineID: "test-machine", SessionID: "owner", Arguments: json.RawMessage(args)})
		if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, want) {
			t.Fatalf("%s: wanted refusal containing %q; got %+v", tool, want, result)
		}
	}
	for _, tool := range []string{"task_complete", "todo_complete"} {
		refuse(tool, `{"id":"todo_delivery"}`, "task_review")
	}
	refuse("task_review", `{"todo_id":"todo_delivery","verdict":"accepted","note":"Reviewed the change"}`, "gitlab.example.test")
	refuse("task_review", `{"todo_id":"todo_delivery","verdict":"accepted","outcome":"cannot","reason":"No access","user_check":true}`, "user_check")
	if row, err := database.GetTodo(ctx, task); err != nil || row.DoneAt != nil {
		t.Fatalf("refusal closed the task: %+v, %v", row, err)
	}
	if ledger, err := database.ListTodoSupervision(ctx); err != nil || len(ledger) != 1 || ledger[0].State != "pending_review" || string(ledger[0].Reviews) != "[]" {
		t.Fatalf("refusal wrote the review ledger: %+v, %v", ledger, err)
	}
}
