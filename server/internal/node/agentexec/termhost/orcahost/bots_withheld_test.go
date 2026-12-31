package orcahost_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// blockingNode is a node around the bridge whose folder rules can block what works in a folder.
type blockingNode struct {
	*nodeOfBridge
	blocked string          // the folder that is; "": none
	kept    map[string]bool // the sessions that never are
}

func (n *blockingNode) ask(method string, req, out any) error {
	n.t.Helper()
	return n.askIn(n.t.Context(), method, req, out)
}

func (n *blockingNode) askIn(ctx context.Context, method string, req, out any) error {
	n.t.Helper()
	raw, _ := json.Marshal(req)
	rows, _ := n.list()
	sessions := map[string]string{orcaisotest.BotHome: orcaisotest.BotHomeUUID, orcaisotest.BotRun: orcaisotest.BotRunUUID}
	pushed := func() <-chan struct{} { done := make(chan struct{}); close(done); return done }
	blocks := orcahost.BlocksChats(
		func(session, folder string) bool {
			return n.blocked != "" && strings.HasPrefix(folder, n.blocked) && !n.kept[session]
		},
		func(session string) string {
			for _, row := range rows {
				if row.SessionID == session {
					return row.Cwd
				}
			}
			return ""
		}, func() bool { return n.blocked != "" })
	got, err := n.bots.Handle(ctx, method, raw, func() *orcahost.Runtime { return &orcart.Client{MetaPath: n.o.Fake.MetaPath} }, sessions, n.h.local.BotQuestions(), n.list, pushed, blocks)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(got)
	return json.Unmarshal(b, out)
}

func startBlockingNode(t *testing.T) (n *blockingNode, folder string) {
	t.Helper()
	return startAnsweringNode(t, nil)
}

// startAnsweringNode is startBlockingNode with somebody who answers the cards.
func startAnsweringNode(t *testing.T, answer func(proto.Interaction) proto.Resolution, setup ...func(*orcaisotest.Bots)) (n *blockingNode, folder string) {
	t.Helper()
	h, o := startBotsBridge(t, answer, setup...)
	n = &blockingNode{nodeOfBridge: &nodeOfBridge{t: t, h: h, o: o, bots: new(orcahost.NodeBots)}, kept: map[string]bool{}}
	t.Cleanup(n.bots.Runs(h.bridge))
	waitUntil(t, "the bot's run told as its own", func() bool {
		rows, _ := n.list()
		return slices.ContainsFunc(rows, func(s proto.Session) bool { return s.SessionID == orcaisotest.BotRunUUID && s.ParentAgentID() != "" })
	})
	row, _ := h.row(orcaisotest.BotHomeUUID)
	return n, row.Cwd
}

func (n *blockingNode) helper() proto.OrcaBot {
	n.t.Helper()
	bot, ok := n.told(proto.OrcaBotRosterRequest{Bound: []proto.OrcaRef{}})
	if !ok {
		n.t.Fatal("the bot is not told of")
	}
	return bot
}

// told is the bot as the roster has it that req asks for.
func (n *blockingNode) told(req any) (bot proto.OrcaBot, ok bool) {
	n.t.Helper()
	var roster proto.OrcaBotRoster
	if err := n.ask("agentbot.roster", req, &roster); err != nil || !roster.Chats {
		n.t.Fatalf("roster %+v %v", roster, err)
	}
	if _, current := req.(proto.OrcaBotRosterRequest); roster.Bound != current {
		n.t.Errorf("asked with %+v the node says it went by it: %t", req, roster.Bound)
	}
	i := slices.IndexFunc(roster.Bots, func(b proto.OrcaBot) bool { return b.BotID == orcaisotest.BotID })
	if i < 0 {
		return proto.OrcaBot{}, false
	}
	return roster.Bots[i], true
}

// The roster of a computer that blocks a bot's folder has the bot, how much waits and what it is doing, and nothing its chats
// say or which they are. A rule on another folder changes nothing, and lifting the rule brings it all back.
func TestNodeTellsNothingOfABlockedBotsChats(t *testing.T) {
	n, folder := startBlockingNode(t)
	before := n.helper()
	if before.LastSaid == "" || before.Ask == "" || before.SessionID != orcaisotest.BotHomeUUID || len(before.Waiting) == 0 || before.Folder != folder {
		t.Fatalf("the fake bot has nothing to keep out: %+v", before)
	}
	same := func(what string) {
		t.Helper()
		if got := n.helper(); got.Blocked || got.LastSaid != before.LastSaid || got.Ask != before.Ask || got.SessionID != before.SessionID || !slices.Equal(got.Waiting, before.Waiting) {
			t.Errorf("%s: %+v, want %+v", what, got, before)
		}
	}
	n.blocked = "/somewhere/else"
	same("a rule on another folder")
	n.blocked = folder
	got := n.helper()
	raw, _ := json.Marshal(got)
	for _, secret := range []string{before.LastSaid, before.Ask, string(before.HomeSessionID), before.SessionID.String()} {
		if quoted, _ := json.Marshal(secret); strings.Contains(string(raw), strings.Trim(string(quoted), `"`)) {
			t.Errorf("%q is still told: %s", secret, raw)
		}
	}
	if !got.Blocked || got.HomeSessionID != proto.OrcaHomeWithheld || got.Name != before.Name || got.NeedsYou != before.NeedsYou || got.Open != before.Open || got.State != before.State ||
		got.LastActiveMs != before.LastActiveMs || got.Folder != folder || len(got.Waiting) != len(before.Waiting) || !got.Waiting[0].OnlyInOrca {
		t.Errorf("the bot itself is not told as before:\n%+v\nwant\n%+v", got, before)
	}
	n.kept[orcaisotest.BotHomeUUID] = true // a session the rules never keep out by itself
	if got := n.helper(); !got.Blocked || got.LastSaid != "" || got.SessionID != "" {
		t.Errorf("a chat that is never kept out, of a bot that is blocked: %+v", got)
	}
	n.kept, n.blocked = map[string]bool{}, ""
	same("lifted")
}

// Which Home Chat a blocked bot has is told to the manager that names it, and to no other; what its chats say to none. An older
// manager names a chat when it reads it by its id. Until it has, or had the time to, it hears nothing of the bot, and that goes
// for each start of a manager anew.
func TestNodeNamesABlockedHomeChatToWhoBindsIt(t *testing.T) {
	n, folder := startBlockingNode(t)
	before := n.helper()
	n.blocked = folder
	for _, tc := range []struct {
		bound []proto.OrcaRef
		want  proto.OrcaRef
	}{{[]proto.OrcaRef{}, proto.OrcaHomeWithheld}, {[]proto.OrcaRef{"another", orcaisotest.BotRun}, proto.OrcaHomeWithheld}, {[]proto.OrcaRef{"another", orcaisotest.BotHome}, orcaisotest.BotHome}} {
		got, ok := n.told(proto.OrcaBotRosterRequest{Bound: tc.bound})
		if !ok || got.HomeSessionID != tc.want || got.LastSaid != "" || got.Ask != "" || got.HomeTitle != "" || got.SessionID != "" || got.NeedsYou != before.NeedsYou {
			t.Errorf("bound %v: told %t %+v, want its Home Chat as %q", tc.bound, ok, got, tc.want)
		}
	}
	older := func(what string, want bool) {
		t.Helper()
		if got, ok := n.told(struct{}{}); ok != want || ok && (got.HomeSessionID != orcaisotest.BotHome || got.LastSaid != "" || got.SessionID != "") {
			t.Errorf("an older manager, %s: told %t %+v", what, ok, got)
		}
	}
	older("just started", false)
	var page agents.BotPage
	if err := n.ask("agentbot.describe", agents.BotHistoryRequest{BotID: orcaisotest.BotID, Limit: 1}, &page); err != nil || page.SessionID != "" || !page.Blocked {
		t.Fatalf("the bot described %+v %v", page, err)
	}
	if err := n.ask("agentbot.send", agents.BotSendRequest{BotID: orcaisotest.BotID, SessionID: orcaisotest.BotHome, OperationID: "op-1"}, &page); err == nil {
		t.Fatal("a send without a text")
	}
	older("which has named it beside the bot", false)
	if err := n.ask("agentbot.describe", agents.BotHistoryRequest{SessionID: orcaisotest.BotHome, Limit: 1}, &page); err != nil {
		t.Fatal(err)
	}
	older("which has read the chat", true)
	n.blocked = ""
	if got, ok := n.told(struct{}{}); !ok || got.LastSaid != before.LastSaid || got.HomeSessionID != before.HomeSessionID {
		t.Errorf("lifted: %+v", got)
	}
	n.blocked = folder

	if n.lists(n.connect(t.Context(), 7, n.answers), struct{}{}) { // the next manager to start says an epoch with its calls
		t.Error("the next manager to start is told what the last one named")
	}
}

func (n *blockingNode) answers(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var out json.RawMessage
	err := n.askIn(ctx, method, raw, &out)
	return out, err
}

// connect is a manager's connection to the node, which answers with answers and ends it with ctx. epoch is what the manager says
// with its calls, 0 for none.
func (n *blockingNode) connect(ctx context.Context, epoch int64, answers func(context.Context, string, json.RawMessage) (any, error)) *rpc.Peer {
	near, far := net.Pipe()
	manager, node := rpc.New("m", near), rpc.New("n", far)
	manager.CallEpoch, node.AcceptEpoch, node.OnRequest = func() int64 { return epoch }, true, answers
	go func() { _ = manager.Serve(ctx, near) }()
	go func() { _ = node.Serve(ctx, far) }()
	n.t.Cleanup(func() { _ = near.Close() })
	return manager
}

// lists: the roster that manager asks for with params has the bot.
func (n *blockingNode) lists(manager *rpc.Peer, params any) bool {
	n.t.Helper()
	var roster proto.OrcaBotRoster
	if err := manager.Call(n.t.Context(), "agentbot.roster", params, &roster); err != nil || !roster.Running {
		n.t.Fatalf("roster %+v %v", roster, err)
	}
	return slices.ContainsFunc(roster.Bots, func(b proto.OrcaBot) bool { return b.BotID == orcaisotest.BotID })
}

// A call can still be on its way in the node when the next manager asks, as when a version is taken back. The node has let go of its
// connection by then: what it names or binds does not go to the next manager, and what that one has named stays.
func TestALateCallOfTheLastManagerChangesNothing(t *testing.T) {
	read := agents.BotHistoryRequest{SessionID: orcaisotest.BotHome, Limit: 1}
	n, folder := startBlockingNode(t)
	n.blocked = folder
	for _, tc := range []struct {
		name  string
		late  any
		epoch int64 // the next manager's, the last one's being 7: none, or the same with the database put back
		reads bool  // the next manager has read the chat itself by then
	}{
		{"a read of the chat", read, 0, false}, {"a read of the chat, the same epoch", read, 7, false},
		{"a roster", proto.OrcaBotRosterRequest{Bound: []proto.OrcaRef{}}, 0, true}, {"a roster, the same epoch", proto.OrcaBotRosterRequest{Bound: []proto.OrcaRef{}}, 7, true},
		{"a roster of one that does not say", struct{}{}, 0, true},
	} {
		connection, end := context.WithCancel(t.Context())
		defer end()
		var hold atomic.Bool
		came, let, handled := make(chan struct{}), make(chan struct{}), make(chan struct{})
		last := n.connect(connection, 7, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if hold.Load() {
				defer close(handled)
				close(came)
				<-let
			}
			return n.answers(ctx, method, raw)
		})
		if !n.lists(last, proto.OrcaBotRosterRequest{Bound: []proto.OrcaRef{orcaisotest.BotHome}}) {
			t.Fatalf("%s: the last manager is not told of the bot that it binds", tc.name)
		}
		hold.Store(true)
		method := "agentbot.roster"
		if tc.late == any(read) {
			method = "agentbot.describe"
		}
		go func() { _ = last.Call(connection, method, tc.late, nil) }()
		<-came
		end()
		next := n.connect(t.Context(), tc.epoch, n.answers)
		if n.lists(next, struct{}{}) {
			t.Errorf("%s: the next manager starts with what the last one bound", tc.name)
		}
		if tc.reads {
			if err := next.Call(t.Context(), "agentbot.describe", read, nil); err != nil {
				t.Fatal(err)
			}
		}
		close(let)
		<-handled
		if got := n.lists(next, struct{}{}); got != tc.reads {
			t.Errorf("%s: then the next manager is told of the bot: %t, want %t", tc.name, got, tc.reads)
		}
	}
}

// refused: the call is answered with the one refusal, and Orca got nothing of it.
func (n *blockingNode) refused(what, method string, req any) {
	n.t.Helper()
	before := n.writes()
	var out json.RawMessage
	err := n.ask(method, req, &out)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeBotBlocked || !strings.Contains(string(re.Data), `"delivered":"none"`) {
		n.t.Errorf("%s: %s %v, want %s", what, out, err, proto.CodeBotBlocked)
	}
	if n.writes() != before {
		n.t.Errorf("%s: Orca got something of it", what)
	}
}

// writes counts what Orca was asked to do.
func (n *blockingNode) writes() (count int) {
	for _, method := range []string{"agentSession.send", "bots.session.start", "bots.chats.open", "bots.items.owner.comment"} {
		count += n.o.Fake.Count(method)
	}
	return count
}

// Nothing is read, opened, started or sent for a bot in a blocked folder, by its id or by its chat's, and by a node that has not
// read the bots yet either. The roster and what a row is read from go on, without the chat's words or its session. A rule on another
// folder changes nothing, and lifting the rule brings all of it back.
func TestNodeRefusesABlockedBot(t *testing.T) {
	n, folder := startBlockingNode(t)
	bot, home := proto.OrcaRef(orcaisotest.BotID), orcaisotest.BotHome
	calls := []struct {
		what, method string
		req          any
	}{
		{"its history", "agentbot.history", agents.BotHistoryRequest{BotID: string(bot), Limit: 5}},
		{"its history, by the chat", "agentbot.history", agents.BotHistoryRequest{SessionID: home, Limit: 5}},
		{"its items", "agentbot.items", map[string]any{"bot_id": bot}},
		{"its chats", "agentbot.chats", proto.OrcaBotChatRequest{BotID: bot}},
		{"its chats, for a start", "agentbot.chats", proto.OrcaBotChatRequest{BotID: bot, OperationID: "op-1"}},
		{"a closed chat opened", "agentbot.chat.open", proto.OrcaBotChatRequest{BotID: bot, ChatID: "chat-1"}},
		{"a new chat", "agentbot.chat.start", proto.OrcaBotChatRequest{BotID: bot, OperationID: "op-2"}},
		{"a message", "agentbot.send", agents.BotSendRequest{BotID: string(bot), SessionID: home, OperationID: "op-3", Text: "hello"}},
		{"a message, by the chat", "agentbot.send", agents.BotSendRequest{SessionID: home, OperationID: "op-4", Text: "hello"}},
	}
	n.blocked = folder
	for _, c := range calls { // the first one finds a node that has read no bots
		n.refused(c.what, c.method, c.req)
	}
	page := func(req agents.BotHistoryRequest) agents.BotPage {
		t.Helper()
		var page agents.BotPage
		if err := n.ask("agentbot.describe", req, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	for _, req := range []agents.BotHistoryRequest{{BotID: string(bot), Row: true}, {BotID: string(bot)}, {SessionID: home, Row: true}, {SessionID: home}} {
		if got := page(req); !got.Blocked || got.CanSend || len(got.Messages) != 0 || got.SessionID != "" || got.BotID != bot || got.RankTimeMs == 0 {
			t.Errorf("described for %+v: %+v", req, got)
		}
	}
	for _, blocked := range []string{"/somewhere/else", ""} {
		n.blocked = blocked
		if got := page(agents.BotHistoryRequest{BotID: string(bot), Row: true}); got.Blocked || !got.CanSend || len(got.Messages) == 0 || got.SessionID == "" {
			t.Errorf("described with %q blocked: %+v", blocked, got)
		}
		var chats proto.OrcaBotChats
		if err := n.ask("agentbot.chats", proto.OrcaBotChatRequest{BotID: bot}, &chats); err != nil || len(chats.Chats) < 2 || !chats.CanCreate {
			t.Errorf("its chats with %q blocked: %+v %v", blocked, chats, err)
		}
		var history agents.BotPage
		if err := n.ask("agentbot.history", agents.BotHistoryRequest{BotID: string(bot), Limit: 5}, &history); err != nil || len(history.Messages) == 0 {
			t.Errorf("its history with %q blocked: %+v %v", blocked, history, err)
		}
	}
}

// A side chat that works outside the bot's folder is the bot's all the same: a call that names only the chat is refused while that folder
// is blocked, and what is said of the chat then is that it is blocked and whose it is. So it is when the folder it works in is.
func TestNodeRefusesASideChatThatWorksElsewhere(t *testing.T) {
	const side, site = "orca_side_1", "/work/site"
	n, home := startBlockingNode(t)
	n.o.Set(func(o *orcaisotest.Bots) {
		o.Chats = []orcaisotest.BotChat{{ID: side, Title: "Paint", Words: "Which blue?", At: 1795756200000}}
	})
	chat := func(id string) map[string]any {
		return map[string]any{"paneKey": "structured-agent-session-" + id + ":aa", "agentType": "claude", "state": "done", "updatedAt": 1795756239063}
	}
	n.o.Fake.SetWorktrees(map[string]any{"worktreeId": orcaisotest.BotWorktree, "path": orcaisotest.BotFolder, "branch": "", "hostId": "local", "agents": []any{chat(orcaisotest.BotHome)}},
		map[string]any{"worktreeId": "wt-site", "path": site, "branch": "main", "hostId": "local", "agents": []any{chat(side)}})
	waitUntil(t, "the side chat known as the bot's", func() bool {
		n.blocked = home
		var page agents.BotPage
		return n.ask("agentbot.describe", agents.BotHistoryRequest{SessionID: side, Row: true}, &page) == nil && page.Blocked
	})
	for _, blocked := range []string{home, site, "/elsewhere", ""} {
		n.blocked = blocked
		var page agents.BotPage
		if err := n.ask("agentbot.describe", agents.BotHistoryRequest{SessionID: side, Row: true}, &page); err != nil {
			t.Fatal(err)
		}
		if blocked == home || blocked == site {
			// Which bot it is is said when the bot is blocked: somebody who reads it locks every chat of that bot.
			if !page.Blocked || (page.BotID == orcaisotest.BotID) != (blocked == home) || page.SessionID != "" || page.CanSend || len(page.Messages) != 0 {
				t.Errorf("described with %q blocked: %+v", blocked, page)
			}
			n.refused("its history with "+blocked+" blocked", "agentbot.history", agents.BotHistoryRequest{SessionID: side, Limit: 5})
			n.refused("a message with "+blocked+" blocked", "agentbot.send", agents.BotSendRequest{SessionID: side, OperationID: "op-1", Text: "hello"})
			continue
		}
		if page.Blocked || page.BotID != "" || !page.CanSend || n.ask("agentbot.history", agents.BotHistoryRequest{SessionID: side, Limit: 5}, &page) != nil {
			t.Errorf("described with %q blocked: %+v", blocked, page)
		}
	}
}

// An answer that is on its way when the bot's folder is blocked does not reach Orca, and one that Orca may have taken is not sent
// again. The question is left to Orca from then on: no other card goes up for it, once the rule is lifted either.
func TestNoAnswerReachesABotBlockedMeanwhile(t *testing.T) {
	yes := func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Not now"}}
	}
	quiet := func(n *blockingNode, sent int) {
		t.Helper()
		reads := n.o.Fake.Count("bots.items.list")
		waitUntil(t, "two more reads of the items", func() bool { return n.o.Fake.Count("bots.items.list") >= reads+2 })
		if got := n.writes(); got != sent {
			t.Errorf("Orca was asked to do %d things, want %d", got, sent)
		}
		n.blocked = ""
		waitUntil(t, "the question left to Orca", func() bool { b := n.helper(); return len(b.Waiting) == 1 && b.Waiting[0].OnlyInOrca })
		reads = n.o.Fake.Count("bots.items.list")
		waitUntil(t, "two more reads after the lift", func() bool { return n.o.Fake.Count("bots.items.list") >= reads+2 })
		n.h.mu.Lock()
		defer n.h.mu.Unlock()
		if got := n.writes(); got != sent || len(n.h.asked) != 1 {
			t.Errorf("after the lift: %d cards, and Orca was asked to do %d things, want 1 and %d", len(n.h.asked), got, sent)
		}
	}
	t.Run("not sent yet", func(t *testing.T) {
		asked, let := make(chan struct{}), make(chan struct{})
		n, folder := startAnsweringNode(t, func(ix proto.Interaction) proto.Resolution { close(asked); <-let; return yes(ix) })
		<-asked
		n.helper() // the bridge goes by the rules of the last call
		n.blocked = folder
		close(let)
		quiet(n, 0)
	})
	t.Run("not known whether Orca took it", func(t *testing.T) {
		let := make(chan struct{})
		n, folder := startAnsweringNode(t, func(ix proto.Interaction) proto.Resolution { <-let; return yes(ix) },
			func(o *orcaisotest.Bots) { o.OwnerOnly, o.LostSends = true, 1 })
		n.helper()
		sending, release := n.o.Fake.Hold("agentSession.send")
		close(let)
		<-sending
		n.blocked = folder
		release()
		quiet(n, 2) // the comment that this Orca takes from nobody here, and the one message
	})
}

// A chat that runs nobody knows where is kept out while some folder is blocked, and only then; a chat the node blocks for
// another reason always is.
func TestBlocksChats(t *testing.T) {
	some := false
	blocks := orcahost.BlocksChats(func(session, folder string) bool { return session == "never" || folder == "/bots" },
		func(session string) string { return map[string]string{"side": "/bots", "other": "/work"}[session] }, func() bool { return some })
	for _, tc := range []struct {
		session, folder string
		without, with   bool
	}{{"side", "", false, true}, {"side", "/work", false, true}, {"other", "/bots", false, true}, {"other", "", false, false}, {"other", "/work", false, false}, {"gone", "", false, true}, {"", "", false, true}, {"never", "/work", true, true}} {
		if some = false; blocks(tc.session, tc.folder) != tc.without {
			t.Errorf("%q in %q, nothing blocked: want %t", tc.session, tc.folder, tc.without)
		}
		if some = true; blocks(tc.session, tc.folder) != tc.with {
			t.Errorf("%q in %q, some folder blocked: want %t", tc.session, tc.folder, tc.with)
		}
	}
}
