package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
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

// The published Integrations graduation and the live To-dos CAS supply the HTTP contract for the Tasks cutover.
func TestTasksGASettingsConflictEnvelope(t *testing.T) {
	const id = assistantwire.AssistantID
	store := &settingsStore{vals: map[string][]byte{
		"assistant": []byte(`{"integrations_v2":false,"todos_v2":true,"timezone":"UTC","main":"current-main"}`),
	}}
	var broadcasts int
	bus := settingsRecordingHub{permissionTestHub{assistantLink{newTestHub(t)}}, func(assistantwire.SettingsChangedEvent) { broadcasts++ }}
	svc := assistant.New(assistant.Options{ID: id, Hub: bus, Store: func() assistant.Store { return store }})
	for _, tc := range []struct{ name, patch, code string }{
		{"graduated off wins over stale expectation", `{"integrations_v2":false,"expected_integrations_v2":false,"launcher":"codex","main":"another-conversation","timezone":"Asia/Tokyo"}`, "integrations_v2_graduated"},
		{"stale graduated setting", `{"integrations_v2":true,"expected_integrations_v2":false,"timezone":"Asia/Tokyo"}`, "configuration_conflict"},
		{"stale To-dos setting", `{"todos_v2":true,"expected_todos_v2":false,"timezone":"Asia/Tokyo"}`, "configuration_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(tc.patch))
			r.Header.Set(ManagerHeader, id)
			r.Header.Set(assistantwire.RoleHeader, "full")
			w := httptest.NewRecorder()
			svc.ServeHTTP(w, r)
			var failure struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil || w.Code != http.StatusConflict || failure.Code != tc.code || failure.Error == "" {
				t.Fatalf("HTTP %d %s, want 409 with code %q and an error message (decode: %v)", w.Code, w.Body, tc.code, err)
			}
		})
	}
	if store.puts != 0 || broadcasts != 0 {
		t.Fatalf("rejected patches made %d writes and %d settings broadcasts", store.puts, broadcasts)
	}
}
