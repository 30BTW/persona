package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type reportedPublishEvent struct {
	event string
	list  assistantwire.FleetSessions
	patch assistantwire.FleetSessionsPatch
}

type reportedFleetHub struct {
	machine       string
	rows          []proto.Session
	sessionsPatch bool

	mu     sync.Mutex
	events []reportedPublishEvent
	notify chan struct{}
}

func (h *reportedFleetHub) Hello(context.Context) (assistantwire.Hello, error) {
	return assistantwire.Hello{
		Locale:             "en",
		IncompleteSessions: true,
		SessionsPatch:      h.sessionsPatch,
		Assistant:          assistantwire.Placement{MachineID: h.machine, Machines: []string{h.machine}},
	}, nil
}

func (h *reportedFleetHub) DeviceCall(_ context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices": []assistantwire.Device{{ID: h.machine, Name: h.machine, Home: "/home/u", Kind: "local", Online: true, Reachable: true}},
		})
	case assistantwire.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.rows})
	}
	return json.RawMessage(`{}`), nil
}

func (h *reportedFleetHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (h *reportedFleetHub) AppCall(context.Context, assistantwire.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *reportedFleetHub) NotifyRequest(context.Context, assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{OK: true}, nil
}
func (h *reportedFleetHub) Broadcast(context.Context, assistantwire.Broadcast) {}
func (h *reportedFleetHub) Snapshot(context.Context, assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	return assistantwire.SnapshotResult{}, nil
}
func (h *reportedFleetHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func (h *reportedFleetHub) Tell(event string, params any) error {
	if event != assistantwire.EventFleetSessions && event != assistantwire.EventFleetSessionsPatch {
		return nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	rec := reportedPublishEvent{event: event}
	if event == assistantwire.EventFleetSessions {
		if err := json.Unmarshal(raw, &rec.list); err != nil {
			return err
		}
	} else {
		if err := json.Unmarshal(raw, &rec.patch); err != nil {
			return err
		}
	}
	h.mu.Lock()
	h.events = append(h.events, rec)
	h.mu.Unlock()
	select {
	case h.notify <- struct{}{}:
	default:
	}
	return nil
}

func (h *reportedFleetHub) eventCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.events)
}

func (h *reportedFleetHub) waitRow(t *testing.T, sid, desc string, minEvents int, match func(proto.Session) bool) (proto.Session, reportedPublishEvent) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		h.mu.Lock()
		n := len(h.events)
		if n >= minEvents && n > 0 {
			last := h.events[n-1]
			var rows []proto.Session
			if last.event == assistantwire.EventFleetSessions {
				rows = last.list.Sessions
			} else if rawRow, ok := last.patch.Rows[wireids.SessionID(sid)]; ok {
				var decoded proto.Session
				if err := json.Unmarshal(rawRow, &decoded); err == nil {
					rows = []proto.Session{decoded}
				}
			}
			for _, row := range rows {
				if row.SessionID == sid && match(row) {
					h.mu.Unlock()
					return row, last
				}
			}
		}
		h.mu.Unlock()
		select {
		case <-h.notify:
		case <-timer.C:
			h.mu.Lock()
			evs := append([]reportedPublishEvent(nil), h.events...)
			h.mu.Unlock()
			t.Fatalf("timed out waiting for %s (%s): events=%d last=%+v", sid, desc, len(evs), evs)
		}
	}
}

type reportedFleetDevices struct {
	*devices.Devices
	machine string
	rows    []proto.Session
}

var _ ports.Devices = reportedFleetDevices{}

func (d reportedFleetDevices) Has(id string) bool                 { return id == d.machine }
func (d reportedFleetDevices) Canonical(id string) string         { return id }
func (d reportedFleetDevices) PhysicalAliases(id string) []string { return []string{id} }
func (d reportedFleetDevices) List() []devices.Summary {
	return []devices.Summary{{ID: d.machine, Name: d.machine, Home: "/home/u", Online: true, Reachable: true}}
}
func (d reportedFleetDevices) Summary(id string) (devices.Summary, bool) {
	v := d.List()[0]
	return v, id == v.ID
}
func (d reportedFleetDevices) Sessions(id string) ([]proto.Session, bool) {
	if id != d.machine {
		return nil, false
	}
	return append([]proto.Session(nil), d.rows...), true
}
func (d reportedFleetDevices) Session(id, sid string) (proto.Session, bool) {
	if id != d.machine {
		return proto.Session{}, false
	}
	for _, row := range d.rows {
		if row.SessionID == sid {
			return row, true
		}
	}
	return proto.Session{}, false
}

type reportedBatchStore struct {
	*platformtest.MemStore
}

func (s *reportedBatchStore) PutSettings(ctx context.Context, entries map[string]any) error {
	for k, v := range entries {
		if err := s.MemStore.PutSetting(ctx, k, v); err != nil {
			return err
		}
	}
	return nil
}

func TestReportedModelsSaveAndDeleteRepublishesFleetSessions(t *testing.T) {
	const machine = "mac"
	const launcherName = "team-gw"
	const modelID = "gateway/team-model-alpha-cc"
	const fakeAPIKey = "sk-test-reported-republish-key"

	reqModel := modelID
	rows := []proto.Session{
		{
			MachineID:      machine,
			SessionID:      "agent-settled",
			Cwd:            "/code/app",
			Status:         proto.StatusDone,
			State:          proto.StateIdle,
			Launcher:       launcherName,
			RequestedModel: &reqModel,
			Model:          "model-canonical-v1",
			Rev:            5,
		},
		{
			MachineID: machine,
			SessionID: "agent-other",
			Cwd:       "/code/other",
			Status:    proto.StatusDone,
			State:     proto.StateIdle,
			Launcher:  "other-gw",
			Rev:       5,
		},
	}

	hub := &reportedFleetHub{
		machine:       machine,
		rows:          rows,
		sessionsPatch: true,
		notify:        make(chan struct{}, 32),
	}
	devs := reportedFleetDevices{
		Devices: devices.New(devices.Options{}),
		machine: machine,
		rows:    rows,
	}
	store := &reportedBatchStore{MemStore: &platformtest.MemStore{}}
	s := assistant.New(assistant.Options{
		Hub:       hub,
		Devices:   devs,
		Store:     func() assistant.Store { return store },
		SecretKey: filepath.Join(t.TempDir(), "secret.key"),
		Modules:   []modapi.Module{},
	})

	callHTTP := func(method, path, body string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(t.Context())
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body.String())
		}
	}

	// Create a second managed launcher so team-gw is not the sole fallback provider when deleted later.
	callHTTP(http.MethodPost, "/api/v1/launchers", `{
		"name": "other-gw",
		"base_url": "https://other.example.com",
		"api_key": "`+fakeAPIKey+`",
		"model": "other-model",
		"models": [{"id": "other-model", "no_effort": false}]
	}`)

	// Create launcher without reported_model first.
	callHTTP(http.MethodPost, "/api/v1/launchers", `{
		"name": "`+launcherName+`",
		"base_url": "https://gateway.example.com",
		"api_key": "`+fakeAPIKey+`",
		"model": "`+modelID+`",
		"models": [{"id": "`+modelID+`", "no_effort": false}]
	}`)

	// Deliver initial settled sessions snapshot to hub.
	rawSessions, err := json.Marshal(assistantwire.DeviceSessions{MachineID: machine, Sessions: rows})
	if err != nil {
		t.Fatal(err)
	}
	s.NodeEvent(machine, "sessions.changed", rawSessions)
	row, _ := hub.waitRow(t, "agent-settled", "initial publish without reported_models", 1, func(r proto.Session) bool {
		return len(r.ReportedModels()) == 0
	})
	if row.ReportedModels() != nil {
		t.Fatalf("initial ReportedModels = %v, want nil", row.ReportedModels())
	}

	// 1. PUT adds reported_model -> automatically republishes with updated reported_models (incremental patch).
	beforeCount := hub.eventCount()
	callHTTP(http.MethodPut, "/api/v1/launchers/"+launcherName, `{
		"base_url": "https://gateway.example.com",
		"model": "`+modelID+`",
		"models": [{"id": "`+modelID+`", "reported_model": "model-canonical-v1", "no_effort": false}]
	}`)
	wantV1 := map[string]string{modelID: "model-canonical-v1", "default": "model-canonical-v1"}
	row, ev := hub.waitRow(t, "agent-settled", "added reported_models", beforeCount+1, func(r proto.Session) bool {
		return reflect.DeepEqual(r.ReportedModels(), wantV1)
	})
	if ev.event != assistantwire.EventFleetSessionsPatch {
		t.Fatalf("expected incremental %s on reported_model edit, got %s", assistantwire.EventFleetSessionsPatch, ev.event)
	}
	if _, leaked := ev.patch.Rows[wireids.SessionID("agent-other")]; leaked {
		t.Fatalf("unrelated settled session agent-other was unnecessarily patched: %+v", ev.patch.Rows)
	}

	// 2. PUT changes an unrelated field (display_name) without altering reported_model -> no redundant hub publish.
	afterAdd := hub.eventCount()
	callHTTP(http.MethodPut, "/api/v1/launchers/"+launcherName, `{
		"base_url": "https://gateway.example.com",
		"display_name": "Team Gateway Renamed",
		"model": "`+modelID+`",
		"models": [{"id": "`+modelID+`", "reported_model": "model-canonical-v1", "no_effort": false}]
	}`)
	select {
	case <-hub.notify:
		t.Fatalf("unrelated display_name save unexpectedly published sessions (count %d -> %d)", afterAdd, hub.eventCount())
	case <-time.After(100 * time.Millisecond):
	}

	// 3. PUT edits reported_model to v2 -> automatically republishes with v2.
	callHTTP(http.MethodPut, "/api/v1/launchers/"+launcherName, `{
		"base_url": "https://gateway.example.com",
		"model": "`+modelID+`",
		"models": [{"id": "`+modelID+`", "reported_model": "model-canonical-v2", "no_effort": false}]
	}`)
	wantV2 := map[string]string{modelID: "model-canonical-v2", "default": "model-canonical-v2"}
	_, _ = hub.waitRow(t, "agent-settled", "updated reported_models v2", afterAdd+1, func(r proto.Session) bool {
		return reflect.DeepEqual(r.ReportedModels(), wantV2)
	})

	// 4. PUT explicitly clears reported_model -> automatically republishes clearing reported_models.
	beforeClear := hub.eventCount()
	callHTTP(http.MethodPut, "/api/v1/launchers/"+launcherName, `{
		"base_url": "https://gateway.example.com",
		"model": "`+modelID+`",
		"models": [{"id": "`+modelID+`", "reported_model": "", "no_effort": false}]
	}`)
	_, _ = hub.waitRow(t, "agent-settled", "cleared reported_models via PUT", beforeClear+1, func(r proto.Session) bool {
		return len(r.ReportedModels()) == 0
	})

	// 5. PUT restores reported_model, then DELETE launcher -> automatically republishes clearing reported_models.
	beforeRestore := hub.eventCount()
	callHTTP(http.MethodPut, "/api/v1/launchers/"+launcherName, `{
		"base_url": "https://gateway.example.com",
		"model": "`+modelID+`",
		"models": [{"id": "`+modelID+`", "reported_model": "model-canonical-v3", "no_effort": false}]
	}`)
	wantV3 := map[string]string{modelID: "model-canonical-v3", "default": "model-canonical-v3"}
	_, _ = hub.waitRow(t, "agent-settled", "restored reported_models v3", beforeRestore+1, func(r proto.Session) bool {
		return reflect.DeepEqual(r.ReportedModels(), wantV3)
	})

	beforeDel := hub.eventCount()
	callHTTP(http.MethodDelete, "/api/v1/launchers/"+launcherName, "")
	_, _ = hub.waitRow(t, "agent-settled", "cleared reported_models after delete", beforeDel+1, func(r proto.Session) bool {
		return len(r.ReportedModels()) == 0
	})
}
