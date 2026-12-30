package agents

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A bot's chats are read by any of the user's devices, and opened and started only by their own apps with full access. An
// extension gets nothing, and what is refused never reaches the computer. Refusals carry their code.
func TestServeBotChats(t *testing.T) {
	computer := &chatComputer{chats: proto.OrcaBotChats{CanCreate: true, Chats: []proto.OrcaBotChat{{ChatID: "c1", SessionID: "home1", Home: true}}}, start: newChat}
	svc, helper, _ := chatService(t, nil, computer)
	ask := func(call BotChatCall, extension, owner bool, body string) (int, map[string]any) {
		mux, rec := http.NewServeMux(), httptest.NewRecorder()
		mux.HandleFunc("/{id}", func(w http.ResponseWriter, r *http.Request) { svc.ServeBotChats(w, r, call, extension, owner) })
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/"+strings.ReplaceAll(helper, ":", "%3A"), strings.NewReader(body)))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	body := `{"machineId":"studio","botId":"bot-1","clientId":"` + chatRequest + `","chatId":"chat-old"}`
	for name, tc := range map[string]struct {
		extension, owner bool
		read, write      int
	}{
		"one of the user's own apps":                   {false, true, 200, 200},
		"a device that only reads, or a pairing token": {false, false, 200, 403},
		"an extension": {true, false, 403, 403},
	} {
		computer.calls = nil
		if code, out := ask(ReadBotChats, tc.extension, tc.owner, ""); code != tc.read || code == 200 && (out["canCreate"] != tc.owner || out["botId"] != "bot-1") {
			t.Errorf("%s reads: %d %v", name, code, out)
		}
		if code, out := ask(StartBotChat, tc.extension, tc.owner, body); code != tc.write || code == 200 && out["sessionId"] != "session-new" {
			t.Errorf("%s starts one: %d %v", name, code, out)
		}
		if code, out := ask(OpenBotChat, tc.extension, tc.owner, body); code != tc.write || code == 200 && out["sessionId"] != "session-old" {
			t.Errorf("%s opens one: %d %v", name, code, out)
		}
		if wrote := slices.ContainsFunc(computer.calls, func(call string) bool { return strings.Contains(call, "agentbot.chat.") }); wrote != tc.owner {
			t.Errorf("%s: the computer was asked %v", name, computer.calls)
		}
	}
	if code, out := ask(StartBotChat, false, true, strings.Replace(body, "bot-1", "bot-2", 1)); code != 409 || out["code"] != BotChatConflict || out["error"] == nil {
		t.Errorf("another bot's chat: %d %v", code, out)
	}
	if code, _ := ask(StartBotChat, false, true, "{"); code != 400 {
		t.Errorf("no JSON: %d", code)
	}
}

// What is kept of a computer's bots follows its rosters: a whole one says it for every bot of the computer, a partial one
// for its bots alone and nothing of the chats, and none at all, or a computer that is away, leaves what was said last.
func TestHeldBots(t *testing.T) {
	var held HeldBots
	bot := func(id string, change ...func(*proto.OrcaBot)) proto.OrcaBot {
		b := helperBot()
		b.BotID, b.Waiting = proto.OrcaRef(id), []proto.OrcaBotWaiting{{ID: "i1/e1", SessionID: "side", Ask: "Merge *it*?"}}
		for _, fn := range change {
			fn(&b)
		}
		return b
	}
	sources := map[proto.OrcaRef][]string{"a": {"bot_a", "bot_by_hand"}, "b": {"bot_b"}, "never": {"bot_never"}}
	hold := func(complete, chats bool, bots ...proto.OrcaBot) []string {
		return held.Hold("studio", "Studio", proto.OrcaBotRoster{Bots: bots, Chats: chats}, complete, sources)
	}
	says := func(id string) proto.SessionBot {
		row, ok := held.Row("studio", id)
		if !ok {
			t.Fatalf("nothing kept of %s", id)
		}
		return row.bot
	}
	if got := hold(true, true, bot("a"), bot("b"), bot("no source")); !slices.Equal(got, []string{"bot_a", "bot_b", "bot_by_hand"}) || held.Len() != 2 {
		t.Fatalf("changed %v, %d kept", got, held.Len())
	}
	if b := says("a"); !b.ChatsAvailable || len(b.Waiting) != 1 || b.Waiting[0].Ask != "Merge it?" {
		t.Errorf("the row %+v", b)
	}
	if got := hold(true, true, bot("b"), bot("a")); got != nil {
		t.Errorf("read again as it was: %v changed", got)
	}
	if got := hold(false, false, bot("a")); got != nil || !says("a").ChatsAvailable {
		t.Errorf("a partial read: %v changed, chats %v", got, says("a").ChatsAvailable)
	}
	if got := hold(true, true, bot("a", func(b *proto.OrcaBot) { b.Waiting[0].SessionID = "elsewhere" }), bot("b")); !slices.Equal(got, []string{"bot_a", "bot_by_hand"}) {
		t.Errorf("a question that moved: %v changed", got)
	}
	if got := hold(true, false, bot("b")); !slices.Equal(got, []string{"bot_a", "bot_b", "bot_by_hand"}) {
		t.Errorf("a bot gone, and chats no more: %v changed", got)
	}
	if a, b := says("a"), says("b"); a.Status != proto.BotUnavailable || a.ChatsAvailable || len(a.Waiting) != 1 || b.Status != proto.BotNeedsYou || b.ChatsAvailable {
		t.Errorf("the one gone %+v, the other %+v", a, b)
	}
	held.Hold("laptop", "", proto.OrcaBotRoster{Bots: []proto.OrcaBot{bot("a")}}, true, sources)
	held.Keep(func(machine string) bool { return machine == "laptop" })
	if _, ok := held.Row("studio", "a"); ok || held.Len() != 1 {
		t.Errorf("a computer out of the fleet is kept: %d", held.Len())
	}
	if held.Hold("laptop", "", proto.OrcaBotRoster{}, true, nil); held.Len() != 0 {
		t.Errorf("a bot without a source is kept")
	}
}
