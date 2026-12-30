package autonomy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestEvaluateAgentCardBlocksCredentialAndLockWrites(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	trustedTask := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "task-1").WithRoles(false, false, false, true))
	guidedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationGuided, "srv", "main-1").WithRoles(true, false, false, false))

	raw, err := os.ReadFile(filepath.Join("..", "..", "connectorwire", "testdata", "credential_names.json"))
	if err != nil {
		t.Fatal(err)
	}
	var names struct{ Sensitive, Plain []string }
	if err := json.Unmarshal(raw, &names); err != nil || len(names.Sensitive) == 0 || len(names.Plain) == 0 {
		t.Fatalf("credential_names.json: %v", err)
	}

	extraSensitive := []string{
		"mcp__examplehome__unlock_door",
		"mcp__examplehome__disarm_alarm",
		"mcp__exampleidp__createApiToken",
		"mcp__examplevault__rotate_secret",
		"mcp__examplebank__reset_password",
		"ExampleHome_Unlock_Door",
		"unlockFrontDoor",
		"disarmHomeAlarm",
	}
	for _, name := range append(names.Sensitive, extraSensitive...) {
		ix := proto.Interaction{
			Kind:      proto.IxPermission,
			ToolName:  name,
			ToolInput: json.RawMessage(`{"id":"r1"}`),
		}
		for callerName, caller := range map[string]TrustDecision{"main": trustedMain, "task": trustedTask} {
			dec := EvaluateAgentCard(caller, ix, false, privacy(false))
			if dec.Allowed() || dec.Reason() != "credential_or_lock_write_protected" {
				t.Fatalf("EvaluateAgentCard(%s, %q): allowed=%v reason=%q, want denied credential_or_lock_write_protected",
					callerName, name, dec.Allowed(), dec.Reason())
			}
		}
		if dec := EvaluateAgentCard(guidedMain, ix, false, unasked(t)); dec.Allowed() || dec.Reason() != guidedMain.Reason() {
			t.Fatalf("guided EvaluateAgentCard(%q): allowed=%v reason=%q, want %q", name, dec.Allowed(), dec.Reason(), guidedMain.Reason())
		}
	}

	for _, name := range append(names.Plain, "Bash", "Edit", "Write", "Read", "mcp__examplenotes__append_note") {
		ix := proto.Interaction{
			Kind:      proto.IxPermission,
			ToolName:  name,
			ToolInput: json.RawMessage(`{"id":"r1"}`),
		}
		dec := EvaluateAgentCard(trustedMain, ix, false, privacy(false))
		if !dec.Allowed() {
			t.Fatalf("EvaluateAgentCard(%q): allowed=false reason=%q, want allowed", name, dec.Reason())
		}
	}
}

func TestEvaluateAgentCardBlocksScheduleFollowupScripts(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	taintedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false).WithExternalDataTurn(true))

	for _, tc := range []struct {
		name       string
		tool       string
		input      string
		wantAllow  bool
		wantReason string
	}{
		{
			name:       "top-level script mode",
			tool:       "schedule_followup",
			input:      `{"action":"create","mode":"script","script":"echo hi"}`,
			wantAllow:  false,
			wantReason: "scheduled_script_owner_only",
		},
		{
			name:       "mcp namespaced script payload",
			tool:       "mcp__persona__schedule_followup",
			input:      `{"action":"create","task":{"mode":"script","script":"echo hi"}}`,
			wantAllow:  false,
			wantReason: "scheduled_script_owner_only",
		},
		{
			name:       "nested changes script field",
			tool:       "persona.schedule_followup",
			input:      `{"action":"update","changes":{"script":"echo hi"}}`,
			wantAllow:  false,
			wantReason: "scheduled_script_owner_only",
		},
		{
			name:       "malformed schedule payload fails closed",
			tool:       "mcp__persona__schedule_followup",
			input:      `["not-an-object"]`,
			wantAllow:  false,
			wantReason: "unparseable_schedule_payload",
		},
		{
			name:      "agent mode followup stays allowed",
			tool:      "mcp__persona__schedule_followup",
			input:     `{"action":"create","mode":"agent","prompt":"check build"}`,
			wantAllow: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  tc.tool,
				ToolInput: json.RawMessage(tc.input),
			}
			dec := EvaluateAgentCard(trustedMain, ix, false, privacy(false))
			if dec.Allowed() != tc.wantAllow {
				t.Fatalf("trusted EvaluateAgentCard: allowed=%v reason=%q, want allowed=%v", dec.Allowed(), dec.Reason(), tc.wantAllow)
			}
			if !tc.wantAllow && dec.Reason() != tc.wantReason {
				t.Fatalf("trusted EvaluateAgentCard: reason=%q, want %q", dec.Reason(), tc.wantReason)
			}
			if !tc.wantAllow {
				tdec := EvaluateAgentCard(taintedMain, ix, false, privacy(false))
				if tdec.Allowed() {
					t.Fatalf("tainted EvaluateAgentCard allowed %s: %+v", tc.name, tdec)
				}
			}
		})
	}
}

func TestEvaluateAgentCardRedlinesProperty(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	sensitiveActions := []string{
		"rotate_secret", "reset_password", "create_api_token", "delete_access_key",
		"store_credential", "createApiToken", "rotateSecretKey", "unlock_door",
		"unlockFrontDoor", "disarm_alarm", "disarmHomeAlarm", "set_oauth_token",
	}
	prefixes := []string{"", "persona.", "mcp__persona__", "mcp__home__", "mcp__vault__", "MCP__IDP__"}
	followupNames := []string{"schedule_followup", "persona.schedule_followup", "mcp__persona__schedule_followup"}

	rapid.Check(t, func(rt *rapid.T) {
		if rapid.Bool().Draw(rt, "is_credential_or_lock") {
			prefix := rapid.SampledFrom(prefixes).Draw(rt, "prefix")
			action := rapid.SampledFrom(sensitiveActions).Draw(rt, "action")
			tool := prefix + action
			if rapid.Bool().Draw(rt, "pad_space") {
				tool = " " + tool + " "
			}
			ix := proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  tool,
				ToolInput: json.RawMessage(`{"id":"x"}`),
			}
			dec := EvaluateAgentCard(trustedMain, ix, false, privacy(false))
			if dec.Allowed() || dec.Reason() != "credential_or_lock_write_protected" {
				rt.Fatalf("EvaluateAgentCard(%q) = allowed:%v reason:%q, want denied credential_or_lock_write_protected",
					tool, dec.Allowed(), dec.Reason())
			}
			return
		}

		tool := rapid.SampledFrom(followupNames).Draw(rt, "followup_tool")
		scriptBody := rapid.StringMatching(`[a-z0-9 _/-]{1,24}`).Draw(rt, "script")
		var payload map[string]any
		switch rapid.IntRange(0, 3).Draw(rt, "shape") {
		case 0:
			payload = map[string]any{"action": "create", "script": scriptBody}
		case 1:
			payload = map[string]any{"action": "create", "mode": "script"}
		case 2:
			payload = map[string]any{"action": "create", "task": map[string]any{"script": scriptBody}}
		default:
			payload = map[string]any{"action": "update", "changes": map[string]any{"mode": strings.ToUpper("script")}}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			rt.Fatal(err)
		}
		ix := proto.Interaction{
			Kind:      proto.IxPermission,
			ToolName:  tool,
			ToolInput: raw,
		}
		dec := EvaluateAgentCard(trustedMain, ix, false, privacy(false))
		if dec.Allowed() || dec.Reason() != "scheduled_script_owner_only" {
			rt.Fatalf("EvaluateAgentCard(%q, %s) = allowed:%v reason:%q, want denied scheduled_script_owner_only",
				tool, raw, dec.Allowed(), dec.Reason())
		}
	})
}
