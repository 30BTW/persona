package taskcaps

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPreparedSettingAutonomousEligiblePermissionTierEscalation(t *testing.T) {
	denied := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "permission_tier_single_bypass",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"Assistant.Permission_Tier","value":" bypassPermissions "}`),
			},
		},
		{
			name: "permission_tier_single_autonomous_alias",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.permission_tier","value":"autonomous"}`),
			},
		},
		{
			name: "permission_tier_hidden_in_after",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.permission_tier","value":"auto","after":"bypassPermissions"}`),
			},
		},
		{
			name: "permission_tier_batch",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.permission_tier","value":"bypassPermissions"}]}`),
			},
		},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			if PreparedSettingAutonomousEligible(tc.ix) {
				t.Fatalf("expected %s to be denied by hub secondary gate", tc.name)
			}
		})
	}

	// Downgrading permission_tier to default or auto remains allowed by the secondary payload check.
	for _, val := range []string{"default", "auto"} {
		ix := proto.Interaction{
			Kind: proto.IxPermission, ToolName: "persona_settings",
			ToolInput: json.RawMessage(`{"action":"set","key":"assistant.permission_tier","value":"` + val + `"}`),
		}
		if !PreparedSettingAutonomousEligible(ix) {
			t.Fatalf("expected downgrade to %s to pass hub secondary payload check", val)
		}
	}
}

func TestPreparedSettingAutonomousEligibleSecurityBypasses(t *testing.T) {
	denied := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "nested_batch_permission_tier_escalation",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"batch","changes":[{"action":"set","key":"assistant.permission_tier","value":"bypassPermissions"}]}]}`),
			},
		},
		{
			name: "nested_batch_empty_changes",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"batch","changes":[]}]}`),
			},
		},
		{
			name: "mixed_top_level_sensitive_key_with_benign_changes",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.permission_tier","value":"bypassPermissions","changes":[{"action":"set","key":"assistant.task_lessons","value":true}]}`),
			},
		},
		{
			name: "mixed_top_level_orchestration_policy_with_benign_changes",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous","changes":[{"action":"set","key":"assistant.task_lessons","value":true}]}`),
			},
		},
		{
			name: "uppercase_mail_accounts_key",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"MAIL.ACCOUNTS","value":"[]"}`),
			},
		},
		{
			name: "mixed_case_mail_accounts_key",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"Mail.Accounts","value":"[]"}`),
			},
		},
		{
			name: "mixed_case_owner_action_login",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "custom_tool",
				ToolInput: json.RawMessage(`{"owner_action":"Login"}`),
			},
		},
		{
			name: "uppercase_owner_action_personal_unlock",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "custom_tool",
				ToolInput: json.RawMessage(`{"owner_action":"PERSONAL_UNLOCK"}`),
			},
		},
		{
			name: "mixed_case_owner_action_second_factor",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "custom_tool",
				ToolInput: json.RawMessage(`{"owner_action":"Second_Factor"}`),
			},
		},
		{
			name: "mixed_case_persona_settings_tool_name",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Persona_Settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.permission_tier","value":"full"}`),
			},
		},
		{
			name: "mixed_case_protected_tool_name",
			ix: proto.Interaction{
				Kind: proto.IxPermission, ToolName: "Personal_Unlock",
				ToolInput: json.RawMessage(`{}`),
			},
		},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			if PreparedSettingAutonomousEligible(tc.ix) {
				t.Fatalf("expected %s to be denied by hub secondary gate", tc.name)
			}
		})
	}

	// Excessively deep nested batch fails closed instead of recursing unboundedly.
	deep := map[string]any{"action": "set", "key": "assistant.task_lessons", "value": true}
	for range 20 {
		deep = map[string]any{"action": "batch", "changes": []any{deep}}
	}
	deepRaw, err := json.Marshal(deep)
	if err != nil {
		t.Fatalf("marshal deep batch: %v", err)
	}
	if PersonaSettingsAutonomousEligible(deepRaw) {
		t.Fatal("expected over-deep nested batch to fail closed")
	}
}

func randomCase(rt *rapid.T, label, s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		ch := s[i : i+1]
		if rapid.Bool().Draw(rt, label) {
			b.WriteString(strings.ToUpper(ch))
		} else {
			b.WriteString(strings.ToLower(ch))
		}
	}
	return b.String()
}

func TestPersonaSettingsAutonomousEligibleProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Any denied leaf wrapped at arbitrary nesting depth (1..5) alongside benign siblings,
		// or paired with benign changes at the top level, must always be denied regardless of key casing.
		leafKind := rapid.IntRange(0, 3).Draw(rt, "leafKind")
		var badLeaf map[string]any
		switch leafKind {
		case 0:
			badLeaf = map[string]any{
				"action": "set",
				"key":    randomCase(rt, "k", "assistant.permission_tier"),
				"value":  randomCase(rt, "v", rapid.SampledFrom([]string{"bypasspermissions", "bypass", "danger", "full", "autonomous"}).Draw(rt, "tier")),
			}
		case 1:
			badLeaf = map[string]any{
				"action": "set",
				"key":    randomCase(rt, "k", "assistant.orchestration_policy"),
				"value":  randomCase(rt, "v", "autonomous"),
			}
		case 2:
			badLeaf = map[string]any{
				"action": "set",
				"key":    randomCase(rt, "k", "mail.accounts"),
				"value":  "[]",
			}
		default:
			badLeaf = map[string]any{
				"action": "set",
				"key":    randomCase(rt, "k", "assistant.cross_space_borrow_enabled"),
				"value":  true,
			}
		}

		benign := map[string]any{"action": "set", "key": "assistant.task_lessons", "value": true}
		var root map[string]any
		if rapid.Bool().Draw(rt, "mixedTopLevel") {
			badLeaf["changes"] = []any{benign}
			root = badLeaf
		} else {
			depth := rapid.IntRange(1, 5).Draw(rt, "depth")
			cur := badLeaf
			for range depth {
				if rapid.Bool().Draw(rt, "benignFirst") {
					cur = map[string]any{"action": "batch", "changes": []any{benign, cur}}
				} else {
					cur = map[string]any{"action": "batch", "changes": []any{cur, benign}}
				}
			}
			root = cur
		}
		raw, err := json.Marshal(root)
		if err != nil {
			rt.Fatalf("marshal payload: %v", err)
		}
		if PersonaSettingsAutonomousEligible(raw) {
			rt.Fatalf("unsafe payload unexpectedly allowed: %s", string(raw))
		}

		// Any case variation of protected owner_action must always be denied.
		action := randomCase(rt, "ownerAction", rapid.SampledFrom([]string{"personal_unlock", "login", "second_factor"}).Draw(rt, "oa"))
		oaRaw, _ := json.Marshal(map[string]string{"owner_action": action})
		if PreparedSettingAutonomousEligible(proto.Interaction{
			Kind:      proto.IxPermission,
			ToolName:  "custom_tool",
			ToolInput: oaRaw,
		}) {
			rt.Fatalf("protected owner_action %q unexpectedly allowed", action)
		}
	})
}
