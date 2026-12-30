package botguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// GroupBinding stays the same when the same paired app changes provider.
func GroupBinding(api botport.Client, openID string, at time.Time, chat string) string {
	sum := sha256.Sum256([]byte(api.Domain() + "\x00" + api.AppID() + "\x00" + openID + "\x00" + at.UTC().Format(time.RFC3339Nano) + "\x00" + chat))
	return outboundvoice.GroupBotPrefix + hex.EncodeToString(sum[:16])
}

func GroupMember(ctx context.Context, api botport.Client, chat, reply string) bool {
	mode, _, err := api.ChatKind(ctx, chat)
	if err != nil || mode != "group" && mode != "topic" {
		return false
	}
	if reply != "" {
		items, err := api.Message(ctx, reply)
		if err != nil || len(items) != 1 || items[0].Deleted || items[0].MessageID != reply || items[0].ChatID != chat {
			return false
		}
	}
	in, err := api.InChat(ctx, chat)
	return err == nil && in
}

// SendGroup performs one approved write. An uncertain response cannot
// authorize a second attempt or a private fallback.
func SendGroup(ctx context.Context, api botport.Client, p assistantwire.InboxOutboundSendParams) assistantwire.InboxOutboundSendResult {
	content := botcard.TextContent(p.Text)
	var id string
	var err error
	if p.ReplyTo != "" {
		id, err = api.Reply(ctx, p.ReplyTo, botcard.TypeText, content, p.RequestKey, p.ReplyInThread)
	} else {
		id, err = api.Send(ctx, "chat_id", p.Target, botcard.TypeText, content, p.RequestKey)
	}
	if err != nil || !outboundvoice.ValidLarkReplyMessageID(id) {
		return assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeUnknown}
	}
	return assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeSent, MessageRef: id}
}
