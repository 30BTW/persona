//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The Feishu chat is the lark module's (lark_chat.go): these tests reach it as the core does, through the port, and
// read its state as it is stored (the settings row botStateKey, in the shape below).

// chatCards are the cards in the chat's records.
func chatCards(s *Service) map[string]botCard {
	var cards map[string]botCard
	s.larkModule().Book(context.Background(), func(b assistantwire.ChatBook) { cards = b.Cards() })
	return cards
}

// botAnswer hands the owner's text message mid (replying to parent in the thread rooted at root, with action) to the
// chat and says whether the chat took it as the answer to a card: it did not go on into a conversation.
func botAnswer(t testing.TB, s *Service, f *fakeHub, mid, text, action, root, parent string) bool {
	t.Helper()
	before := len(sendOnces(f))
	feishuSay(t, s, f, nil, p2pText(mid, text, root, parent), action)
	return len(sendOnces(f)) == before
}
