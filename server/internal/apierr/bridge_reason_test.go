package apierr

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The Orca chat bridge's refusals keep their generic codes (runtime_away, refused, unknown, session_gone) and are worded
// by their reason in the request's language, Orca's own words in a refusal's summary and kept as its detail.
func TestOrcaBridgeRefusalsAreWordedByReason(t *testing.T) {
	for _, tc := range []struct{ code, reason, detail string }{
		{"runtime_away", "orca_away", ""},
		{"runtime_away", "orca_away_page", ""},
		{"refused", "orca_refused", "The chat is busy."},
		{"unknown", "orca_unknown", ""},
		{"session_gone", "orca_session_gone", ""},
		{"unsupported", "orca_closed", ""},
		{"unsupported", "orca_mode_unsupported", "acceptEdits"},
		{"unsupported", "orca_mode_in_orca", ""},
		{"unsupported", "orca_rename_unsupported", ""},
		{"unsupported", "orca_start_unsupported", ""},
		{"unsupported", "orca_start_folder", ""},
		{"unsupported", "orca_start_launcher", "orca-unknown"},
	} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			data, _ := json.Marshal(map[string]any{"reason": tc.reason, "detail": tc.detail})
			err := &rpc.Error{Code: tc.code, Message: "node words", Data: data}
			rec := httptest.NewRecorder()
			body := call(t, langWriter{rec, lang}, rec, err)
			want := i18n.T(lang, "rpc-errors."+tc.reason, i18n.Args{"detail": tc.detail})
			if body["error"] != want || body["code"] != tc.code || want == "" || strings.Contains(want, "rpc-errors.") {
				t.Fatalf("%s %s: %v, want %q", tc.reason, lang, body, want)
			}
			if tc.detail != "" && (body["detail"] != tc.detail || !strings.Contains(want, tc.detail)) {
				t.Fatalf("%s %s: detail %v", tc.reason, lang, body)
			}
		}
	}
}

// A chat Orca can't open for its provider on that computer (#17684) is worded by why, naming the provider (data
// program) in the request's language; Orca's own words are the detail beside it.
func TestOrcaChatUnavailableIsWordedWithTheProvider(t *testing.T) {
	const orcaWords = "Codex can't open as a chat here because its chat runtime isn't installed on this host (install it from a new chat tab in Orca). Start it in a terminal instead."
	for _, reason := range []string{"orca_chat_runtime_missing", "orca_chat_unavailable"} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			data, _ := json.Marshal(map[string]any{"reason": reason, "program": "Codex", "detail": orcaWords, "delivered": "none"})
			rec := httptest.NewRecorder()
			body := call(t, langWriter{rec, lang}, rec, &rpc.Error{Code: "unsupported", Message: "node words", Data: data})
			want := i18n.T(lang, "rpc-errors."+reason, i18n.Args{"program": "Codex"})
			if body["error"] != want || body["code"] != "unsupported" || !strings.Contains(want, "Codex") ||
				strings.Contains(want, "{") || strings.Contains(want, "rpc-errors.") {
				t.Fatalf("%s %s: %v, want %q", reason, lang, body, want)
			}
			if body["detail"] != orcaWords {
				t.Fatalf("%s %s: detail %v", reason, lang, body["detail"])
			}
		}
	}
}

func TestT3CodeQueueRecoveryError(t *testing.T) {
	detail := "[?] first\n[-] " + strings.Repeat("long <&> ", 300) + "\n{detail}."
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, tc := range []struct{ reason, message string }{
			{"t3code_queue_recovery", "T3 Code queue delivery is uncertain"},
			{"t3code_queue_recovery_truncated", "T3 Code queue delivery is uncertain"},
			{"", "the Codex message was sent into the running turn but could not be removed from its queue"},
			{"", "the queued messages are still shown as queued"}, // Claude Code
		} {
			reason := tc.reason
			fields := map[string]string{"delivered": "unknown"}
			want := i18n.T(lang, "rpc-errors.in_doubt")
			if reason != "" {
				fields["reason"], fields["detail"] = reason, detail
				want = i18n.T(lang, "rpc-errors."+reason, i18n.Args{"detail": detail})
			}
			data, _ := json.Marshal(fields)
			rec := httptest.NewRecorder()
			body := call(t, langWriter{rec, lang}, rec, &rpc.Error{Code: "send_now_in_doubt", Message: tc.message, Data: data})
			if rec.Code != 409 || body["code"] != "send_now_in_doubt" || body["delivered"] != "unknown" || body["error"] != want {
				t.Fatalf("%s %q: HTTP %d, %v", lang, reason, rec.Code, body)
			}
			if reason == "t3code_queue_recovery_truncated" && want == i18n.T(lang, "rpc-errors.t3code_queue_recovery", i18n.Args{"detail": detail}) {
				t.Fatalf("%s: missing truncation warning", lang)
			}
			if reason != "" && (!strings.Contains(want, detail) || body["detail"] != detail) {
				t.Fatalf("%s %s: recovery text changed", lang, reason)
			}
		}
	}
}

func TestQueueMarkerInLocalizedError(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		var shown []string
		for _, detail := range []string{`[?] "accepted\n\u005b-] second"`, "[?] \"accepted\"\n[-] \"second\""} {
			data, _ := json.Marshal(map[string]string{"reason": "t3code_queue_recovery", "delivered": "unknown", "detail": detail})
			rec := httptest.NewRecorder()
			body := call(t, langWriter{rec, lang}, rec, &rpc.Error{Code: "send_now_in_doubt", Message: "queue state unknown", Data: data})
			message, _ := body["error"].(string)
			if rec.Code != 409 || !strings.HasSuffix(message, detail) || !strings.Contains(message, "JSON") {
				t.Fatalf("%s: %q", lang, message)
			}
			shown = append(shown, strings.Join(strings.Fields(message), " "))
		}
		if shown[0] == shown[1] {
			t.Fatalf("%s: one message looks like two", lang)
		}
	}
}
