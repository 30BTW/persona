package larkcli

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	"github.com/nwverse/persona/server/internal/connectorwire"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

var errReplyVisibilityDenied = errors.New("lark-cli: this chat is excluded from AI and knowledge-base reads")

func (c *Connector) visibilityFor(ctx context.Context) inboxread.Visibility {
	if p := c.Visibility(); !connectorwire.GroupRead(ctx) {
		return p
	} else {
		return p.GroupsOnly()
	}
}

func filterReplyChatsWithPolicy(page adapter.ChatList, policy inboxread.Visibility) adapter.ChatList {
	if !policy.Enabled() {
		return page
	}
	visible := make([]adapter.Chat, 0, len(page.Chats))
	for _, chat := range page.Chats {
		if !policy.ChatExcluded(chat.ChatID, chat.ChatType, chat.ChatMode, chat.IsGroup) {
			visible = append(visible, chat)
		}
	}
	page.Chats = visible
	page.Total = len(visible)
	return page
}

func (c *Connector) filterReplyChats(ctx context.Context, page adapter.ChatList) adapter.ChatList {
	return filterReplyChatsWithPolicy(page, c.visibilityFor(ctx))
}

func filterReplyMessagesWithPolicy(page adapter.MessagePage, policy inboxread.Visibility) adapter.MessagePage {
	if !policy.Enabled() {
		return page
	}
	visible := make([]adapter.Message, 0, len(page.Messages))
	for _, message := range page.Messages {
		if !policy.ChatExcluded(message.ChatID, message.ChatType, message.ChatMode, message.IsGroup) {
			visible = append(visible, message)
		}
	}
	page.Messages = visible
	page.Total = len(visible)
	return page
}

// filterReplySearch is the connector-side result boundary. The manager repeats it before model delivery. Disabled
// controls preserve the provider's bytes; enabled controls accept only the normalized message/chat envelopes and drop
// every row whose chat cannot be verified. Malformed results fail the whole call rather than leaking an unfiltered row.
func (c *Connector) filterReplySearch(ctx context.Context, kind string, raw json.RawMessage) (string, error) {
	policy := c.visibilityFor(ctx)
	if !policy.Enabled() {
		return string(raw), nil
	}
	switch kind {
	case "", "messages":
		var page adapter.MessagePage
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", errors.New("lark-cli: cannot enforce chat visibility on malformed message search results")
		}
		return marshal(filterReplyMessagesWithPolicy(page, policy), nil)
	case "chats":
		var page adapter.ChatList
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", errors.New("lark-cli: cannot enforce chat visibility on malformed chat search results")
		}
		return marshal(filterReplyChatsWithPolicy(page, policy), nil)
	default:
		return string(raw), nil
	}
}

// checkReplyChat vetoes a model/KB target before any message-body read (inboxread.Visibility.Allows). Thread-only reads
// have no verifiable chat and are refused whenever either control is enabled.
func (c *Connector) checkReplyChat(ctx context.Context, chatID string) error {
	if c.visibilityFor(ctx).Allows(ctx, c.runner, chatID) {
		return nil
	}
	return errReplyVisibilityDenied
}
