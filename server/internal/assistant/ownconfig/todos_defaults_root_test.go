package ownconfig_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestOwnConfigTodosDefaultsAndOverlay(t *testing.T) {
	const minutesBound = 1440 // root supervise_batch.go: maxSupervisionBatchMinutes
	// Missing todos section: all switches default to false and timeout defaults to 5s.
	emptyFile := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(emptyFile, []byte(`{"assistant":{"owner":"Example"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ownconfig.Read(emptyFile, minutesBound)
	if err != nil {
		t.Fatal(err)
	}
	h := c.Over(assistantwire.Hello{})
	if h.Todos != nil || h.Todos.SoftBindingOn() || h.Todos.AllowMultiAgentReuseOn() {
		t.Fatalf("expected nil/off todos config, got %+v", h.Todos)
	}
	var nilBridge *assistantwire.DecisionBridgeConfig
	if nilBridge.On() || nilBridge.SyncApprovalsOn() || nilBridge.SyncTodoDecisionsOn() ||
		nilBridge.Timeout() != assistantwire.DefaultDecisionBridgeTimeout {
		t.Fatalf("unexpected nil bridge defaults")
	}

	// Explicit todos section in manager.json overlays onto Hello.
	cfgFile := filepath.Join(t.TempDir(), "manager.json")
	cfgJSON := `{
		"todos": {
			"soft_binding": true,
			"allow_multi_agent_reuse": true,
			"decision_bridge": {
				"enabled": true,
				"endpoint": "http://127.0.0.1:8790/api/cockpit/decision/approve",
				"token_file": "/tmp/example.token",
				"timeout_ms": 2500,
				"sync_approvals": true,
				"sync_todo_decisions": true
			}
		}
	}`
	if err := os.WriteFile(cfgFile, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = ownconfig.Read(cfgFile, minutesBound)
	if err != nil {
		t.Fatal(err)
	}
	h = c.Over(assistantwire.Hello{})
	if !h.Todos.SoftBindingOn() || !h.Todos.AllowMultiAgentReuseOn() {
		t.Fatalf("todos switches not enabled: %+v", h.Todos)
	}
	b := h.Todos.DecisionBridge
	if !b.On() || !b.SyncApprovalsOn() || !b.SyncTodoDecisionsOn() ||
		b.Endpoint != "http://127.0.0.1:8790/api/cockpit/decision/approve" ||
		b.TokenFile != "/tmp/example.token" ||
		b.Timeout().Milliseconds() != 2500 {
		t.Fatalf("decision_bridge overlay mismatch: %+v", b)
	}
}
