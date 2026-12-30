package agents

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// helperBot is a bot as a current node's roster has it.
func helperBot() proto.OrcaBot {
	return proto.OrcaBot{BotID: "bot-1", Name: "Helper", Agent: "antigravity", AgentLabel: "Antigravity", Specialty: "Reviews **pull requests**",
		HomeSessionID: "chat-home", SessionID: "6f1e2d3c-4b5a-4c69-8d7e-0a1b2c3d4e5f", LastActiveMs: 1795756238978, Folder: "/home/example/.orca/bots/helper",
		NeedsYou: 1, Open: 3, State: proto.OrcaBotStateIdle, LastSaid: "## Done\n\n- the **fix** is [ready](https://example.com/1)",
		Ask: "Merge the *fix* today?"}
}

// lastRead is a source of the bot whose row comes from bot as read last, on a computer that answers none of its calls.
func lastRead(t *testing.T, bot proto.OrcaBot, machineName string, reachable bool) (*BotSource, *fakeBotCaller) {
	t.Helper()
	caller := &fakeBotCaller{}
	registry := NewBotRegistry(nil, caller)
	registry.UseLookup(func(machineID, botID string) (BotRow, bool) {
		if machineID != "studio" || botID != string(bot.BotID) {
			return BotRow{}, false
		}
		return RowOfBot("studio", machineName, bot, reachable), true
	})
	src, err := registry.Source(DiscoveredBot("studio", string(bot.BotID), bot.Name))
	if err != nil {
		t.Fatal(err)
	}
	return src, caller
}

// The row the apps build against: `bot` in camelCase beside the fields every personal row has, the bot's name as the
// title, its words as one plain line and its last activity as the rank. It is made without asking the bot's computer.
func TestBotRowShape(t *testing.T) {
	src, caller := lastRead(t, helperBot(), "Studio", true)
	list, err := src.Sessions(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("rows %+v %v", list, err)
	}
	raw, _ := json.Marshal(list[0])
	want := `{"id":"` + src.Name() + `:endpoint","source":"` + src.Name() + `","sessionKey":"endpoint","accountId":"` + strings.TrimPrefix(src.Name(), "bot_") +
		`","provider":"bot","title":"Helper","kind":"bot","canSend":true,"unreadCount":0,"rankTimeMs":1795756238978,"previewText":"Done the fix is ready",` +
		`"bot":{"botId":"bot-1","machineId":"studio","machineName":"Studio","sessionId":"6f1e2d3c-4b5a-4c69-8d7e-0a1b2c3d4e5f","agent":"antigravity",` +
		`"agentLabel":"Antigravity","purpose":"Reviews pull requests","status":"needs_you","needsYou":1,"openItems":3,"ask":"Merge the fix today?"}}`
	if string(raw) != want {
		t.Errorf("row\n%s\nwant\n%s", raw, want)
	}
	if st, err := src.Status(t.Context()); err != nil || st.Error != "" || !st.Providers[0].Available || st.Accounts[0].Status != "active" {
		t.Errorf("status %+v %v", st, err)
	}
	if len(caller.calls) != 0 {
		t.Errorf("the row asked the computer: %+v", caller.calls)
	}
}

// An older node's roster has none of the newer facts: its bots' rows say what it knows, and no more.
func TestBotRowWithAnOlderNode(t *testing.T) {
	bot := proto.OrcaBot{BotID: "bot-1", Name: "Helper", Agent: "claude", Specialty: "Tidies the workspace.", HomeSessionID: "chat-home", HomeTitle: "Home",
		LastActiveMs: 1795756238978, Folder: "/home/example/.orca/bots/helper", NeedsYou: 1, Open: 1}
	src, _ := lastRead(t, bot, "Machine B", true)
	list, err := src.Sessions(t.Context())
	if err != nil || len(list) != 1 || list[0].Bot == nil {
		t.Fatalf("rows %+v %v", list, err)
	}
	raw, _ := json.Marshal(list[0].Bot)
	if want := `{"botId":"bot-1","machineId":"studio","machineName":"Machine B","agent":"claude","purpose":"Tidies the workspace.",` +
		`"status":"needs_you","needsYou":1,"openItems":1}`; string(raw) != want {
		t.Errorf("bot %s, want %s", raw, want)
	}
}

// The cases every client decodes (spec/fixtures/agent-bots): a bot as its computer's roster has it, and what its row
// says. What is not known is left out, not sent empty; the counts and the status always go. Every status has a case.
func TestBotRowFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "agent-bots", "rows.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string `json:"name"`
		Computer struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Reachable bool   `json:"reachable"`
			Chats     bool   `json:"chats"`
		} `json:"computer"`
		Roster proto.OrcaBot  `json:"roster"`
		Row    map[string]any `json:"row"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	statuses := map[proto.BotStatus]bool{}
	for _, c := range cases {
		src, _ := lastRead(t, c.Roster, c.Computer.Name, c.Computer.Reachable)
		src.last = func(string, string) (BotRow, bool) {
			return RowOfBot("studio", c.Computer.Name, c.Roster, c.Computer.Reachable).WithChats(c.Computer.Chats), true
		}
		list, err := src.Sessions(t.Context())
		if err != nil || len(list) != 1 || c.Computer.ID != "studio" {
			t.Fatalf("%s: %+v %v", c.Name, list, err)
		}
		statuses[list[0].Bot.Status] = true
		var row map[string]any
		raw, _ := json.Marshal(list[0])
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		maps.DeleteFunc(row, func(k string, _ any) bool {
			return !slices.Contains([]string{"title", "previewText", "canSend", "rankTimeMs", "bot"}, k)
		})
		if !reflect.DeepEqual(row, c.Row) {
			got, _ := json.Marshal(row)
			want, _ := json.Marshal(c.Row)
			t.Errorf("%s:\n%s\nwant\n%s", c.Name, got, want)
		}
	}
	if len(statuses) != 5 {
		t.Errorf("cases for %v, want every status", statuses)
	}
}

// The status is the first that holds, in this order.
func TestBotStatus(t *testing.T) {
	const blocked, working, idle = proto.OrcaBotStateBlocked, proto.OrcaBotStateWorking, proto.OrcaBotStateIdle
	for _, c := range []struct {
		name          string
		away, noChat  bool
		waiting       int
		state         proto.OrcaBotState
		paused        bool
		want          proto.BotStatus
		sends, asking bool
	}{
		{name: "nothing going on", state: idle, want: proto.BotIdle, sends: true},
		{name: "an older node, which does not say what it does", want: proto.BotIdle, sends: true},
		{name: "a newer node, with a state this build does not know", state: proto.OrcaBotState("future"), want: proto.BotIdle, sends: true},
		{name: "a newer node's unknown state while paused", state: proto.OrcaBotState("future"), paused: true, want: proto.BotPaused, sends: true},
		{name: "paused", state: idle, paused: true, want: proto.BotPaused, sends: true},
		{name: "at work", state: working, want: proto.BotWorking, sends: true},
		{name: "paused, finishing what it does", state: working, paused: true, want: proto.BotWorking, sends: true},
		{name: "an item waits", waiting: 2, state: idle, want: proto.BotNeedsYou, sends: true, asking: true},
		{name: "an item waits while it works", waiting: 1, state: working, want: proto.BotNeedsYou, sends: true, asking: true},
		{name: "an item waits while it is paused", waiting: 1, state: idle, paused: true, want: proto.BotNeedsYou, sends: true, asking: true},
		{name: "its chat waits on a prompt", state: blocked, want: proto.BotNeedsYou, sends: true},
		{name: "its computer or its Orca is away", away: true, waiting: 1, state: working, paused: true, want: proto.BotUnavailable, asking: true},
		{name: "it has no chat open", noChat: true, state: idle, want: proto.BotUnavailable},
	} {
		bot := helperBot()
		bot.NeedsYou, bot.State, bot.Paused = c.waiting, c.state, c.paused
		if c.noChat {
			bot.HomeSessionID, bot.Folder = "", ""
		}
		src, _ := lastRead(t, bot, "Studio", !c.away)
		list, err := src.Sessions(t.Context())
		if err != nil || len(list) != 1 {
			t.Fatalf("%s: %+v %v", c.name, list, err)
		}
		if row := list[0]; row.Bot.Status != c.want || row.CanSend != c.sends || (row.Bot.Ask != "") != c.asking {
			t.Errorf("%s: %s, can send %v, asks %q; want %s, %v", c.name, row.Bot.Status, row.CanSend, row.Bot.Ask, c.want, c.sends)
		}
		// Its source says whether it can be reached, and never an error: the apps take that for a source that lists nothing.
		if st, err := src.Status(t.Context()); err != nil || st.Error != "" || st.Providers[0].Available == (c.want == proto.BotUnavailable) {
			t.Errorf("%s: its source's status %+v %v", c.name, st, err)
		}
	}

	// A newer node's unknown state on the wire decodes as nothing known and never becomes working or needs_you.
	for _, tc := range []struct {
		paused bool
		want   proto.BotStatus
	}{
		{false, proto.BotIdle},
		{true, proto.BotPaused},
	} {
		raw := `{"bot_id":"bot-1","name":"Helper","agent":"claude","home_session_id":"chat-home","folder":"/home/example/.orca/bots/helper","state":"future-state"}`
		var bot proto.OrcaBot
		if err := json.Unmarshal([]byte(raw), &bot); err != nil {
			t.Fatalf("unmarshal future state: %v", err)
		}
		if bot.State != proto.OrcaBotStateUnknown {
			t.Fatalf("decoded future state = %q, want %q", bot.State, proto.OrcaBotStateUnknown)
		}
		bot.Paused = tc.paused
		src, _ := lastRead(t, bot, "Studio", true)
		list, err := src.Sessions(t.Context())
		if err != nil || len(list) != 1 || list[0].Bot.Status != tc.want {
			t.Errorf("paused=%v: got %+v %v, want status %s", tc.paused, list, err, tc.want)
		}
	}
}

// A bot's words in its row are one plain line, and a reply that only says there is nothing to say is none.
func TestBotRowWords(t *testing.T) {
	long := strings.Repeat("word ", 100)
	for said, want := range map[string]string{
		"Merged **#12** and `main` is\ngreen.": "Merged #12 and main is green.",
		"NO_REPLY":                             "",
		"  NO_REPLY\n":                         "",
		"I said NO_REPLY once.":                "I said NO_REPLY once.",
		"**Done: the first half of a cut":      "Done: the first half of a cut",
	} {
		bot := helperBot()
		bot.LastSaid = said
		src, _ := lastRead(t, bot, "", true)
		if list, _ := src.Sessions(t.Context()); list[0].PreviewText != want {
			t.Errorf("%q reads %q, want %q", said, list[0].PreviewText, want)
		}
	}
	bot := helperBot()
	bot.LastSaid, bot.Specialty, bot.Ask = long, long, long
	src, _ := lastRead(t, bot, "", true)
	list, _ := src.Sessions(t.Context())
	for _, line := range []string{list[0].PreviewText, list[0].Bot.Purpose, list[0].Bot.Ask} {
		if n := len([]rune(line)); n > botLineMax+1 || strings.ContainsAny(line, "\n") {
			t.Errorf("a line of %d characters", n)
		}
	}
}

// The session of a messages page is the same row, which says whether the computer takes a message right now.
func TestBotMessagesPageCarriesTheRow(t *testing.T) {
	caller := &homeBotCaller{home: "chat-home"}
	registry := NewBotRegistry(nil, caller)
	registry.UseLookup(func(string, string) (BotRow, bool) { return RowOfBot("machine-b", "Studio", helperBot(), true), true })
	src, err := registry.Source(DiscoveredBot("machine-b", "bot-1", "Helper"))
	if err != nil {
		t.Fatal(err)
	}
	page, err := src.Messages(t.Context(), BotSessionKey, "", 5)
	if err != nil || page.Session == nil || page.Session.Bot == nil {
		t.Fatalf("page %+v %v", page, err)
	}
	list, _ := src.Sessions(t.Context())
	if got, _ := json.Marshal(page.Session); !slices.Equal(got, func() []byte { b, _ := json.Marshal(list[0]); return b }()) {
		t.Errorf("the page's session %s is not the list's", got)
	}
}

// An endpoint bound to a session keeps asking its computer and has no `bot`; so does one bound to a bot nobody has read
// yet. An extension's source cannot say it has one: the field is not among those a source fills in.
func TestBotFieldIsOnlyForBotsThatWereRead(t *testing.T) {
	caller := &fakeBotCaller{pages: map[string]BotPage{testBotRegistration.SessionID: testBotPage(), "": testBotPage()}}
	registry := NewBotRegistry(nil, caller)
	registry.UseLookup(func(string, string) (BotRow, bool) { return BotRow{}, false })
	for _, reg := range []BotRegistration{testBotRegistration, {ID: "unread", Provider: "orca", Title: "Unread bot", MachineID: "machine-b", BotID: "bot-9"}} {
		src, err := registry.Source(reg)
		if err != nil {
			t.Fatal(err)
		}
		before := caller.count("agentbot.describe")
		list, err := src.Sessions(t.Context())
		if err != nil || len(list) != 1 || list[0].Bot != nil || list[0].RankTimeMs != 100 || caller.count("agentbot.describe") != before+1 {
			t.Errorf("%s: %+v %v", reg.ID, list, err)
		}
	}
	var claimed AgentSession
	if err := json.Unmarshal([]byte(`{"sessionKey":"main","provider":"example","bot":{"machineId":"studio","status":"idle"}}`), &claimed); err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(Wrap("example", claimed, "")); strings.Contains(string(raw), `"bot"`) {
		t.Errorf("a source claimed to be a bot: %s", raw)
	}
}

// The manager reports a bot's change as it reads it (Updated), so the poll, which lists the bot again and finds it
// changed, does not tell the apps a second time.
func TestBotChangeIsToldOnce(t *testing.T) {
	bot := helperBot()
	registry := NewBotRegistry(nil, BotCallFunc(func(context.Context, string, string, any, any) error {
		return &rpc.Error{Code: "unavailable", Message: "asked"}
	}))
	registry.UseLookup(func(string, string) (BotRow, bool) { return RowOfBot("studio", "Studio", bot, true), true })
	src, err := registry.Source(DiscoveredBot("studio", "bot-1", "Helper"))
	if err != nil {
		t.Fatal(err)
	}
	var told [][]string
	svc := NewService(nil, func(ids []string) { told = append(told, ids) }, nil, src)
	svc.PollOnce(t.Context())
	bot.LastActiveMs, bot.LastSaid = bot.LastActiveMs+1000, "Another answer."
	svc.Updated(src.Name(), []string{BotSessionKey})
	svc.PollOnce(t.Context())
	svc.PollOnce(t.Context())
	if len(told) != 1 || !slices.Equal(told[0], []string{src.Name() + ":" + BotSessionKey}) {
		t.Fatalf("told %v", told)
	}
	list, err := svc.Sessions(t.Context(), "", "")
	if err != nil || len(list) != 1 || list[0].PreviewText != "Another answer." {
		t.Fatalf("after the change %+v %v", list, err)
	}
	if _, err := svc.Session(t.Context(), src.Name()+":nobody"); HTTPStatus(err) != http.StatusNotFound {
		t.Fatalf("an unknown key: %v", err)
	}
}
