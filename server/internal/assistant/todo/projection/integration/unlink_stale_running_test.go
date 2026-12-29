package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

type unlinkHub struct {
	mu       sync.Mutex
	sessions []proto.Session
}

func (*unlinkHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Assistant: assistant.Placement{MachineID: "box", Machines: []string{"box"}}}, nil
}

func (h *unlinkHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method != assistantwire.DeviceSessionsList {
		return json.RawMessage(`{}`), nil
	}
	h.mu.Lock()
	list := append([]proto.Session(nil), h.sessions...)
	h.mu.Unlock()
	return json.Marshal(map[string]any{"sessions": list})
}

func (*unlinkHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*unlinkHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*unlinkHub) Tell(string, any) error                         { return nil }
func (*unlinkHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*unlinkHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*unlinkHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*unlinkHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func httpJSON(t *testing.T, svc *assistant.Service, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	res := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	svc.ServeHTTP(res, req)
	return res
}

func openUnlinkPostgres(t *testing.T) (*db.DB, *assistant.Service, *unlinkHub) {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	d, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(statestore.Machine{})
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	hub := &unlinkHub{sessions: []proto.Session{
		{MachineID: "box", SessionID: "run-1", Title: "Worker 1", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now, StateSince: now},
		{MachineID: "box", SessionID: "run-2", Title: "Worker 2", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now, StateSince: now},
	}}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return d }, Modules: []modapi.Module{}})
	return d, svc, hub
}

func readTodoRow(t *testing.T, svc *assistant.Service, id string) (assistantwire.TodoSummary, assistantwire.TodoCounts, int64) {
	t.Helper()
	res := httpJSON(t, svc, http.MethodGet, todos, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", todos, res.Code, res.Body)
	}
	var list struct {
		Todos []struct {
			ID            string                    `json:"id"`
			StateRevision int64                     `json:"state_revision"`
			View          assistantwire.TodoSummary `json:"view"`
		} `json:"todos"`
		Counts assistantwire.TodoCounts `json:"counts"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, row := range list.Todos {
		if row.ID == id {
			detail := httpJSON(t, svc, http.MethodGet, todos+"/"+id, nil)
			if detail.Code != http.StatusOK {
				t.Fatalf("GET %s/%s = %d: %s", todos, id, detail.Code, detail.Body)
			}
			var one struct {
				Todo struct {
					StateRevision int64                     `json:"state_revision"`
					View          assistantwire.TodoSummary `json:"view"`
				} `json:"todo"`
			}
			if err := json.Unmarshal(detail.Body.Bytes(), &one); err != nil {
				t.Fatal(err)
			}
			if one.Todo.View.Phase != row.View.Phase || one.Todo.View.Reason != row.View.Reason || one.Todo.StateRevision != row.StateRevision {
				t.Fatalf("detail %+v (rev=%d) != list %+v (rev=%d)", one.Todo.View, one.Todo.StateRevision, row.View, row.StateRevision)
			}
			return row.View, list.Counts, row.StateRevision
		}
	}
	t.Fatalf("todo %s not found in list", id)
	return assistantwire.TodoSummary{}, assistantwire.TodoCounts{}, 0
}

func readTodoView(t *testing.T, svc *assistant.Service, id string) (assistantwire.TodoSummary, assistantwire.TodoCounts) {
	t.Helper()
	view, counts, _ := readTodoRow(t, svc, id)
	return view, counts
}

func createTodoHTTP(t *testing.T, svc *assistant.Service, title string) string {
	t.Helper()
	res := httpJSON(t, svc, http.MethodPost, todos, map[string]any{"title": title})
	if res.Code != http.StatusOK && res.Code != http.StatusCreated {
		t.Fatalf("create todo = %d: %s", res.Code, res.Body)
	}
	var created struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil || created.Todo.ID == "" {
		t.Fatalf("decode created todo: %v %s", err, res.Body)
	}
	return created.Todo.ID
}

// TestUnlinkLastAgentConvergesAndLegacyStaleRunningFallsBack exercises both paths end-to-end
// against PostgreSQL over the HTTP API:
//  1. Fresh unlink of the last active Agent settles canonical execution_state from running to idle
//     and immediately clears working/agent_running on list, detail, and counts.
//  2. Multi-agent unlink keeps working/agent_running while another active Agent remains, and settles
//     only when the final active Agent is unlinked.
//  3. Unlinking a local Agent from a task with a live ExternalRun settles local execution_state to
//     idle so the ExternalRun keeps projecting working.
//  4. Legacy dirty rows (open + canonical execution_state=running + only dismissed Agents) fall back
//     out of working/agent_running on read even after a fresh service restart (both unsupervised and
//     supervised).
func TestUnlinkLastAgentConvergesAndLegacyStaleRunningFallsBack(t *testing.T) {
	d, svc, hub := openUnlinkPostgres(t)
	ctx := t.Context()

	t.Run("fresh unlink of single agent settles canonical state and view", func(t *testing.T) {
		id := createTodoHTTP(t, svc, "Unlink single agent")
		if res := httpJSON(t, svc, http.MethodPut, todos+"/"+id+"/agents/box/run-1", nil); res.Code != http.StatusOK {
			t.Fatalf("link run-1 = %d: %s", res.Code, res.Body)
		}
		if view, counts := readTodoView(t, svc, id); view.Phase != assistantwire.TodoPhaseWorking || view.Reason != assistantwire.TodoReasonAgentRunning || counts.InProgress != 1 {
			t.Fatalf("before unlink = %+v counts=%+v, want working/agent_running InProgress=1", view, counts)
		}
		before, err := d.ReadTodoState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if before.State.ExecutionState != "running" {
			t.Fatalf("canonical before unlink = %+v, want running", before.State)
		}

		if res := httpJSON(t, svc, http.MethodDelete, todos+"/"+id+"/agents/box/run-1", nil); res.Code != http.StatusOK {
			t.Fatalf("unlink run-1 = %d: %s", res.Code, res.Body)
		}
		after, err := d.ReadTodoState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if after.State.Lifecycle != "open" || after.State.ExecutionState != "idle" || after.State.RunEpoch != before.State.RunEpoch {
			t.Fatalf("canonical after unlink = %+v, want open/idle with run_epoch=%d", after.State, before.State.RunEpoch)
		}
		view, counts, rev := readTodoRow(t, svc, id)
		if view.Phase != assistantwire.TodoPhaseTodo || view.Reason != assistantwire.TodoReasonRest || counts.InProgress != 0 {
			t.Fatalf("after unlink = %+v counts=%+v, want todo/rest InProgress=0", view, counts)
		}
		if rev != after.StateRevision() {
			t.Fatalf("wire state_revision = %d, want DB revision %d", rev, after.StateRevision())
		}
		// Clients reading state_revision from GET after unlink must succeed on an expected_version CAS PATCH.
		if res := httpJSON(t, svc, http.MethodPatch, todos+"/"+id, map[string]any{
			"title":            "Renamed after unlink",
			"expected_version": rev,
		}); res.Code != http.StatusOK {
			t.Fatalf("PATCH with expected_version=%d after unlink = %d: %s", rev, res.Code, res.Body)
		}
	})

	t.Run("multi-agent stays working until last active agent is unlinked", func(t *testing.T) {
		id := createTodoHTTP(t, svc, "Multi-agent unlink")
		if res := httpJSON(t, svc, http.MethodPut, todos+"/"+id+"/agents/box/run-1", nil); res.Code != http.StatusOK {
			t.Fatalf("link run-1 = %d: %s", res.Code, res.Body)
		}
		if res := httpJSON(t, svc, http.MethodPut, todos+"/"+id+"/agents/box/run-2", nil); res.Code != http.StatusOK {
			t.Fatalf("link run-2 = %d: %s", res.Code, res.Body)
		}
		if res := httpJSON(t, svc, http.MethodDelete, todos+"/"+id+"/agents/box/run-1", nil); res.Code != http.StatusOK {
			t.Fatalf("unlink run-1 = %d: %s", res.Code, res.Body)
		}
		if st, err := d.ReadTodoState(ctx, id); err != nil || st.State.ExecutionState != "running" {
			t.Fatalf("state after first unlink = %+v err=%v, want running", st.State, err)
		}
		if view, counts := readTodoView(t, svc, id); view.Phase != assistantwire.TodoPhaseWorking || view.Reason != assistantwire.TodoReasonAgentRunning || counts.InProgress != 1 {
			t.Fatalf("view after first unlink = %+v counts=%+v, want working/agent_running InProgress=1", view, counts)
		}

		if res := httpJSON(t, svc, http.MethodDelete, todos+"/"+id+"/agents/box/run-2", nil); res.Code != http.StatusOK {
			t.Fatalf("unlink run-2 = %d: %s", res.Code, res.Body)
		}
		if st, err := d.ReadTodoState(ctx, id); err != nil || st.State.ExecutionState != "idle" {
			t.Fatalf("state after second unlink = %+v err=%v, want idle", st.State, err)
		}
		if view, counts := readTodoView(t, svc, id); view.Phase != assistantwire.TodoPhaseTodo || view.Reason != assistantwire.TodoReasonRest || counts.InProgress != 0 {
			t.Fatalf("view after second unlink = %+v counts=%+v, want todo/rest InProgress=0", view, counts)
		}
	})

	t.Run("external run keeps working after local agent unlink", func(t *testing.T) {
		id := createTodoHTTP(t, svc, "External run task")
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if res := httpJSON(t, svc, http.MethodPut, todos+"/"+id+"/external-run", map[string]any{
			"source":     "workflow",
			"run_id":     "ext-1",
			"status":     "running",
			"summary":    "Pipeline running",
			"updated_at": now,
		}); res.Code != http.StatusOK {
			t.Fatalf("bind external run = %d: %s", res.Code, res.Body)
		}
		if res := httpJSON(t, svc, http.MethodPut, todos+"/"+id+"/agents/box/run-1", nil); res.Code != http.StatusOK {
			t.Fatalf("link run-1 = %d: %s", res.Code, res.Body)
		}
		if res := httpJSON(t, svc, http.MethodDelete, todos+"/"+id+"/agents/box/run-1", nil); res.Code != http.StatusOK {
			t.Fatalf("unlink run-1 = %d: %s", res.Code, res.Body)
		}
		if st, err := d.ReadTodoState(ctx, id); err != nil || st.State.ExecutionState != "idle" {
			t.Fatalf("local canonical state after unlink = %+v err=%v, want idle", st.State, err)
		}
		if view, _ := readTodoView(t, svc, id); view.Phase != assistantwire.TodoPhaseWorking {
			t.Fatalf("external run after local unlink = %+v, want working", view)
		}
		if res := httpJSON(t, svc, http.MethodDelete, todos+"/"+id+"/external-run", nil); res.Code != http.StatusOK {
			t.Fatalf("clear external run = %d: %s", res.Code, res.Body)
		}
		if view, counts := readTodoView(t, svc, id); view.Phase != assistantwire.TodoPhaseTodo || view.Reason != assistantwire.TodoReasonRest || counts.InProgress != 0 {
			t.Fatalf("after clearing external run = %+v counts=%+v, want todo/rest InProgress=0", view, counts)
		}
	})

	t.Run("legacy dirty DB rows with dismissed agents fall back out of working", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			supervised bool
		}{
			{"unsupervised", false},
			{"supervised", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				id := createTodoHTTP(t, svc, "Legacy dirty "+tc.name)
				if res := httpJSON(t, svc, http.MethodPut, todos+"/"+id+"/agents/box/run-1", nil); res.Code != http.StatusOK {
					t.Fatalf("link run-1 = %d: %s", res.Code, res.Body)
				}
				if tc.supervised {
					if err := d.PutTodoSupervision(ctx, db.TodoSupervisionRow{
						TodoID:     id,
						Supervisor: "conv_main",
						State:      "working",
						UpdatedAt:  time.Now().UTC(),
					}); err != nil {
						t.Fatal(err)
					}
				}
				if res := httpJSON(t, svc, http.MethodDelete, todos+"/"+id+"/agents/box/run-1", nil); res.Code != http.StatusOK {
					t.Fatalf("unlink run-1 = %d: %s", res.Code, res.Body)
				}
				// Re-introduce the legacy dirty state left behind by older managers:
				// open + canonical execution_state=running while only a dismissed todo_agents row exists.
				if err := d.StartTodoWork(ctx, id); err != nil {
					t.Fatal(err)
				}
				st, err := d.ReadTodoState(ctx, id)
				if err != nil || st.State.ExecutionState != "running" {
					t.Fatalf("seeded dirty state = %+v err=%v, want running", st.State, err)
				}

				// Restart service to verify reload from PostgreSQL preserves HasDismissedAgents on both /todos and /directions/tree.
				fresh := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return d }, Modules: []modapi.Module{}})
				view, counts := readTodoView(t, fresh, id)
				if view.Phase != assistantwire.TodoPhaseTodo || view.Reason != assistantwire.TodoReasonRest {
					t.Fatalf("legacy dirty (%s) view = %+v, want todo/rest", tc.name, view)
				}
				if counts.InProgress != 0 {
					t.Fatalf("legacy dirty (%s) counts = %+v, want InProgress=0", tc.name, counts)
				}
				treeRes := httpJSON(t, fresh, http.MethodGet, "/api/v1/assistant/directions/tree", nil)
				if treeRes.Code != http.StatusOK {
					t.Fatalf("GET directions/tree = %d: %s", treeRes.Code, treeRes.Body)
				}
				var tree struct {
					Directions []struct {
						Tasks []struct {
							ID    string `json:"id"`
							State string `json:"state"`
						} `json:"tasks"`
					} `json:"directions"`
				}
				if err := json.Unmarshal(treeRes.Body.Bytes(), &tree); err != nil {
					t.Fatal(err)
				}
				for _, dir := range tree.Directions {
					for _, tk := range dir.Tasks {
						if tk.ID == id && tk.State != "planned" {
							t.Fatalf("legacy dirty (%s) direction tree state = %q, want planned", tc.name, tk.State)
						}
					}
				}
			})
		}
	})
}
