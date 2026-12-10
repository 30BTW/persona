package integration_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type hub struct {
	assistant.Hub
	mu     sync.Mutex
	rows   []proto.Session
	counts []int
}

func (*hub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Assistant: assistantwire.Placement{MachineID: "box"}}, nil
}
func (h *hub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch p.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistantwire.Device{{ID: "box", Home: "/home/me", Online: true, Reachable: true}}})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.rows})
	}
	return json.RawMessage(`{}`), nil
}
func (h *hub) Broadcast(_ context.Context, b assistant.Broadcast) {
	var e assistantwire.SidebarEvent
	if json.Unmarshal(b.Message, &e) != nil || e.Type != "assistant_settings" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.counts = append(h.counts, e.Sidebar.UnarchivedChatCount)
}
func (*hub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*hub) Tell(string, any) error { return nil }
func (*hub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func TestAssistantSnapshotAndPublishedLifecycle(t *testing.T) {
	ctx := context.Background()
	st := &platformtest.MemStore{}
	if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "box", "main": "main", "main_machine_id": "box"}); err != nil {
		t.Fatal(err)
	}
	row := func(id string) proto.Session { return proto.Session{MachineID: "box", SessionID: id, Assistant: true} }
	h := &hub{rows: []proto.Session{row("main"), row("ordinary"), row("health"), row("aside")}}
	h.rows[2].Space, h.rows[3].Origin = "health", "aside"
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf})
	check := func(want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/assistant?archived=1", nil))
		var out struct {
			Sidebar *assistantwire.Sidebar `json:"sidebar"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || out.Sidebar == nil || out.Sidebar.UnarchivedChatCount != want {
			t.Fatalf("snapshot want %d: status %d, %s, %v", want, rec.Code, rec.Body.String(), err)
		}
		svc.Resync(ctx)
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.counts) == 0 || h.counts[len(h.counts)-1] != want {
			t.Fatalf("push want %d: %v", want, h.counts)
		}
	}
	check(2)
	h.mu.Lock()
	h.rows = append(h.rows, row("new"))
	h.mu.Unlock()
	check(3)
	h.mu.Lock()
	h.rows[4].Archived = true
	h.mu.Unlock()
	check(2)
	h.mu.Lock()
	h.rows[4].Archived = false
	h.mu.Unlock()
	check(3)
	h.mu.Lock()
	h.rows[4].SetDeleted(true)
	h.mu.Unlock()
	check(2)
	h.mu.Lock()
	h.rows[0].SetDeleted(true)
	h.rows[1].SetDeleted(true)
	h.mu.Unlock()
	check(0)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !reflect.DeepEqual(h.counts, []int{2, 3, 2, 3, 2, 0}) {
		t.Fatalf("pushes: %v", h.counts)
	}
}
