package modruntime_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

type statusModule struct{}

func (statusModule) Info() modapi.Info {
	return modapi.Info{ID: "status-test", API: modapi.API, Origin: modapi.OriginBuiltin,
		Feature: "module.status-test", HotReload: true}
}
func (statusModule) Register(modapi.Host) error { return nil }

func TestManagerStatusFollowsPublishedModuleSwitch(t *testing.T) {
	const manager = "status-manager"
	statuses := make(chan assistantwire.ManagerStatus, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				return assistantwire.ManagerStatusHello{LiveManagerStatus: true}, nil
			}
			return nil, nil
		}
		peer.OnEvent = func(event string, data json.RawMessage) {
			if event == assistantwire.EventManagerStatus {
				var status assistantwire.ManagerStatus
				if json.Unmarshal(data, &status) == nil {
					statuses <- status
				}
			}
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	defer server.Close()

	b := assistant.NewBusHub(assistant.BusOptions{ID: manager, Hub: server.URL, Token: "test"})
	st := &platformtest.MemStore{}
	s := assistant.New(assistant.Options{ID: manager, Hub: b, Store: func() assistant.Store { return st },
		Modules: []modapi.Module{statusModule{}}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = b.Serve(ctx, s)
	}()
	defer func() { cancel(); <-done }()
	read := func(want bool) assistantwire.ManagerStatus {
		t.Helper()
		select {
		case got := <-statuses:
			if got.PendingRestart || len(got.Capabilities) == 0 ||
				!slices.Contains(got.ModuleFeatures, "modules") || slices.Contains(got.ModuleFeatures, "module.status-test") != want {
				t.Fatalf("manager.status = %+v, want enabled %t", got, want)
			}
			return got
		case <-ctx.Done():
			t.Fatal("timed out waiting for manager.status")
			return assistantwire.ManagerStatus{}
		}
	}
	before := read(true)
	req := httptest.NewRequest(http.MethodPut, assistantwire.ModulesPath, strings.NewReader(`{"module":"status-test","state":"disabled"}`))
	req.Header.Set(assistantwire.ManagerHeader, manager)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT modules = %d %s", w.Code, w.Body)
	}
	after := read(false)
	if !slices.Equal(before.Capabilities, after.Capabilities) {
		t.Fatalf("module flag changed unrelated capabilities: before %v, after %v", before.Capabilities, after.Capabilities)
	}
}

func TestCapabilityCatalogFollowsPublishedModuleSwitch(t *testing.T) {
	const manager = "status-manager"
	st := &platformtest.MemStore{}
	s := assistant.New(assistant.Options{ID: manager, Store: func() assistant.Store { return st },
		Modules: []modapi.Module{statusModule{}}})
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, manager)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
		}
		return w
	}
	check := func(on bool, want assistantwire.CapabilityState) {
		t.Helper()
		path := assistantwire.CapabilitiesCatalogPath + "/builtin_module/status-test"
		var detail assistantwire.CapabilityDetail
		if err := json.Unmarshal(request(http.MethodGet, path, "").Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		lifecycle := detail.Item.ModuleLifecycle
		if lifecycle == nil || lifecycle.ModuleID != "status-test" || !lifecycle.Compiled || !lifecycle.HotReload ||
			lifecycle.Enabled != on || lifecycle.Loaded != on || lifecycle.RestartRequired ||
			detail.Item.Availability.State != want {
			t.Fatalf("catalog availability = %s, lifecycle = %+v, want %s and enabled/loaded %t",
				detail.Item.Availability.State, lifecycle, want, on)
		}
	}
	check(true, assistantwire.CapabilityStateAvailable)
	request(http.MethodPut, assistantwire.ModulesPath, `{"module":"status-test","state":"disabled"}`)
	check(false, assistantwire.CapabilityStateModuleOff)
	request(http.MethodPut, assistantwire.ModulesPath, `{"module":"status-test","state":"enabled"}`)
	check(true, assistantwire.CapabilityStateAvailable)
}
