package orcahost_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// botChatCalls makes the calls about a bot's chats on a node whose bridge runs against the fake Orca.
type botChatCalls struct {
	h     *rpcBridge
	o     *orcaisotest.Bots
	chats *orcahost.BotChats
	rows  []proto.Session
}

func startBotChats(t *testing.T, setup ...func(o *orcaisotest.Bots)) *botChatCalls {
	t.Helper()
	h, o := startBotsBridge(t, nil, append([]func(o *orcaisotest.Bots){func(o *orcaisotest.Bots) { o.Question, o.Status = "", "working" }}, setup...)...)
	return &botChatCalls{h: h, o: o, chats: new(orcahost.BotChats)}
}

func (c *botChatCalls) call(ctx context.Context, method string, req proto.OrcaBotChatRequest, out any) error {
	raw, _ := json.Marshal(req)
	got, err := c.chats.Handle(ctx, method, raw, &orcart.Client{MetaPath: c.o.Fake.MetaPath}, c.h.bridge, slices.Values(c.rows))
	if err != nil {
		return err
	}
	b, _ := json.Marshal(got)
	return json.Unmarshal(b, out)
}

func (c *botChatCalls) list(t *testing.T) proto.OrcaBotChats {
	t.Helper()
	var chats proto.OrcaBotChats
	if err := c.call(t.Context(), "agentbot.chats", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID}, &chats); err != nil {
		t.Fatal(err)
	}
	return chats
}

func (c *botChatCalls) start(ctx context.Context, op string, req proto.OrcaBotChatRequest) (proto.OrcaBotChatOpened, error) {
	req.BotID, req.OperationID = orcaisotest.BotID, proto.ClientOpID(op)
	var opened proto.OrcaBotChatOpened
	err := c.call(ctx, "agentbot.chat.start", req, &opened)
	return opened, err
}

// A bot's chats are Orca's, the open Home Chat first and then by their last activity, each with the session the computer
// lists it under; a closed one can be opened again. The runs the bot started by itself, which Orca leaves out, come from
// the node's sessions, and nobody else's does.
func TestBotChatsListsTheBotsChats(t *testing.T) {
	c := startBotChats(t, func(o *orcaisotest.Bots) {
		o.Chats = []orcaisotest.BotChat{{ID: "orca_side_1", Title: "Paint", Words: "Which blue?", At: 1795756200000},
			{ID: "orca_side_2", Words: "Plan the trip\nto the coast", Closed: true, At: 1795756230000}}
	})
	run := proto.Session{SessionID: orcaisotest.BotRunUUID, Title: "Look around"}
	run.SetBot(&proto.BotRef{ID: orcaisotest.BotID, Name: "Helper"})
	home := proto.Session{SessionID: orcaisotest.BotHomeUUID, Title: "Helper"}
	home.SetBot(&proto.BotRef{ID: orcaisotest.BotID, Name: "Helper", Home: true})
	other := proto.Session{SessionID: "other", Title: "Another bot's"}
	other.SetBot(&proto.BotRef{ID: "bot-x", Name: "Other"})
	c.rows = []proto.Session{run, home, other, {SessionID: "plain"}}
	waitUntil(t, "the side chat listed", func() bool { _, ok := c.h.row("orca_side_1"); return ok })
	got := c.list(t)
	want := []proto.OrcaBotChat{
		{ChatID: orcaisotest.BotHome, SessionID: orcaisotest.BotHomeUUID, Title: "Home", Home: true, LastActiveMs: 1795756238978},
		{ChatID: "orca_side_2", Title: "Plan the trip", Closed: true, CanOpen: true, LastActiveMs: 1795756230000},
		{ChatID: "orca_side_1", SessionID: "orca_side_1", Title: "Paint", LastActiveMs: 1795756200000},
		{ChatID: orcaisotest.BotRunUUID, SessionID: orcaisotest.BotRunUUID, Title: "Look around", Automatic: true, LastActiveMs: run.UpdatedAt.UnixMilli()},
	}
	if got.BotID != orcaisotest.BotID || !got.CanCreate || !slices.Equal(got.Chats, want) {
		t.Fatalf("chats %+v\nwant %+v", got, want)
	}
	c.list(t)
	if n := c.o.Fake.Count("bots.session.start"); n != 1 || c.o.Started() != 0 {
		t.Fatalf("asked %d times whether Orca starts chats, %d made", n, c.o.Started())
	}
}

// Opening a closed chat opens it in Orca and answers with its session, listed as an open chat of the bot's by then. A
// chat that is no chat of the bot's is refused, as is any call while no bridge lists Orca's chats.
func TestBotChatOpenListsAClosedChat(t *testing.T) {
	c := startBotChats(t, func(o *orcaisotest.Bots) {
		o.Chats = []orcaisotest.BotChat{{ID: "orca_side_1", Title: "Paint", Words: "Which blue?", Closed: true, At: 1795756200000}}
	})
	var opened proto.OrcaBotChatOpened
	if err := c.call(t.Context(), "agentbot.chat.open", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID, ChatID: "orca_side_1"}, &opened); err != nil {
		t.Fatal(err)
	}
	if want := (proto.OrcaBotChatOpened{ChatID: "orca_side_1", SessionID: "orca_side_1"}); opened != want {
		t.Fatalf("opened %+v, want %+v", opened, want)
	}
	if row, ok := c.h.row("orca_side_1"); ok && row.Status == proto.StatusOffline {
		t.Fatalf("still listed closed: %+v", row)
	}
	for name, tc := range map[string]struct {
		req  proto.OrcaBotChatRequest
		code string
	}{
		"another bot's chat": {proto.OrcaBotChatRequest{BotID: orcaisotest.BotID, ChatID: "orca_other"}, "not_found"},
		"another bot":        {proto.OrcaBotChatRequest{BotID: "bot-gone", ChatID: "orca_side_1"}, "not_found"},
		"no chat":            {proto.OrcaBotChatRequest{BotID: orcaisotest.BotID}, "invalid"},
	} {
		if err := c.call(t.Context(), "agentbot.chat.open", tc.req, &opened); rpcErrCode(err) != tc.code {
			t.Errorf("%s: %v, want %s", name, err, tc.code)
		}
	}
	bridge := c.h.bridge
	c.h.bridge = nil
	defer func() { c.h.bridge = bridge }()
	if err := c.call(t.Context(), "agentbot.chats", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID}, &opened); rpcErrCode(err) != "unsupported" {
		t.Errorf("without a bridge: %v", err)
	}
}

// A new chat is listed as the bot's own open chat, of its mark, before it is answered with, so an app can go there. One
// asked for by several at once, under one operation or each under its own, is one chat: Orca makes one for each that
// reaches it at the same time.
func TestBotChatStartIsOneChatHoweverOftenAsked(t *testing.T) {
	c := startBotChats(t)
	opened, err := c.start(t.Context(), "op-1", proto.OrcaBotChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the new chat pushed with the bot's mark", func() bool {
		row, ok := c.h.row(string(opened.SessionID))
		return ok && row.Bot != nil && row.Bot.ID == orcaisotest.BotID && !row.Bot.Home && row.Status != proto.StatusOffline
	})
	c.o.Set(func(o *orcaisotest.Bots) { o.Chats[0].Words = "Hello" })
	if again, err := c.start(t.Context(), "op-1", proto.OrcaBotChatRequest{Retry: true}); err != nil || again != opened {
		t.Fatalf("asked for again after the first message: %+v %v, want %+v", again, err, opened)
	}
	var wg sync.WaitGroup
	got := make([]proto.OrcaBotChatOpened, 12)
	for i := range got {
		wg.Go(func() {
			op := "op-shared"
			if i%2 == 1 {
				op = "op-" + string(rune('a'+i))
			}
			var err error
			if got[i], err = c.start(t.Context(), op, proto.OrcaBotChatRequest{}); err != nil {
				t.Errorf("start %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	for i := range got {
		if got[i] != got[0] || got[i].ChatID == opened.ChatID {
			t.Errorf("start %d led to %+v, the first to %+v", i, got[i], got[0])
		}
	}
	if n := c.o.Started(); n != 2 {
		t.Errorf("%d chats made, want 2", n)
	}
}

// Orca made the chat and its answer got lost. Asked for again, on the same node or on one started since, the chat is
// found and none is made. Once somebody has written in a chat made since, it cannot be told whether that is the one:
// nothing is made then either, and the caller is told.
func TestBotChatStartWithALostAnswerMakesNoSecondChat(t *testing.T) {
	for name, tc := range map[string]struct {
		restarted, written bool
	}{"the same node": {}, "a node started since": {restarted: true}, "written in since": {written: true}, "written in, a node started since": {true, true}} {
		t.Run(name, func(t *testing.T) {
			c := startBotChats(t, func(o *orcaisotest.Bots) {
				o.Chats = []orcaisotest.BotChat{{ID: "orca_side_1", Title: "Paint", Words: "Which blue?", At: 1795756200000}}
			})
			req := proto.OrcaBotChatRequest{Known: []proto.OrcaRef{orcaisotest.BotHome, "orca_side_1"}}
			c.o.Set(func(o *orcaisotest.Bots) { o.ChatFates = []string{orcaisotest.ChatLost} })
			if _, err := c.start(t.Context(), "op-1", req); rpcErrCode(err) != "unknown" {
				t.Fatalf("a lost answer: %v", err)
			}
			if tc.written {
				c.o.Set(func(o *orcaisotest.Bots) { o.Chats[1].Words = "Hello" })
			}
			if tc.restarted {
				c.chats, req.Retry = new(orcahost.BotChats), true
			}
			opened, err := c.start(t.Context(), "op-1", req)
			if tc.written {
				if rpcErrCode(err) != "unresolved" {
					t.Errorf("answered %+v %v, want unresolved", opened, err)
				}
			} else if err != nil || opened.ChatID != "orca_new_1" {
				t.Errorf("answered %+v %v, want the chat made", opened, err)
			}
			if n := c.o.Started(); n != 1 {
				t.Errorf("%d chats made", n)
			}
		})
	}
}

// The chats made since for others are not taken for this one: a request whose outcome is not known, and that made none,
// makes its own though another's chat has words in it by now. Any other chat with words in it may be the one.
func TestBotChatStartTellsOtherRequestsChatsApart(t *testing.T) {
	c := startBotChats(t, func(o *orcaisotest.Bots) {
		o.Chats = []orcaisotest.BotChat{{ID: "orca_side_1", Title: "Paint", Words: "Which blue?", At: 1795756200000}}
	})
	home := proto.OrcaRef(orcaisotest.BotHome)
	if opened, err := c.start(t.Context(), "op-1", proto.OrcaBotChatRequest{Known: []proto.OrcaRef{home}, Retry: true}); rpcErrCode(err) != "unresolved" || c.o.Started() != 0 {
		t.Fatalf("a chat with words in it that nobody accounts for: %+v %v, %d made", opened, err, c.o.Started())
	}
	if opened, err := c.start(t.Context(), "op-1", proto.OrcaBotChatRequest{Known: []proto.OrcaRef{home, "orca_side_1"}, Retry: true}); err != nil || opened.ChatID != "orca_new_1" {
		t.Fatalf("with it accounted for: %+v %v", opened, err)
	}
}

// What Orca turned down did nothing: the caller hears which it was, and asking again asks Orca again.
func TestBotChatStartRefused(t *testing.T) {
	c := startBotChats(t, func(o *orcaisotest.Bots) { o.ChatFates = []string{orcaisotest.ChatRefused} })
	if _, err := c.start(t.Context(), "op-1", proto.OrcaBotChatRequest{}); rpcErrCode(err) != "refused" || c.o.Started() != 0 {
		t.Fatalf("refused: %v, %d made", err, c.o.Started())
	}
	if opened, err := c.start(t.Context(), "op-1", proto.OrcaBotChatRequest{}); err != nil || opened.ChatID != "orca_new_1" {
		t.Fatalf("asked again: %+v %v", opened, err)
	}
	c.o.Set(func(o *orcaisotest.Bots) { o.Gone = true })
	if _, err := c.start(t.Context(), "op-2", proto.OrcaBotChatRequest{}); rpcErrCode(err) != "not_found" {
		t.Errorf("a bot that is gone: %v", err)
	}
	old := startBotChats(t, func(o *orcaisotest.Bots) {
		o.ChatFates = []string{orcaisotest.ChatNoMethod}
		o.Chats = []orcaisotest.BotChat{{ID: "orca_side_1", Title: "Paint", Words: "Which blue?", Closed: true}}
	})
	if chats := old.list(t); chats.CanCreate || slices.ContainsFunc(chats.Chats, func(chat proto.OrcaBotChat) bool { return chat.CanOpen }) {
		t.Errorf("an Orca without the methods offers them: %+v", chats)
	}
	if _, err := old.start(t.Context(), "op-1", proto.OrcaBotChatRequest{}); rpcErrCode(err) != "unsupported" {
		t.Errorf("an Orca without the method: %v", err)
	}
}

// Whoever asks may go away while Orca works on it: the start goes on, and asking again finds the chat it made.
func TestBotChatStartOutlivesWhoAsked(t *testing.T) {
	c := startBotChats(t)
	gone, leave := context.WithCancel(t.Context())
	leave()
	if _, err := c.start(gone, "op-1", proto.OrcaBotChatRequest{}); err != nil && rpcErrCode(err) != "unknown" {
		t.Fatalf("asked and gone: %v", err)
	}
	waitUntil(t, "the chat made", func() bool { return c.o.Started() == 1 })
	if opened, err := c.start(t.Context(), "op-1", proto.OrcaBotChatRequest{Retry: true}); err != nil || opened.ChatID != "orca_new_1" || c.o.Started() != 1 {
		t.Fatalf("asked again: %+v %v, %d made", opened, err, c.o.Started())
	}
}
