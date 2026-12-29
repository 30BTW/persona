package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
)

func planningList(t *testing.T, svc *assistant.Service, role, query string) (w.TaskList, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?"+query, nil)
	req.Header.Set(w.RoleHeader, role)
	res := httptest.NewRecorder()
	svc.ServeHTTP(res, req)
	var list w.TaskList
	body := res.Body.String()
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != 200 || list.Tasks == nil {
		t.Fatalf("tasks?%s: %d %.400s (%v)", query, res.Code, body, err)
	}
	if res.Header().Get("ETag") != w.TaskListETag(res.Body.Bytes()) ||
		(res.Header().Get(w.TaskOwnerRowsHeader) == "1") != strings.Contains(query, "owner_rows") {
		t.Fatalf("wrong page validators or scope: %v", res.Header())
	}
	for _, row := range list.Tasks {
		p := row.Planning
		if (p != nil) != strings.Contains(query, "planning") || p != nil && (p.After == nil || p.Agents == nil || p.PrerequisiteBlockers == nil) {
			t.Fatalf("incomplete or unexpected data on %s: %.500s", row.ID, body)
		}
	}
	return list, body
}

func legacyTaskNotes(t *testing.T, svc *assistant.Service, role string) map[w.TaskID]string {
	t.Helper()
	var list struct {
		Todos []struct {
			ID    w.TaskID `json:"id"`
			Notes string   `json:"notes"`
		} `json:"todos"`
	}
	raw := windowHTTP(t, svc, role, http.MethodGet, "/api/v1/todos", "", 200)
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatal(err)
	}
	notes := make(map[w.TaskID]string, len(list.Todos))
	for _, row := range list.Todos {
		notes[row.ID] = row.Notes
	}
	return notes
}

func checkPlanningSummaries(t *testing.T, plain, planned []w.TaskSummary, notes map[w.TaskID]string) {
	t.Helper()
	if len(plain) != len(planned) {
		t.Fatalf("ordinary list has %d rows, planning has %d", len(plain), len(planned))
	}
	for i, row := range planned {
		if want, ok := notes[row.ID]; !ok || row.Planning.Notes != want {
			t.Errorf("%s planning notes %q differ from legacy list (present=%v, notes=%q)", row.ID, row.Planning.Notes, ok, want)
		}
		row.Planning = nil
		if !reflect.DeepEqual(row, plain[i]) {
			before, _ := json.Marshal(plain[i])
			after, _ := json.Marshal(row)
			t.Errorf("planning changed summary %s: %s -> %s", row.ID, before, after)
		}
	}
}

func TestTaskListPlanningStoryProgress(t *testing.T) {
	for _, tc := range []struct{ name, criterion, brief string }{
		{"request echo", "Publish the draft", `{"goal":"Release","request":{"text":"Publish the draft"},"started_by":"owner"}`},
		{"different scope", "Check the links", `{"goal":"Release","done_when":["Read the draft"],"started_by":"owner"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			at := time.Now().UTC().Truncate(time.Second)
			const id = "todo_supervised"
			svc, _ := newToldManager(t, func(d *db.DB) {
				mustSeedSetting(t, d.CreateTodo(ctx, db.TodoRow{ID: id, ItemType: db.ItemTypeTask, Title: "Release", Notes: "Keep this note",
					Origin: apartChat, CreatedAt: at, UpdatedAt: at}))
				mustSeedSetting(t, d.PutTodoSupervision(ctx, db.TodoSupervisionRow{
					TodoID: id, Supervisor: apartChat, DoneWhen: []string{tc.criterion}, Reviews: []byte("[]"), UpdatedAt: at,
					Criteria: []db.TodoCriterion{{Criterion: tc.criterion, State: "met", By: "judge", At: &at}},
				}))
				_, err := d.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "brief", Brief: []byte(tc.brief), CreatedAt: at, UpdatedAt: at})
				mustSeedSetting(t, err)
				_, err = d.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{BriefID: "brief", TodoID: id, LinkedAt: at})
				mustSeedSetting(t, err)
			})
			plain, body := planningList(t, svc, "full", "")
			if len(plain.Tasks) != 1 || plain.Counts.Open != 1 || plain.Tasks[0].StoryProgress == nil || plain.Tasks[0].StoryProgress.Criterion != tc.criterion {
				t.Fatalf("expected progress from the open task's supervision ledger: %s", body)
			}
			planned, _ := planningList(t, svc, "full", "include=planning")
			checkPlanningSummaries(t, plain.Tasks, planned.Tasks, legacyTaskNotes(t, svc, "full"))
			if p := planned.Tasks[0].Planning; p.Notes != "Keep this note" || len(p.Lineage) != 1 || p.Lineage[0].TodoID != id {
				t.Fatalf("missing notes or live brief link: %+v", p)
			}
		})
	}
}

func TestTaskListPlanningColdHistory(t *testing.T) {
	ctx := t.Context()
	at := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	svc, _ := newToldManager(t, func(d *db.DB) {
		_, err := d.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "shared", Brief: []byte(`{"goal":"Draft","started_by":"leader"}`), CreatedAt: at, UpdatedAt: at})
		mustSeedSetting(t, err)
		prev := ""
		for i, id := range []string{"todo_first", "todo_next"} {
			done := at.Add(time.Duration(i) * time.Hour)
			var after []string
			if prev != "" {
				after = []string{prev}
			}
			mustSeedSetting(t, d.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Report", Notes: "Stored notes " + id, Origin: apartChat, ItemType: db.ItemTypeTask,
				CreatedAt: done, UpdatedAt: done, DoneAt: &done, DoneBy: db.DoneByReview, DueDate: &at, After: after}))
			_, err = d.SeeTodo(ctx, id, &done)
			mustSeedSetting(t, err)
			_, err = d.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{BriefID: "shared", TodoID: id, LinkedAt: done, Continues: prev})
			mustSeedSetting(t, err)
			prev = id
		}
		var id string
		mustSeedSetting(t, d.QueryRow(ctx, `INSERT INTO todo_agents(todo_id,machine_id,session_id,linked_at,released_at,title,cwd,source,via)
			VALUES ('todo_next','box','worker',$1,$1,'Draft','/work','manual','omitted') RETURNING todo_id`, at).Scan(&id))
		mustSeedSetting(t, d.SetTodoThread(ctx, id, db.TodoThread{Channel: "chat", ChatID: "room", ThreadID: "omitted", Title: "omitted"}, at.Add(time.Hour)))
	})
	for _, role := range []string{"extension", "full"} {
		// Warm the short projection first. Neither direction may reuse the other's cached rows.
		plain, before := planningList(t, svc, role, "include=owner_rows")
		page, body := planningList(t, svc, role, "include=owner_rows,planning&limit=1")
		if len(plain.Tasks) != 2 || len(page.Tasks) != 1 || page.Tasks[0].ID != "todo_next" || page.NextCursor == "" || page.Counts != plain.Counts {
			t.Fatalf("%s: %s", role, body)
		}
		p := page.Tasks[0].Planning
		if !slices.Equal(p.After, []w.TaskID{"todo_first"}) || !p.DependenciesComplete ||
			p.Notes != "Stored notes todo_next" || len(p.Agents) != 1 || p.Agents[0].SessionID != "worker" ||
			p.Agents[0].Title != "Draft" || !p.Agents[0].ReleasedAt.Equal(at) || p.Thread == nil || p.Thread.ChatID != "room" ||
			p.DueDate != at.Format(time.DateOnly) || strings.Contains(body, "omitted") || len(p.Lineage) != 2 ||
			p.Lineage[0].SupersededBy != "todo_next" || p.Lineage[1].Continues != "todo_first" {
			t.Fatalf("%s cold details: %s", role, body)
		}
		last, _ := planningList(t, svc, role, "include=planning,owner_rows&limit=1&cursor="+url.QueryEscape(page.NextCursor.String()))
		if last.NextCursor != "" || len(last.Tasks) != 1 || last.Tasks[0].Planning.Notes != "Stored notes todo_first" {
			t.Fatalf("%s last page: %+v", role, last)
		}
		checkPlanningSummaries(t, plain.Tasks, slices.Concat(page.Tasks, last.Tasks), legacyTaskNotes(t, svc, role))
		if _, after := planningList(t, svc, role, "include=owner_rows"); before != after || strings.Contains(after, "Stored notes") {
			t.Fatalf("%s ordinary page changed: %s -> %s", role, before, after)
		}
	}
}

func TestTaskListPlanningExtensionPrerequisites(t *testing.T) {
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	const hidden = "todo_hidden"
	svc, _ := newToldManager(t, func(d *db.DB) {
		for _, row := range []db.TodoRow{
			{ID: "todo_request", RequireAcceptedAfter: true},
			{ID: "todo_visible", PartOf: "todo_request"},
			{ID: hidden, Title: "Private work", PartOf: "todo_request"},
			{ID: "todo_dismissed", Title: "Private history"},
			{ID: "todo_child", PartOf: hidden, SplitFrom: hidden, Notes: hidden},
			{ID: "todo_partial", PartOf: "todo_request"},
			{ID: "todo_all", PartOf: "todo_request"},
			{ID: "todo_across", PartOf: "todo_request"},
		} {
			if row.Title == "" {
				row.Title = "Work"
			}
			row.CreatedAt, row.UpdatedAt, row.ItemType = at, at, db.ItemTypeTask
			mustSeedSetting(t, d.CreateTodo(ctx, row))
		}
		for _, id := range []string{hidden, "todo_dismissed"} {
			var got string
			mustSeedSetting(t, d.QueryRow(ctx, `INSERT INTO todo_agents(todo_id,machine_id,session_id,linked_at,released_at,dismissed_at,cwd)
				VALUES ($1,'box','private-session',$2,$2,CASE WHEN $1='todo_dismissed' THEN $2::timestamptz END,$3) RETURNING todo_id`, id, at, identity.HealthDir("/example/home")).Scan(&got))
		}
		store := repositorystore.New(d)
		for id, deps := range map[string][]string{"todo_partial": {"todo_visible", hidden}, "todo_all": {hidden}, "todo_across": {"todo_visible"}} {
			n := 0
			mustSeedSetting(t, topology.Transact(ctx, store, at.Add(time.Second), func(tx topology.Write) error {
				return topology.SetAfter(ctx, tx, id, deps, func() string { n++; return fmt.Sprintf("blocker_%s_%d", id, n) })
			}))
		}
	})
	owner, _ := planningList(t, svc, "full", "")
	full, _ := planningList(t, svc, "full", "include=planning")
	checkPlanningSummaries(t, owner.Tasks, full.Tasks, legacyTaskNotes(t, svc, "full"))
	if len(full.Tasks) != 8 {
		t.Fatalf("owner rows = %d", len(full.Tasks))
	}
	// A request with a private piece is itself hidden by the legacy authorization rule.
	legacy := legacyTaskNotes(t, svc, "extension")
	if len(legacy) != 5 {
		t.Fatalf("legacy visibility: %+v", legacy)
	}
	plain, _ := planningList(t, svc, "extension", "")
	var planned []w.TaskSummary
	got := map[w.TaskID]w.TaskSummary{}
	query := "include=planning&limit=1"
	for {
		page, body := planningList(t, svc, "extension", query)
		if names := namesAt(t, []byte(body), []string{hidden, "todo_dismissed", "Private work", "Private history", "private-session"}); len(names) != 0 {
			t.Fatalf("hidden references %v: %s", names, body)
		}
		if len(page.Tasks) != 1 || page.Counts.Open != len(legacy) || got[page.Tasks[0].ID].ID != "" {
			t.Fatalf("page: %s", body)
		}
		got[page.Tasks[0].ID] = page.Tasks[0]
		planned = append(planned, page.Tasks[0])
		if page.NextCursor == "" {
			break
		}
		query = "include=planning&limit=1&cursor=" + url.QueryEscape(page.NextCursor.String())
	}
	checkPlanningSummaries(t, plain.Tasks, planned, legacy)
	for id := range legacy {
		if got[id].ID != id || got[id].PartOf != "" {
			t.Errorf("missing task or visible private parent: %+v", got[id])
		}
	}
	if len(got) != len(legacy) || got["todo_child"].SplitFrom != "" {
		t.Fatalf("visible rows: %+v", got)
	}
	for _, tc := range []struct {
		id       w.TaskID
		after    []w.TaskID
		complete bool
		blockers []w.TaskPrerequisiteID
	}{
		{"todo_partial", []w.TaskID{"todo_visible"}, false, []w.TaskPrerequisiteID{"", "todo_visible"}},
		{"todo_all", []w.TaskID{}, false, []w.TaskPrerequisiteID{""}},
		{"todo_across", []w.TaskID{"todo_visible"}, true, []w.TaskPrerequisiteID{"todo_visible"}},
	} {
		p := got[tc.id].Planning
		if p == nil {
			t.Fatalf("missing %s", tc.id)
		}
		slices.Sort(p.PrerequisiteBlockers)
		if !slices.Equal(p.After, tc.after) || p.DependenciesComplete != tc.complete || !slices.Equal(p.PrerequisiteBlockers, tc.blockers) {
			t.Errorf("%s: %+v", tc.id, p)
		}
	}
}

func TestTaskListPlanningUntold(t *testing.T) {
	svc, _ := newToldManager(t, func(d *db.DB) {
		now := time.Now().UTC()
		mustSeedSetting(t, d.CreateTodo(t.Context(), db.TodoRow{ID: "todo_pending", Title: "Unknown origin", Origin: "pending-origin", CreatedAt: now, UpdatedAt: now}))
	})
	body := windowHTTP(t, svc, "extension", http.MethodGet, "/api/v1/tasks?include=owner_rows,planning", "", http.StatusServiceUnavailable)
	if !strings.Contains(body, "todo_not_told_yet") {
		t.Fatalf("wrong refusal: %s", body)
	}
}

func TestTaskListPlanningMembership(t *testing.T) {
	reader := newListReader(t, 1, 1)
	for _, tc := range []struct {
		include  string
		count    int
		planning bool
	}{
		{"planning", 2, true}, {"owner_rows", 4, false}, {"owner_rows,planning", 4, true}, {"", 2, false},
	} {
		res := reader.do(http.MethodGet, "/api/v1/tasks?include="+tc.include, "", "full")
		var list w.TaskList
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != 200 || len(list.Tasks) != tc.count {
			t.Fatalf("%q: %d %s, %v", tc.include, res.Code, res.Body, err)
		}
		for _, row := range list.Tasks {
			if (row.Planning != nil) != tc.planning {
				t.Fatalf("include=%q: %s", tc.include, res.Body)
			}
		}
	}
	res := reader.do(http.MethodGet, "/api/v1/tasks?include=planning,unknown", "", "full")
	if res.Code != 400 || !strings.Contains(res.Body.String(), `"code":"invalid_task_include"`) {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
}
