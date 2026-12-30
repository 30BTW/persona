package orcahost

// Property tests for a bot's new chats, from the request an app makes to Orca: the manager's book of requests
// (agents.Service.StartBotChat, over a store that outlives it), the node's (BotChats) and an Orca that behaves as 1.4.327
// was measured to. Anything between them may get lost and either may be started again at any point, while the owner writes
// in the chats and starts some in Orca as well. The rules are stated as what the owner sees:
//   1. one request is one chat: once it was answered with a chat, it is answered with that one for good;
//   2. no more chats are made than requests were, whatever got lost and however often each was asked for;
//   3. a request is never answered with a chat somebody had written in before it was first made, and with one written in
//      since only when that very chat was given for it before, by Orca or by the node, its answer lost or not;
//   4. what is refused says why in one of the documented codes, and nothing but a chat somebody may have written in
//      meanwhile leaves a request without one once everything works again.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

// chatStore is the manager's settings table.
type chatStore map[string][]byte

func (s chatStore) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := s[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s chatStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	s[key] = raw
	return err
}

// chatWorld is the way from an app to Orca, and what the owner knows of it.
type chatWorld struct {
	orca    *orcaisotest.Bots
	client  *orcart.Client
	store   chatStore
	node    *BotChats
	manager *agents.Service
	row     string
	gave    []string // the chats the node answered starts with
	link    string   // what becomes of the next start on its way to the node: "" nothing, "request lost", "answer lost"
}

const chatWorldMachine = "studio"

func (w *chatWorld) CallBot(ctx context.Context, _, method string, params, out any) error {
	raw, _ := json.Marshal(params)
	var req proto.OrcaBotChatRequest
	_ = json.Unmarshal(raw, &req)
	var got any
	var err error
	switch method {
	case "agentbot.chats":
		got, err = w.node.list(ctx, w.client, req.BotID, nil, nil)
	case "agentbot.chat.start":
		link := w.link
		w.link = ""
		if link == "request lost" {
			return errors.New("the connection is gone")
		}
		var chat proto.OrcaRef
		if chat, err = w.node.start(ctx, w.client, req); err == nil {
			w.gave = append(w.gave, string(chat))
			got = proto.OrcaBotChatOpened{ChatID: chat, SessionID: wireids.SessionID("session-" + string(chat))}
		}
		if link == "answer lost" {
			return errors.New("the connection is gone")
		}
	}
	if err != nil {
		return err
	}
	b, _ := json.Marshal(got)
	return json.Unmarshal(b, out)
}

func (w *chatWorld) startManager(t interface{ Fatal(...any) }) {
	registry := agents.NewBotRegistry(w.store, w)
	bot := proto.OrcaBot{BotID: orcaisotest.BotID, Name: "Helper", HomeSessionID: orcaisotest.BotHome}
	registry.UseLookup(func(string, string) (agents.BotRow, bool) {
		return agents.RowOfBot(chatWorldMachine, "Studio", bot, true).WithChats(true), true
	})
	src, err := registry.Source(agents.DiscoveredBot(chatWorldMachine, orcaisotest.BotID, "Helper"))
	if err != nil {
		t.Fatal(err)
	}
	w.manager, w.row = agents.NewService(w.store, nil, nil, src), src.Name()+":"+agents.BotSessionKey
}

func (w *chatWorld) ask(ctx context.Context, request int) (*proto.SessionBotChatReceipt, error) {
	return w.manager.StartBotChat(ctx, w.row, proto.SessionBotChatRequest{MachineID: chatWorldMachine, BotID: orcaisotest.BotID,
		ClientID: proto.ClientOpID(fmt.Sprintf("00000000-0000-4000-8000-%012d", request))})
}

func TestRapidBotChatStartsAreOneChatEach(t *testing.T) {
	orca := orcaisotest.NewBots(t)
	client := &orcart.Client{MetaPath: orca.Fake.MetaPath}
	rapid.Check(t, func(t *rapid.T) {
		orca.Set(func(o *orcaisotest.Bots) { o.Chats, o.ChatFates, o.Made, o.Handed = nil, nil, 0, nil })
		w := &chatWorld{orca: orca, client: client, store: chatStore{}, node: new(BotChats)}
		w.startManager(t)
		given := map[int]*proto.SessionBotChatReceipt{} // request → what it was answered with
		used := map[int][]proto.OrcaRef{}               // request → the chats written in when it was first made
		meant := map[int][]string{}                     // request → the chats given for it, the answer lost or not
		byOwner := 0                                    // chats the owner started in Orca
		written := func() (out []proto.OrcaRef) {
			orca.Set(func(o *orcaisotest.Bots) {
				for _, c := range o.Chats {
					if c.Words != "" {
						out = append(out, proto.OrcaRef(c.ID))
					}
				}
			})
			return out
		}
		check := func(request int, got *proto.SessionBotChatReceipt, err error) {
			if err != nil {
				code, status := agents.ErrorCode(err), agents.HTTPStatus(err)
				if !(code == agents.BotChatUnavailable && status == http.StatusBadGateway || code == agents.BotChatUnresolved && status == http.StatusConflict) {
					t.Fatalf("request %d: %d %q: %v", request, status, code, err)
				}
				if given[request] != nil {
					t.Fatalf("request %d had chat %s and is refused now: %v", request, given[request].ChatID, err)
				}
				return
			}
			if was := given[request]; was != nil && *was != *got {
				t.Fatalf("request %d led to %+v and now to %+v", request, *was, *got)
			}
			if slices.Contains(used[request], got.ChatID) {
				t.Fatalf("request %d was answered with chat %s, which had words in it before", request, got.ChatID)
			}
			if given[request] == nil && slices.Contains(written(), got.ChatID) && !slices.Contains(meant[request], string(got.ChatID)) {
				t.Fatalf("request %d was answered with chat %s, which has words in it and is not one of its %v", request, got.ChatID, meant[request])
			}
			given[request] = got
		}
		ask := func(request int) error {
			handed := func() (ids []string) {
				orca.Set(func(o *orcaisotest.Bots) { ids = slices.Clone(o.Handed) })
				return ids
			}
			before := len(handed())
			w.gave = nil
			got, err := w.ask(t.Context(), request)
			meant[request] = append(meant[request], handed()[before:]...)
			check(request, got, err)
			meant[request] = append(meant[request], w.gave...) // it is this request's from now on, though the answer was lost
			return err
		}
		var asked []int
		for range rapid.IntRange(1, 12).Draw(t, "steps") {
			switch rapid.SampledFrom([]string{"ask", "ask", "ask", "ask", "write", "start in Orca", "restart the node", "restart the manager"}).Draw(t, "step") {
			case "ask":
				request := rapid.IntRange(1, 3).Draw(t, "request")
				if !slices.Contains(asked, request) {
					asked, used[request] = append(asked, request), written()
				}
				w.link = rapid.SampledFrom([]string{"", "", "request lost", "answer lost"}).Draw(t, "link")
				fate := rapid.SampledFrom([]string{"", "", orcaisotest.ChatLost, orcaisotest.ChatRefused}).Draw(t, "Orca")
				orca.Set(func(o *orcaisotest.Bots) { o.ChatFates = []string{fate} })
				_ = ask(request)
				orca.Set(func(o *orcaisotest.Bots) { o.ChatFates = nil })
			case "write":
				at := rapid.IntRange(0, 5).Draw(t, "in chat") // drawn before the fake is locked: a draw may end the run
				orca.Set(func(o *orcaisotest.Bots) {
					if n := len(o.Chats); n > 0 {
						o.Chats[at%n].Words = "Hello"
					}
				})
			case "start in Orca":
				before := orca.Started()
				if _, err := client.StartBotChat(t.Context(), orcaisotest.BotID); err != nil {
					t.Fatal(err)
				}
				byOwner += orca.Started() - before
			case "restart the node":
				w.node = new(BotChats)
			case "restart the manager":
				w.startManager(t)
			}
			if made := orca.Started() - byOwner; made > len(asked) {
				t.Fatalf("%d chats made for the %d requests %v", made, len(asked), asked)
			}
		}
		w.link = ""
		for _, request := range asked { // everything works again
			if err := ask(request); err != nil && (agents.ErrorCode(err) != agents.BotChatUnresolved || len(written()) == 0) {
				t.Fatalf("request %d has no chat though everything works: %v", request, err)
			}
		}
		if made := orca.Started() - byOwner; made > len(asked) {
			t.Fatalf("%d chats made for the %d requests %v", made, len(asked), asked)
		}
	})
}
