package historyadapt

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Every reason a person reads has words in each language, and none is left as a bare code.
func TestHistoryReasonsHaveWords(t *testing.T) {
	for _, code := range []string{"very_slow_twice", "pause_too_long", "source_stop", "write_failed", "state_unreadable",
		"state_save_failed", "anchors_unreadable", "anchors_save_failed", "plan_save_failed", "call_timeout", "call_connection_closed",
		"call_no_code", "call_unknown_code", "not_ready_after_call", "stop_file", "asked", "source_pace", "transient", "slow",
		"slow_deferred_chat", "very_slow", "very_slow_list", "slow_repeated", "plan_changed", "not_approved", "no_plan", "plan_gone",
		"plan_unreadable", "disabled", "not_listed", "error"} {
		for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			r := newReason(code, "method", "history", "code", "x", "ms", "1", "limit", "1", "minutes", "1", "hours", "2", "class", "error",
				"chat", "abc", "count", "3", "of", "20", "mult", "2.0", "seconds", "60")
			if got := historyReasonText(l, r); got == r.String() || strings.Contains(got, "{") {
				t.Fatalf("%s in %s: %q", code, l, got)
			}
		}
	}
	if got := historyReasonText("en", historyReason{Code: "asked", Text: "my words"}); !strings.Contains(got, "my words") {
		t.Fatalf("text: %q", got)
	}
}

func TestReasonTextPreservation(t *testing.T) {
	r := historyReason{
		Code: "source_stop",
		Args: map[string]string{"text": "clobbered"},
		Text: "rate limited",
	}
	if got := historyReasonText(i18n.En, r); got != "the source asked to stop: rate limited" {
		t.Fatalf("historyReasonText = %q, want %q", got, "the source asked to stop: rate limited")
	}
}

type noticeHost struct {
	statusHost
	title, body string
}

func (h *noticeHost) Notify(_ context.Context, title, body string) { h.title, h.body = title, body }

func TestHistoryStoppedTranslations(t *testing.T) {
	for _, code := range []string{"not_approved", "no_plan", "plan_gone", "plan_unreadable", "error", "plan_changed", "plan_save_failed"} {
		bodies := map[string]bool{}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			h := &noticeHost{statusHost: statusHost{lang: lang}}
			(&controls{host: h}).stopped(t.Context(), "sample", newReason(code, "count", "2", "class", "permission"))
			if h.title == "" || !strings.Contains(h.body, "sample") || strings.ContainsAny(h.title+h.body, "{}") || strings.Contains(h.body, "assistant-kb_history") || bodies[h.body] {
				t.Fatalf("%s in %s: %q %q", code, lang, h.title, h.body)
			}
			bodies[h.body] = true
		}
	}
}

func TestImportRecoveryMessages(t *testing.T) {
	for _, key := range []string{"assistant-kb_history.step_action_title", "assistant-kb_history.step_handoff", "assistant-kb_history.step_account", "assistant-kb_history.step_source_unavailable", "assistant-kb_history.step_sandbox", "assistant-kb_history.step_update", "assistant-kb_history.step_review", "extension-status.sandbox_required", "hub-extension_sandbox.start_blocked"} {
		seen := map[string]bool{}
		for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			text := i18n.T(l, key, i18n.Args{"why": "probe", "source": "example"})
			if text == "" || text == key || seen[text] || strings.ContainsAny(text, "{}") {
				t.Fatal(key, l, text)
			}
			seen[text] = true
		}
	}
}
