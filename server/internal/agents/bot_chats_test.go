package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// chatComputer is a bot's computer for the calls about its chats: what it lists, and what becomes of each start.
type chatComputer struct {
	mu     sync.Mutex
	chats  proto.OrcaBotChats
	start  func(req proto.OrcaBotChatRequest) (proto.OrcaBotChatOpened, error)
	calls  []string
	starts []proto.OrcaBotChatRequest
	// listedFor are the starts the chats were read for, "" for a list.
	listedFor []proto.ClientOpID
}

func (c *chatComputer) CallBot(_ context.Context, machine, method string, params, out any) error {
	raw, _ := json.Marshal(params)
	var req proto.OrcaBotChatRequest
	_ = json.Unmarshal(raw, &req)
	c.mu.Lock()
	c.calls = append(c.calls, machine+" "+method)
	start := c.start
	if method == "agentbot.chat.start" {
		c.starts = append(c.starts, req)
	} else if method == "agentbot.chats" {
		c.listedFor = append(c.listedFor, req.OperationID)
	}
	chats := c.chats
	c.mu.Unlock()
	var got any = chats
	switch method {
	case "agentbot.chat.start":
		opened, err := start(req)
		if err != nil {
			return err
		}
		got = opened
	case "agentbot.chat.open":
		if req.ChatID != "chat-old" {
			return &rpc.Error{Code: "not_found", Message: "/home/example/secret has no such chat"}
		}
		got = proto.OrcaBotChatOpened{ChatID: req.ChatID, SessionID: "session-old"}
	}
	b, _ := json.Marshal(got)
	return json.Unmarshal(b, out)
}

func newChat(proto.OrcaBotChatRequest) (proto.OrcaBotChatOpened, error) {
	return proto.OrcaBotChatOpened{ChatID: "chat-new", SessionID: "session-new"}, nil
}

const chatRequest, otherChatRequest = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b"

// chatService is a manager that has two bots on machine studio, over what kv kept before it.
func chatService(t *testing.T, kv KV, computer *chatComputer) (svc *Service, helper, other string) {
	t.Helper()
	registry := NewBotRegistry(kv, computer)
	registry.UseLookup(func(_, botID string) (BotRow, bool) {
		bot := helperBot()
		bot.BotID = proto.OrcaRef(botID)
		return RowOfBot("studio", "Studio", bot, true).WithChats(botID != "bot-far"), true
	})
	svc = NewService(kv, nil, nil)
	ids := []string{}
	for _, bot := range []string{"bot-1", "bot-2", "bot-far"} {
		src, err := registry.Source(DiscoveredBot("studio", bot, bot))
		if err != nil || !svc.Add(src) {
			t.Fatal(err)
		}
		ids = append(ids, src.Name()+":"+BotSessionKey)
	}
	return svc, ids[0], ids[1]
}

func helperChat(req proto.SessionBotChatRequest) proto.SessionBotChatRequest {
	req.MachineID, req.BotID = "studio", "bot-1"
	return req
}

// What the apps get of a bot's chats: camelCase, titles as one plain line, whose they are, and whether whoever asks may
// start one, which the computer and the caller both decide.
func TestBotChatsShape(t *testing.T) {
	computer := &chatComputer{chats: proto.OrcaBotChats{BotID: "bot-1", CanCreate: true, Chats: []proto.OrcaBotChat{
		{ChatID: "c1", SessionID: "home1", Title: "Home", Home: true, LastActiveMs: 456},
		{ChatID: "c2", SessionID: "side1", Title: "## Paint\nthe *shed*", LastActiveMs: 123},
		{ChatID: "run1", SessionID: "run1", Automatic: true}, {ChatID: "c4", Title: "Sketch", Closed: true, CanOpen: true, Empty: true}}}}
	svc, helper, _ := chatService(t, nil, computer)
	got, err := svc.BotChats(t.Context(), helper, true)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if want := `{"machineId":"studio","botId":"bot-1","canCreate":true,"chats":[{"chatId":"c1","sessionId":"home1","title":"Home","home":true,"lastActiveMs":456},` +
		`{"chatId":"c2","sessionId":"side1","title":"Paint the shed","lastActiveMs":123},{"chatId":"run1","sessionId":"run1","automatic":true},` +
		`{"chatId":"c4","title":"Sketch","closed":true,"canOpen":true}]}`; string(raw) != want {
		t.Errorf("chats\n%s\nwant\n%s", raw, want)
	}
	if got, err := svc.BotChats(t.Context(), helper, false); err != nil || got.CanCreate {
		t.Errorf("one who may not start a chat is told %+v %v", got, err)
	}
	computer.chats = proto.OrcaBotChats{BotID: "bot-1"}
	if got, err := svc.BotChats(t.Context(), helper, true); err != nil || got.CanCreate || got.Chats == nil {
		t.Errorf("on a computer that starts none: %+v %v", got, err)
	}
}

// An app gets the newest chats of a bot that has very many. A request is stored with all of them: an old one left out
// would pass for one made since.
func TestBotWithVeryManyChats(t *testing.T) {
	computer := &chatComputer{start: newChat}
	computer.chats.CanCreate = true
	for i := range proto.SessionBotChatsMax + 50 {
		computer.chats.Chats = append(computer.chats.Chats, proto.OrcaBotChat{ChatID: proto.OrcaRef("c" + strconv.Itoa(i)), LastActiveMs: int64(1000 - i)})
	}
	svc, helper, _ := chatService(t, nil, computer)
	got, err := svc.BotChats(t.Context(), helper, true)
	if err != nil || len(got.Chats) != proto.SessionBotChatsMax || got.Chats[0].ChatID != "c0" {
		t.Fatalf("%d chats %v", len(got.Chats), err)
	}
	if _, err := svc.StartBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ClientID: chatRequest})); err != nil || len(computer.starts[0].Known) != len(computer.chats.Chats) {
		t.Fatalf("known %d, want all %d (%v)", len(computer.starts[0].Known), len(computer.chats.Chats), err)
	}
}

// One request is one chat: asked for again, at once or after the first message or a restart of the manager, it is
// answered as before and the computer is not asked. The same id for another bot is refused, with nothing asked.
func TestStartBotChatAnswersARequestOnce(t *testing.T) {
	kv := &memKV{m: map[string][]byte{}}
	release := make(chan struct{})
	computer := &chatComputer{chats: proto.OrcaBotChats{CanCreate: true, Chats: []proto.OrcaBotChat{{ChatID: "c1"}}},
		start: func(proto.OrcaBotChatRequest) (proto.OrcaBotChatOpened, error) {
			<-release
			return proto.OrcaBotChatOpened{ChatID: "chat-new", SessionID: "session-new"}, nil
		}}
	svc, helper, other := chatService(t, kv, computer)
	want := proto.SessionBotChatReceipt{MachineID: "studio", BotID: "bot-1", ChatID: "chat-new", SessionID: "session-new"}
	var wg sync.WaitGroup
	for i := range 8 {
		id := proto.ClientOpID(chatRequest)
		if i%2 == 1 {
			id = proto.ClientOpID(strings.ToUpper(chatRequest))
		}
		wg.Go(func() {
			if got, err := svc.StartBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ClientID: id})); err != nil || *got != want {
				t.Errorf("answered %+v %v", got, err)
			}
		})
	}
	close(release)
	wg.Wait()
	svc, helper, other = chatService(t, kv, computer) // the manager was started again
	if got, err := svc.StartBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ClientID: chatRequest})); err != nil || *got != want {
		t.Errorf("after a restart: %+v %v", got, err)
	}
	if len(computer.starts) != 1 || computer.starts[0].Retry || computer.starts[0].OperationID != chatRequest {
		t.Errorf("the computer was asked for %+v", computer.starts)
	}
	calls := len(computer.calls)
	_, err := svc.StartBotChat(t.Context(), other, proto.SessionBotChatRequest{MachineID: "studio", BotID: "bot-2", ClientID: chatRequest})
	if HTTPStatus(err) != http.StatusConflict || ErrorCode(err) != BotChatConflict || len(computer.calls) != calls {
		t.Errorf("the id for another bot: %v, %d calls more", err, len(computer.calls)-calls)
	}
	if raw := string(kv.m[botChatStartsKey]); strings.Contains(raw, "known") || !strings.Contains(raw, "session-new") {
		t.Errorf("kept %s", raw)
	}
}

// An answer that did not come leaves open whether there is a chat: the next try says so and names the chats the bot had
// before the first, and those other requests led to, on a manager started again too. A first try that did nothing is no
// such try; a later one that did nothing leaves the first as open as it was. The caller hears a code for each, and no word of the computer's.
func TestStartBotChatAfterALostAnswer(t *testing.T) {
	kv := &memKV{m: map[string][]byte{}}
	computer := &chatComputer{chats: proto.OrcaBotChats{CanCreate: true, Chats: []proto.OrcaBotChat{{ChatID: "c1"}, {ChatID: "c2"}}}, start: newChat}
	svc, helper, _ := chatService(t, kv, computer)
	if _, err := svc.StartBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ClientID: otherChatRequest})); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name    string
		err     error
		code    string
		status  int
		restart bool
		retry   bool // what the computer is told
	}{
		{"it did nothing", &rpc.Error{Code: "refused", Message: "secret"}, BotChatUnavailable, 502, false, false},
		{"so the next begins anew, and the connection goes", errors.New("read /run/secret.sock: closed"), BotChatUnavailable, 502, false, false},
		{"it cannot tell", &rpc.Error{Code: "unresolved", Message: "secret"}, BotChatUnresolved, 409, true, true},
		{"it lists no chats just now, which says nothing of the first", &rpc.Error{Code: "unsupported", Message: "secret"}, BotChatUnavailable, 502, false, true},
		{"nor does a bot it cannot find", &rpc.Error{Code: "not_found", Message: "secret"}, BotChatUnavailable, 502, true, true},
		{"and answers", nil, "", 200, true, true},
	} {
		if step.restart {
			svc, helper, _ = chatService(t, kv, computer)
		}
		computer.start = newChat
		if step.err != nil {
			computer.start = func(proto.OrcaBotChatRequest) (proto.OrcaBotChatOpened, error) {
				return proto.OrcaBotChatOpened{}, step.err
			}
		}
		got, err := svc.StartBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ClientID: chatRequest}))
		if step.err == nil && (err != nil || got.ChatID != "chat-new") || step.err != nil && (HTTPStatus(err) != step.status || ErrorCode(err) != step.code || strings.Contains(err.Error(), "secret")) {
			t.Errorf("%s: %+v %v", step.name, got, err)
		}
		if sent := computer.starts[len(computer.starts)-1]; sent.Retry != step.retry || !slices.Equal(sent.Known, []proto.OrcaRef{"c1", "c2", "chat-new"}) {
			t.Errorf("%s: asked for %+v", step.name, sent)
		}
	}
}

// A bot that cannot be reached says nothing of an earlier try. A request whose answer was lost hears that this is not known,
// not that there is no such bot, with the bot's row there or gone, on a manager started again too, and finds its one chat
// once the bot is back. One that has its chat gets it all the while. A first request then is refused, and leaves nothing.
func TestStartBotChatWhileTheBotIsAway(t *testing.T) {
	kv := &memKV{m: map[string][]byte{}}
	computer := &chatComputer{chats: proto.OrcaBotChats{CanCreate: true}, start: newChat}
	svc, helper, _ := chatService(t, kv, computer)
	ask := func(svc *Service, id proto.ClientOpID) (int, string, *proto.SessionBotChatReceipt) {
		got, err := svc.StartBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ClientID: id}))
		if err != nil {
			return HTTPStatus(err), ErrorCode(err), nil
		}
		return 200, "", got
	}
	const answered, lost, first = otherChatRequest, chatRequest, "00000000-0000-4000-8000-00000000000c"
	if status, _, _ := ask(svc, answered); status != 200 {
		t.Fatal(status)
	}
	computer.start = func(proto.OrcaBotChatRequest) (proto.OrcaBotChatOpened, error) {
		return proto.OrcaBotChatOpened{}, errors.New("made, and the connection is gone")
	}
	if status, code, _ := ask(svc, lost); status != 502 || code != BotChatUnavailable {
		t.Fatalf("the answer lost: %d %s", status, code)
	}
	away := NewBotRegistry(kv, computer)
	away.UseLookup(func(_, id string) (BotRow, bool) { return RowOfBot("studio", "Studio", helperBot(), false), true })
	src, err := away.Source(DiscoveredBot("studio", "bot-1", "Helper"))
	if err != nil {
		t.Fatal(err)
	}
	asked := len(computer.calls)
	for name, offline := range map[string]*Service{"the computer is away": NewService(kv, nil, nil, src), "the row is gone": NewService(kv, nil, nil)} {
		if status, code, _ := ask(offline, lost); status != 502 || code != BotChatUnavailable {
			t.Errorf("%s, the one not known: %d %s", name, status, code)
		}
		if status, _, got := ask(offline, answered); status != 200 || got.ChatID != "chat-new" {
			t.Errorf("%s, the one answered: %d %+v", name, status, got)
		}
		if status, _, _ := ask(offline, first); status != 404 {
			t.Errorf("%s, a first one: %d", name, status)
		}
	}
	if len(computer.calls) != asked || strings.Contains(string(kv.m[botChatStartsKey]), first) {
		t.Errorf("asked %v, kept %s", computer.calls[asked:], kv.m[botChatStartsKey])
	}
	computer.start = newChat
	if status, _, got := ask(svc, lost); status != 200 || got.ChatID != "chat-new" || !computer.starts[len(computer.starts)-1].Retry {
		t.Errorf("back again: %d %+v, asked %+v", status, got, computer.starts[len(computer.starts)-1])
	}
}

// Nothing is asked of a computer that cannot start a chat, for a request that names no bot, another one or no id, or for a
// session that is no such bot's.
func TestBotChatCallsAreChecked(t *testing.T) {
	computer := &chatComputer{chats: proto.OrcaBotChats{CanCreate: true}, start: newChat}
	svc, helper, _ := chatService(t, nil, computer)
	far := "bot_" + DiscoveredBot("studio", "bot-far", "").ID + ":" + BotSessionKey
	plain := &memSource{name: "gateway", sessions: []AgentSession{AgentSession{SessionKey: "s1", Provider: "grok_bot"}}}
	svc.Add(plain)
	start := func(id string, req proto.SessionBotChatRequest) error {
		_, err := svc.StartBotChat(t.Context(), id, req)
		return err
	}
	open := func(id string, req proto.SessionBotChatRequest) error {
		_, err := svc.OpenBotChat(t.Context(), id, req)
		return err
	}
	read := func(id string, _ proto.SessionBotChatRequest) error {
		_, err := svc.BotChats(t.Context(), id, true)
		return err
	}
	for name, tc := range map[string]struct {
		do     func(string, proto.SessionBotChatRequest) error
		id     string
		req    proto.SessionBotChatRequest
		status int
	}{
		"no id for the request":              {start, helper, helperChat(proto.SessionBotChatRequest{}), 400},
		"an id that is no UUID":              {start, helper, helperChat(proto.SessionBotChatRequest{ClientID: "x"}), 400},
		"no bot":                             {start, helper, proto.SessionBotChatRequest{ClientID: chatRequest}, 400},
		"another bot":                        {start, helper, proto.SessionBotChatRequest{MachineID: "studio", BotID: "bot-2", ClientID: chatRequest}, 409},
		"another computer":                   {open, helper, proto.SessionBotChatRequest{MachineID: "laptop", BotID: "bot-1", ChatID: "chat-old"}, 409},
		"no chat":                            {open, helper, helperChat(proto.SessionBotChatRequest{}), 400},
		"a computer that lists no chats":     {start, far, proto.SessionBotChatRequest{MachineID: "studio", BotID: "bot-far", ClientID: chatRequest}, 404},
		"the chats of such a computer":       {read, far, proto.SessionBotChatRequest{}, 404},
		"a session of an extension's source": {read, "gateway:s1", proto.SessionBotChatRequest{}, 404},
		"an unknown source":                  {read, "nobody:s1", proto.SessionBotChatRequest{}, 404},
	} {
		if err := tc.do(tc.id, tc.req); err == nil || HTTPStatus(err) != tc.status {
			t.Errorf("%s: %v (%d), want %d", name, err, HTTPStatus(err), tc.status)
		}
	}
	if len(computer.calls) != 0 {
		t.Errorf("the computer was asked %v", computer.calls)
	}
	if err := open(helper, helperChat(proto.SessionBotChatRequest{ChatID: "chat-x"})); HTTPStatus(err) != 404 || ErrorCode(err) != BotChatUnsupported || strings.Contains(err.Error(), "secret") {
		t.Errorf("a chat that is not the bot's: %v", err)
	}
	if got, err := svc.OpenBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ChatID: "chat-old"})); err != nil || got.SessionID != "session-old" || got.ChatID != "chat-old" {
		t.Errorf("opened %+v %v", got, err)
	}
	computer.chats.CanCreate = false
	if err := start(helper, helperChat(proto.SessionBotChatRequest{ClientID: chatRequest})); HTTPStatus(err) != 404 || len(computer.starts) != 0 {
		t.Errorf("an Orca that starts no chats: %v, asked %v", err, computer.starts)
	}
}

// An app hears within botChatAnswer, whatever takes how long, and the start goes on: the next ask with the same id joins
// it and gets the chat. An app that went away changes nothing.
func TestStartBotChatAnswersInTimeAndGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		computer := &chatComputer{chats: proto.OrcaBotChats{CanCreate: true}, start: func(proto.OrcaBotChatRequest) (proto.OrcaBotChatOpened, error) {
			<-time.After(botChatStarting - time.Second)
			return proto.OrcaBotChatOpened{ChatID: "chat-new", SessionID: "session-new"}, nil
		}}
		svc, helper, _ := chatService(t, nil, computer)
		ask := func(ctx context.Context) (*proto.SessionBotChatReceipt, error) {
			return svc.StartBotChat(ctx, helper, helperChat(proto.SessionBotChatRequest{ClientID: chatRequest}))
		}
		gone, leave := context.WithTimeout(t.Context(), time.Second)
		defer leave()
		if _, err := ask(gone); HTTPStatus(err) != 502 {
			t.Errorf("an app that went away: %v", err)
		}
		began := time.Now()
		if _, err := ask(t.Context()); HTTPStatus(err) != 502 || ErrorCode(err) != BotChatUnavailable || time.Since(began) > botChatAnswer {
			t.Errorf("after %v: %v", time.Since(began), err)
		}
		if got, err := ask(t.Context()); err != nil || got.ChatID != "chat-new" || len(computer.starts) != 1 {
			t.Errorf("asked again: %+v %v, the computer %d times", got, err, len(computer.starts))
		}
	})
}

// askerContext is the context of the app that asks, by name in what a context derived from it prints.
type askerContext struct{ context.Context }

func (askerContext) String() string { return "asker" }

// contextKV hands on the context a start reads the book with.
type contextKV struct {
	memKV
	read chan context.Context
}

func (k *contextKV) Setting(ctx context.Context, key string, out any) (bool, error) {
	k.read <- ctx
	return k.memKV.Setting(ctx, key, out)
}

// A start goes by the context of the request that began it: its values, not its end, and a time limit of its own. It never
// reads the shorter context the asker waits with, which was one variable with it and is made while the start begins
// (#50659). One processor lets the asker get that far first, so this fails without the race detector as well.
func TestStartBotChatGoesByTheContextOfItsRequest(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	type key struct{}
	for range 20 {
		kv := &contextKV{memKV{m: map[string][]byte{}}, make(chan context.Context, 1)}
		computer := &chatComputer{chats: proto.OrcaBotChats{CanCreate: true}, start: newChat}
		svc, helper, _ := chatService(t, kv, computer)
		began := time.Now()
		asker, leave := context.WithCancel(context.WithValue(t.Context(), key{}, "who asks"))
		if got, err := svc.StartBotChat(askerContext{asker}, helper, helperChat(proto.SessionBotChatRequest{ClientID: chatRequest})); err != nil || got.ChatID != "chat-new" {
			t.Fatalf("started %+v %v", got, err)
		}
		leave()
		ctx := <-kv.read
		if line := fmt.Sprint(ctx); !strings.HasPrefix(line, "asker.WithoutCancel.") || ctx.Value(key{}) != "who asks" {
			t.Fatalf("the start went by %s", line)
		}
		if until, limited := ctx.Deadline(); !limited || until.Sub(began) <= botChatAnswer {
			t.Fatalf("the start has until %v (%t), no longer than its asker waits", until.Sub(began), limited)
		}
	}
}

// The book of requests stays bounded, the newest kept; one that cannot be written is no start.
func TestBotChatStartsAreKeptBounded(t *testing.T) {
	book := &botChatStartBook{rows: map[proto.ClientOpID]botChatStart{}, loaded: true}
	at := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	for i := range botChatStartsMax + 3 {
		if err := book.put(t.Context(), proto.ClientOpID(rune('a'+i)), &botChatStart{CreatedAt: at.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, oldest := book.rows[proto.ClientOpID(rune('a'))]; oldest || len(book.rows) != botChatStartsMax {
		t.Errorf("%d kept, the oldest among them: %v", len(book.rows), oldest)
	}
	kv := &botFailKV{memKV{m: map[string][]byte{}}}
	computer := &chatComputer{chats: proto.OrcaBotChats{CanCreate: true}, start: newChat}
	svc, helper, _ := chatService(t, kv, computer)
	if _, err := svc.StartBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ClientID: chatRequest})); HTTPStatus(err) != 502 || len(computer.starts) != 0 {
		t.Errorf("a request that could not be kept: %v, asked %v", err, computer.starts)
	}
}
