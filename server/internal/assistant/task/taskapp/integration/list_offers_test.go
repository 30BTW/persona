package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/proto"
)

// offersWorkedOut counts how often a decision's execution offer is worked out: each time reads its Agent's custody once,
// and how many list builds the state batch reads make. Custody is counted per machine and session so one decision cannot
// be worked twice while another is skipped and the total still looks right.
type offersWorkedOut struct {
	*repositorystore.Store
	builds    atomic.Int32
	custodyMu sync.Mutex
	custody   map[string]int
}

func (o *offersWorkedOut) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	if _, ok := todolist.InputsFromContext(ctx); ok {
		o.builds.Add(1)
	}
	return o.Store.ListTodoStateChanges(ctx, ids, known)
}

func (o *offersWorkedOut) Custody(ctx context.Context, machine, session string) (*db.CustodyRow, error) {
	o.custodyMu.Lock()
	o.custody[machine+"\x00"+session]++
	o.custodyMu.Unlock()
	return o.Store.Custody(ctx, machine, session)
}

func (o *offersWorkedOut) resetCustody() {
	o.custodyMu.Lock()
	clear(o.custody)
	o.custodyMu.Unlock()
}

func (o *offersWorkedOut) custodyCount() int {
	o.custodyMu.Lock()
	defer o.custodyMu.Unlock()
	n := 0
	for _, calls := range o.custody {
		n += calls
	}
	return n
}

// offeringTasks is a manager with n tasks whose first ones wait for the owner's decision, each with an option that
// offers execution. touch writes a row as another program would, which the manager learns from the database alone;
// dispatch records that each of them was last dispatched in a role, which a start would then take.
type offeringTasks struct {
	svc      *assistant.Service
	store    *offersWorkedOut
	touch    func()
	dispatch func()
}

func newOfferingTasks(t testing.TB, n, decisions int) offeringTasks {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(ctx, dsn, db.ManagerSet)
	must(err)
	t.Cleanup(d.Close)
	must(d.TruncateForTest(ctx))
	store := &offersWorkedOut{Store: repositorystore.New(d), custody: map[string]int{}} // it also gives d the rules a review is written by
	other, err := pgx.Connect(ctx, dsn)
	must(err)
	t.Cleanup(func() { _ = other.Close(context.WithoutCancel(ctx)) })
	must(d.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "conv1"}))
	must(d.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{Profiles: []models.ModelProfile{{ID: "example", Name: "Example", DefaultRole: "dev",
		Tiers: map[string]models.ModelTier{"dev": {Launcher: "claude", Model: "m", PermissionMode: proto.ModeDefault}}}}}))
	must(d.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "example"}))
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	asks, sessions := map[string]any{}, []proto.Session{}
	for i := range n {
		id, session := fmt.Sprintf("todo_%d", i), fmt.Sprintf("worker-%d", i)
		must(d.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Example task", ItemType: db.ItemTypeTask, Origin: "conv1", CreatedAt: at, UpdatedAt: at}))
		if i >= decisions {
			continue
		}
		must(d.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "conv1", DoneWhen: []string{"It works"}, State: "needs_user",
			Reviews: json.RawMessage(fmt.Sprintf(`[{"at":%q,"verdict":"needs_user"}]`, at.Format(time.RFC3339Nano))), UpdatedAt: at}))
		_, err := d.LinkTodoAgentOfDoneTask(ctx, id, "box", session, "Worker", "/code/app", "claude", "", "", "", at)
		must(err)
		must(d.PutCustody(ctx, db.CustodyRow{ChildMachine: "box", ChildSession: session, ParentKind: db.CustodyParentConversation, ParentSession: "conv1", TodoID: id,
			ResolvedLaunch: json.RawMessage(`{"machine_id":"box","runtime":"claude","launcher":"claude","capability":"readonly","preset":"dev"}`)}))
		sessions = append(sessions, proto.Session{SessionID: session, MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app", PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: at})
		asks[id] = map[string]any{"no_card": true, "machine_id": "server", "session_id": "conv1", "asked_at": at.Format(time.RFC3339Nano), "conclusion": true, "outcome": "decide",
			"headline": "Choose the next step", "reason": "A fix is needed", "recommend": "Repair", "why_owner": "irreversible", "options": []map[string]any{
				{"label": "Repair", "leads_to": "Edit the code", "grants_execute": true, "execution_permission": map[string]any{"mode": proto.ModeDefault, "source": "agent", "allowed_modes": []string{}, "workspace": "/code/app"}},
				{"label": "Look", "leads_to": "Keep reading"}}}
	}
	must(d.PutSetting(ctx, "assistant.acceptance", asks))
	hub := newPermTestHub(proto.Launcher{Name: "claude", Agent: "claude"}, proto.Launcher{Name: "codex", Agent: "codex"})
	hub.setSessions("box", sessions...)
	hub.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/server"})
	svc := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(svc.Close)
	return offeringTasks{svc: svc, store: store, dispatch: func() {
		t.Helper()
		for i := range decisions {
			must(d.PutModelRouting(ctx, db.ModelRoutingRow{At: at, TodoID: fmt.Sprintf("todo_%d", i), SessionID: fmt.Sprintf("worker-%d", i), ProfileID: "example",
				Active: true, Tier: "dev", Of: 1, Launcher: "claude", Model: "m", Detail: json.RawMessage(`{}`)}))
		}
	}, touch: func() {
		t.Helper()
		_, err := other.Exec(ctx, `UPDATE todos SET title = title WHERE id = 'todo_0'`)
		must(err)
	}}
}

var offeringLists = []string{"/api/v1/tasks?filter=active&limit=200&cards=waiting", "/api/v1/todos", "/api/v1/modules/task-workspace/board"}

// taskWorkspaceBuiltIn reports whether this build contains the task-workspace module.
func taskWorkspaceBuiltIn() bool {
	return slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == "task-workspace" })
}

// A list that checks what it kept and then builds anew works out each decision's offer once, whichever of the three
// lists it is and whether a row or the offer itself changed; the offer it shows is the one the decision has now.
func TestListsWorkOutAnOfferOnce(t *testing.T) {
	for _, list := range offeringLists {
		t.Run(list, func(t *testing.T) {
			if strings.HasPrefix(list, "/api/v1/modules/") && !taskWorkspaceBuiltIn() {
				t.Skip("the task-workspace module is not compiled into this build")
			}
			tasks := newOfferingTasks(t, 2, 2)
			read := func(path string) []string {
				t.Helper()
				var answer any
				if err := json.Unmarshal(permHTTP(t, tasks.svc, http.MethodGet, path, nil, "", http.StatusOK), &answer); err != nil {
					t.Fatal(err)
				}
				var offers []string
				offersIn(answer, &offers)
				slices.Sort(offers)
				return slices.Compact(offers) // a list may tell a decision in two places
			}
			var before []string
			for _, step := range []struct {
				what    string
				change  func()
				changed bool
				builds  int32
			}{
				{"the first list", func() {}, true, 1},
				{"the list as it was", func() {}, false, 0},
				{"another program wrote a row", tasks.touch, false, 1},
				{"the offer changed", tasks.dispatch, true, 1},
			} {
				step.change()
				tasks.store.builds.Store(0)
				tasks.store.custodyMu.Lock()
				for k := range tasks.store.custody {
					delete(tasks.store.custody, k)
				}
				tasks.store.custodyMu.Unlock()
				offers := read(list)
				tasks.store.custodyMu.Lock()
				custody := make(map[string]int, len(tasks.store.custody))
				for k, n := range tasks.store.custody {
					custody[k] = n
				}
				tasks.store.custodyMu.Unlock()
				if total := custody["box\x00worker-0"] + custody["box\x00worker-1"]; total != 2 || len(custody) != 2 {
					t.Errorf("%s: custody calls %v, want one for box/worker-0 and one for box/worker-1", step.what, custody)
				}
				if n := tasks.store.builds.Load(); n != step.builds {
					t.Errorf("%s: %d lists were built, want %d", step.what, n, step.builds)
				}
				if len(offers) == 0 || slices.Equal(offers, before) == step.changed {
					t.Errorf("%s: offers %q after %q, want some, and changed: %v", step.what, offers, before, step.changed)
				}
				before = offers
			}
			alone := append(read("/api/v1/todos/todo_0"), read("/api/v1/todos/todo_1")...)
			slices.Sort(alone)
			if alone = slices.Compact(alone); !slices.Equal(before, alone) {
				t.Errorf("the list offers %q, the tasks alone %q", before, alone)
			}
		})
	}
}

// offersIn adds the execution offers of the decisions in answer to offers.
func offersIn(answer any, offers *[]string) {
	switch v := answer.(type) {
	case []any:
		for _, item := range v {
			offersIn(item, offers)
		}
	case map[string]any:
		for key, item := range v {
			if key == "execution_permission" {
				*offers = append(*offers, fmt.Sprint(item))
			}
			offersIn(item, offers)
		}
	}
}
