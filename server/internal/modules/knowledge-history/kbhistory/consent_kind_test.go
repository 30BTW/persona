package kbhistory

import (
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
)

// The history plan's facts use the same unified kind rule as daily ingestion: every plan chat is a
// chat-domain fact, so an empty or source-made-up kind normalizes to group instead of bypassing the selection.
func TestChatFactsUseUnifiedChatDomainKind(t *testing.T) {
	cases := []struct {
		name       string
		chat       planChat
		wantKind   string
		wantSelect bool
	}{
		{"known group", planChat{ID: "g", Kind: "group"}, "group", true},
		{"empty kind normalizes to group", planChat{ID: "u", Kind: ""}, "group", true},
		{"made-up kind normalizes to group", planChat{ID: "x", Kind: "folded-kind"}, "group", true},
		{"synthetic unlisted kind normalizes to group", planChat{ID: "ul", Kind: Unlisted}, "group", true},
		{"known dm with bot flag keeps dm kind", planChat{ID: "b", Kind: "dm", Bot: true}, "dm", true},
		{"known official", planChat{ID: "o", Kind: "official"}, "official", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := chatFacts("imchat", tc.chat)
			if !f.ChatDomain {
				t.Fatal("history facts must be chat-domain")
			}
			if f.EffectiveKind() != tc.wantKind {
				t.Fatalf("effective kind = %q, want %q (raw %q)", f.EffectiveKind(), tc.wantKind, f.Kind)
			}
			if f.Selected() != tc.wantSelect {
				t.Fatalf("Selected = %v, want %v", f.Selected(), tc.wantSelect)
			}
			if tc.chat.Bot && !f.Bot {
				t.Fatal("Bot flag was not carried into the selection facts")
			}
		})
	}
}

// An unknown kind in the plan is read exactly like a default-off group: only the personal rules read it; turning
// the group rule on reads it whole. This is the parity the chat-kind rule locks with daily ingestion.
func TestNeedUnknownKindMatchesGroup(t *testing.T) {
	ret := kb.Retention{TextDays: 365, AttachmentDays: 30}
	def := kb.Defaults()
	got := Need(&def, ret, "imchat", planChat{ID: "x", Kind: "made-up"})
	if !got.Read || got.Whole || !got.Personal || !got.Mine || !got.Mentions {
		t.Fatalf("default selection on unknown kind: %+v (want personal mine+mentions)", got)
	}

	groupOn := kb.Defaults()
	r := groupOn.Messages.Rules[kb.RuleGroup]
	r.On = true
	groupOn.Messages.Rules[kb.RuleGroup] = r
	whole := Need(&groupOn, ret, "imchat", planChat{ID: "x", Kind: ""})
	if !whole.Read || !whole.Whole {
		t.Fatalf("group-on selection on empty kind: %+v (want whole)", whole)
	}

	// With the personal rules off and the group rule off, an unknown-kind chat is not read at all.
	personalOff := kb.Defaults()
	for _, name := range []string{kb.RuleMentions, kb.RuleMine} {
		rr := personalOff.Messages.Rules[name]
		rr.On = false
		personalOff.Messages.Rules[name] = rr
	}
	if none := Need(&personalOff, ret, "imchat", planChat{ID: "x", Kind: "weird"}); none.Read {
		t.Fatalf("unknown kind with all matching rules off: %+v (want no read)", none)
	}
}

// Source overrides reach the history plan through the same EffectiveMessageRule resolver: a source override that turns the
// group rule on makes the plan read that source's unknown/empty-kind chats whole, while another source keeps the
// global default.
func TestNeedHonoursSourceOverride(t *testing.T) {
	ret := kb.Retention{TextDays: 365, AttachmentDays: 30}
	sel := kb.Defaults()
	sel.Messages.Sources = map[string]map[string]kb.MessageRule{
		"imchat": {
			kb.RuleGroup: {On: true},
		},
	}
	if err := sel.Validate(); err != nil {
		t.Fatal(err)
	}
	imchat := Need(&sel, ret, "imchat", planChat{ID: "g", Kind: "group", FiledAs: "imchat"})
	if !imchat.Whole {
		t.Fatalf("imchat group override should read whole: %+v", imchat)
	}
	other := Need(&sel, ret, "otherim", planChat{ID: "g", Kind: "group", FiledAs: "otherim"})
	if other.Whole {
		t.Fatalf("the other source must keep the global group-off personal plan: %+v", other)
	}
	// An override keyed by the filing source applies even when the driver connector id differs.
	filed := Need(&sel, ret, "connector", planChat{ID: "g", Kind: "group", FiledAs: "imchat"})
	if !filed.Whole {
		t.Fatalf("filed-as imchat override should apply: %+v", filed)
	}
}

// Bot-rule parity on the history plan: a dm-kind chat with Bot=true is judged by the default-off bot rule for a plain
// message, so the plan is personal-only (the personal rules still read the owner's messages).
func TestNeedBotFlagRoutesToBotRule(t *testing.T) {
	ret := kb.Retention{TextDays: 365, AttachmentDays: 30}
	sel := kb.Defaults()
	got := Need(&sel, ret, "imchat", planChat{ID: "b", Kind: "dm", Bot: true})
	if !got.Read || got.Whole {
		t.Fatalf("bot dm under defaults: %+v (want personal, not whole)", got)
	}
}
