package integration_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisedTurnSnapshotAndResync(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	store := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"})
	store.todos = []db.TodoRow{
		{ID: "live", Title: "Check document", Origin: "parent", CreatedAt: now, UpdatedAt: now},
		{ID: "closed", Title: "Earlier attempt", Origin: "parent", CreatedAt: now, UpdatedAt: now, DoneAt: &now, DoneBy: db.DoneByCancelled},
	}
	store.supervision = []db.TodoSupervisionRow{{TodoID: "live", Supervisor: "parent"}, {TodoID: "closed", Supervisor: "parent", State: "cancelled"}}
	d := &inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": {
		{MachineID: "box", SessionID: "parent", Assistant: true, Cwd: "/home/me/.persona/assistant", Title: "Request", Status: proto.StatusDone, UpdatedAt: now, LastText: "Work started"},
	}}}
	h := &preserveHub{hub: &hub{changed: make(chan struct{}, 1), devices: []assistantwire.Device{{ID: "box", Home: "/home/me"}}}}
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: h, Devices: d, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf})
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/todos", nil))
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	svc.FleetEvent(ctx, assistantwire.EventFleetSessionsResync, []byte(`{"machine_id":"box"}`))
	snapshot := getAssistantSnapshot(t, svc, "/api/v1/assistant")
	for name, rows := range map[string][]proto.Session{"snapshot": snapshot.Conversations, "published": h.published("box")} {
		row := indexBySessionID(t, name, rows)["parent"]
		if row.State != proto.StateWorking || !row.BackgroundWorking || row.Status != proto.StatusDone || row.Work == nil || row.Work.Running != 1 {
			t.Fatalf("%s: id=%q status=%s state=%s background=%v work=%+v", name, row.SessionID, row.Status, row.State, row.BackgroundWorking, row.Work)
		}
		if name == "published" && (row.View() == nil || row.View().Phase != "working") {
			t.Fatalf("published view=%+v", row.View())
		}
	}
}
