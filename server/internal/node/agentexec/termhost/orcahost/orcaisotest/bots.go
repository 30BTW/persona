package orcaisotest

import (
	"slices"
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
	Home      string            // the open Home Chat's Orca session
	Status    string            // the item's status
	Question  string            // the item question's event ("": none)
	TwoAsks   bool              // the question has two decisions
	Closed    bool              // Orca closed the first Home Chat (a reset): worktree.ps no longer lists it
	Tabs      []any             // the chats among the tabs (session.tabs.listAll) beyond worktree.ps's
	Refuse    int               // how many answers Orca refuses before it takes one
	OwnerOnly bool              // every answer is the owner-only invalid_argument (the local CLI cannot change items)
	Raised    string            // the Orca session the item was raised in
	NoHome    bool              // the bot has no open Home Chat
	Gone      bool              // the bot was removed: the roster no longer has it
	SendCodes []string          // the refusal codes of the next messages Orca turns down, before it takes one
	LostSends int               // how many messages Orca takes without its answer getting back
	Messages  []BotMessage      // the messages the chats took, each operation once
	Comments  []BotComment      // the owner's comments Orca took, each request once
	Chats     []BotChat         // the bot's other chats
	ChatFates []string          // what becomes of the next starts and opens of a chat (ChatLost…); "" is answered
	Made      int               // how many chats a start made
	Handed    []string          // the chat each start led to, whether or not its answer got back
	ops       map[string]string // the operations taken: id → payload fingerprint
}

// BotMessage is one message a chat took (agentSession.send).
type BotMessage struct{ Chat, Text, OperationID string }

// BotComment is one owner's comment Orca took (bots.items.owner.comment).
type BotComment struct{ Question, Text, RequestID string }

// botBlock is one history content block.
type botBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// botJournalBody is a history item's body.
type botJournalBody struct {
	Kind   string     `json:"kind"`
	Role   string     `json:"role"`
	Blocks []botBlock `json:"blocks"`
}

// botJournalItem is one history item.
type botJournalItem struct {
	ItemID     string         `json:"itemId"`
	Revision   int            `json:"revision"`
	Sequence   int            `json:"sequence"`
	ObservedAt int64          `json:"observedAt"`
	Body       botJournalBody `json:"body"`
}

// botHistoryPage is the history page bots.history answers.
type botHistoryPage struct {
	SessionID string           `json:"sessionId"`
	Epoch     string           `json:"epoch"`
	Fence     int              `json:"fence"`
	Working   bool             `json:"working"`
	Items     []botJournalItem `json:"items"`
	HasOlder  bool             `json:"hasOlder"`
	HasNewer  bool             `json:"hasNewer"`
	Window    struct{}         `json:"window"`
}

// botHistoryReply is agentSession.history's result for a bot session.
type botHistoryReply struct {
	OK              bool                `json:"ok"`
	Page            botHistoryPage      `json:"page"`
	ProviderSession fakeProviderSession `json:"providerSession"`
}

// botEmptyOptionsReply is agentSession.options' {"current":{}} answer.
type botEmptyOptionsReply struct {
	Current struct{} `json:"current"`
}

// botSendReply is agentSession.send's answer.
type botSendReply struct {
	OK       bool        `json:"ok"`
	Replayed bool        `json:"replayed"`
	Value    struct{}    `json:"value"`
	Refusal  *botRefusal `json:"refusal,omitempty"`
}

// botRefusal is why Orca turned a message down.
type botRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// botRosterEntry is one bots.roster bot.
type botRosterEntry struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Agent     string `json:"agent"`
	Paused    bool   `json:"paused"`
	Linked    []any  `json:"linked"`
	Specialty string `json:"specialty"`
}

// botRosterReply is bots.roster's result.
type botRosterReply struct {
	Bots []botRosterEntry `json:"bots"`
}

// botChat is one bots.chats chat.
type botChat struct {
	ID             string   `json:"id"`
	Title          *string  `json:"title"`
	LastActivityAt int64    `json:"lastActivityAt"`
	LastAsked      *string  `json:"lastAsked"`
	LastTurn       *botTurn `json:"lastTurn,omitempty"`
	Home           bool     `json:"home"`
	Closed         bool     `json:"closed"`
}

// botTurn is a chat's last turn.
type botTurn struct {
	State string `json:"state"`
	At    int64  `json:"at"`
}

// botChatsReply is bots.chats' result.
type botChatsReply struct {
	Bot   string    `json:"bot"`
	Chats []botChat `json:"chats"`
}

// botItemChat is an item's chat reference.
type botItemChat struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

// botDecisionOption is one decision's option.
type botDecisionOption struct {
	Label       string `json:"label"`
	Detail      string `json:"detail,omitempty"`
	Recommended bool   `json:"recommended"`
}

// botDecision is one question decision.
type botDecision struct {
	Question string              `json:"question"`
	Multi    bool                `json:"multi,omitempty"`
	Replies  []botDecisionOption `json:"replies"`
}

// botQuestion is an item's question object.
type botQuestion struct {
	EventID   string        `json:"eventId"`
	Gist      string        `json:"gist"`
	Text      string        `json:"text"`
	Decisions []botDecision `json:"decisions"`
}

// botItem is one bots.items.list item.
type botItem struct {
	UID            string       `json:"uid"`
	Number         int          `json:"number"`
	Title          string       `json:"title"`
	Status         string       `json:"status"`
	Chat           botItemChat  `json:"chat"`
	LastActivityAt int64        `json:"lastActivityAt"`
	Question       *botQuestion `json:"question,omitempty"`
}

// botItemsReply is bots.items.list's result.
type botItemsReply struct {
	BotID   string    `json:"botId"`
	BotName string    `json:"botName"`
	Items   []botItem `json:"items"`
}

// botCommentReply is bots.items.owner.comment's result.
type botCommentReply struct {
	EventID string `json:"eventId"`
}

func NewBots(t *testing.T) *Bots {
	t.Helper()
	t.Setenv("ORCA_USER_DATA_PATH", t.TempDir())
	o := &Bots{Fake: orcarttest.New(t), Home: BotHome, Raised: BotHome, Status: "needs_you", Question: "e4", Tabs: []any{},
		ops: map[string]string{}}
	o.trees()
	providers := map[string]string{BotHome: BotHomeUUID, BotRun: BotRunUUID, BotNewHome: BotNewHomeUUID,
		BotTabHome: BotTabHomeUUID}
	o.Fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		session, _ := p["sessionId"].(string)
		provider, ok := providers[session]
		if !ok {
			o.mu.Lock()
			defer o.mu.Unlock()
			if i := slices.IndexFunc(o.Chats, func(c BotChat) bool { return c.ID == session }); i >= 0 {
				return botHistoryReply{OK: true, Page: botHistoryPage{SessionID: session, Epoch: "epoch-1", Fence: 1, Items: []botJournalItem{}}}
			}
			return orcarttest.Fail{Code: "agent_session_identity_required"}
		}
		items := []botJournalItem{{ItemID: session + "-reply", Revision: 1, Sequence: 3, ObservedAt: 1795756238978,
			Body: botJournalBody{Kind: "message", Role: "assistant", Blocks: []botBlock{{Type: "text", Text: "Reply from " + session}}}}}
		page := botHistoryPage{SessionID: session, Epoch: "epoch-1", Fence: 7, Working: false, Items: items}
		return botHistoryReply{OK: true, Page: page, ProviderSession: fakeProviderSession{Key: "session_id", ID: provider}}
	})
	o.Fake.Handle("agentSession.options", func(orcarttest.Params) any { return botEmptyOptionsReply{} })
	o.Fake.Handle("agentSession.currentRequests", func(orcarttest.Params) any {
		return fakeRequestsReply{Marker: fakeMarker{Version: "v1"}, JSON: "[]", NextCursor: nil}
	})
	o.Fake.Handle("agentSession.send", o.Send)
	o.Fake.Handle("session.tabs.listAll", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		return fakeTabsReply{Snapshots: []fakeTabsSnapshot{{Worktree: BotWorktree, Tabs: append(slices.Clone(o.Tabs), o.chatTabs()...)}}}
	})
	o.Fake.Handle("bots.roster", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.Gone {
			return botRosterReply{Bots: []botRosterEntry{}}
		}
		return botRosterReply{Bots: []botRosterEntry{{ID: BotID, Name: "Helper", Agent: "claude", Paused: false,
			Linked: []any{}, Specialty: "Tidies the workspace."}}}
	})
	o.Fake.Handle("bots.chats", func(p orcarttest.Params) any {
		if p["botId"] != BotID {
			return orcarttest.Fail{Code: "bot_not_found"}
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		home, all := "Home", p["all"] == true
		chats := []botChat{{ID: o.Home, Title: &home, LastActivityAt: 1795756238978, Home: true, Closed: o.NoHome}}
		if o.Home != BotHome && all { // Orca takes the name "Home" back from a chat that is no longer the Home Chat
			chats = append(chats, botChat{ID: BotHome, LastActivityAt: 1795756000000, Closed: true})
		}
		return botChatsReply{Bot: "Helper", Chats: append(chats, o.chatRows(all)...)}
	})
	o.Fake.Handle("bots.items.list", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		item := botItem{UID: BotItemUID, Number: 1, Title: "Find latency wins", Status: o.Status,
			Chat: botItemChat{ID: o.Raised, Kind: "home", Title: "Home"}, LastActivityAt: 1795756224333}
		if o.Question != "" {
			decisions := []botDecision{{Question: BotQuestion, Multi: true, Replies: []botDecisionOption{
				{Label: "Front end", Detail: "items 1, 2 and 4", Recommended: true},
				{Label: "Not now", Recommended: false}}}}
			text := "**Conclusion:** room left.\n\n" + BotQuestion + "\n   - Front end (recommended): items 1, 2 and 4\n   - Not now"
			if o.TwoAsks {
				decisions = append(decisions, botDecision{Question: BotQuestion2, Replies: []botDecisionOption{
					{Label: "Yes", Recommended: false}, {Label: "No", Recommended: false}}})
				text = "**Conclusion:** room left.\n\n1. " + BotQuestion + "\n   - Front end\n   - Not now\n\n2. " + BotQuestion2
			}
			item.Question = &botQuestion{EventID: o.Question, Gist: "Conclusion: room left.", Text: text, Decisions: decisions}
		}
		var items []botItem
		if statuses, _ := p["statuses"].([]any); len(statuses) == 0 || statuses[0] == o.Status {
			items = append(items, item)
		}
		return botItemsReply{BotID: BotID, BotName: "Helper", Items: items}
	})
	o.Fake.Handle("bots.items.owner.comment", o.Comment)
	o.handleChats()
	return o
}

// Comment is bots.items.owner.comment: one request's comment is taken once.
func (o *Bots) Comment(p orcarttest.Params) any {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.OwnerOnly {
		return orcarttest.Refuse("invalid_argument", "Only your owner changes items this way, in Orca.")
	}
	if o.Refuse > 0 {
		o.Refuse--
		return orcarttest.Fail{Code: "item_busy"}
	}
	var c BotComment
	c.Question, _ = p["questionId"].(string)
	c.Text, _ = p["text"].(string)
	c.RequestID, _ = p["requestId"].(string)
	if !slices.ContainsFunc(o.Comments, func(had BotComment) bool { return had.RequestID == c.RequestID }) {
		o.Comments = append(o.Comments, c)
	}
	return botCommentReply{EventID: "e5"}
}

// Send is agentSession.send by Orca's rules for a message's operation id (the same in every version that refuses an
// owner's comment, 1.4.272 to 1.4.322): an id already taken replays for the same payload and conflicts for another one,
// in any chat, however old the id's time is.
func (o *Bots) Send(p orcarttest.Params) any {
	o.mu.Lock()
	defer o.mu.Unlock()
	envelope, _ := p["envelope"].(orcarttest.Params)
	chat, _ := envelope["sessionId"].(string)
	id, _ := envelope["clientOperationId"].(string)
	fingerprint, _ := envelope["payloadFingerprint"].(string)
	refuse := func(code string) any {
		return botSendReply{Refusal: &botRefusal{Code: code, Message: "Orca's words for " + code}}
	}
	if taken, ok := o.ops[id]; ok {
		if taken != fingerprint {
			return refuse("agent_session_operation_conflict")
		}
		return botSendReply{OK: true, Replayed: true}
	}
	if len(o.SendCodes) > 0 {
		code := o.SendCodes[0]
		o.SendCodes = o.SendCodes[1:]
		return refuse(code)
	}
	body, _ := p["body"].(orcarttest.Params)
	blocks, _ := body["blocks"].([]any)
	first, _ := blocks[0].(orcarttest.Params)
	text, _ := first["text"].(string)
	o.ops[id] = fingerprint
	o.Messages = append(o.Messages, BotMessage{Chat: chat, Text: text, OperationID: id})
	if o.LostSends > 0 {
		o.LostSends--
		return orcarttest.Fail{Code: "runtime_error"} // taken, but the answer says nothing of it
	}
	return botSendReply{OK: true}
}

// Took are the messages the chats took so far.
func (o *Bots) Took() []BotMessage {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]BotMessage(nil), o.Messages...)
}

// Commented are the owner's comments Orca took so far.
func (o *Bots) Commented() []BotComment {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.Comments)
}

// trees lists the chats in the bot's folder in worktree.ps: its first Home Chat (until Orca closed it), its own run and
// the chat a reset makes its Home Chat.
func (o *Bots) trees() {
	o.mu.Lock()
	closed := o.Closed
	o.mu.Unlock()
	agents := []any{}
	if !closed {
		agents = append(agents, orcarttest.Params{"paneKey": "structured-agent-session-" + BotHome + ":aa", "agentType": "claude",
			"state": "done", "conversationName": "Helper", "updatedAt": 1795756239063})
	}
	agents = append(agents,
		orcarttest.Params{"paneKey": "structured-agent-session-" + BotRun + ":bb", "agentType": "claude", "state": "done",
			"conversationName": "Look around", "updatedAt": 1795751550629},
		orcarttest.Params{"paneKey": "structured-agent-session-" + BotNewHome + ":cc", "agentType": "claude", "state": "done",
			"conversationName": "Helper", "updatedAt": 1795751550000})
	o.Fake.SetWorktrees(orcarttest.Params{"worktreeId": BotWorktree, "path": BotFolder, "branch": "", "hostId": "local",
		"agents": agents})
}

// Set changes the fake's bot under its lock, then lists its chats again.
func (o *Bots) Set(fn func(o *Bots)) {
	o.mu.Lock()
	fn(o)
	o.mu.Unlock()
	o.trees()
}
