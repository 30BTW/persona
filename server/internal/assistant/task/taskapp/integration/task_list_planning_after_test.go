package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func plannedPiece(t *testing.T, svc *assistant.Service, role string) *w.TaskPlanning {
	t.Helper()
	list, raw := planningList(t, svc, role, "include=planning")
	for _, task := range list.Tasks {
		if task.ID == "todo_piece" {
			return task.Planning
		}
	}
	t.Fatalf("missing piece: %s", raw)
	return nil
}

func TestTaskListPlanningAfter(t *testing.T) {
	for _, tc := range []struct {
		name             string
		explicit, hidden bool
	}{
		{name: "satisfied"},
		{name: "explicit wait", explicit: true},
		{name: "hidden satisfied", hidden: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
			targets := []string{"todo_a", "todo_b"}
			want, active := []w.TaskID{"todo_a", "todo_b"}, []w.TaskID{"todo_b"}
			if tc.explicit {
				targets = []string{"todo_b", "todo_c"}
				want, active = []w.TaskID{"todo_b"}, []w.TaskID{"todo_b", "todo_c"}
			}
			var store *repositorystore.Store
			svc, _ := newToldManager(t, func(d *db.DB) {
				store = repositorystore.New(d)
				for _, row := range []db.TodoRow{
					{ID: "todo_root", RequireAcceptedAfter: true},
					{ID: "todo_a", PartOf: "todo_root", DoneAt: &at, DoneBy: db.DoneByReview},
					{ID: "todo_b", PartOf: "todo_root"}, {ID: "todo_c", PartOf: "todo_root"},
					{ID: "todo_piece", PartOf: "todo_root"},
				} {
					row.Title, row.ItemType, row.CreatedAt, row.UpdatedAt = row.ID, db.ItemTypeTask, at, at
					mustSeedSetting(t, d.CreateTodo(ctx, row))
				}
				reviews := fmt.Sprintf(`[{"at":%q,"verdict":"accepted","note":"Verified"}]`, at.Format(time.RFC3339))
				mustSeedSetting(t, d.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: "todo_a", Supervisor: apartChat,
					DoneWhen: []string{"Check"}, State: "accepted", Reviews: []byte(reviews), UpdatedAt: at}))
				if tc.hidden {
					(&windowStore{Store: store}).privateLink(t, at, "todo_a")
				}
				basis, err := d.GetTodo(ctx, "todo_a")
				mustSeedSetting(t, err)
				mustSeedSetting(t, topology.Transact(ctx, store, at, func(tx topology.Write) error {
					for _, id := range targets {
						edge, err := tx.Bind(ctx, db.TodoBlockerRow{ID: "edge_" + id, TodoID: "todo_piece", Kind: topology.TodoDone, TargetRef: id, LegacyAfter: id != "todo_c", ConditionJSON: "{}"})
						if err != nil {
							return err
						}
						if id == "todo_a" {
							saved, err := tx.Observe(ctx, *edge, at, basis)
							if err != nil {
								return err
							}
							if saved == nil {
								return fmt.Errorf("failed to satisfy A")
							}
						}
					}
					_, err := tx.ProjectAfter(ctx, "todo_piece")
					return err
				}))
			})
			edges := func() []db.TodoBlockerRow {
				t.Helper()
				rows, err := store.ListTodoBlockersByTodo(ctx, "todo_piece")
				mustSeedSetting(t, err)
				return rows
			}
			patch := func(ids []w.TaskID) {
				t.Helper()
				body, err := json.Marshal(map[string][]w.TaskID{"after": ids})
				mustSeedSetting(t, err)
				windowHTTP(t, svc, "full", http.MethodPatch, "/api/v1/tasks/todo_piece", string(body), 200)
			}
			var legacy struct {
				Todos []struct {
					ID    string
					After []w.TaskID
				}
			}
			raw := windowHTTP(t, svc, "full", http.MethodGet, "/api/v1/todos", "", 200)
			mustSeedSetting(t, json.Unmarshal([]byte(raw), &legacy))
			var displayed []w.TaskID
			for _, row := range legacy.Todos {
				if row.ID == "todo_piece" {
					displayed = row.After
				}
			}
			if !slices.Equal(displayed, active) {
				t.Fatalf("legacy list after=%v, want active waits %v", displayed, active)
			}
			before := edges()
			p := plannedPiece(t, svc, "full")
			if !slices.Equal(p.PrerequisiteBlockers, []w.TaskPrerequisiteID{"todo_b"}) {
				t.Fatalf("unmet blockers: %v", p.PrerequisiteBlockers)
			}
			if tc.hidden {
				ext := plannedPiece(t, svc, "extension")
				if !slices.Equal(ext.After, []w.TaskID{"todo_b"}) || ext.DependenciesComplete || !slices.Equal(ext.PrerequisiteBlockers, p.PrerequisiteBlockers) {
					t.Errorf("hidden satisfied prerequisite: after=%v complete=%t blockers=%v", ext.After, ext.DependenciesComplete, ext.PrerequisiteBlockers)
				}
				return
			}
			if !p.DependenciesComplete || !slices.Equal(p.After, want) {
				t.Errorf("planning.after=%v complete=%t, want %v and true", p.After, p.DependenciesComplete, want)
			}
			patch(p.After)
			if got := edges(); !reflect.DeepEqual(got, before) {
				t.Fatalf("writing back planning.after changed edges: %+v -> %+v", before, got)
			}
			if tc.explicit {
				return
			}
			want = append(want, "todo_c")
			patch(append(p.After, "todo_c"))
			if got := edges(); len(got) != 3 || got[0].ID != "edge_todo_a" || got[0].State != db.TodoBlockerStateSatisfied || !slices.Equal(plannedPiece(t, svc, "full").After, want) {
				t.Fatalf("adding C lost the satisfied prerequisite: %+v", got)
			}
			windowHTTP(t, svc, "full", http.MethodPatch, "/api/v1/tasks/todo_a", `{"done":false}`, 200)
			if got := edges(); len(got) != 3 || got[0].State != db.TodoBlockerStateActive || !slices.Contains(plannedPiece(t, svc, "full").PrerequisiteBlockers, "todo_a") {
				t.Fatalf("reopening A did not restore its block: %+v", got)
			}
		})
	}
}

func TestTaskListPlanningAfterReadFailure(t *testing.T) {
	store := &prerequisiteReads{Store: repositorystore.New(openIsolatedManagerDB(t))}
	at := time.Now().UTC()
	mustSeedSetting(t, store.CreateTodo(t.Context(), db.TodoRow{ID: "todo_piece", Title: "Work", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at}))
	store.apart.Store(true)
	svc := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(svc.Close)
	for _, role := range []string{"full", "extension"} {
		if p := plannedPiece(t, svc, role); p.DependenciesComplete {
			t.Errorf("%s: failed prerequisite read reported as complete", role)
		}
	}
}
