//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Every Inbox AI-twin turn prompt (in all supported languages, with or without attached KB context) must explicitly
// direct conclusions to kb_update instead of shared auto-memory.
func TestInboxAgentPromptDirectsConclusionsToKBNotMemory(t *testing.T) {
	for _, tc := range []struct {
		lang      string
		wantNoMem string
		wantKB    string
	}{
		{"", "不要写共用自动记忆", "kb_update"},
		{"English", "Do not write shared auto-memory", "kb_update"},
		{"日本語", "共用の自動メモリ", "kb_update"},
	} {
		for _, withKB := range []bool{false, true} {
			name := tc.lang
			if name == "" {
				name = "zh-Hans"
			}
			if withKB {
				name += "/with-kb"
			} else {
				name += "/no-kb"
			}
			t.Run(name, func(t *testing.T) {
				a := prompts.InboxAgent{
					Language: tc.lang,
					Owner:    "Example owner",
					EventID:  "mail:42",
					Title:    "Schedule follow-up",
					Item:     prompts.InboxItem{Language: tc.lang, Kind: "mail", Context: "Can we move Friday's review?"},
				}
				if withKB {
					a.KB = &prompts.KBContext{ChatName: "Example chat", ChatID: "chat_1", Summary: "Project review"}
				}
				got := prompts.RenderInboxAgent(a)
				if !strings.Contains(got, tc.wantNoMem) {
					t.Errorf("missing no-auto-memory rule %q in:\n%s", tc.wantNoMem, got)
				}
				if !strings.Contains(got, tc.wantKB) {
					t.Errorf("missing kb_update guidance %q in:\n%s", tc.wantKB, got)
				}
			})
		}
	}
}

// kb_update remains allowed for OriginInbox without popping an approval card, and continues enforcing its synchronous
// sensitivity check (kbWriteCheckOf) when sensitive information is present.
func TestInboxKBUpdateAllowedWithSensitivityCheckNoCard(t *testing.T) {
	h, _, it := handledHub(t)
	h.knowledge = newKnowledge(h.Service, &knowledge.Options{Dir: t.TempDir()})
	h.f.mu.Lock()
	h.f.hello.KB = &KBSettings{}
	h.f.mu.Unlock()
	t.Cleanup(h.knowledge.End)
	h.originSet(t.Context(), "server", "s1", OriginInbox, it.ID, "")

	// 1. Ordinary conclusion succeeds directly with 0 approval cards.
	res := h.mcpCallWithOrigin(
		t.Context(), "server", "s1", "kb_update",
		json.RawMessage(`{"kind":"projects","id":"alpha","log":"Moved Friday review to Monday."}`),
		true, OriginInbox,
	)
	if res.IsError || !strings.Contains(toolText(res), "Saved projects/alpha.") {
		t.Fatalf("OriginInbox kb_update failed: %+v", res)
	}
	if cards := len(h.pendingInteractions()); cards != 0 {
		t.Fatalf("OriginInbox kb_update popped %d approval card(s), want 0", cards)
	}

	// 2. Sensitive content (tagged health by info.tag) is still refused synchronously by kbWriteCheckOf with 0 approval
	// cards and nothing saved.
	h.noInfoTag = false
	h.f.fakeModel(t)
	h.f.mu.Lock()
	h.f.infoTag = `{"categories":["health"]}`
	h.f.mu.Unlock()
	sensRes := h.mcpCallWithOrigin(
		t.Context(), "server", "s1", "kb_update",
		json.RawMessage(`{"kind":"projects","id":"alpha","log":"Private medical lab result."}`),
		true, OriginInbox,
	)
	if !sensRes.IsError || !strings.Contains(toolText(sensRes), "sensitive information") {
		t.Fatalf("expected sensitivity guard to refuse sensitive kb_update, got: %+v", sensRes)
	}
	if cards := len(h.pendingInteractions()); cards != 0 {
		t.Fatalf("sensitive kb_update refusal popped %d approval card(s), want 0", cards)
	}
}
