package orcaisotest

import (
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// Orca bots on this computer (#16891): one bot whose Home Chat is a structured session in its home folder, another
// structured session there that the bot ran on its own (a Look around), and the items it keeps.
const (
	BotID          = "bot-c3"
	BotHome        = "orca_home_a1"
	BotHomeUUID    = "6f1e2d3c-4b5a-4c69-8d7e-0a1b2c3d4e5f"
	BotRun         = "orca_run_b2"
	BotRunUUID     = "7a2b3c4d-5e6f-4a7b-9c8d-1e2f3a4b5c6d"
	BotNewHome     = "orca_home_new"
	BotNewHomeUUID = "8b3c4d5e-6f7a-4b8c-8d9e-2f3a4b5c6d7e"
	// BotTabHome is a Home Chat a reset has just opened: no turn yet, so only Orca's tabs list it.
	BotTabHome     = "orca_home_tab"
	BotTabHomeUUID = "9c4d5e6f-7a8b-4c9d-8e0f-3a4b5c6d7e8f"
	BotFolder      = "/home/example/.orca/bots/helper"
	BotWorktree    = "folder:e5"
	BotItemUID     = "item-d4"
	BotQuestion    = "Which first?"
	BotQuestion2   = "**Ship** it today?\nMore words."
)

// Bots is a fake Orca with the bot: its roster, chats, items and the two structured sessions' rows and history.
type Bots struct {
	Fake *orcarttest.Fake

	mu        sync.Mutex
	Home      string // the open Home Chat's Orca session
	Status    string // the item's status
	Question  string // the item question's event ("": none)
	TwoAsks   bool   // the question has two decisions
	Closed    bool   // Orca closed the first Home Chat (a reset): worktree.ps no longer lists it
	Tabs      []any  // the chats among the tabs (session.tabs.listAll) beyond worktree.ps's
	Refuse    int    // how many answers Orca refuses before it takes one
	OwnerOnly bool   // every answer is the owner-only invalid_argument (the local CLI cannot change items)
}

func NewBots(t *testing.T) *Bots {
	t.Helper()
	t.Setenv("ORCA_USER_DATA_PATH", t.TempDir())
	o := &Bots{Fake: orcarttest.New(t), Home: BotHome, Status: "needs_you", Question: "e4", Tabs: []any{}}
	o.trees()
	providers := map[string]string{BotHome: BotHomeUUID, BotRun: BotRunUUID, BotNewHome: BotNewHomeUUID,
		BotTabHome: BotTabHomeUUID}
	o.Fake.Handle("agentSession.history", func(p map[string]any) any {
		session, _ := p["sessionId"].(string)
		provider, ok := providers[session]
		if !ok {
			return orcarttest.Fail{Code: "agent_session_identity_required"}
		}
		items := []any{map[string]any{"itemId": session + "-reply", "revision": 1, "sequence": 3, "observedAt": 1795756238978,
			"body": map[string]any{"kind": "message", "role": "assistant", "blocks": []any{map[string]any{"type": "text", "text": "Reply from " + session}}}}}
		return map[string]any{"ok": true, "page": map[string]any{"sessionId": session, "epoch": "epoch-1", "fence": 7,
			"working": false, "items": items, "hasOlder": false, "hasNewer": false, "window": map[string]any{}},
			"providerSession": map[string]any{"key": "session_id", "id": provider}}
	})
	o.Fake.Handle("agentSession.options", func(map[string]any) any { return map[string]any{"current": map[string]any{}} })
	o.Fake.Handle("agentSession.currentRequests", func(map[string]any) any {
		return map[string]any{"marker": map[string]any{"version": "v1"}, "json": "[]", "nextCursor": nil}
	})
	o.Fake.Handle("agentSession.send", func(map[string]any) any {
		return map[string]any{"ok": true, "replayed": false, "value": map[string]any{}}
	})
	o.Fake.Handle("session.tabs.listAll", func(map[string]any) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		return map[string]any{"snapshots": []any{map[string]any{"worktree": BotWorktree, "tabs": o.Tabs}}}
	})
	o.Fake.Handle("bots.roster", func(map[string]any) any {
		return map[string]any{"bots": []any{map[string]any{"id": BotID, "name": "Helper", "agent": "claude", "paused": false,
			"linked": []any{}, "specialty": "Tidies the workspace."}}}
	})
	o.Fake.Handle("bots.chats", func(p map[string]any) any {
		if p["botId"] != BotID {
			return orcarttest.Fail{Code: "bot_not_found"}
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		chats := []any{map[string]any{"id": o.Home, "title": "Home", "lastActivityAt": 1795756238978, "home": true, "closed": false}}
		if o.Home != BotHome {
			chats = append(chats, map[string]any{"id": BotHome, "title": "Home", "lastActivityAt": 1795756000000, "home": true, "closed": true})
		}
		return map[string]any{"bot": "Helper", "chats": chats}
	})
	o.Fake.Handle("bots.items.list", func(p map[string]any) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		item := map[string]any{"uid": BotItemUID, "number": 1, "title": "Find latency wins", "status": o.Status,
			"chat": map[string]any{"id": BotHome, "kind": "home", "title": "Home"}, "lastActivityAt": 1795756224333}
		if o.Question != "" {
			decisions := []any{map[string]any{"question": BotQuestion, "multi": true, "replies": []any{
				map[string]any{"label": "Front end", "detail": "items 1, 2 and 4", "recommended": true},
				map[string]any{"label": "Not now", "recommended": false}}}}
			text := "**Conclusion:** room left.\n\n" + BotQuestion + "\n   - Front end (recommended): items 1, 2 and 4\n   - Not now"
			if o.TwoAsks {
				decisions = append(decisions, map[string]any{"question": BotQuestion2, "replies": []any{
					map[string]any{"label": "Yes", "recommended": false}, map[string]any{"label": "No", "recommended": false}}})
				text = "**Conclusion:** room left.\n\n1. " + BotQuestion + "\n   - Front end\n   - Not now\n\n2. " + BotQuestion2
			}
			item["question"] = map[string]any{"eventId": o.Question, "gist": "Conclusion: room left.", "text": text, "decisions": decisions}
		}
		var items []any
		if statuses, _ := p["statuses"].([]any); len(statuses) == 0 || statuses[0] == o.Status {
			items = append(items, item)
		}
		return map[string]any{"botId": BotID, "botName": "Helper", "items": items}
	})
	o.Fake.Handle("bots.items.owner.comment", func(map[string]any) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.OwnerOnly {
			return orcarttest.Refuse("invalid_argument", "Only your owner changes items this way, in Orca.")
		}
		if o.Refuse > 0 {
			o.Refuse--
			return orcarttest.Fail{Code: "item_busy"}
		}
		return map[string]any{"eventId": "e5"}
	})
	return o
}

// trees lists the chats in the bot's folder in worktree.ps: its first Home Chat (until Orca closed it), its own run and
// the chat a reset makes its Home Chat.
func (o *Bots) trees() {
	o.mu.Lock()
	closed := o.Closed
	o.mu.Unlock()
	agents := []any{}
	if !closed {
		agents = append(agents, map[string]any{"paneKey": "structured-agent-session-" + BotHome + ":aa", "agentType": "claude",
			"state": "done", "conversationName": "Helper", "updatedAt": 1795756239063})
	}
	agents = append(agents,
		map[string]any{"paneKey": "structured-agent-session-" + BotRun + ":bb", "agentType": "claude", "state": "done",
			"conversationName": "Look around", "updatedAt": 1795751550629},
		map[string]any{"paneKey": "structured-agent-session-" + BotNewHome + ":cc", "agentType": "claude", "state": "done",
			"conversationName": "Helper", "updatedAt": 1795751550000})
	o.Fake.SetWorktrees(map[string]any{"worktreeId": BotWorktree, "path": BotFolder, "branch": "", "hostId": "local",
		"agents": agents})
}

// Set changes the fake's bot under its lock, then lists its chats again.
func (o *Bots) Set(fn func(o *Bots)) {
	o.mu.Lock()
	fn(o)
	o.mu.Unlock()
	o.trees()
}
