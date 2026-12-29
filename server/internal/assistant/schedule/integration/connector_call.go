package integration

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type connectorHub struct {
	*assistant.BusHub
	item proto.Item
}

func (connectorHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Assistant: assistant.Placement{MachineID: "box"}}, nil
}

func (connectorHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (connectorHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h connectorHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	row := proto.Session{MachineID: "box", SessionID: "conv1", Assistant: true, Status: proto.StatusWorking}
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.RawMessage(`{"devices":[{"id":"box","online":true,"reachable":true}]}`), nil
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": []proto.Session{row}})
	case assistant.DeviceSessionGet:
		return json.Marshal(map[string]any{"session": row, "ok": true})
	case assistant.DeviceSessionItems:
		return json.Marshal(proto.TurnOriginPage{Items: []proto.Item{h.item}})
	}
	return json.RawMessage(`{}`), nil
}

type connectorDevices struct {
	platformtest.FakeDevices
	hub connectorHub
}

func (d *connectorDevices) List() []devices.Summary {
	return []devices.Summary{{ID: "box", Name: "box", Online: true, Reachable: true}}
}
func (d *connectorDevices) Summary(id string) (devices.Summary, bool) {
	return d.List()[0], id == "box"
}
func (d *connectorDevices) ConnectedNodeIDs() []string { return []string{"box"} }
func (d *connectorDevices) Session(machine, id string) (proto.Session, bool) {
	return proto.Session{MachineID: "box", SessionID: "conv1", Assistant: true, Status: proto.StatusWorking}, machine == "box" && id == "conv1"
}
func (d *connectorDevices) Sessions(machine string) ([]proto.Session, bool) {
	row, ok := d.Session(machine, "conv1")
	if !ok {
		return nil, false
	}
	return []proto.Session{row}, true
}
func (d *connectorDevices) SessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	rows, ok := d.Sessions(machine)
	if ok && !keep(&rows[0]) {
		return nil, true
	}
	return rows, ok
}
func (d *connectorDevices) CallNode(ctx context.Context, machine, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: machine, Method: method, Params: params})
}

type connectorStore struct{ *platformtest.MemStore }

func (*connectorStore) ConversationSpaces(context.Context, []string) (map[string]string, error) {
	return map[string]string{"conv1": ""}, nil
}

// CallOwnerConnector drives the same request as a node after a direct app send.
// The test supplies a real extension manager and checks its audit after dispatch.
func CallOwnerConnector(t *testing.T, manager assistant.ExtensionTools, action, args string) {
	t.Helper()
	ctx := t.Context()
	store := &connectorStore{new(platformtest.MemStore)}
	store.SetRaw("assistant", []byte(`{"machine_id":"box","main":"conv1","main_machine_id":"box"}`))
	store.SetRaw("assistant.origins", []byte(`{"conv1":{"machine_id":"box","origin":"user","by":"start"}}`))
	item := proto.Item{ID: "input#0", Role: "user", Kind: proto.KindText, ClientMsgID: "app-direct", Text: "Update the list"}
	hub := connectorHub{assistant.NewBusHub(assistant.BusOptions{}), item}
	svc := assistant.New(assistant.Options{Hub: hub, Devices: &connectorDevices{hub: hub}, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	defer svc.Close()
	svc.SetExtensions(manager)
	if _, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "box", SessionID: "conv1", Human: true, Params: map[string]any{"client_msg_id": item.ClientMsgID, "text": item.Text}}); err != nil {
		t.Fatal(err)
	}
	if out := platformtest.MCPCall(t, ctx, svc.NodeRequest, "box", "conv1", action, args, true); out.IsError {
		t.Fatalf("owner connector call failed: %+v", out)
	}
}
