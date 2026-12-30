package larkcli

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestInboxHandoffPromptKeepsContextWindowAndConfirmation(t *testing.T) {
	prompt := prompts.RenderInboxItem(prompts.InboxItem{Source: "larkcli", Kind: "bot_handoff"})
	for _, want := range []string{
		"This is a handoff, not a new request for the owner.",
		"Any reply to Lark requires the owner's confirmation.",
		"Current messages (new activity):",
		"Background history (context only, not new requests):",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("handoff prompt lost %q: %s", want, prompt)
		}
	}
}

// The marks are spelled exactly as the tier criteria name them.
func TestContextMarksMatchTheTierCriteria(t *testing.T) {
	criteria := prompts.RenderInboxTriage(prompts.InboxTriage{})
	for _, mark := range []string{inboxread.MarkOwner, inboxread.MarkAll} {
		if !strings.Contains(criteria, "「"+mark+"」") {
			t.Errorf("the tier criteria do not name the mark %q", mark)
		}
	}
}

func TestContextSectionsMatchThePrompt(t *testing.T) {
	context := formats.InboxContext("New", "Earlier")
	for _, kind := range []string{"dm", "bot", "mention", "group"} {
		p := prompts.RenderInboxItem(prompts.InboxItem{Source: "larkcli", Kind: kind})
		for _, section := range []string{"Current messages (new activity):", "Background history (context only, not new requests):"} {
			if !strings.Contains(context, section) || !strings.Contains(p, section) {
				t.Errorf("%s: the context and prompt must agree on %q", kind, section)
			}
		}
	}
}
