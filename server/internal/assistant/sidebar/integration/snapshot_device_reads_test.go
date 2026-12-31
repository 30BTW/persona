package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// publishRound marks the ctx of a snapshot a test publishes, so the reads of the timers a publish leaves behind are
// not counted as the publish's own.
type publishRound struct{}

// snapshotHub keeps the rows of the last snapshot, and counts the device lists asked of the hub to make it.
type snapshotHub struct {
	*hub
	listErr    error
	reads      int
	rows       map[string]assistant.SessionView
	invalidate func() // emits fleet.devices_changed after a test changes devices/listErr
}

func (h *snapshotHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistant.DeviceDevicesList {
		h.mu.Lock()
		err := h.listErr
		if ctx.Value(publishRound{}) != nil {
			h.reads++
		}
		h.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return h.hub.DeviceCall(ctx, p)
}

func (h *snapshotHub) Snapshot(_ context.Context, s assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rows = make(map[string]assistant.SessionView, len(s.Sessions))
	for _, row := range s.Sessions {
		h.rows[row.SessionID] = row
	}
	return assistant.SnapshotResult{}, nil
}

// publishEndedDirections publishes the snapshot of a manager on box whose ended directions ids have conversations no
// connected computer lists, under what titles and origins say of them, as often as the returned function is called. It
// returns the snapshot's rows and how often making it asked the hub for the device list.
func publishEndedDirections(t *testing.T, h *snapshotHub, titles, origins string, ids ...string) func() (map[string]assistant.SessionView, int) {
	t.Helper()
	store := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"})
	at := time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC)
	ended := map[string]any{}
	for _, id := range ids {
		ended[id] = map[string]any{"by": "user", "at": at, "ended_at": at.Add(time.Hour)}
	}
	if err := store.PutSetting(t.Context(), "assistant.directions", ended); err != nil {
		t.Fatal(err)
	}
	store.SetRaw("assistant.titles", []byte(titles))
	store.SetRaw("assistant.origins", []byte(origins))
	d := &inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{
		"box": {{MachineID: "box", SessionID: "main", Assistant: true}},
	}}
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: h, Devices: d,
		Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf})
	h.invalidate = func() { svc.FleetEvent(context.Background(), assistantwire.EventDevicesChanged, nil) }
	return func() (map[string]assistant.SessionView, int) {
		t.Helper()
		h.mu.Lock()
		before := h.reads
		h.mu.Unlock()
		svc.Publish(context.WithValue(t.Context(), publishRound{}, true))
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, id := range ids {
			if row, ok := h.rows[id]; !ok || row.Direction == nil || row.Direction.EndedAt == nil {
				t.Fatalf("direction %s is not in the snapshot as ended: %+v", id, h.rows)
			}
		}
		return h.rows, h.reads - before
	}
}

// A direction whose conversation has a row already, from its title or its origin, keeps that row's computer: the
// computer hosting it is not worked out, which would ask the hub for the device list per row and per publish (#40003).
func TestSnapshotAsksForNoDevicesForTheRowsItHas(t *testing.T) {
	h := &snapshotHub{hub: &hub{devices: []assistantwire.Device{{ID: "box", Online: true}, {ID: "remote"}}}}
	publish := publishEndedDirections(t, h,
		`{"titled":{"machine_id":"remote","title":"Kitchen garden","by":"user"}}`,
		`{"opened":{"machine_id":"remote","origin":"user","by":"start"},"unplaced":{"origin":"user","by":"start"}}`,
		"titled", "opened", "unplaced")
	for round := range 3 {
		rows, reads := publish()
		if reads != 0 {
			t.Fatalf("round %d asked for the device list %d times", round, reads)
		}
		for id, machine := range map[string]string{"titled": "remote", "opened": "remote", "unplaced": ""} {
			if rows[id].MachineID != machine {
				t.Fatalf("round %d: %s is on %q, want %q", round, id, rows[id].MachineID, machine)
			}
		}
	}
}

// A direction without a row gets one on the computer hosting it, worked out at every publish on the device list as it
// is then: the computer its conversation was named on while the hub lists it, else the assistant's.
func TestSnapshotPlacesAMissingRowOnTheDevicesOfItsOwnRound(t *testing.T) {
	h := &snapshotHub{hub: &hub{}}
	publish := publishEndedDirections(t, h, `{"unnamed":{"machine_id":"remote","by":"start"}}`, `{}`, "unnamed")
	box, remote := assistantwire.Device{ID: "box", Online: true}, assistantwire.Device{ID: "remote"}
	for _, step := range []struct {
		name    string
		devices []assistantwire.Device
		err     error
		machine string
	}{
		{"listed", []assistantwire.Device{box, remote}, nil, "remote"},
		{"removed", []assistantwire.Device{box}, nil, "box"},
		{"listed again", []assistantwire.Device{box, remote}, nil, "remote"},
		{"list not read", []assistantwire.Device{box, remote}, errors.New("hub away"), "box"},
	} {
		h.mu.Lock()
		h.devices, h.listErr = step.devices, step.err
		h.mu.Unlock()
		h.invalidate()
		rows, reads := publish()
		if rows["unnamed"].MachineID != step.machine || reads != 1 {
			t.Fatalf("%s: on %q after %d device lists, want %q after 1", step.name, rows["unnamed"].MachineID, reads, step.machine)
		}
	}
}
