package tonecards_test

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func planConversation(t *testing.T, conversation assistantwire.ToneConversation) tonecards.Ask {
	t.Helper()
	c := tonecards.New(newHost(&memSets{}))
	ask, err := c.Plan(t.Context(), "example-style", assistantwire.ToneProposal{
		Base:         0,
		Conversation: conversation,
		Cards:        []assistantwire.ToneCardDraft{casualDraft()},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return ask
}

func withConversationTitle(t *testing.T, ask tonecards.Ask, title string, found bool) tonecards.Ask {
	t.Helper()
	ask, err := ask.WithConversationTitle(title, found)
	if err != nil {
		t.Fatalf("WithConversationTitle: %v", err)
	}
	return ask
}

func TestToneProposalConversationShowsStoredTitle(t *testing.T) {
	ask := withConversationTitle(t, planConversation(t, "lark:oc_secret-reference"), "Project review", true)
	summary := ask.Summary(i18n.En)
	if !strings.Contains(summary, "Only for this conversation: Project review") {
		t.Fatalf("summary did not use the stored title:\n%s", summary)
	}
	if strings.Contains(summary, "oc_secret-reference") {
		t.Fatalf("summary echoed the raw conversation reference:\n%s", summary)
	}
}

func TestToneProposalUnknownConversationShowsUnknownReference(t *testing.T) {
	ask := withConversationTitle(t, planConversation(t, "lark:oc_forged-reference"), "", false)
	summary := ask.Summary(i18n.En)
	if !strings.Contains(summary, "Only for this conversation: unknown conversation reference") {
		t.Fatalf("summary did not mark the reference unknown:\n%s", summary)
	}
	if strings.Contains(summary, "oc_forged-reference") {
		t.Fatalf("summary echoed the raw unknown reference:\n%s", summary)
	}
}

func TestToneProposalConversationTitleSurvivesCardInput(t *testing.T) {
	ask := withConversationTitle(t, planConversation(t, "conv_known"), "Project review", true)
	raw, err := json.Marshal(ask)
	if err != nil {
		t.Fatal(err)
	}
	var restored tonecards.Ask
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if got := restored.Summary(i18n.En); !strings.Contains(got, "Only for this conversation: Project review") {
		t.Fatalf("restored summary = %q", got)
	}
}

func planSizedConversation(t *testing.T, variableRules int) tonecards.Ask {
	t.Helper()
	const fixedCards = 14
	drafts := make([]assistantwire.ToneCardDraft, 0, fixedCards+1)
	for i := 0; i < fixedCards; i++ {
		draft := casualDraft()
		draft.Name = "Size card " + string(rune('A'+i))
		draft.Rules = strings.Repeat("x", assistantwire.ToneCardRulesMost)
		draft.DefaultUse = ""
		drafts = append(drafts, draft)
	}
	draft := casualDraft()
	draft.Name = "Size card O"
	draft.Rules = strings.Repeat("y", variableRules)
	draft.DefaultUse = ""
	drafts = append(drafts, draft)

	c := tonecards.New(newHost(&memSets{}))
	ask, err := c.Plan(t.Context(), "example-style", assistantwire.ToneProposal{
		Base:         0,
		Conversation: "lark:oc_title_size",
		Cards:        drafts,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return ask
}

func summaryRuneMax(ask tonecards.Ask) int {
	var max int
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if n := utf8.RuneCountInString(ask.Summary(lang)); n > max {
			max = n
		}
	}
	return max
}

func TestConversationTitleRevalidatesSummarySize(t *testing.T) {
	lo, hi := 1, assistantwire.ToneCardRulesMost
	for lo <= hi {
		mid := (lo + hi) / 2
		_, err := planSizedConversation(t, mid).WithConversationTitle("A", true)
		switch {
		case err == nil:
			lo = mid + 1
		case code(err) == assistantwire.CodeToneTooLarge:
			hi = mid - 1
		default:
			t.Fatalf("WithConversationTitle: %v", err)
		}
	}
	if hi < 1 {
		t.Fatal("a short title did not fit any valid proposal")
	}

	ask := planSizedConversation(t, hi)
	if unknown := summaryRuneMax(ask); unknown <= assistantwire.ToneSummaryMost {
		t.Fatalf("unknown-title placeholder was %d runes, want over %d", unknown, assistantwire.ToneSummaryMost)
	}
	short, err := ask.WithConversationTitle("A", true)
	if err != nil {
		t.Fatalf("short title did not release the placeholder: %v", err)
	}
	if got := summaryRuneMax(short); got > assistantwire.ToneSummaryMost {
		t.Fatalf("short-title summary was %d runes, want at most %d", got, assistantwire.ToneSummaryMost)
	}

	longTitle := strings.Repeat("L", outboundtext.MaxChatTitleRunes)
	if _, err := ask.WithConversationTitle(longTitle, true); code(err) != assistantwire.CodeToneTooLarge {
		t.Fatalf("long title error = %v, want %q", err, assistantwire.CodeToneTooLarge)
	}
}
