package integration_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// A stored page of a conversation is live while the conversation's own computer is connected to this manager, whatever the
// hub's list still says: that list is not asked for. Without such a connection the list decides.
func TestStoredHistoryAsksTheHubOnlyForAComputerNotConnectedHere(t *testing.T) {
	up := devices.Summary{ID: "server", Online: true, Reachable: true}
	for _, tc := range []struct {
		name      string
		computers []devices.Summary
		listed    []assistantwire.Device
		machine   string
		fallback  bool
	}{
		{name: "connected, the hub's list behind", computers: []devices.Summary{up}, listed: []assistantwire.Device{{ID: "server"}}, machine: "server"},
		// The peer closed and the entry is not cleaned up yet, while the hub already has it offline.
		{name: "connection just lost", computers: []devices.Summary{{ID: "server", Online: true}}, listed: []assistantwire.Device{{ID: "server"}},
			machine: "server", fallback: true},
		// Another conversation moved from this computer to a connected one, which shows it online in the logical projection.
		{name: "offline, another conversation moved away", computers: []devices.Summary{{ID: "away"}, up},
			listed: []assistantwire.Device{{ID: "away"}, {ID: "server", Online: true, Reachable: true}}, machine: "away", fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Stored before the service starts, which reads the moved conversation into its index at once.
			store, frozenEnd := newMemHistoryLogicalStore(), 2
			store.addConversation(&db.LogicalConversation{MachineID: "away", SessionID: "moved", Epoch: 2, Revision: 9, History: "logical", Segments: []logwire.Segment{
				makeSegment("seg-1", 1, "away", "moved", "agy", "m1", 0, &frozenEnd, "retired"),
				makeSegment("seg-2", 2, "server", "moved-here", "codex", "m2", 2, nil, "active"),
			}})
			if err := store.PutConversationPage(t.Context(), db.ConversationPage{
				MachineID: tc.machine, SessionID: "chat", History: "h1", Revision: 100, FromSeq: 0, ThroughSeq: 2, Tail: true,
				Items: []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question"},
					{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer"},
				},
			}); err != nil {
				t.Fatal(err)
			}
			h := newHistoryTestHarnessOn(t, store, func(machine, method string, _ json.RawMessage) (json.RawMessage, error) {
				return nil, fmt.Errorf("unexpected node call %s on %s", method, machine)
			})
			h.listed.Store(&tc.listed)
			h.devs.mu.Lock()
			h.devs.computers = tc.computers
			h.devs.mu.Unlock()
			h.devs.setSessions(tc.machine, []proto.Session{{SessionID: "chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Rev: 100}})

			var page struct {
				Items    []proto.Item `json:"items"`
				Partial  bool         `json:"partial"`
				Fallback bool         `json:"fallback"`
			}
			if err := h.svc.Call(t.Context(), tc.machine, assistant.DeviceSessionItems, map[string]any{"session_id": "chat", "turns": 2, "lazy_images": true}, &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != 2 || page.Fallback != tc.fallback || page.Partial != tc.fallback {
				t.Fatalf("page = %+v, want 2 items, fallback and partial %t", page, tc.fallback)
			}
		})
	}
}
