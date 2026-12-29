package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type startInventory struct{ *onlineInventory }

func (d *startInventory) AtomicSessionsSnapshotState(dst []proto.Session, machine string) ([]proto.Session, bool, bool, bool) {
	rows, ok := d.AppendSessions(dst, machine)
	return rows, ok, ok, false
}

type startRefreshHub struct {
	patchCapturingHub
	devs    *startInventory
	partial bool
}

func (h *startRefreshHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceAssistantPrepare:
		main, _ := h.devs.Session(call.Device, "main")
		return json.Marshal(map[string]string{"cwd": main.Cwd})
	case assistant.DeviceAssistantSend:
		// The node knows the new row but sends no session change event.
		main, _ := h.devs.Session(call.Device, "main")
		h.devs.mu.Lock()
		h.devs.rows[call.Device] = append(h.devs.rows[call.Device], proto.Session{
			MachineID: call.Device, SessionID: "new-chat", Assistant: true, Cwd: main.Cwd,
			StartedByPersona: true, Status: proto.StatusWorking, State: proto.StateWorking,
		})
		h.devs.mu.Unlock()
		return json.RawMessage(`{"session_id":"new-chat"}`), nil
	}
	return h.hub.DeviceCall(ctx, call)
}

func (h *startRefreshHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.mu.Lock()
	h.partial = snap.Partial
	h.mu.Unlock()
	return assistant.SnapshotResult{}, nil
}

func TestConversationNewPublishesDuringPartialSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		st := &platformtest.MemStore{}
		st.FailKey("assistant.directions", errors.New("directions unavailable"))
		if err := st.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "box", Main: "main", MainMachineID: "box"}); err != nil {
			t.Fatal(err)
		}
		d := &startInventory{&onlineInventory{&inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{
			"box": {{MachineID: "box", SessionID: "main", Assistant: true, Status: proto.StatusIdle}},
		}}}}
		summary, _ := d.Summary("box")
		d.rows["box"][0].Cwd = identity.StateDirOn(summary.Home, summary.DataDir, identity.AssistantDirName("assistant"))
		h := &startRefreshHub{devs: d}
		svc := assistant.New(assistant.Options{
			ID: "assistant", Hub: h, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{},
		})
		defer svc.Close()
		svc.Resync(ctx)
		svc.FleetEvent(ctx, assistantwire.EventFleetSessionsResync, json.RawMessage(`{"machine_id":"box"}`))
		synctest.Wait()
		if _, rows := h.snapshot(); !h.partial || rows["main"] == "" || rows["new-chat"] != "" {
			t.Fatalf("expected a partial snapshot with only the main conversation, partial=%t rows=%d", h.partial, len(rows))
		}

		reply := svc.Tool(ctx, assistant.ToolCall{
			Name: "conversation_new", MachineID: "box", SessionID: "main", Arguments: json.RawMessage(`{"text":"Check the trail map."}`),
		})
		if reply.IsError || len(reply.Content) == 0 || !strings.Contains(reply.Content[0].Text, "new-chat") {
			t.Fatalf("conversation_new returned %+v", reply)
		}
		// No node event or resync should be needed to publish the start.
		synctest.Wait()
		_, rows := h.snapshot()
		if !h.partial || !h.lastInc || rows["new-chat"] == "" {
			t.Fatalf("missing start in incomplete fleet update, partial=%t incomplete=%t rows=%d", h.partial, h.lastInc, len(rows))
		}
		var row proto.Session
		if err := json.Unmarshal([]byte(rows["new-chat"]), &row); err != nil {
			t.Fatal(err)
		}
		if row.MachineID != "box" || !row.Assistant || !row.StartedByPersona || row.View() == nil || row.View().Phase != agentviewwire.AgentPhaseWorking {
			t.Fatalf("expected a working conversation with a view, got %+v", row)
		}
	})
}
