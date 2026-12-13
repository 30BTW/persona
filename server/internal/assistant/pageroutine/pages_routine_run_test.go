package pageroutine

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(main *testing.M) { os.Exit(dbtest.Main(main)) }

type promptHost struct {
	*fakeHost
	component *views.Component
}

func (host promptHost) Views() *views.Component { return host.component }

type promptViewsHost struct {
	views.Host
	store platform.Store
}

func (host promptViewsHost) AssistantID() string   { return "" }
func (host promptViewsHost) Store() platform.Store { return host.store }

func TestPageRoutineSlotPrompt(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " is unset")
	}
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	_, fake := newFake(t)
	service := New(promptHost{fake, views.New(promptViewsHost{store: repositorystore.New(database)})})
	for _, watch := range []map[string]any{
		{"question": "Private total", "display": "number", "unit": "unit-xyz"},
		{"question": "Private report", "display": "table", "columns": []string{"private-column"}},
	} {
		display := watch["display"].(string)
		id := db.NewAssistantPageID()
		title := "Summary " + display
		if _, err := database.CreateAssistantPage(ctx, db.NewAssistantPage{
			ID: id, Title: title, Icon: "heart", OwnerKind: db.AssistantPageOwnerMain,
			CreatedMachine: "server", CreatedSession: "main-1", OfferView: "view-" + id, At: time.Now(),
			Watch: views.PageJSON(watch), View: json.RawMessage(`{"fallback":"Summary","sections":[{"key":"summary","items":[{"type":"metric","key":"streak","label":"Streak","value":"12 days"},{"type":"text","key":"h1","text":"Last week"}]}]}`),
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := database.KeepAssistantPage(ctx, db.AssistantPageKeep{OfferView: "view-" + id, Device: "phone", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		task := schedule.Task{ID: "rt_" + display, PageID: id, Title: title, Prompt: "Update dashboard.", Repeat: schedule.RepeatDaily}
		page, _, err := database.BindAssistantPageRoutine(ctx, id, task.ID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		grant := db.AssistantPageGrantRow{PageID: id, GranteeKind: db.AssistantPageGrantRoutine, GranteeRef: task.ID, CreatedAt: time.Now(), Slots: json.RawMessage(`{"items":{"streak":"metric","h1":"metric","gone":"text"}}`)}
		if _, err := database.GrantAssistantPageSlots(ctx, grant, page.Version); err != nil {
			t.Fatal(err)
		}
		task.PageHeader, err = service.PrepareRun(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		full := schedule.TaskPrompt(task, time.Now(), time.Now(), time.UTC, false, true, false)
		for _, forbidden := range []string{"Private total", "Private report", "unit-xyz", "private-column", "`reading`", "alert_text", "\"h1\"", "\"gone\""} {
			if strings.Contains(full, forbidden) {
				t.Errorf("unauthorized %q in run prompt", forbidden)
			}
		}
		for _, required := range []string{id, `"streak":"metric"`, `action: "patch"`, `items`} {
			if !strings.Contains(full, required) {
				t.Errorf("missing %q in header %s", required, task.PageHeader)
			}
		}
		grant.Slots = json.RawMessage(`{"reading":true}`)
		if _, err := database.GrantAssistantPageSlots(ctx, grant, page.Version); err != nil {
			t.Fatal(err)
		}
		header, err := service.PrepareRun(ctx, task)
		if err != nil || !strings.Contains(header, watch["question"].(string)) || strings.Contains(header, "`items`") {
			t.Errorf("reading only: %s %v", header, err)
		}
		grant.Slots = json.RawMessage(`{"items":{"streak":"text"}}`)
		if _, err := database.GrantAssistantPageSlots(ctx, grant, page.Version); err != nil {
			t.Fatal(err)
		}
		if header, err := service.PrepareRun(ctx, task); err == nil || header != "" {
			t.Errorf("no matching slots: %s %v", header, err)
		}
	}
}
