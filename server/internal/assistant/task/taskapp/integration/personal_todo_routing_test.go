package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// routeStore records which way each write of a to-do came: the shared function or the personal store.
type routeStore struct {
	*repositorystore.Store
	mu      sync.Mutex
	routes  []string
	claimed chan string
}

func (s *routeStore) note(route string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes = append(s.routes, route)
}

func (s *routeStore) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	routes := s.routes
	s.routes = nil
	return routes
}

func (s *routeStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, at time.Time) (*db.TodoRow, error) {
	s.note("shared edit")
	return s.Store.EditTodo(ctx, id, e, at)
}

func (s *routeStore) EditPersonalTodo(ctx context.Context, id string, e db.TodoEdit, at time.Time) (*db.TodoRow, error) {
	s.note("personal edit")
	return s.Store.EditPersonalTodo(ctx, id, e, at)
}

func (s *routeStore) SetTodoSomeday(ctx context.Context, id string, until *time.Time) (*db.TodoRow, error) {
	s.note("shared someday")
	return s.Store.SetTodoSomeday(ctx, id, until)
}

func (s *routeStore) SetPersonalTodoSomeday(ctx context.Context, id string, until *time.Time) (*db.TodoRow, error) {
	s.note("personal someday")
	return s.Store.SetPersonalTodoSomeday(ctx, id, until)
}

func (s *routeStore) RestoreTodo(ctx context.Context, id string, at time.Time) (*db.TodoRow, error) {
	s.note("shared restore")
	return s.Store.RestoreTodo(ctx, id, at)
}

func (s *routeStore) RestorePersonalTodo(ctx context.Context, id string, at time.Time) (*db.TodoRow, error) {
	s.note("personal restore")
	return s.Store.RestorePersonalTodo(ctx, id, at)
}

func (s *routeStore) LockPersonalTodoTx(ctx context.Context, tx pgx.Tx, id string) (*db.TodoRow, json.RawMessage, error) {
	s.note("personal lock")
	return s.Store.LockPersonalTodoTx(ctx, tx, id)
}

func (s *routeStore) ClaimTodoReminder(ctx context.Context, id string, remindAt, now time.Time) (bool, error) {
	ok, err := s.Store.ClaimTodoReminder(ctx, id, remindAt, now)
	if ok && err == nil {
		s.claimed <- id
	}
	return ok, err
}

// The personal page and the Reminders import also reach to-dos that are tasks. After the storage split those are not in
// the personal table, so only a to-do found to be personal is written through its store.
func TestPersonalTodoWritesFollowTheKind(t *testing.T) {
	if !slices.ContainsFunc(kernel.Builtin(), func(module modapi.Module) bool { return module.Info().ID == modapi.PersonalTodosModule }) {
		t.Skip("personal-todos is excluded from this build")
	}
	ctx := t.Context()
	database, repositories := openTerminalTestDB(t)
	store := &routeStore{Store: repositories, claimed: make(chan string, 4)}
	mustSeedSetting(t, store.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Enabled: []string{modapi.PersonalTodosModule}}))
	service := newService(assistant.Options{
		Hub: inboxHub{}, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(ctx, store, t.Logf),
	})
	call := func(method, path string, body any, status int, out any) {
		t.Helper()
		code, raw := resumeHTTPJSON(t, service, method, path, body)
		if code != status {
			t.Fatalf("%s %s: %d %s", method, path, code, raw)
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	const items = modapi.PersonalTodosPath + "/items"
	const imports = modapi.PersonalTodosPath + "/import/reminders"
	type reply struct {
		Item modapi.PersonalTodo `json:"item"`
	}
	remindAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	create := func(title string) string {
		var out reply
		call(http.MethodPost, items, map[string]any{"title": title, "remind_at": remindAt}, http.StatusCreated, &out)
		return string(out.Item.ID)
	}
	reminder := func(title string) any {
		return map[string]any{"items": []map[string]any{{"external_id": "reminder", "title": title}}}
	}
	mine, task := create("Buy milk"), create("Fix the gate")
	call(http.MethodPost, imports, reminder("Call home"), http.StatusOK, nil)
	link, found, err := database.GetTodoImport(ctx, db.TodoImportSourceReminders, "reminder")
	if err != nil || !found {
		t.Fatal(link, found, err)
	}
	for _, id := range []string{task, link.TodoID} { // either can become a task later
		call(http.MethodPatch, "/api/v1/todos/"+id, map[string]any{"item_type": db.ItemTypeTask}, http.StatusOK, nil)
	}
	store.take()

	for id, want := range map[string][]string{
		mine: {"personal edit", "personal someday", "personal someday", "personal restore", "personal lock"},
		task: {"shared edit", "shared someday", "shared someday", "shared restore"},
	} {
		item := items + "/" + id
		var got reply
		call(http.MethodPatch, item, map[string]any{"priority": db.PriorityHigh}, http.StatusOK, &got)
		if got.Item.ScheduleOnly != (id == task) || got.Item.Priority != db.PriorityHigh {
			t.Fatalf("edited %+v", got.Item)
		}
		call(http.MethodPut, item+"/someday", map[string]any{"until": remindAt.Add(24 * time.Hour)}, http.StatusOK, nil)
		call(http.MethodDelete, item+"/someday", nil, http.StatusOK, nil)
		call(http.MethodPut, item+"/restored", nil, http.StatusOK, nil)
		var delegated modapi.PersonalTodoDelegation
		call(http.MethodPost, item+"/delegate", nil, http.StatusOK, &delegated)
		if (delegated.TaskID.String() == id) != (id == task) {
			t.Fatalf("%s delegated to %s", id, delegated.TaskID)
		}
		if routes := store.take(); !slices.Equal(routes, want) {
			t.Errorf("%s went %v, want %v", id, routes, want)
		}
	}

	var counts modapi.ReminderImportResult
	call(http.MethodPost, imports, reminder("Call Grandma"), http.StatusOK, &counts)
	if row, err := database.GetTodo(ctx, link.TodoID); err != nil || row.Title != "Call Grandma" || counts.Updated != 1 {
		t.Fatalf("second import %+v, row %+v, %v", counts, row, err)
	}
	if routes := store.take(); !slices.Equal(routes, []string{"shared edit"}) {
		t.Errorf("the import went %v", routes)
	}

	// These know only an id, or find a row that may be a task, so the personal store must not offer them.
	for _, name := range []string{"ClaimTodoReminder", "CreateSourceTodo", "LockTodoDueTx"} {
		if _, ok := reflect.TypeFor[db.PersonalTodoStore]().MethodByName(name); ok {
			t.Errorf("db.PersonalTodoStore has %s", name)
		}
	}
	// A due reminder is claimed by id for either kind.
	past := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	for _, id := range []string{mine, task} {
		call(http.MethodPatch, items+"/"+id, map[string]any{"remind_at": past}, http.StatusOK, nil)
	}
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); service.Run(run) }()
	defer func() { stop(); <-done }()
	claimed := map[string]bool{}
	for len(claimed) < 2 {
		select {
		case id := <-store.claimed:
			claimed[id] = true
		case <-time.After(20 * time.Second):
			t.Fatalf("claimed %v, want %s and %s", claimed, mine, task)
		}
	}
}
