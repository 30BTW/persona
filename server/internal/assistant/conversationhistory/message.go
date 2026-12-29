package conversationhistory

import (
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/pasted"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// SlashCommandRe matches a slash-only instruction (/compact, /clear, /model x…), not the user's words.
var SlashCommandRe = lazyre.New(`^/[A-Za-z][\w:-]*(\s[^\n]*)?$`)

// Message is what assistant.messages gives of an item: the user's and the assistant's text only; tools, thinking,
// notices, injected context and slash commands are left out. A user message a voice call passed on says so with the
// owner's own lines it carries, and one with pasted-looking parts names them with the message without them (#28296).
func Message(it proto.Item) (assistantwire.AssistantMessage, bool) {
	return MessageWithReceipts(it, OwnerReceipts{}, false)
}

// MessageWithReceipts is Message with durable write-once owner receipts (assistant_share_receipts) so messages
// accepted directly from the owner (first turn, app sends, legacy ReplyInput, quiet relay carry, and Hub-authenticated
// ChannelOwner sends) carry origin=human_direct and sender_kind=human across restarts without write side effects.
func MessageWithReceipts(it proto.Item, receipts OwnerReceipts, allowFirstTurn bool) (assistantwire.AssistantMessage, bool) {
	return projectMessage(it, receipts, allowFirstTurn)
}

func projectMessage(it proto.Item, receipts OwnerReceipts, allowFirstTurn bool) (assistantwire.AssistantMessage, bool) {
	if it.Kind != proto.KindText {
		return assistantwire.AssistantMessage{}, false
	}
	origin, senderKind := ClassifyOrigin(it)
	msg := assistantwire.AssistantMessage{Seq: it.Seq, At: it.TS, Truncated: it.FullSize > 0, Origin: origin, SenderKind: senderKind}
	switch it.Role {
	case "user":
		automated := it.From != "" || it.Injected != nil ||
			prompts.StructuredItemSource(it) != nil || prompts.ItemSource(it) != nil ||
			it.NativeLoopID != "" ||
			(it.Botmux != nil && (it.Botmux.Kind == proto.BotmuxTrigger || it.Botmux.SenderType == proto.BotmuxSenderBot)) ||
			isAutomatedOrigin(origin) ||
			(it.ClientMsgID == "" && !prompts.UserAuthoredContext(it.Text) && prompts.ParseInjected(it.Text) != nil)
		if automated {
			return msg, false
		}
		if !applyUserText(&msg, it) {
			return msg, false
		}
		// A channel account alone proves no ownership. Only an exact, complete
		// receipt for this message may refine a structured human sender.
		verified := origin == assistantwire.AssistantMessageOriginChannelHuman &&
			strictReceiptDigestMatches(it, receipts.byClientMsgID[it.ClientMsgID])
		if verified || (it.Botmux == nil && origin == "" && senderKind == "" && receipts.Matches(it, allowFirstTurn)) {
			msg.Origin = assistantwire.AssistantMessageOriginHumanDirect
			msg.SenderKind = assistantwire.AssistantMessageSenderHuman
		}
		if own, kinds := pasted.Split(msg.Text); len(kinds) > 0 {
			msg.Pasted, msg.OwnText = kinds, own
		}
	case "assistant":
		text := strings.TrimSpace(wire.AssistantCardText(it.Text))
		if text == "" {
			return msg, false
		}
		msg.Role, msg.Text = "assistant", text
	default:
		return msg, false
	}
	return msg, true
}
