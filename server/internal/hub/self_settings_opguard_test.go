package hub

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// persona_settings agents.op_guard (#25340): get reads each machine's switch from its manager; set is a phone card
// classed like the other per-machine Agent boundaries, and only an approved card writes the switch.
func TestPersonaSettingsOpGuard(t *testing.T) {
	h := newTestHub(t)
	h.store = &settingsStore{vals: map[string][]byte{}}
	registerMachine(h, newMachine(h, MachineConfig{ID: "computer", Name: "Computer"}))
	var mu sync.Mutex
	on := true
	var puts []string
	newMCPWaitTestBus(t, h, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return map[string]any{}, nil
		}
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		if req.Path != "/api/v1/machines/computer/op-guard" {
			return assistantwire.HTTPResponse{Status: 404, Body: json.RawMessage(`{"error":"unexpected test route"}`)}, nil
		}
		mu.Lock()
		defer mu.Unlock()
		if req.Method == "PUT" {
			var in struct {
				On bool `json:"on"`
			}
			if err := json.Unmarshal(req.Body, &in); err != nil {
				return nil, err
			}
			puts = append(puts, string(req.Body))
			on = in.On
		}
		b, _ := json.Marshal(map[string]bool{"on": on})
		return assistantwire.HTTPResponse{Status: 200, Body: b}, nil
	})
	allow := false
	var cards []proto.Interaction
	h.askVia = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		cards = append(cards, ix)
		a := allow
		return proto.Resolution{Allow: &a}, nil
	}
	m := h.localMachine("computer")
	ctx := context.Background()
	tool := func(args string) (string, error) {
		t.Helper()
		return h.toolPersonaSettings(ctx, assistantwire.AssistantID, m, "conv1", json.RawMessage(args), nil)
	}

	found := false
	for _, s := range h.selfSettings() {
		found = found || s.key == opGuardSettingKey
	}
	if !found {
		t.Fatal("agents.op_guard is not in the hub's settings")
	}
	if out, err := tool(`{"action":"get","key":"agents.op_guard"}`); err != nil || !strings.Contains(out, "computer (Computer): on") {
		t.Fatalf("get: %q %v", out, err)
	}
	if _, err := tool(`{"action":"set","key":"agents.op_guard","value":{"machine":"computer"}}`); err == nil {
		t.Fatal("set without on was accepted")
	}
	if _, err := tool(`{"action":"set","key":"agents.op_guard","value":{"machine":"nope","on":false}}`); err == nil {
		t.Fatal("set on an unknown machine was accepted")
	}
	if out, err := tool(`{"action":"set","key":"agents.op_guard","value":{"machine":"computer","on":true}}`); err != nil ||
		!strings.Contains(out, "already on") || len(cards) != 0 {
		t.Fatalf("set to what it is: %q %v, %d cards", out, err, len(cards))
	}

	// Windows has no guard: get says so instead of "on", and set asks nobody.
	m.mu.Lock()
	m.info.OS = "windows"
	m.mu.Unlock()
	if out, err := tool(`{"action":"get","key":"agents.op_guard"}`); err != nil || !strings.Contains(out, "computer (Computer): not available on Windows") {
		t.Fatalf("get on Windows: %q %v", out, err)
	}
	if _, err := tool(`{"action":"set","key":"agents.op_guard","value":{"machine":"computer","on":false}}`); err == nil || len(cards) != 0 {
		t.Fatalf("set on Windows: %v, %d cards", err, len(cards))
	}
	m.mu.Lock()
	m.info.OS = "darwin"
	m.mu.Unlock()

	// Declined on the phone: nothing is written.
	_, _ = tool(`{"action":"set","key":"agents.op_guard","value":{"machine":"computer","on":false}}`)
	if len(cards) != 1 || cards[0].ToolName != "persona_settings" || cards[0].DecisionClass != proto.DecisionOwnerKnows ||
		!strings.Contains(cards[0].Summary, "Computer") {
		t.Fatalf("card = %+v", cards)
	}
	if len(puts) != 0 {
		t.Fatalf("a declined card wrote the switch: %v", puts)
	}

	// Approved: the switch is written off, and get says so.
	allow = true
	if out, err := tool(`{"action":"set","key":"agents.op_guard","value":{"machine":"computer","on":false}}`); err != nil ||
		!strings.Contains(out, "off on computer") {
		t.Fatalf("approved set: %q %v", out, err)
	}
	if len(puts) != 1 || puts[0] != `{"on":false}` {
		t.Fatalf("PUT bodies = %v", puts)
	}
	if out, err := tool(`{"action":"get","key":"agents.op_guard"}`); err != nil || !strings.Contains(out, "computer (Computer): off") {
		t.Fatalf("get after: %q %v", out, err)
	}
}
