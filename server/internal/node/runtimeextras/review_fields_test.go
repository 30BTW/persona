package runtimeextras

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSanitizeAskInteractionClearsReviewFlag(t *testing.T) {
	got := SanitizeAskInteraction(proto.Interaction{Kind: proto.IxPermission, RequiresReview: true}, false, "", "")
	if got.RequiresReview {
		t.Fatalf("node-supplied review flag survived: %+v", got)
	}
}

// A card names a bot only on the word of the built-in bridge, which runs the bots.
func TestAskCardNamesABotOnTheBridgesWordAlone(t *testing.T) {
	for _, tc := range []struct {
		ofBots     bool
		said, want *proto.BotRef
	}{{true, &proto.BotRef{ID: "bot-1", Name: " Helper "}, &proto.BotRef{ID: "bot-1", Name: "Helper"}}, {false, &proto.BotRef{ID: "bot-1"}, nil}, {true, nil, nil}} {
		ix := proto.Interaction{Bot: tc.said}
		if ResolveAskCardIdentity(&ix, "", "", "rt", tc.ofBots, false, proto.Session{}); !ix.Bot.Equal(tc.want) {
			t.Errorf("%+v from a runtime of bots %v: %+v, want %+v", tc.said, tc.ofBots, ix.Bot, tc.want)
		}
	}
}
