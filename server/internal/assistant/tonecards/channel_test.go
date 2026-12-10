package tonecards_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A public mention resolves as the owner at channel_reply: nothing says the chat stays inside the owner's organisation,
// so every shape derives public_professional (never familiar or large_group), Lark's family folds to lark, a binding
// for the chat wins, and a private turn or an owner-only card never gives a block.
func TestMentionBlockPlaces(t *testing.T) {
	ctx := context.Background()
	defaults := []assistantwire.ToneBinding{
		{Audience: assistantwire.ToneAudienceOwner, Card: "tc_00000000000000a1"},
		{Setting: assistantwire.ToneSettingFamiliar, Card: "tc_00000000000000a1"},
		{Setting: assistantwire.ToneSettingLargeGroup, Card: "tc_00000000000000a2"},
		{Setting: assistantwire.ToneSettingPublicProfessional, Card: "tc_00000000000000a3"},
	}
	c := sessionComponent(defaults...)
	for _, tc := range []struct {
		name                string
		public              bool
		channel, kind, chat string
		want                string // the rules the block carries, "" for no block
	}{
		{"private turn", false, "examplechat", "group", "oc_1", ""},
		{"direct chat", true, "examplechat", "direct", "oc_1", pushRules},
		{"group chat", true, "examplechat", "group", "oc_1", pushRules},
		{"topic chat", true, "examplechat", " topic ", "oc_1", pushRules},
		{"chat not named", true, "examplechat", "", "oc_1", pushRules},
		{"chat shape unknown", true, "examplechat", "announcement-ish", "", pushRules},
	} {
		got := c.MentionBlock(ctx, tc.public, tc.channel, tc.kind, tc.chat)
		switch {
		case tc.want == "" && got != "":
			t.Errorf("%s: block %q", tc.name, got)
		case tc.want != "" && (!strings.Contains(got, tc.want) || strings.Contains(got, ownerRules)):
			t.Errorf("%s: block %q, want the card with %q", tc.name, got, tc.want)
		case tc.want != "" && !strings.Contains(got, "in first person"):
			t.Errorf("%s: not written as the owner: %q", tc.name, got)
		}
	}

	// Lark's family is one channel, and a binding for the one chat beats it (no setting binding, which would beat a
	// channel's).
	c = sessionComponent(assistantwire.ToneBinding{Audience: assistantwire.ToneAudienceOwner, Card: "tc_00000000000000a1"},
		assistantwire.ToneBinding{Surface: assistantwire.ToneSurfaceChannelReply, Channel: "lark", Card: "tc_00000000000000a4"},
		assistantwire.ToneBinding{Conversation: "lark:oc_9", Card: "tc_00000000000000a1"})
	if got := c.MentionBlock(ctx, true, "larkx", "group", "oc_1"); !strings.Contains(got, larkRules) {
		t.Errorf("larkx is not lark: %q", got)
	}
	if got := c.MentionBlock(ctx, true, "larkx", "group", "oc_9"); !strings.Contains(got, ownerRules) {
		t.Errorf("the chat's own binding lost: %q", got)
	}
	// A chat id a binding cannot name leaves the conversation out; the place still resolves.
	if got := c.MentionBlock(ctx, true, "larkx", "group", "oc\x00"+strings.Repeat("x", 300)); !strings.Contains(got, larkRules) {
		t.Errorf("an unnameable chat lost the channel's card: %q", got)
	}

	// Only the owner's card stored: a mention speaks as the owner to others, so it gets none.
	c = sessionComponent(assistantwire.ToneBinding{Audience: assistantwire.ToneAudienceOwner, Card: "tc_00000000000000a1"})
	if got := c.MentionBlock(ctx, true, "examplechat", "direct", "oc_1"); got != "" {
		t.Errorf("the owner's card reached a mention: %q", got)
	}
	// No binding: nothing, so the mention's message stays as it was.
	if got := sessionComponent().MentionBlock(ctx, true, "examplechat", "direct", "oc_1"); got != "" {
		t.Errorf("a block with no binding: %q", got)
	}
}
