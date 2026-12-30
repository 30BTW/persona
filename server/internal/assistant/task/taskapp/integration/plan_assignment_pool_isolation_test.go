package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func grantedPlanTaskJSON(todoID, title string) map[string]any {
	return map[string]any{
		"title":                 title,
		"todo_id":               todoID,
		"machine":               "box",
		"cwd":                   "/code/app",
		"permission":            proto.ModeBypass,
		"caller_permission":     proto.ModeBypass,
		"execution_decision_id": "dec_owner_ok_for_" + todoID,
	}
}

// TestConfirmedExecutionRefusesAmbiguousMissingAndIsolatesGrants verifies against real Postgres that
// agent_start (via confirmedExecution -> findPlanAssignment) fails closed on ambiguous or missing plan
// bindings, never panics on empty task lists, never inherits task[0]'s grant for another to-do or a
// reservation, and resolves multi-task and multi-plan cases identically to the per-row query.
func TestConfirmedExecutionRefusesAmbiguousMissingAndIsolatesGrants(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	mkPlan := func(id, conv, state string, tasks ...map[string]any) db.TaskPlanRow {
		if tasks == nil {
			tasks = []map[string]any{}
		}
		raw, err := json.Marshal(tasks)
		if err != nil {
			t.Fatal(err)
		}
		return db.TaskPlanRow{ID: id, Conversation: conv, State: state, Tasks: raw, CreatedAt: now, UpdatedAt: now}
	}

	for _, tc := range []struct {
		name         string
		plans        []db.TaskPlanRow
		todoPlanID   string
		wantRefused  bool
		wantNoBypass bool
	}{
		{
			name: "ambiguous across two plans without PlanID is refused",
			plans: []db.TaskPlanRow{
				mkPlan("p_a1", "other1", "started", map[string]any{"title": "x", "todo_id": "todo_target", "permission": proto.ModePlan}),
				mkPlan("p_a2", "other2", "started", map[string]any{"title": "y", "todo_id": "todo_target", "permission": proto.ModePlan}),
			},
			wantRefused: true,
		},
		{
			name: "ambiguous with PlanID whose task[0] holds another todo bypass grant is refused",
			plans: []db.TaskPlanRow{
				mkPlan("p_b0", "conv1", "started", grantedPlanTaskJSON("someone_else", "other"), map[string]any{"title": "mine", "reserved_todo_id": "zz"}),
				mkPlan("p_b1", "other1", "started", map[string]any{"title": "x", "todo_id": "todo_target"}),
				mkPlan("p_b2", "other2", "started", map[string]any{"title": "y", "todo_id": "todo_target"}),
			},
			todoPlanID:  "p_b0",
			wantRefused: true,
		},
		{
			name: "missing binding with PlanID whose task[0] holds another todo bypass grant is refused",
			plans: []db.TaskPlanRow{
				mkPlan("p_c0", "conv1", "started", grantedPlanTaskJSON("someone_else", "other"), map[string]any{"title": "mine"}),
			},
			todoPlanID:  "p_c0",
			wantRefused: true,
		},
		{
			name: "reserved-only at task[1] proceeds without inheriting task[0] bypass grant",
			plans: []db.TaskPlanRow{
				mkPlan("p_d0", "conv1", "started", grantedPlanTaskJSON("someone_else", "other"), map[string]any{"title": "mine", "reserved_todo_id": "todo_target"}),
			},
			todoPlanID:   "p_d0",
			wantNoBypass: true,
		},
		{
			name:        "PlanID naming a plan with zero tasks is refused without panic",
			plans:       []db.TaskPlanRow{mkPlan("p_e0", "conv1", "started")},
			todoPlanID:  "p_e0",
			wantRefused: true,
		},
		{
			name: "missing binding with plain task[0] of another todo is refused",
			plans: []db.TaskPlanRow{
				mkPlan("p_f0", "conv1", "started", map[string]any{"title": "other", "todo_id": "someone_else"}, map[string]any{"title": "mine"}),
			},
			todoPlanID:  "p_f0",
			wantRefused: true,
		},
		{
			name: "duplicate binding inside one started plan is refused",
			plans: []db.TaskPlanRow{
				mkPlan("p_dup", "other1", "started",
					map[string]any{"title": "first", "todo_id": "todo_target"},
					map[string]any{"title": "second", "todo_id": "todo_target"}),
			},
			wantRefused: true,
		},
		{
			name: "one plan with several todos resolves non-zero index binding",
			plans: []db.TaskPlanRow{
				mkPlan("p_multi", "conv1", "started",
					map[string]any{"title": "other", "todo_id": "someone_else", "permission": proto.ModePlan, "execution_decision_id": "dec_other"},
					map[string]any{"title": "mine", "todo_id": "todo_target", "machine": "box", "cwd": "/code/app", "permission": proto.ModeDefault}),
			},
			todoPlanID:   "p_multi",
			wantNoBypass: true,
		},
		{
			name: "several plans for one todo ignores dismissed plan and resolves unique started plan",
			plans: []db.TaskPlanRow{
				mkPlan("p_old", "conv1", "dismissed", map[string]any{"title": "old", "todo_id": "todo_target"}),
				mkPlan("p_cur", "conv1", "started",
					map[string]any{"title": "other", "todo_id": "someone_else", "permission": proto.ModePlan, "execution_decision_id": "dec_other"},
					map[string]any{"title": "mine", "todo_id": "todo_target", "machine": "box", "cwd": "/code/app", "permission": proto.ModeDefault}),
			},
			wantNoBypass: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newPermTestHub()
			svc, database := setupPermService(t, hub)
			ctx := t.Context()
			traytell.Invalidate()
			for _, p := range tc.plans {
				if err := database.CreateTaskPlan(ctx, p); err != nil {
					t.Fatalf("CreateTaskPlan %s: %v", p.ID, err)
				}
			}
			if err := database.CreateTodo(ctx, db.TodoRow{
				ID:        "todo_target",
				Title:     "Target task",
				Origin:    "conv1",
				PlanID:    tc.todoPlanID,
				CreatedAt: now,
				UpdatedAt: now,
			}); err != nil {
				t.Fatalf("CreateTodo: %v", err)
			}
			// Set caller default to plan mode after seeding Postgres so the first to-do book load sees todo_target
			// and unconfirmed starts cannot accidentally run in bypassPermissions.
			permHTTP(t, svc, http.MethodPut, "/api/v1/assistant", map[string]any{"default_permission_mode": proto.ModePlan}, "", http.StatusOK)

			out, err := runToolJSON(t, svc, "conv1", "agent_start", map[string]any{
				"todo_id":         "todo_target",
				"machine":         "box",
				"cwd":             "/code/app",
				"launcher":        "claude",
				"permission_mode": "acceptEdits",
				"prompt":          "Continue work on the task",
			})
			starts := hub.startedList()
			if tc.wantRefused {
				if err == nil {
					t.Fatalf("agent_start succeeded unexpectedly (starts=%d, out=%s)", len(starts), out)
				}
				if strings.Contains(err.Error(), "no such todo") {
					t.Fatalf("unexpected fixture error: %v", err)
				}
				if len(starts) != 0 {
					t.Fatalf("refused agent_start launched %d agent(s): %+v", len(starts), starts)
				}
				return
			}
			if err != nil {
				t.Fatalf("agent_start failed unexpectedly: %v (out=%s)", err, out)
			}
			if len(starts) != 1 {
				t.Fatalf("starts = %d, want 1", len(starts))
			}
			gotMode, _ := starts[0]["permission_mode"].(string)
			if tc.wantNoBypass && gotMode == proto.ModeBypass {
				t.Fatalf("start unexpectedly inherited bypassPermissions grant: %+v", starts[0])
			}
		})
	}
}

type poolProbeStore struct {
	*repositorystore.Store
	bgDetailsEntered chan struct{}
	bgDetailsOnce    sync.Once
	bgDetailsRelease chan struct{}
	bgReleaseOnce    sync.Once
	fgDetails        atomic.Int32
}

func (s *poolProbeStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if db.PoolRoleFromContext(ctx) == db.PoolBackground {
		ctx = db.WithRole(ctx, db.PoolForeground)
	}
	return s.Store.Setting(ctx, key, out)
}

func (s *poolProbeStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	if db.PoolRoleFromContext(ctx) == db.PoolBackground {
		ctx = db.WithRole(ctx, db.PoolForeground)
	}
	return s.Store.SettingWithRevision(ctx, key, out)
}

func (s *poolProbeStore) TodoDetailsByID(ctx context.Context, ids []string) ([]db.TodoDetail, error) {
	// Park the background history read inside the detail call, after its history-window query has reached it, so the
	// pool can be saturated only after the background flight is in flight.
	if db.PoolRoleFromContext(ctx) == db.PoolBackground && slices.Contains(ids, "todo_cold") {
		s.bgDetailsOnce.Do(func() { close(s.bgDetailsEntered) })
		select {
		case <-s.bgDetailsRelease:
		case <-ctx.Done():
		}
	}
	if db.PoolRoleFromContext(ctx) != db.PoolBackground {
		s.fgDetails.Add(1)
	}
	return s.Store.TodoDetailsByID(ctx, ids)
}

func (s *poolProbeStore) releaseBackgroundDetails() {
	s.bgReleaseOnce.Do(func() { close(s.bgDetailsRelease) })
}

// TestForegroundReadsAndTraysNotBlockedByBusyBackgroundPool verifies against real Postgres with
// production pool bulkheads (dbpools.LoadManagerLimits) that when the background pool is completely
// saturated:
//  1. Foreground TodoHistory reads (records.historyCache) do not join background-led flights and succeed promptly.
//  2. Foreground traytell Map/History/Bindings reads do not join background-led flights and succeed promptly.
//  3. Live-loop tray rounds (tellTrays) and feed tray reads stay on the foreground pool and complete promptly.
func TestForegroundReadsAndTraysNotBlockedByBusyBackgroundPool(t *testing.T) {
	baseDSN := os.Getenv(dbtest.Env)
	if baseDSN == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	ownDSN, drop, err := dbtest.Own(ctx, baseDSN)
	if err != nil {
		t.Fatalf("dbtest.Own: %v", err)
	}
	t.Cleanup(drop)

	limits, err := dbpools.LoadManagerLimits()
	if err != nil {
		t.Fatalf("LoadManagerLimits: %v", err)
	}
	database, err := db.Open(ctx, ownDSN, db.ManagerSet, limits.Options(func(string, ...any) {})...)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(database.Close)

	store := &poolProbeStore{
		Store:            repositorystore.New(database),
		bgDetailsEntered: make(chan struct{}),
		bgDetailsRelease: make(chan struct{}),
	}
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"tasks_kernel": true,
		"main":         "main-chat",
		"machine_id":   "box",
	}); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	coldAt := now.Add(-15 * 24 * time.Hour)
	planTasks, _ := json.Marshal([]map[string]any{{
		"todo_id":            "todo_live",
		"title":              "Live task",
		"machine":            "box",
		"cwd":                "/work/live",
		"workspace":          map[string]any{"mode": "new"},
		"workspace_resolved": map[string]any{"path": "/work/live", "created": true},
	}})
	if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: "plan_live", Conversation: "main-chat", State: "started", Tasks: planTasks, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTaskPlan: %v", err)
	}
	if err := database.CreateTodo(ctx, db.TodoRow{
		ID: "todo_live", Title: "Live task", Origin: "main-chat", PlanID: "plan_live", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTodo live: %v", err)
	}
	if err := database.CreateTodo(ctx, db.TodoRow{
		ID: "todo_cold", Title: "Old done task", Notes: strings.Repeat("cold detail ", 10), Origin: "main-chat",
		ItemType: db.ItemTypeTask, DoneAt: &coldAt, DoneBy: db.DoneByReview, CreatedAt: coldAt.Add(-time.Hour), UpdatedAt: coldAt,
	}); err != nil {
		t.Fatalf("CreateTodo cold: %v", err)
	}
	if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_cold", Supervisor: "main-chat", State: "accepted", Round: 1,
		Reviews: json.RawMessage(`[{"at":"2026-11-01T00:00:00Z","verdict":"accepted","round":1,"note":"ok"}]`), UpdatedAt: coldAt,
	}); err != nil {
		t.Fatalf("PutTodoSupervision cold: %v", err)
	}

	hub := newRecountHub()
	devs := devices.New(devices.Options{})
	svc := newService(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		<-runDone
	})

	svc.FleetUp(runCtx)
	// Let the initial lightweight recount load s.todos without reading cold TodoDetailsByID.
	hub.waitTodosNeedsYou(t, 1, 10*time.Second)

	bgMax := 0
	for _, p := range database.PoolStats().Pools {
		if p.Role == db.PoolBackground.String() {
			bgMax = int(p.MaxConns)
		}
	}
	if bgMax <= 0 {
		t.Fatalf("expected positive background pool max conns, got %d", bgMax)
	}

	// Start the background digest first and park it inside the cold detail read before saturating the pool: saturating
	// first would block the earlier history-window query and never reach the detail entry.
	bgReqCtx, cancelBGReq := context.WithCancel(ctx)
	bgDone := make(chan error, 1)
	var bgWaitWG sync.WaitGroup
	bgWaitWG.Add(1)
	go func() {
		defer bgWaitWG.Done()
		_, err := svc.OverviewDigestInput(db.Background(bgReqCtx))
		bgDone <- err
	}()
	select {
	case <-store.bgDetailsEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for background TodoDetailsByID to enter store")
	}
	t.Cleanup(func() {
		cancelBGReq()
		bgWaitWG.Wait()
	})

	// Saturate every background pool connection with transactions that hold them until released.
	holdCtx, cancelHold := context.WithCancel(ctx)
	holdRelease := make(chan struct{})
	var releaseOnce sync.Once
	ready := make(chan struct{}, bgMax)
	var heldWG sync.WaitGroup
	holdErrs := make(chan error, bgMax+1)
	for range bgMax {
		heldWG.Add(1)
		go func() {
			defer heldWG.Done()
			err := database.Transaction(db.Background(holdCtx), func(tx pgx.Tx) error {
				ready <- struct{}{}
				<-holdRelease
				return nil
			})
			if err != nil {
				holdErrs <- err
			}
		}()
	}
	for range bgMax {
		<-ready
	}
	releaseHolds := func() {
		releaseOnce.Do(func() { close(holdRelease) })
	}
	t.Cleanup(func() {
		cancelHold()
		releaseHolds()
		heldWG.Wait()
	})

	// Let the parked detail call enter and wait on the now-exhausted background pool; the foreground pool stays free.
	store.releaseBackgroundDetails()

	// Foreground GET /api/v1/todos must not join the blocked background historyCache flight.
	fgDetailsBefore := store.fgDetails.Load()
	todosStart := time.Now()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("phase 1 foreground GET /api/v1/todos = %d: %s", rec.Code, rec.Body.String())
	}
	if d := time.Since(todosStart); d > 3*time.Second {
		t.Fatalf("foreground TodoDetailsByID waited %v behind saturated :bg pool, want <3s", d)
	}
	if store.fgDetails.Load() <= fgDetailsBefore {
		t.Fatalf("foreground GET made no independent foreground TodoDetailsByID call (%d before, %d after)", fgDetailsBefore, store.fgDetails.Load())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "todo_cold") || !strings.Contains(body, strings.Repeat("cold detail ", 10)) {
		t.Fatalf("foreground list is missing todo_cold or its full notes: %.500s", body)
	}
	select {
	case err := <-bgDone:
		t.Fatalf("background digest finished while the background pool was still held: %v", err)
	default:
	}

	// Phase 2: background traytell Map, History, and Bindings flights blocked on :bg must never stall foreground callers.
	owner := new(int)
	for _, tc := range []struct {
		name string
		read func(context.Context, func()) error
	}{
		{
			name: "Map",
			read: func(c context.Context, entered func()) error {
				_, err := traytell.Map(c, owner, []string{"plan_live"}, func(c context.Context, ids []string) (map[string]*db.TaskPlanRow, error) {
					if entered != nil {
						entered()
					}
					rows, err := database.TaskPlansByID(c, ids)
					if err != nil {
						return nil, err
					}
					out := make(map[string]*db.TaskPlanRow, len(rows))
					for i := range rows {
						out[rows[i].ID] = &rows[i]
					}
					return out, nil
				})
				return err
			},
		},
		{
			name: "History",
			read: func(c context.Context, entered func()) error {
				_, err := traytell.History(c, owner, now.Add(-time.Hour), 100, func(c context.Context, since time.Time) ([]*db.TaskPlanRow, error) {
					if entered != nil {
						entered()
					}
					rows, err := database.TaskPlansMadeSinceWindow(c, since, 100)
					if err != nil {
						return nil, err
					}
					out := make([]*db.TaskPlanRow, len(rows))
					for i := range rows {
						out[i] = &rows[i]
					}
					return out, nil
				}, func(r *db.TaskPlanRow) time.Time { return r.UpdatedAt }, func(r *db.TaskPlanRow) string { return r.ID })
				return err
			},
		},
		{
			name: "Bindings",
			read: func(c context.Context, entered func()) error {
				_, err := traytell.Bindings(c, owner, []string{"todo_live"}, func(c context.Context, ids []string) (map[string][]*db.TaskPlanRow, error) {
					if entered != nil {
						entered()
					}
					rows, err := database.StartedTaskPlansForTodos(c, ids)
					if err != nil {
						return nil, err
					}
					out := map[string][]*db.TaskPlanRow{"todo_live": {}}
					for i := range rows {
						out["todo_live"] = append(out["todo_live"], &rows[i])
					}
					return out, nil
				})
				return err
			},
		},
	} {
		traytell.Invalidate()
		entered := make(chan struct{})
		var enteredOnce sync.Once
		bgWaitWG.Add(1)
		go func() {
			defer bgWaitWG.Done()
			_ = tc.read(db.Background(bgReqCtx), func() { enteredOnce.Do(func() { close(entered) }) })
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: timed out waiting for background flight to enter DB", tc.name)
		}
		at := time.Now()
		if err := tc.read(ctx, nil); err != nil {
			t.Fatalf("%s: foreground read failed while :bg saturated: %v", tc.name, err)
		}
		if d := time.Since(at); d > 2*time.Second {
			t.Fatalf("%s: foreground read took %v while :bg saturated, want <2s", tc.name, d)
		}
	}

	// Phase 3: clear prior trays, mutate a to-do and trigger a fresh live tray round while :bg stays saturated.
	// tellTrays and the feed tray read must stay on :fg and finish promptly instead of blocking behind :bg.
	hub.mu.Lock()
	hub.trays = nil
	hub.mu.Unlock()
	for len(hub.trayNotify) > 0 {
		<-hub.trayNotify
	}
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/todos", strings.NewReader(`{"title":"Urgent tray check","origin":"main-chat","plan_id":"plan_live"}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set(assistant.RoleHeader, "full")
	createRec := httptest.NewRecorder()
	svc.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK && createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/todos = %d: %s", createRec.Code, createRec.Body.String())
	}
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req3.Header.Set(assistant.RoleHeader, "full")
	rec3 := httptest.NewRecorder()
	svc.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("phase 3 GET /api/v1/todos = %d: %s", rec3.Code, rec3.Body.String())
	}

	trayStart := time.Now()
	_ = hub.waitTray(t, "main-chat", 3*time.Second)
	if d := time.Since(trayStart); d > 3*time.Second {
		t.Fatalf("live tray round took %v while :bg saturated, want <3s", d)
	}

	feedStart := time.Now()
	feedReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/main-chat/feed", nil)
	feedReq.Header.Set(assistant.RoleHeader, "full")
	feedRec := httptest.NewRecorder()
	svc.ServeHTTP(feedRec, feedReq)
	if feedRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant/conversations/main-chat/feed = %d: %s", feedRec.Code, feedRec.Body.String())
	}
	if d := time.Since(feedStart); d > 2*time.Second {
		t.Fatalf("feed tray read waited %v behind saturated :bg pool, want <2s", d)
	}

	releaseHolds()
	heldWG.Wait()
	close(holdErrs)
	for err := range holdErrs {
		if err != nil {
			t.Fatalf("background hold transaction failed: %v", err)
		}
	}
	select {
	case err := <-bgDone:
		if err != nil {
			t.Fatalf("background OverviewDigestInput failed after the pool was released: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("background OverviewDigestInput did not finish after the pool was released")
	}
	cancelBGReq()
	bgWaitWG.Wait()
}
