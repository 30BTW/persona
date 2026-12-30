package inboxread

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

func parseExcludedChatIDs(raw json.RawMessage) (map[string]struct{}, error) {
	var values []string
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, fmt.Errorf("options.inbox_exclude_chats: must be an array of chat ids")
		}
	}
	ids := make(map[string]struct{}, len(values))
	for _, id := range values {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, fmt.Errorf("options.inbox_exclude_chats contains an empty chat id")
		}
		if len(id) > 256 {
			return nil, fmt.Errorf("options.inbox_exclude_chats chat id is too long")
		}
		if _, exists := ids[id]; exists {
			return nil, fmt.Errorf("options.inbox_exclude_chats contains a duplicate chat id")
		}
		ids[id] = struct{}{}
	}
	return ids, nil
}

func DirectChatType(chatType, chatMode string) (direct, known bool) {
	values := []string{strings.ToLower(strings.TrimSpace(chatType)), strings.ToLower(strings.TrimSpace(chatMode))}
	for _, kind := range values {
		if kind == "p2p" || kind == "direct" {
			return true, true
		}
	}
	for _, kind := range values {
		switch kind {
		case "group", "topic":
			return false, true
		}
	}
	return false, false
}

// Visibility is one snapshot of which chats may not be read.
type Visibility struct {
	invalid  bool
	excluded map[string]struct{}
	direct   bool
	enabled  bool
}

// replyVisibilityPolicyLocked takes one immutable union of connector-local and manager-owned controls. A result page
// uses this single snapshot for every row, so a concurrent options update cannot mix two authorization decisions.
func (c *Collector) replyVisibilityPolicyLocked() Visibility {
	p := Visibility{
		invalid: c.managedInboxVisibilityInvalid,
		direct:  c.inboxExcludeDirectChats || c.managedInboxExcludeDirectChats,
	}
	p.enabled = p.invalid || p.direct || len(c.inboxExcludeChats) > 0 || len(c.managedInboxExcludeChats) > 0
	if p.enabled {
		p.excluded = make(map[string]struct{}, len(c.inboxExcludeChats)+len(c.managedInboxExcludeChats))
		for id := range c.inboxExcludeChats {
			p.excluded[id] = struct{}{}
		}
		for id := range c.managedInboxExcludeChats {
			p.excluded[id] = struct{}{}
		}
	}
	return p
}

// Visibility is the controls as they are now.
func (c *Collector) Visibility() Visibility {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return c.replyVisibilityPolicyLocked()
}

func ChatKind(chatType, chatMode string, isGroup cli.ChatGroupFlag) (direct, known, consistent bool) {
	direct, known = DirectChatType(chatType, chatMode)
	switch isGroup {
	case cli.ChatGroupUnspecified:
		return direct, known, true
	case cli.ChatGroupTrue:
		if known && direct {
			return false, false, false
		}
		return false, true, true
	case cli.ChatGroupFalse:
		if known && !direct {
			return false, false, false
		}
		return true, true, true
	default:
		return false, false, false
	}
}

func (p Visibility) ChatExcluded(chatID, chatType, chatMode string, isGroup cli.ChatGroupFlag) bool {
	if !p.enabled {
		return false
	}
	chatID = strings.TrimSpace(chatID)
	if p.invalid || chatID == "" {
		return true
	}
	if _, listed := p.excluded[chatID]; listed {
		return true
	}
	direct, known, consistent := ChatKind(chatType, chatMode, isGroup)
	if !consistent {
		return true
	}
	return p.direct && (!known || direct)
}

func (c *Collector) replyChatExcludedLocked(chatID, chatType, chatMode string) bool {
	return c.replyVisibilityPolicyLocked().ChatExcluded(chatID, chatType, chatMode, cli.ChatGroupUnspecified)
}

func (c *Collector) replyChatExcluded(chatID, chatType, chatMode string) bool {
	return c.Visibility().ChatExcluded(chatID, chatType, chatMode, cli.ChatGroupUnspecified)
}

func (c *Collector) MessageExcluded(message cli.Message) bool {
	return c.Visibility().ChatExcluded(message.ChatID, message.ChatType, message.ChatMode, message.IsGroup)
}

func (c *Collector) replyThingExcludedLocked(thing wire.ConnectorInboxThing) bool {
	chatID := ""
	for _, tag := range thing.Tags {
		if tag.Key == tagChat {
			chatID = tag.Value
			break
		}
	}
	kind := ""
	switch thing.Kind {
	case "dm", "bot":
		kind = "p2p"
	case "group", "mention", ownerPromiseKind:
		kind = "group"
	}
	return c.replyVisibilityPolicyLocked().ChatExcluded(chatID, kind, "", cli.ChatGroupUnspecified)
}

// SetManagedInboxVisibility applies manager.json's central boundary without persisting it in connector options.
// Invalid input fails the whole source closed: a malformed privacy boundary must not silently select legacy reads.
func (c *Collector) SetManagedInboxVisibility(chats []string, direct bool) error {
	raw, _ := json.Marshal(chats)
	excluded, err := parseExcludedChatIDs(raw)
	c.inboxMu.Lock()
	c.managedInboxVisibilityInvalid = err != nil
	c.managedInboxExcludeChats = excluded
	c.managedInboxExcludeDirectChats = direct
	c.inboxMu.Unlock()
	return err
}

func (c *Collector) replyVisibilityEnabled() bool {
	return c.Visibility().enabled
}

// Enabled reports whether any control is on.
func (p Visibility) Enabled() bool { return p.enabled }

// Denies reports whether chatID may not be read whatever its kind is.
func (p Visibility) Denies(chatID string) bool {
	_, listed := p.excluded[chatID]
	return p.invalid || listed
}

// Allows says whether the messages of a chat known by its ID alone may be asked for. It is asked before any message is,
// because a search or a history answers with the text. A chat left out by its ID needs no read. While direct chats are
// left out, the chat's own record has to say that it is a group; one that cannot be read, or says nothing, does not.
func (p Visibility) Allows(ctx context.Context, chats ChatReader, chatID string) bool {
	chatID = strings.TrimSpace(chatID)
	if !p.enabled {
		return true
	}
	if chatID == "" || p.Denies(chatID) {
		return false
	}
	if !p.direct {
		return true
	}
	chat, err := chats.GetChat(ctx, chatID)
	if err != nil {
		return false
	}
	direct, known, consistent := ChatKind(chat.ChatType, chat.ChatMode, chat.IsGroup)
	return consistent && known && !direct
}

// ChatReader reads a chat's own record, without its messages.
type ChatReader interface {
	GetChat(ctx context.Context, chatID string) (cli.Chat, error)
}

// Direct reports whether every direct chat is left out.
func (p Visibility) Direct() bool { return p.direct }

// GroupsOnly is p for a reader that may see groups alone.
func (p Visibility) GroupsOnly() Visibility {
	p.enabled, p.direct = true, true
	return p
}
