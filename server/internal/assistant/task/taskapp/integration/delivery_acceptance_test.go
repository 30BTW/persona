package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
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
	refuse("task_review", `{"todo_id":"todo_delivery","verdict":"accepted","note":"Reviewed the change"}`, "Settings › Automation")
	refuse("task_review", `{"todo_id":"todo_delivery","verdict":"accepted","outcome":"cannot","reason":"No access","user_check":true}`, "user_check")
	if row, err := database.GetTodo(ctx, task); err != nil || row.DoneAt != nil {
		t.Fatalf("refusal closed the task: %+v, %v", row, err)
	}
	if ledger, err := database.ListTodoSupervision(ctx); err != nil || len(ledger) != 1 || ledger[0].State != "pending_review" || string(ledger[0].Reviews) != "[]" {
		t.Fatalf("refusal wrote the review ledger: %+v, %v", ledger, err)
	}
}

type localizedPassWriter struct {
	*httptest.ResponseRecorder
	lang i18n.Lang
}

func (writer localizedPassWriter) Lang() i18n.Lang { return writer.lang }

func TestLegacyOwnerPassUnsupportedDeliveryHost(t *testing.T) {
	ctx := t.Context()
	database, store := openTerminalTestDB(t)
	const task = "todo_legacy"
	const mr = "https://gitlab.example.test/team/project/-/merge_requests/7"
	now := time.Now().UTC().Truncate(time.Second)
	asked := now.Format(time.RFC3339)
	mustSeedSetting(t, database.CreateTodo(ctx, db.TodoRow{ID: task, Title: "Verify the change", Origin: "owner", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}))
	reviews, err := json.Marshal([]assistant.TaskReview{{At: now, Verdict: "accepted", UserCheck: true}})
	mustSeedSetting(t, err)
	mustSeedSetting(t, database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: task, Supervisor: "owner", State: "user_check", Reviews: reviews, UpdatedAt: now}))
	mustSeedSetting(t, store.PutSetting(ctx, "assistant.acceptance", map[string]any{task: map[string]string{"asked_at": asked}}))
	_, _, err = store.ImportTodoRepositoryLinkDetails(ctx, task, []repository.LinkInput{{URL: mr, Role: repository.LinkRoleDelivery}}, "explicit")
	mustSeedSetting(t, err)
	service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
	for lang, settings := range map[i18n.Lang]string{i18n.En: "Settings › Automation", i18n.ZhHans: "设置 › 自动化", i18n.Ja: "設定 › 自動化"} {
		writer := localizedPassWriter{httptest.NewRecorder(), lang}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/tasks/"+task+"/accept", strings.NewReader(`{"asked_at":"`+asked+`"}`))
		service.ServeHTTP(writer, req)
		body := writer.Body.String()
		for _, want := range []string{settings, "reference", "delivery_gate", "off", `"delivered":"none"`, "accept_not_taken"} {
			if writer.Code != http.StatusUnprocessableEntity || !strings.Contains(body, want) {
				t.Fatalf("%s Pass: wanted 422 with %q, got %d %s", lang, want, writer.Code, body)
			}
		}
	}
	if row, err := database.GetTodo(ctx, task); err != nil || row.DoneAt != nil {
		t.Fatalf("Pass closed an unverified task: %+v, %v", row, err)
	}
	if ledger, err := database.ListTodoSupervision(ctx); err != nil || len(ledger) != 1 || ledger[0].State != "user_check" || strings.Contains(string(ledger[0].Reviews), "delivery_recheck") {
		t.Fatalf("Pass changed the waiting review: %+v, %v", ledger, err)
	}
}
