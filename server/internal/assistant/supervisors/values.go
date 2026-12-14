package supervisors

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// ConversationID is a conversation id as supervisors knows it. The zero ConversationID is no conversation id;
// ParseConversationID never makes one.
type ConversationID struct{ conversation string }

// ParseConversationID is the conversation id raw names; empty text is invalid.
func ParseConversationID(raw string) (out outcome.Of[ConversationID, Fail]) {
	if parts := conversationIDRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(ConversationID{conversation: raw})
}

// conversationIDRule adds what is wrong with raw as a conversation id to parts.
func conversationIDRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, raw != "" && strings.IndexFunc(raw, unicode.IsSpace) < 0, "supervisors.conversation.empty", "conversation")
}

// Wire is the conversation id as the wire carries it. Adapters only.
func (c ConversationID) Wire() string { return c.conversation }
