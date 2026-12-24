//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A public subagent id reaches the active segment's subagent through the fleet's node call (#22419); the segment's own
// id stays private.
func TestLogicalSubagentReadIsRoutedToItsSegment(t *testing.T) {
	s, _, d, _ := logicalPair(t, "codex")
	activatePair(t, d)
	var asked string
	devs := overDevs(newFleetDevs())
	devs.callNode = func(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		asked = method + " " + p.SessionID
		return json.Marshal(map[string]any{"session_id": p.SessionID, "items": []proto.Item{}})
	}
	devs.add("server", "Server")
	devs.setSessions("server", []proto.Session{
		{SessionID: "side-chat", Assistant: true, Agent: "claude"},
		{SessionID: "target-chat", Assistant: true, Agent: "codex", Subagents: []proto.Subagent{{ID: "a1", SessionID: "target-chat@a1"}}},
	})
	s.devs = logicalTestDevices(devs, s)
	s.logicalChanged()

	out, err := s.devs.CallNode(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"side-chat@a1"}`))
	if err != nil || asked != DeviceSessionItems+" target-chat@a1" {
		t.Fatalf("asked %q, %v; want target-chat@a1", asked, err)
	}
	var got struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(out, &got) != nil || got.SessionID != "side-chat@a1" {
		t.Fatalf("reply %s names another session", out)
	}
	if _, err := s.devs.CallNode(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"target-chat@a1"}`)); !isLogicalRefusal(err, "private_segment") {
		t.Fatalf("a segment's own subagent id: %v, want private_segment", err)
	}
}
