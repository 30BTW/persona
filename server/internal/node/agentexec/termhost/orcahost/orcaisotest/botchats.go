package orcaisotest

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// BotChat is one more chat of the bot, beside its Home Chats and its runs: a side chat, or one started here. Words is
// what was last written in it, "" for a chat nobody has written in yet.
type BotChat struct {
	ID, Title, Words string
	Closed           bool
	At               int64
}

// The answers a chat start or open can get.
const (
	// ChatLost: the chat is there, and the connection closes without a word of it.
	ChatLost = "lost"
	// ChatRefused: Orca turns it down and does nothing.
	ChatRefused = "refused"
	// ChatNoMethod: an Orca that does not have the method.
	ChatNoMethod = "no method"
)

// handleChats answers bots.session.start and bots.chats.open as Orca 1.4.327 does for a bot's owner: a start gives a chat
// of the bot nobody has written in when there is one, whatever newChatId says, else a new one; opening a chat of the
// bot's opens it again, and one of no bot's is refused. Starts that come at once each make one.
func (o *Bots) handleChats() {
	fate := func() string {
		if len(o.ChatFates) == 0 {
			return ""
		}
		next := o.ChatFates[0]
		if next != ChatNoMethod { // an Orca without a method stays so
			o.ChatFates = o.ChatFates[1:]
		}
		return next
	}
	reply := func(fate, session string) any {
		if fate == ChatLost {
			return orcarttest.Lose()
		}
		return orcarttest.Params{"bot": "Helper", "chatId": session, "sessionId": session, "title": nil, "focused": false}
	}
	o.Fake.Handle("bots.session.start", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		if len(o.ChatFates) > 0 && o.ChatFates[0] == ChatNoMethod {
			return orcarttest.Fail{Code: "method_not_found"}
		}
		if p["botId"] != BotID || o.Gone {
			return orcarttest.Fail{Code: "bot_not_found"}
		}
		fate := fate()
		if fate == ChatRefused {
			return orcarttest.Refuse("runtime_busy", "Try again.")
		}
		i := slices.IndexFunc(o.Chats, func(c BotChat) bool { return c.Words == "" && c.Title == "" && !c.Closed })
		if i < 0 {
			o.mu.Unlock() // it makes the chat without looking again: another start may be doing the same
			time.Sleep(2 * time.Millisecond)
			o.mu.Lock()
			o.Made++
			o.Chats = append(o.Chats, BotChat{ID: fmt.Sprintf("orca_new_%d", o.Made), At: 1795756300000 + int64(o.Made)})
			i = len(o.Chats) - 1
		}
		o.Handed = append(o.Handed, o.Chats[i].ID)
		return reply(fate, o.Chats[i].ID)
	})
	o.Fake.Handle("bots.chats.open", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		if len(o.ChatFates) > 0 && o.ChatFates[0] == ChatNoMethod {
			return orcarttest.Fail{Code: "method_not_found"}
		}
		if p["botId"] != BotID || o.Gone {
			return orcarttest.Refuse("invalid_argument", "bot_not_found")
		}
		i := slices.IndexFunc(o.Chats, func(c BotChat) bool { return c.ID == p["chatId"] })
		if i < 0 {
			return orcarttest.Refuse("invalid_argument", "Helper has no such chat.")
		}
		o.Chats[i].Closed = false
		return reply(fate(), o.Chats[i].ID)
	})
}

// chatRows are the chats bots.chats lists beside the Home Chats, the closed ones only when all are asked for.
func (o *Bots) chatRows(all bool) (rows []botChat) {
	for _, c := range o.Chats {
		if c.Closed && !all {
			continue
		}
		row := botChat{ID: c.ID, LastActivityAt: c.At, Closed: c.Closed}
		if c.Title != "" {
			row.Title = &c.Title
		}
		if c.Words != "" {
			row.LastAsked, row.LastTurn = &c.Words, &botTurn{State: "settled", At: c.At}
		}
		rows = append(rows, row)
	}
	return rows
}

// chatTabs are the open ones among Orca's tabs.
func (o *Bots) chatTabs() (tabs []any) {
	for _, c := range o.Chats {
		if !c.Closed {
			tabs = append(tabs, orcarttest.Params{"type": "agent-session", "sessionId": c.ID, "agent": "claude",
				"title": cmp.Or(c.Title, "Claude Chat")}) // what its tab says while nobody has named it
		}
	}
	return tabs
}

// Started is how many chats bots.session.start made.
func (o *Bots) Started() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.Made
}
