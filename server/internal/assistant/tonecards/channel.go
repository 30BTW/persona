package tonecards

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// MentionBlock is the tone card block a turn answering a public mention carries in its message (channel/
// mention_message, after the public caution, which wins over it), "" when the turn is not public or no card applies.
// The owner writes in someone else's chat, so the place is channel_reply as the owner: the channel id as a binding
// names it (Lark's family is lark), the chat as <channel>:<chat id>, a group or topic chat as the group audience and any
// other (a direct chat, or one the channel did not name) as a contact. The chat's shape is the only signal here and
// nothing says the chat stays inside the owner's organisation, so the setting derives to public_professional. The
// message is pinned when the turn is checkpointed, so a changed card speaks from the next mention on. card is the card
// in the block (outboundvoice.ToneCardOf), which the turn keeps so the ledger rows of its answer name it.
func (c *Component) MentionBlock(ctx context.Context, public bool, channelID, chatKind, chatID string) (block string, card proto.ToneCardRef) {
	if !public || !c.HasCards(ctx) {
		return "", proto.ToneCardRef{}
	}
	ch := toneChannel(channelID)
	place := assistantwire.TonePlace{Surface: assistantwire.ToneSurfaceChannelReply, Audience: assistantwire.ToneAudienceContact, Channel: ch}
	switch shape := assistantwire.ToneChatShape(strings.TrimSpace(chatKind)); shape {
	case assistantwire.ToneChatGroup, assistantwire.ToneChatTopic:
		place.Audience, place.Signals.Chat = assistantwire.ToneAudienceGroup, shape
	case assistantwire.ToneChatDirect:
		place.Signals.Chat = shape
	}
	// A chat a binding cannot name leaves the conversation out rather than making the whole place invalid.
	if ref := string(ch) + ":" + strings.TrimSpace(chatID); ch != "" && strings.TrimSpace(chatID) != "" && refValid(ref) {
		place.Conversation = assistantwire.ToneConversation(ref)
	}
	res := c.Resolve(ctx, place)
	return res.Block, outboundvoice.ToneCardOf(res)
}
