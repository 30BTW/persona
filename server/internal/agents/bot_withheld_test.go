package agents

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const botFolder = "/bots/helper"

// chattyBot is a bot whose every fact that comes from a chat is told: its Home Chat, a question from a side chat, one from a
// chat no list has, and a side chat that stands on an approval.
func chattyBot() proto.OrcaBot {
	b := helperBot()
	b.BotID, b.Folder, b.HomeSessionID, b.HomeTitle, b.SessionID = "a", botFolder, "orca-home", "SECRET home", "secret-home"
	b.LastSaid, b.Ask, b.NeedsYou, b.Open, b.State = "SECRET words", "SECRET question?", 2, 3, proto.OrcaBotStateBlocked
	b.Waiting = []proto.OrcaBotWaiting{
		{ID: "i1/e1", SessionID: "secret-side", ChatTitle: "SECRET side", Ask: "SECRET question?", RaisedIn: "secret-side", RaisedFolder: botFolder, LastActiveMs: 9},
		{ID: "i2/e1", SessionID: "secret-home", ChatTitle: "SECRET gone", Ask: "SECRET other?", LastActiveMs: 8},
		{ID: "chat/secret-orca", SessionID: "secret-side-2", ChatTitle: "SECRET stuck", RaisedIn: "secret-side-2", RaisedFolder: botFolder, Closed: true, LastActiveMs: 7}}
	return b
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func blockedFolder(folder string) func(wireids.SessionID, string) bool {
	return func(_ wireids.SessionID, at string) bool { return at == folder }
}

// Of a bot in a blocked folder nothing is told that its chats said or that names one of them. What it is, how much waits and
// since when stays, and so does its place in the list. What waits says that only Orca takes the answer.
func TestWithoutBlockedChats(t *testing.T) {
	bot := chattyBot()
	if got := WithoutBlockedChats(bot, botFolder, blockedFolder("/elsewhere")); !reflect.DeepEqual(got, bot) {
		t.Errorf("another folder is blocked:\n%+v\nwant\n%+v", got, bot)
	}
	got := WithoutBlockedChats(bot, botFolder, blockedFolder(botFolder))
	if raw := strings.ToLower(string(mustJSON(t, got))); strings.Contains(raw, "secret") || strings.Contains(raw, "orca-home") {
		t.Errorf("still told: %s", raw)
	}
	if !strings.Contains(string(mustJSON(t, bot)), "SECRET") || bot.Waiting[0].SessionID != "secret-side" {
		t.Error("the bot it was made from changed")
	}
	before, after := RowOfBot("studio", "Studio", bot, true), RowOfBot("studio", "Studio", got, true)
	if after.said != "" || after.bot.Ask != "" || after.bot.SessionID != "" || after.lastActive != before.lastActive || after.canSend != before.canSend ||
		after.bot.Status != before.bot.Status || after.bot.NeedsYou != 2 || after.bot.OpenItems != 3 || after.bot.Purpose != before.bot.Purpose || after.bot.Agent != before.bot.Agent {
		t.Errorf("the row %+v, before %+v", after, before)
	}
	for i, w := range after.bot.Waiting {
		if want := (proto.SessionBotWaiting{ID: w.ID, TerminalOnly: true}); w != want || w.ID == "" || slices.ContainsFunc(after.bot.Waiting[:i], func(o proto.SessionBotWaiting) bool { return o.ID == w.ID }) {
			t.Errorf("an entry says %+v", w)
		}
	}
	if len(after.bot.Waiting) != 3 || after.bot.Waiting[0].ID != "i1/e1" {
		t.Errorf("what waits: %+v", after.bot.Waiting)
	}
	if again := WithoutBlockedChats(got, botFolder, blockedFolder(botFolder)); !reflect.DeepEqual(again, got) {
		t.Errorf("done twice\n%+v\nis not\n%+v", again, got)
	}
	bot.HomeSessionID = ""
	if got := WithoutBlockedChats(bot, botFolder, blockedFolder(botFolder)); got.HomeSessionID != "" {
		t.Errorf("a bot without a Home Chat has %q", got.HomeSessionID)
	}
}

// Each chat goes by itself: one that is never kept out is told as before in a blocked folder, and one from a blocked folder is
// not told, wherever its card is and wherever the bot is at home.
func TestWithoutBlockedChatsGoesByEachChat(t *testing.T) {
	bot := chattyBot()
	got := WithoutBlockedChats(bot, botFolder, func(session wireids.SessionID, folder string) bool {
		return folder == botFolder && session != "secret-side"
	})
	if got.Waiting[0] != bot.Waiting[0] || got.Ask != bot.Ask || got.LastSaid != "" || got.Waiting[1].Ask != "" || got.Waiting[2].SessionID != "" {
		t.Errorf("one chat is never kept out: %+v", got)
	}
	bot.Waiting[0].RaisedIn, bot.Waiting[0].RaisedFolder, bot.Waiting[0].SessionID = "", "/work/secret", "secret-home"
	got = WithoutBlockedChats(bot, botFolder, blockedFolder("/work/secret"))
	if w := got.Waiting[0]; w.Ask != "" || w.ChatTitle != "" || w.SessionID != "" || got.Ask != "" || got.LastSaid == "" || got.SessionID == "" || got.Waiting[1] != bot.Waiting[1] {
		t.Errorf("a question from a blocked folder, its card in the Home Chat: %+v", got)
	}
}

// What the manager keeps goes by the rules of now: at once when one is set, also of a computer that is away; an answer that was
// on its way and one of an older computer, which leaves nothing out, are kept without it. Lifting the rule brings nothing
// back but what is read again. Another computer with the same ids has rules of its own.
func TestHeldBotsKeepOutABlockedFolder(t *testing.T) {
	var held HeldBots
	blocked := map[string]string{}
	registry := NewBotRegistry(nil, nil)
	registry.UseHeld(&held, func(string, string, string) bool { return false }, func(machine, session, folder string) bool {
		return blocked[machine] != "" && (folder == "" || strings.HasPrefix(folder, blocked[machine]))
	}, func(machine, folder string) bool {
		return blocked[machine] != "" && strings.HasPrefix(folder, blocked[machine])
	})
	sources := map[string]map[proto.OrcaRef][]string{"studio": {"a": {"bot_a"}}, "laptop": {"a": {"bot_a_laptop"}}}
	hold := func(machine string, bots ...proto.OrcaBot) []string {
		return held.Hold(machine, "", proto.OrcaBotRoster{Bots: bots, Chats: true}, true, sources[machine])
	}
	want := func(what, machine string, told bool) {
		t.Helper()
		row, ok := held.Row(machine, "a")
		if !ok || row.bot.NeedsYou != 2 || len(row.bot.Waiting) != 3 || row.lastActive != chattyBot().LastActiveMs {
			t.Fatalf("%s: the bot itself is not told as before: %+v", what, row)
		}
		if got := row.said != "" && row.bot.Ask != "" && row.bot.SessionID != "" && row.bot.Waiting[0].Ask != "" && !row.bot.Waiting[0].TerminalOnly; got != told {
			t.Errorf("%s: told of its chats %t, want %t: %+v", what, got, told, row)
		}
		if !told && strings.Contains(strings.ToLower(string(mustJSON(t, held.bots[heldBotRef{machine, "a"}].bot))), "secret") {
			t.Errorf("%s: still kept: %+v", what, held.bots[heldBotRef{machine, "a"}].bot)
		}
	}
	hold("studio", chattyBot())
	hold("laptop", chattyBot())
	want("no rule", "studio", true)
	blocked["studio"] = "/work"
	if got := held.Retitle("studio"); got != nil {
		t.Errorf("a rule on another folder: %v told", got)
	}
	want("a rule on another folder", "studio", true)
	closed := chattyBot()
	closed.Folder = "" // its Home Chat is not listed, so nothing says where it is now
	hold("studio", closed)
	want("that, and the folder known from before", "studio", true)
	hold("studio", chattyBot())
	blocked["studio"] = "/bots"
	if got := held.Retitle("studio"); !slices.Equal(got, []string{"bot_a"}) {
		t.Errorf("the rule is set: %v told", got)
	}
	want("the rule is set", "studio", false)
	want("the same ids on another computer", "laptop", true)
	if got := append(held.Retitle("studio"), hold("studio", chattyBot())...); got != nil {
		t.Errorf("an answer from before, or of an older computer: %v told", got)
	}
	want("an answer from before, or of an older computer", "studio", false)
	hold("studio", closed)
	want("the folder known from before", "studio", false)
	delete(blocked, "studio")
	if got := held.Retitle("studio"); !slices.Equal(got, []string{"bot_a"}) {
		t.Errorf("the rule is lifted: %v told that it is no longer blocked", got)
	}
	want("lifted, and not read again", "studio", false)
	hold("studio", chattyBot())
	want("lifted and read again", "studio", true)
	held.Hold("studio", "", proto.OrcaBotRoster{}, true, sources["studio"]) // the computer went away
	blocked["studio"] = "/bots"
	if got := held.Retitle("studio"); !slices.Equal(got, []string{"bot_a"}) {
		t.Errorf("set while the computer is away: %v told", got)
	}
	want("set while the computer is away", "studio", false)
	delete(blocked, "studio")
	held.Retitle("studio")
	want("lifted while it is away", "studio", false)

	roster := proto.OrcaBotRoster{Bots: []proto.OrcaBot{chattyBot()}}
	blocked["studio"] = "/bots"
	if held.Withhold("studio", &roster); roster.Bots[0].HomeTitle != "" || roster.Bots[0].LastSaid != "" || roster.Bots[0].HomeSessionID != "orca-home" {
		t.Errorf("a roster for the manager's tools: %+v", roster.Bots[0])
	}
}

// The list of a bot's chats has none that is kept out, and a new one can be started as before. What is read for a start says
// so, and names every chat there is: the one it makes is told from them.
func TestBotChatsLeaveOutBlockedOnes(t *testing.T) {
	computer := &chatComputer{start: newChat, chats: proto.OrcaBotChats{BotID: "bot-1", CanCreate: true, Chats: []proto.OrcaBotChat{
		{ChatID: "c1", SessionID: "home1", Title: "SECRET home", Home: true}, {ChatID: "c2", Title: "SECRET closed", Closed: true}, {ChatID: "c3", SessionID: "kept", Title: "Never kept out"}}}}
	svc, helper, _ := chatService(t, nil, computer)
	src, _, err := svc.source(helper)
	if err != nil {
		t.Fatal(err)
	}
	blocked := true
	src.(*BotSource).blocks = func(machine, session, _ string) bool { return blocked && machine == "studio" && session != "kept" }
	got, err := svc.BotChats(t.Context(), helper, true)
	if err != nil || !got.CanCreate || len(got.Chats) != 1 || got.Chats[0].ChatID != "c3" {
		t.Errorf("listed %+v %v", got, err)
	}
	if _, err := svc.StartBotChat(t.Context(), helper, helperChat(proto.SessionBotChatRequest{ClientID: chatRequest})); err != nil {
		t.Fatal(err)
	}
	if known := computer.starts[0].Known; !slices.Equal(known, []proto.OrcaRef{"c1", "c2", "c3"}) {
		t.Errorf("a start knows of %v", known)
	}
	if want := []proto.ClientOpID{"", chatRequest}; !slices.Equal(computer.listedFor, want) {
		t.Errorf("the chats were read for %q, want %q", computer.listedFor, want)
	}
	blocked = false
	if got, err := svc.BotChats(t.Context(), helper, true); err != nil || len(got.Chats) != 3 {
		t.Errorf("lifted: %+v %v", got, err)
	}
}

// A row that asks its computer says that it is for a list, and a send does not: it goes to the session that is answered.
func TestBotSaysWhatAPageIsFor(t *testing.T) {
	caller := &fakeBotCaller{pages: map[string]BotPage{testBotRegistration.SessionID: testBotPage()}}
	src := newTestBot(t, nil, caller)
	if _, err := src.Sessions(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Messages(t.Context(), BotSessionKey, "", 5); err != nil {
		t.Fatal(err)
	}
	var row []bool
	for _, call := range caller.calls {
		row = append(row, call.params["row"] == true)
	}
	if !slices.Equal(row, []bool{true, false}) {
		t.Errorf("read for a row: %v", row)
	}
}

// An endpoint binds the bot on its own computer whose Home Chat it names, or which it names itself, and no other, while what is
// withheld is told apart. A node is told of its own computer's chats alone.
func TestBoundByHand(t *testing.T) {
	endpoints := []BotRegistration{{ID: "chat", MachineID: "studio", SessionID: "orca-home"}, {ID: "mine", MachineID: "studio", BotID: "b"}, {ID: "away", MachineID: "laptop", SessionID: "orca-away"}}
	for _, tc := range []struct {
		what, machine string
		bot, home     proto.OrcaRef
		want          string
	}{
		{"by its session", "studio", "a", "orca-home", "chat"},
		{"another Home Chat", "studio", "a", "orca-new", ""},
		{"one that is withheld", "studio", "a", proto.OrcaHomeWithheld, ""},
		{"no Home Chat", "studio", "a", "", ""},
		{"by its bot", "studio", "b", proto.OrcaHomeWithheld, "mine"},
		{"the same ids on another computer", "laptop", "a", "orca-home", ""},
		{"the same bot on another computer", "laptop", "b", "", ""},
	} {
		if got := BoundByHand(endpoints, tc.machine, proto.OrcaBot{BotID: tc.bot, HomeSessionID: tc.home}); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.what, got, tc.want)
		}
	}
	for machine, want := range map[string]string{"studio": `{"bound":["orca-home"]}`, "laptop": `{"bound":["orca-away"]}`, "new": `{"bound":[]}`} {
		if got := string(mustJSON(t, proto.OrcaBotRosterRequest{Bound: BoundChats(endpoints, machine)})); got != want {
			t.Errorf("%s is told %s, want %s", machine, got, want)
		}
	}
}

// A bot whose Home Chat is withheld is left out only while it may be the one an endpoint binds: not when its node went by what is
// bound, when nothing is bound there by a session, or when an endpoint binds it as a bot.
func TestLeaveOutUnsure(t *testing.T) {
	bots := []proto.OrcaBot{{BotID: "a", HomeSessionID: proto.OrcaHomeWithheld}, {BotID: "b", HomeSessionID: proto.OrcaHomeWithheld}, {BotID: "c", HomeSessionID: "orca-c"}, {BotID: "d"}}
	chat, bot := BotRegistration{ID: "chat", MachineID: "studio", SessionID: "orca-home"}, BotRegistration{ID: "mine", MachineID: "studio", BotID: "b"}
	for _, tc := range []struct {
		what      string
		endpoints []BotRegistration
		machine   string
		bound     bool
		want      string
	}{
		{"nobody can tell", []BotRegistration{chat, bot}, "studio", false, "bcd"},
		{"the node went by it", []BotRegistration{chat, bot}, "studio", true, "abcd"},
		{"no session is bound", []BotRegistration{bot}, "studio", false, "abcd"},
		{"none is on that computer", []BotRegistration{chat, bot}, "laptop", false, "abcd"},
	} {
		roster := proto.OrcaBotRoster{Bots: slices.Clone(bots), Bound: tc.bound}
		LeaveOutUnsure(tc.endpoints, tc.machine, &roster)
		got := ""
		for _, b := range roster.Bots {
			got += string(b.BotID)
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.what, got, tc.want)
		}
	}
}
