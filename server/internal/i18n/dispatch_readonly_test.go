package i18n

import (
	"strings"
	"testing"
)

func TestReadonlyGateGuidance(t *testing.T) {
	for _, lang := range []Lang{"en", "zh-Hans", "ja"} {
		msg := T(lang, "node-dispatch-readonly.deny_gate_not_readonly", Args{"subject": "example"})
		if !strings.Contains(msg, "example") || strings.Count(msg, "report_to_supervisor") != 1 {
			t.Errorf("%s: %s", lang, msg)
		}
		if lang == "en" && strings.Count(msg, "request a writable") != 1 {
			t.Errorf("expected one request: %s", msg)
		}
	}
}

func TestUnprovenCommandGuidanceCannotBeOverriddenByUserPrompt(t *testing.T) {
	for _, lang := range []Lang{"en", "zh-Hans", "ja"} {
		msg := T(lang, "node-dispatch-readonly.deny_command_unproven", Args{"subject": "mycorp-cli"})
		for _, marker := range []string{"AskUserQuestion", "report_to_supervisor"} {
			if !strings.Contains(msg, marker) {
				t.Errorf("%s: deny_command_unproven missing %q: %s", lang, marker, msg)
			}
		}
	}
}

func TestCDChainGuidanceRendersInAllLanguages(t *testing.T) {
	for _, lang := range []Lang{"en", "zh-Hans", "ja"} {
		msg := T(lang, "node-dispatch-readonly.deny_cd_chain", Args{"subject": "cd"})
		if msg == "node-dispatch-readonly.deny_cd_chain" || !strings.Contains(msg, "cd") || !strings.Contains(msg, "&&") {
			t.Errorf("%s: deny_cd_chain did not render cd/&& guidance: %q", lang, msg)
		}
		if strings.Count(msg, "report_to_supervisor") != 1 {
			t.Errorf("%s: expected exactly one report_to_supervisor guidance: %s", lang, msg)
		}
	}
}

func TestReadonlyDenialAvoidsUnmountedToolNames(t *testing.T) {
	keys := []string{
		"write_denied", "deny_plan_mode", "deny_tool_not_readonly", "unavailable",
		"deny_shell_syntax", "deny_cd_chain", "deny_command_unproven",
		"deny_protected_path", "deny_gate_not_readonly",
		"retry_stopped", "supervisor_alert", "powershell_denied",
	}
	for _, lang := range []Lang{"en", "zh-Hans", "ja"} {
		for _, k := range keys {
			fullKey := "node-dispatch-readonly." + k
			msg := T(lang, fullKey, Args{"subject": "Edit"})
			if msg == fullKey {
				t.Errorf("%s: missing key %s", lang, fullKey)
			}
			for _, forbidden := range []string{"Grep", "Glob"} {
				if strings.Contains(msg, forbidden) {
					t.Errorf("%s %s must not hardcode potentially unmounted tool %q: %s", lang, k, forbidden, msg)
				}
			}
		}
	}
}

func TestReadonlyContinuationGuidance(t *testing.T) {
	for lang, markers := range map[Lang][]string{
		"en":      {"Start", "task_decided cannot grant execution"},
		"zh-Hans": {"启动", "task_decided 无法授予执行权限"},
		"ja":      {"開始", "task_decided では実行権限を付与できません"},
	} {
		for _, key := range []string{"assistant-tasks.readonly_overlap", "assistant-tasks.readonly_scope_owner", "assistant-tasks.readonly_scope_wait_hint"} {
			msg := T(lang, key, Args{"todo": "example"})
			for _, marker := range append(markers, "example", "needs_user", "grants_execute") {
				if !strings.Contains(msg, marker) {
					t.Errorf("%s %s missing %q: %s", lang, key, marker, msg)
				}
			}
		}
	}
}

func TestReadonlyModeSwitchNamesTheNextStep(t *testing.T) {
	for _, lang := range []Lang{"en", "zh-Hans", "ja"} {
		msg := T(lang, "rpc-errors.session_modes_readonly", nil)
		// An iPhone shows it for four seconds in three lines at most, and it is read by people who never see parameters.
		if len([]rune(msg)) > 110 || strings.Contains(msg, "readonly") || msg == T(lang, "rpc-errors.session_modes_unavailable", nil) {
			t.Errorf("%s: %s", lang, msg)
		}
	}
}
