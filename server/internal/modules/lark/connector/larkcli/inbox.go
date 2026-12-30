package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

// Reply is the existing Inbox Send path: the user's tap is the confirmation,
// and the CLI write itself is explicitly made as the bot identity decided in
// the L4 plan. A message id lets us preserve a topic reply; a chat-only thing
// falls back to messages-send.
func (c *Connector) Reply(ctx context.Context, r connectorwire.InboxReply) error {
	_, err := c.ReplyRef(ctx, r)
	return err
}

// ReplyRef sends the Inbox reply and returns the created Lark message_id when
// lark-cli reports one.
func (c *Connector) ReplyRef(ctx context.Context, r connectorwire.InboxReply) (string, error) {
	if strings.HasPrefix(r.Thread, "doc:") {
		return "", fmt.Errorf("%w: lark-cli document comments are read-only", connectorwire.ErrCannotReply)
	}
	if c == nil || c.runner == nil {
		return "", &adapter.Error{Kind: adapter.KindNotInstalled}
	}
	r.Last = inboxread.ReleaseMessageID(r.Last)
	chatID, ok := formats.ChatIDFromThread(r.Thread)
	if !ok {
		return "", fmt.Errorf("%w: the thread names no chat", connectorwire.ErrCannotReply) // never the thread: it is a private id
	}
	var (
		raw       json.RawMessage
		err       error
		repliedTo string
	)
	identity := connectorwire.SendIdentity(ctx)
	if identity == "" {
		identity = "bot"
	}
	if identity != "bot" && identity != "user" {
		return "", errors.New("unsupported message sender identity")
	}
	if c.outboundChatExcluded(ctx, identity, chatID) {
		return "", fmt.Errorf("%w: %s", connectorwire.ErrCannotReply, i18n.T(c.lang(ctx), "assistant-outbound.larkcli_chat_excluded"))
	}
	sendText := r.Text
	if len(r.Mentions) > 0 || strings.ContainsRune(r.Text, '@') || hasAtTagPrefix(r.Text) {
		mentions := make([]connectorwire.OutboundMention, 0, len(r.Mentions))
		for _, m := range r.Mentions {
			mentions = append(mentions, connectorwire.OutboundMention{
				Ref:  string(m.ID),
				Name: m.Name,
			})
		}
		sendText = c.resolveOutboundTextMentions(ctx, identity, chatID, r.Text, mentions)
	}
	if strings.TrimSpace(r.Last) != "" && (strings.Contains(r.Thread, ":thread:") || strings.Contains(r.Thread, ":handoff:")) {
		repliedTo = strings.TrimSpace(r.Last)
		raw, err = c.runner.ReplyTextAs(ctx, identity, r.Last, sendText, r.ClientID, true)
	} else {
		raw, err = c.runner.SendTextAs(ctx, identity, chatID, sendText, r.ClientID)
	}
	if err != nil {
		if identity == "bot" && adapter.KindOf(err) == adapter.KindBotNotInChat && strings.TrimSpace(chatID) != "" {
			c.runner.InvalidateChatCache(chatID)
		}
		return "", err
	}
	ref := adapter.SentMessageID(raw)
	if repliedTo != "" && ref == repliedTo {
		// Never record the parent message id as the newly created reply's ref.
		ref = ""
	}
	return ref, nil
}

// SetStateStore attaches the manager's settings store, where what the collector has read is kept.
func (c *Connector) SetStateStore(store cliwire.StateStore) { c.Collector.SetStateStore(store) }

// Watch owns the background poll and emits the protocol's inbox change event
// only when either poller produced a new or updated item.
func (c *Connector) Watch(ctx context.Context, changed func(connectorwire.Scope)) error {
	return c.Collector.Watch(ctx, func() {
		if changed != nil {
			changed(connectorwire.ScopeInbox)
		}
	})
}

// Collect is memory-only: Watch polls and saves.
func (c *Connector) Collect(ctx context.Context) ([]connectorwire.InboxThing, error) {
	return hubThings(c.Collector.Collect(ctx))
}

// ReplayMessages reads only the given source messages again (inboxread.Collector.ReplayMessages).
func (c *Connector) ReplayMessages(ctx context.Context, chatID, start, end string, ids []string) ([]connectorwire.InboxThing, error) {
	return hubThings(c.Collector.ReplayMessages(ctx, chatID, start, end, ids))
}

// hubThings are the shared collector's items as the hub has them. Both are the connector protocol's InboxThing, so they
// pass the way an extension's do: as its JSON.
func hubThings(things []wire.ConnectorInboxThing, err error) ([]connectorwire.InboxThing, error) {
	if err != nil {
		return nil, err
	}
	out := make([]connectorwire.InboxThing, 0, len(things))
	raw, err := json.Marshal(things)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}

var (
	_ connectorwire.Inbox    = (*Connector)(nil)
	_ connectorwire.Events   = (*Connector)(nil)
	_ connectorwire.RefInbox = (*Connector)(nil)
)
