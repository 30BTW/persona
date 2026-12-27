//go:build !windows

package peerrelaytest_test

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDispatchReadonlyCLIThroughBothGates(t *testing.T) {
	cwd := t.TempDir()
	configure := func(prefixes [][]string) func(p *proto.AssistantLark) {
		return func(p *proto.AssistantLark) {
			p.Policy.ReadOnlyCLIPrefixes = prefixes
			p.Gates = []proto.CommandGate{{Command: "opsctl"}}
		}
	}
	h := startTaintNode(t, "", map[string]json.RawMessage{
		bashGateSID: gateSeed(false, map[string]any{"cwd": cwd, "dispatch_readonly": true}),
	}, func(h *taintNodeHarness) {
		h.boundaryMode = proto.AssistantWriteOff
		h.lark = configure([][]string{{"demo-cli", "list"}, {"opsctl", "list"}})
		h.answer = func(_ context.Context, ix proto.Interaction) (any, error) {
			loop, _, read, external := dispatchcap.NativeClaims(ix)
			allow, ask, unconfirmed := dispatchcap.BashInspectionWithNodeProof(ix, loop, read, external)
			if ask || unconfirmed || allow != external {
				t.Errorf("unexpected permission proof: allow=%v ask=%v unconfirmed=%v external=%v", allow, ask, unconfirmed, external)
			}
			return proto.Resolution{Allow: &allow}, nil
		}
	})

	check := func(t *testing.T, id int, command string, wantAllowed bool) {
		t.Helper()
		call := func(event string) gateReply {
			raw, err := json.Marshal(map[string]any{
				"session_id": bashGateSID, "cwd": cwd, "permission_mode": proto.ModeDefault,
				"hook_event_name": event, "tool_name": "Bash", "tool_use_id": "toolu_query_" + strconv.Itoa(id),
				"tool_input": map[string]string{"command": command},
			})
			if err != nil {
				t.Fatal(err)
			}
			return openGateCall(t, nodeclient.Request{Kind: "hook", Input: raw}).wait(t)
		}
		preTool := call("PreToolUse")
		if wantAllowed && string(preTool.Output) != "null" || !wantAllowed && preTool.decision() != "deny" {
			t.Errorf("PreToolUse output %s, want allowed=%v", preTool.Output, wantAllowed)
		}
		permission := call("PermissionRequest")
		var out struct {
			Hook struct {
				Decision struct {
					Behavior string `json:"behavior"`
				} `json:"decision"`
			} `json:"hookSpecificOutput"`
		}
		want := "deny"
		if wantAllowed {
			want = "allow"
		}
		if err := json.Unmarshal(permission.Output, &out); err != nil || permission.Retry || out.Hook.Decision.Behavior != want {
			t.Errorf("PermissionRequest output %s (retry=%v), want %s", permission.Output, permission.Retry, want)
		}
	}
	for i, tc := range []struct {
		command string
		allowed bool
	}{
		{"demo-cli list -o json", true},
		{"demo-cli list | head", true},
		{"demo-cli describe", false},
		{"demo-cli list --input=.env", false},
		{"demo-cli list --output-file report.json", false},
		{"demo-cli list > report.json", false},
		{"demo-cli list | tee report.json", false},
		{"demo-cli list && touch report.json", false},
		{"DEMO_CONFIG=other demo-cli list", false},
		{"demo-cli list $(pwd)", false},
		{"opsctl list", false},
	} {
		t.Run(tc.command, func(t *testing.T) { check(t, i, tc.command, tc.allowed) })
	}

	h.mu.Lock()
	h.lark = configure([][]string{{"demo-cli", "list"}, {"env"}})
	h.mu.Unlock()
	if err := h.manager.Call(t.Context(), "assistant.lark.invalidate", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	t.Run("invalid refreshed policy", func(t *testing.T) { check(t, 11, "demo-cli list -o json", false) })
}
