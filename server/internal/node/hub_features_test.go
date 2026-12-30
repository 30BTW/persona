package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestHubFeaturesConfiguration(t *testing.T) {
	n, _ := testNode(t)
	waits := func() bool { id, _ := n.mcpWaits.Begin(nil); return id != "" }
	if waits() {
		t.Fatal("a node without a hub announcement must keep single-response MCP calls")
	}
	for _, tt := range []struct {
		name        string
		params      map[string]any
		wantMCPWait bool
	}{
		{"current hub", map[string]any{"machine_id": "computer", "hub_features": []string{nodeproto.PersonaContracts, nodeproto.MCPWait}}, true},
		{"partial configuration", map[string]any{"keep_sessions": []string{}}, true},
		{"older hub with contracts only", map[string]any{"hub_features": []string{nodeproto.PersonaContracts}}, false},
		{"old hub after reconnect", map[string]any{"machine_id": "computer", "hub_features": []string{}}, false},
		{"current hub again", map[string]any{"hub_features": []string{nodeproto.PersonaContracts, nodeproto.MCPWait}}, true},
		{"old manager handover", map[string]any{"machine_id": "computer"}, false},
		{"unknown feature", map[string]any{"hub_features": []string{"future_contracts"}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := nodeCall(t, n, "node.configure", tt.params); err != nil {
				t.Fatal(err)
			}
			if got := waits(); got != tt.wantMCPWait {
				t.Fatalf("MCP waits on = %v, want %v", got, tt.wantMCPWait)
			}
		})
	}
}
