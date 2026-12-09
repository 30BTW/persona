package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Exercise the same ID on two Managers before any list or owner lookup, including a replacement waiting for its snapshot.
func TestTasksGAMixedManagerColdReads(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	routes := h.routes()
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	const aID, bID = assistantwire.AssistantID, "m-0b0b0b"
	tokenA, tokenB := busToken(t, h, aID, "Personal"), busToken(t, h, bID, "Team")
	connect := func(id, token string, caps ...string) *rawBus {
		t.Helper()
		peer := dialRawBusWith(t, srv, token, func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case extwire.MethodAuthorize:
				if id == bID {
					return extwire.Authorized{OK: true, Extension: "task-reader", Scopes: []string{extwire.ScopeTodosRead}}, nil
				}
				return extwire.Authorized{}, nil
			case assistantwire.MethodHTTP:
				var req assistantwire.HTTPRequest
				if err := json.Unmarshal(params, &req); err != nil {
					return nil, err
				}
				if req.Method != http.MethodGet || (req.Path != "/api/v1/tasks/same" && req.Path != "/api/v1/todos/same") {
					return nil, fmt.Errorf("unexpected detail request: %s %s", req.Method, req.Path)
				}
				body, err := json.Marshal(map[string]string{"manager": id, "path": req.Path})
				return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}, err
			default:
				return nil, nil
			}
		})
		caps = append([]string{assistantwire.CapabilityConfigOwn}, caps...)
		if err := peer.call(assistantwire.MethodHello, map[string]any{"id": id, "capabilities": caps}, nil); err != nil {
			t.Fatal(err)
		}
		return peer
	}
	snapshot := func(peer *rawBus, epoch string, enabled bool) {
		t.Helper()
		if err := peer.call(assistantwire.MethodSnapshot, assistantwire.Snapshot{Epoch: epoch, Seq: 1, TasksKernel: enabled}, nil); err != nil {
			t.Fatal(err)
		}
	}
	readCaps := []string{assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes}
	snapshot(connect(aID, tokenA, readCaps...), "new-a", true)
	snapshot(connect(bID, tokenB), "old-b", false)

	const core, legacy = "/api/v1/tasks/same", "/api/v1/todos/same"
	read := func(t *testing.T, path, manager string) {
		t.Helper()
		status, body := call(t, routes, http.MethodGet, path+"?manager="+manager, h.cfg.Token, "")
		if status != http.StatusOK || body["manager"] != manager || body["path"] != path {
			t.Fatalf("GET %s for %s: HTTP %d %v", path, manager, status, body)
		}
	}
	refused := func(t *testing.T, manager, token string, wantStatus int, wantCode string) {
		t.Helper()
		status, body := call(t, routes, http.MethodGet, core+"?manager="+manager, token, "")
		if status != wantStatus || body["code"] != wantCode {
			t.Fatalf("GET %s for %s: HTTP %d %v, want %d %s", core, manager, status, body, wantStatus, wantCode)
		}
	}
	t.Run("A has Core Tasks and B serves the legacy detail", func(t *testing.T) {
		read(t, core, aID)
		read(t, legacy, bID)
		refused(t, bID, h.cfg.Token, http.StatusConflict, "tasks_contracts_unavailable")
	})
	t.Run("B's extension cannot read A's task", func(t *testing.T) {
		refused(t, aID, extTokenPrefix+"bx-token", http.StatusForbidden, "other_manager")
	})
	b := connect(bID, tokenB, readCaps...)
	t.Run("B has announced routes but has yet to send its snapshot", func(t *testing.T) {
		refused(t, bID, h.cfg.Token, http.StatusConflict, "tasks_contracts_unavailable")
	})
	snapshot(b, "new-b", true)
	t.Run("both Managers serve the same ID in their own scope", func(t *testing.T) {
		read(t, core, bID)
		read(t, core, aID)
	})
	if err := b.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "B offline", func() bool { return h.busConnOf(bID) == nil })
	t.Run("B offline with A still available", func(t *testing.T) {
		refused(t, bID, h.cfg.Token, http.StatusServiceUnavailable, "assistant_offline")
		read(t, core, aID)
	})
}

func TestTasksGASettingsConflictEnvelope(t *testing.T) {
	const id = assistantwire.AssistantID
	const saved = `{"integrations_v2":false,"todos_v2":false,"tasks_kernel":false,"timezone":"UTC","main":"current-main"}`
	store := &settingsStore{vals: map[string][]byte{
		"assistant":         []byte(saved),
		"assistant.origins": []byte(`{"another-conversation":{"origin":"user","ext":"example-extension"}}`),
	}}
	bus := &tasksGASettingsHub{permissionTestHub: permissionTestHub{assistantLink{newTestHub(t)}}}
	svc := assistant.New(assistant.Options{ID: id, Hub: bus, Store: func() assistant.Store { return store }})
	request := func(method, patch string, lang i18n.Lang) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/assistant", strings.NewReader(patch)).WithContext(t.Context())
		r.Header.Set(ManagerHeader, id)
		r.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(langRecorder{w, lang}, r)
		return w
	}
	t.Run("GET advertises both flags even when stored off", func(t *testing.T) {
		w := request(http.MethodGet, "", i18n.En)
		var view struct {
			TodosV2     bool `json:"todos_v2"`
			TasksKernel bool `json:"tasks_kernel"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || w.Code != http.StatusOK || !view.TodosV2 || !view.TasksKernel {
			t.Fatalf("GET: HTTP %d, flags %+v, decode %v", w.Code, view, err)
		}
	})
	for _, tc := range []struct{ name, patch, code string }{
		{"Integrations off before CAS", `"integrations_v2":false,"expected_integrations_v2":false,"todos_v2":true,"expected_todos_v2":false`, "integrations_v2_graduated"},
		{"Integrations stale", `"integrations_v2":true,"expected_integrations_v2":false`, "configuration_conflict"},
		{"To-dos off", `"todos_v2":false`, "todos_v2_graduated"},
		{"Task Kernel off", `"tasks_kernel":false`, "tasks_kernel_graduated"},
		{"To-dos off before CAS", `"todos_v2":false,"expected_todos_v2":false,"tasks_kernel":true,"expected_tasks_kernel":false`, "todos_v2_graduated"},
		{"Task Kernel off before CAS", `"tasks_kernel":false,"expected_tasks_kernel":false,"todos_v2":true,"expected_todos_v2":false`, "tasks_kernel_graduated"},
		{"To-dos stale", `"todos_v2":true,"expected_todos_v2":false`, "configuration_conflict"},
		{"Task Kernel stale", `"tasks_kernel":true,"expected_tasks_kernel":false`, "configuration_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch := `{` + tc.patch + `,"launcher":"claude","main":"another-conversation","timezone":"Asia/Tokyo"}`
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				w := request(http.MethodPut, patch, lang)
				var failure struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil || w.Code != http.StatusConflict || failure.Code != tc.code || failure.Error == "" {
					t.Fatalf("%s: HTTP %d %s, want 409 with code %q and an error message (decode: %v)", lang, w.Code, w.Body, tc.code, err)
				}
				if strings.HasSuffix(tc.code, "_graduated") {
					key := "assistant-profile." + tc.code
					if want := i18n.T(lang, key); want == key || failure.Error != want {
						t.Errorf("%s error = %q, want %q", lang, failure.Error, want)
					}
				}
			}
		})
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.puts != 0 || string(store.vals["assistant"]) != saved || bus.broadcasts.Load() != 0 || bus.snapshots.Load() != 0 {
		t.Fatalf("rejected patches made %d writes, %d broadcasts and %d snapshots", store.puts, bus.broadcasts.Load(), bus.snapshots.Load())
	}
}

type tasksGASettingsHub struct {
	permissionTestHub
	broadcasts, snapshots atomic.Int32
}

func (h *tasksGASettingsHub) Broadcast(context.Context, assistantwire.Broadcast) {
	h.broadcasts.Add(1)
}

func (h *tasksGASettingsHub) Snapshot(context.Context, assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	h.snapshots.Add(1)
	return assistantwire.SnapshotResult{}, nil
}
