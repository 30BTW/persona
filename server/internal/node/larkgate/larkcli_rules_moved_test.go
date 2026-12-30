package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Without a way to ask lark-cli (no lark.cli in the hub's config), every lark-cli command that is not one of its own
// printing commands or named as a read (#11193) is confirmed.
func TestLarkCLIGateWithoutRisk(t *testing.T) {
	needsLarkGate(t)
	v := classifyLark(`lark-cli im +chat-create --name x`, nil, "", nil)
	if len(v.Calls) != 1 || larkDecision(proto.AssistantLark{}, v.Calls[0]) != "confirm" {
		t.Fatalf("unknown risk should be confirmed: %+v", v)
	}
	v = classifyLark(`lark-cli im +chat-list`, nil, "", nil)
	if len(v.Calls) != 1 || larkDecision(proto.AssistantLark{}, v.Calls[0]) != "allow" {
		t.Fatalf("a list shortcut only reads: %+v", v)
	}
	v = classifyLark(`lark-cli skills list`, nil, "", nil)
	if len(v.Calls) != 1 || larkDecision(proto.AssistantLark{}, v.Calls[0]) != "allow" {
		t.Fatalf("skills list only prints: %+v", v)
	}
}

// hub.json's lark_gate rules decide lark-cli commands before their risk level.
func TestLarkCLIRules(t *testing.T) {
	needsLarkGate(t)
	rules := []proto.LarkRule{
		{Method: "CLI", Path: "/im/+messages-send", Action: "allow"},
		{Method: "CLI", Path: "/docs/**", Action: "deny"},
	}
	for cmd, want := range map[string]string{
		`lark-cli im +messages-send --chat-id oc_x --text hi`: "allow",
		`lark-cli docs +fetch --doc x`:                        "deny",
		`lark-cli im +messages-reply --message-id om_x`:       "confirm",
		`lark-cli im +chat-list`:                              "allow",
	} {
		v := classifyLark(cmd, nil, "", fakeRisk)
		if len(v.Calls) != 1 {
			t.Fatalf("%s: %+v", cmd, v)
		}
		if got := larkDecision(proto.AssistantLark{Rules: rules}, v.Calls[0]); got != want {
			t.Errorf("%s: got %s, want %s", cmd, got, want)
		}
	}
}
