package fleetinventory_test

import (
	"cmp"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// computers is each computer's sessions, by its id.
type computers map[string][]proto.Session

func (c computers) List() []devices.Summary {
	out := make([]devices.Summary, 0, len(c)+1)
	for id := range c {
		out = append(out, devices.Summary{ID: id})
	}
	return append(out, devices.Summary{ID: "gone"}) // listed, but its sessions are no longer there
}

func (c computers) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := c[id]
	var kept []proto.Session
	for i := range list {
		if keep(&list[i]) {
			kept = append(kept, list[i])
		}
	}
	if len(kept) > 0 {
		panic("ListsBot copied a row out")
	}
	return kept, ok
}

func TestListsBot(t *testing.T) {
	plain := proto.Session{SessionID: "fix-login", Status: proto.StatusWorking}
	home, run, away := proto.Session{SessionID: "home"}, proto.Session{SessionID: "look-around"}, proto.Session{SessionID: "earlier", Status: proto.StatusUnknown}
	home.SetBot(&proto.BotRef{ID: "bot-1", Name: "Garden", Home: true})
	run.SetBot(&proto.BotRef{ID: "bot-1", Name: "Garden"})
	away.SetBot(&proto.BotRef{ID: "bot-1", Name: "Garden", Home: true})
	for name, tc := range map[string]struct {
		computers fleetinventory.Computers
		want      bool
	}{
		"no computers connected yet": {nil, false},
		"no computers":               {computers{}, false},
		"only agents":                {computers{"laptop": {plain}, "studio": {plain}}, false},
		"a bot's own chat":           {computers{"laptop": {plain}, "studio": {plain, home}}, true},
		"another chat of a bot":      {computers{"studio": {run}}, true},
		"its computer is away":       {computers{"studio": {away}}, true},
	} {
		if got := fleetinventory.ListsBot(tc.computers); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

// A card sent to the apps says whose chat asks, as the session's row does now: a card of an older Persona Link, which
// names no bot, and one from before the bot was renamed. A row that does not know the bot's id yet takes nothing from a
// card that does, and the card of any other session names no bot.
func TestNameCardBot(t *testing.T) {
	rows := map[string]proto.Session{"side": {SessionID: "side"}, "early": {SessionID: "early"}, "plain": {SessionID: "plain"}}
	for id, bot := range map[string]proto.BotRef{"side": {ID: "bot-1", Name: "Helper"}, "early": {Name: "Helper"}} {
		row := rows[id]
		row.SetBot(&bot)
		rows[id] = row
	}
	for name, tc := range map[string]struct {
		session   string
		said, get *proto.BotRef
	}{
		"an older Link's card":     {"side", nil, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"renamed since":            {"side", &proto.BotRef{ID: "bot-1", Name: "Old"}, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"the row has no id yet":    {"early", &proto.BotRef{ID: "bot-1", Name: "Helper"}, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"nor has the card":         {"early", nil, &proto.BotRef{Name: "Helper"}},
		"a session that is no bot": {"plain", nil, nil},
		"one that is not listed":   {"gone", &proto.BotRef{ID: "bot-1", Name: "Helper"}, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
	} {
		if got, _ := fleetinventory.NameCardBot(proto.Interaction{MachineID: "mac", SessionID: tc.session, Bot: tc.said}, rows[tc.session], allow("")); !got.Bot.Equal(tc.get) {
			t.Errorf("%s: %+v, want %+v", name, got.Bot, tc.get)
		}
	}
}

// allow is a title policy that gives a card without a title this one, "" none, and leaves any other as it is.
func allow(title string) func(proto.Interaction) proto.Interaction {
	return func(ix proto.Interaction) proto.Interaction {
		if ix.SessionTitle != "" {
			return ix
		}
		return ix.WithOwnTitle(title)
	}
}

// A card of a bot's chat is called what the title policy gives for the chat now (#50569), never what the row says by itself,
// nor what the card was raised with: that may be the chat's title too. Where the policy gives none a generic title stays.
func TestNameCardBotTakesTheTitleFromThePolicy(t *testing.T) {
	row := proto.Session{Title: "The row's own"}
	row.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper"})
	raised := proto.Interaction{SessionID: "chat", Bot: &proto.BotRef{ID: "bot-1", Name: "Helper", Home: true}}
	lends := func(ix proto.Interaction) proto.Interaction {
		if ix.SessionTitle != "" {
			return ix
		}
		return ix.WithTodoTitle("Ship 2.5", "todo_2")
	}
	for name, tc := range map[string]struct {
		card   proto.Interaction
		policy func(proto.Interaction) proto.Interaction
		want   string
	}{
		"given":                     {raised.WithOwnTitle("Helper"), allow("Release notes"), "Release notes"},
		"given, a to-do's before":   {raised.WithTodoTitle("Ship 2.4", "todo_1"), allow("Release notes"), "Release notes"},
		"none given, a title":       {raised.WithOwnTitle("Release notes"), allow(""), ""},
		"none given, a to-do's":     {raised.WithTodoTitle("Ship 2.4", "todo_1"), allow(""), ""},
		"none given, a generic one": {raised.WithOwnTitle("Persona"), allow(""), "Persona"},
		"none given, no title":      {raised, allow(""), ""},
		"a to-do's lent":            {raised.WithOwnTitle("Helper"), lends, "Ship 2.5"},
	} {
		for listed, row := range map[string]proto.Session{"listed": row, "not listed": {}} {
			got, called := fleetinventory.NameCardBot(tc.card, row, tc.policy)
			if got.SessionTitle != tc.want || (got.Titles.SessionTodo == "todo_2") != (tc.want == "Ship 2.5") || got.Titles.SessionTodo == "todo_1" {
				t.Errorf("%s, %s: %q (%+v), want %q", name, listed, got.SessionTitle, got.Titles, tc.want)
			}
			if known := listed == "listed"; got.Bot.Home == known || (called != (fleetinventory.ChatName{})) != known {
				t.Errorf("%s, %s: %+v, called %+v", name, listed, got.Bot, called)
			}
			if _, again := fleetinventory.NameCardBot(tc.card, row, tc.policy); again != called {
				t.Errorf("%s, %s: called %+v, then %+v", name, listed, called, again)
			}
		}
	}
	plain := proto.Interaction{SessionID: "chat", SessionTitle: "Fix login"}
	if got, called := fleetinventory.NameCardBot(plain, proto.Session{Title: "The row's own"}, allow("Release notes")); called != (fleetinventory.ChatName{}) || got.SessionTitle != "Fix login" {
		t.Errorf("no bot's chat: %q, called %+v", got.SessionTitle, called)
	}
}

// Of the card of a bot in a blocked folder only that it waits is told, and that Orca alone takes the answer; cardbook hears so too. The
// cards of another bot and of the same chat on another computer are whole, and so is this one once the rule is lifted.
func TestPlaceCardOfABlockedBot(t *testing.T) {
	row := proto.Session{SessionID: "home", Cwd: "/bots/helper"}
	row.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper", Home: true})
	bot := proto.BotRef{ID: "bot-1", Name: "Helper"}
	rule := "/bots/helper"
	blocks := func(machine, session, folder string) (known proto.BotRef, blocked bool) {
		if session == "known" || session == "listed before" {
			known = bot
		}
		return known, machine == "studio" && rule != "" && (known.ID != "" || folder == rule)
	}
	place := func(ix proto.Interaction, listed bool) (proto.Interaction, fleetinventory.ChatName) {
		return fleetinventory.PlaceCard(ix, func(_, session string) (proto.Session, bool) { return row, listed && session == "home" },
			func(ix proto.Interaction) proto.Interaction { return ix }, func(string, string) (string, string, string, string) { return "studio", "home", "side", "" },
			blocks, func() string { return "Answer it in Orca." })
	}
	for _, tc := range []struct {
		what   string
		card   proto.Interaction
		listed bool
		want   bool
	}{
		{"by the folder of its row", proto.Interaction{MachineID: "studio", SessionID: "home"}, true, true},
		{"by its own folder, its row gone", proto.Interaction{MachineID: "studio", SessionID: "home", Bot: &bot, Cwd: "/bots/helper"}, false, true},
		{"by its session", proto.Interaction{MachineID: "studio", SessionID: "known", Bot: &bot}, false, true},
		{"an older computer's, that names no bot and lists the chat no more", proto.Interaction{MachineID: "studio", SessionID: "listed before", Cwd: "/work"}, false, true},
		{"the same chat on another computer", proto.Interaction{MachineID: "laptop", SessionID: "home"}, true, false},
		{"a bot that lives elsewhere", proto.Interaction{MachineID: "studio", SessionID: "other", Bot: &bot, Cwd: "/work"}, false, false},
		{"a chat of nobody's there", proto.Interaction{MachineID: "studio", SessionID: "plain", Cwd: "/bots/helper"}, false, false},
	} {
		tc.card.ID, tc.card.Kind, tc.card.Summary = "ask", proto.IxQuestion, "SECRET"
		got, name := place(tc.card, tc.listed)
		if is := got.TerminalOnly && got.AnswerIn == proto.AnswerAppOrca && fleetinventory.InOrcaOnly(got) && got.Bot.ID == bot.ID; is != tc.want ||
			name.Blocked() != tc.want || got.TerminalOnly != tc.want || (got.Summary == "") != tc.want || got.ID != "ask" || got.FoldedUnder != "home" {
			t.Errorf("%s: %+v (%+v), want %t", tc.what, got, got.Bot, tc.want)
		}
		if again, name := place(got, false); tc.want && (!fleetinventory.InOrcaOnly(again) || !name.Blocked() || !reflect.DeepEqual(again, got)) {
			t.Errorf("%s: placed again: %+v, was %+v", tc.what, again, got)
		}
		raw := func(ix proto.Interaction) (proto.Interaction, fleetinventory.ChatName) { return place(ix, tc.listed) }
		if held := tc.card; held.Bot != nil || tc.card.SessionID == "listed before" {
			if out := fleetinventory.Outgoing(held, raw, blocks); fleetinventory.InOrcaOnly(out) != tc.want || !tc.want && !reflect.DeepEqual(out, held) {
				t.Errorf("%s: outgoing %+v", tc.what, out)
			}
		}
	}
	if bot.Blocked || row.Bot().Blocked {
		t.Error("the card or the row it was made from changed")
	}
	rule = ""
	whole := proto.Interaction{MachineID: "studio", SessionID: "home", Bot: &bot, Kind: proto.IxQuestion, Summary: "SECRET", Cwd: "/bots/helper"}
	if got, name := place(whole, true); got.TerminalOnly || got.AnswerIn != "" || got.Bot.Blocked || name.Blocked() || got.Summary != "SECRET" || got.Cwd != whole.Cwd {
		t.Errorf("the rule is lifted: %+v", got)
	}
}

// Nothing a card can say of its question is told of a blocked bot's: each field has a word of its own here, whoever adds the next one.
// What is told is what the words waits, since when, whose and where need.
func TestABlockedBotsCardSaysNothing(t *testing.T) {
	var card proto.Interaction
	fillWords(reflect.ValueOf(&card).Elem(), 0)
	bot := proto.BotRef{ID: "bot-1", Name: "Helper"}
	for _, kind := range []string{proto.IxQuestion, proto.IxPlan, proto.IxPermission, proto.IxScreen, proto.IxElicitation, "one of tomorrow"} {
		card.Bot, card.Kind, card.CreatedAt, card.ExpiresAt = &bot, kind, time.Unix(1_700_000_000, 0).UTC(), time.Unix(1_700_000_900, 0).UTC()
		got, _ := fleetinventory.PlaceCard(card, func(_, _ string) (proto.Session, bool) { return proto.Session{}, false }, func(ix proto.Interaction) proto.Interaction { return ix },
			func(string, string) (string, string, string, string) { return "", "", "", "" },
			func(string, string, string) (proto.BotRef, bool) { return bot, true }, func() string { return "Answer it in Orca." })
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var told map[string]any
		if json.Unmarshal(raw, &told) != nil {
			t.Fatal(string(raw))
		}
		names := map[string]bool{"id": true, "mirror_of": true, "manager": true, "machine_id": true, "session_id": true, "todo_id": true, "agent": true, "agent_label": true}
		for field, v := range told {
			if text, _ := json.Marshal(v); strings.Contains(string(text), "WORD") && !names[field] {
				t.Errorf("a %s says %s: %s", kind, field, text)
			}
		}
		if !strings.Contains(string(raw), "Answer it in Orca.") || got.ID != card.ID || got.SessionID != card.SessionID || !got.CreatedAt.Equal(card.CreatedAt) || !got.ExpiresAt.Equal(card.ExpiresAt) ||
			got.Kind != kind || got.Titles != (proto.CardTitles{}) {
			t.Errorf("a %s: %s", kind, raw)
		}
	}
}

// fillWords puts a word in every string of v, and one element in every list.
func fillWords(v reflect.Value, depth int) {
	if depth > 6 || !v.CanSet() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("WORD")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillWords(v.Elem(), depth+1)
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() || v.Type().Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte(`{"text":"WORD"}`))
			return
		}
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillWords(v.Index(0), depth+1)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			fillWords(v.Field(i), depth+1)
		}
	}
}

// ruledFolders are devices whose rules block folder on the computer studio, and which had known listed as a bot's chat there.
type ruledFolders struct {
	folder string
	known  []string
}

func (d ruledFolders) BlocksAgentFolder(machine, folder string) bool {
	return machine == "studio" && d.folder != "" && (folder == "" || folder == d.folder)
}

func (d ruledFolders) BlockedBotChat(machine, session, folder string) (proto.BotRef, bool) {
	return proto.BotRef{}, d.BlocksAgentFolder(machine, cmp.Or(folder, "/nowhere"))
}

func (d ruledFolders) BlockedBotChats(machine string) []string {
	if !d.BlocksAgentFolder(machine, "") {
		return nil
	}
	return d.known
}

func botRow(session, folder, bot string) proto.Session {
	row := proto.Session{MachineID: "studio", SessionID: session, Cwd: folder, Title: "SECRET"}
	if bot != "" {
		row.SetBot(&proto.BotRef{ID: proto.BotID(bot), Name: "Helper"})
	}
	return row
}

func listed(rows []proto.Session) (ids string) {
	for _, row := range rows {
		ids += row.SessionID + " "
	}
	return ids
}

// Nobody is given the row of a chat of a blocked bot: neither one its computer listed last, nor one made of what is kept here, whether
// that says whose chat it is or only the devices know. Sessions of nobody's there, other bots' and the same ids elsewhere are.
func TestWithoutBlockedBots(t *testing.T) {
	list := []proto.Session{botRow("plain", "/bots/helper", ""), botRow("home", "/bots/helper", "bot-1"), botRow("second", "/bots/second", "bot-2"), botRow("kept", "", "")}
	const all = "plain home second kept "
	for _, tc := range []struct {
		what, machine string
		devices       any
		want          string
	}{
		{"its folder blocked", "studio", ruledFolders{folder: "/bots/helper", known: []string{"home", "kept", "of no row"}}, "plain second "},
		{"as far as the rows say it", "studio", ruledFolders{folder: "/bots/helper"}, "plain second kept "},
		{"only one chat of the second bot's", "studio", ruledFolders{folder: "/work", known: []string{"kept"}}, "plain home second "},
		{"no rule", "studio", ruledFolders{known: []string{"kept"}}, all},
		{"on another computer", "laptop", ruledFolders{folder: "/bots/helper", known: []string{"home", "kept"}}, all},
		{"devices that do not know", "studio", nil, all},
	} {
		if got := listed(fleetinventory.WithoutBlockedBots(tc.machine, list, tc.devices)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.what, got, tc.want)
		}
		if listed(list) != all {
			t.Fatalf("%s: the list itself changed", tc.what)
		}
	}
}

// The rows that the archive alone has are made when they are told. The bots' among them are looked at before, and only while a folder is
// blocked on their computer.
func TestArchivedBots(t *testing.T) {
	part := archiveread.Part{Records: map[string]archiveread.Record{}}
	for _, row := range []proto.Session{botRow("old chat", "/bots/helper", "bot-1"), botRow("plain", "/bots/helper", "")} {
		key := archiveread.RuntimeListID("studio", row.SessionID)
		part.Keys, part.Records[key] = append(part.Keys, key), archiveread.Record{Session: archiveread.KeepSession(archiveread.Snapshot(row)), Archived: true}
	}
	rows := fleetinventory.ArchivedBots(ruledFolders{folder: "/bots/helper"}, "studio", part)
	if listed(rows) != "old chat " || !rows[0].Archived || rows[0].Bot().ID != "bot-1" {
		t.Errorf("blocked there: %+v", rows)
	}
	for what, got := range map[string][]proto.Session{"no rule": fleetinventory.ArchivedBots(ruledFolders{}, "studio", part), "elsewhere": fleetinventory.ArchivedBots(ruledFolders{folder: "/bots/helper"}, "laptop", part),
		"nobody knows": fleetinventory.ArchivedBots(nil, "studio", part), "nothing archived": fleetinventory.ArchivedBots(ruledFolders{folder: "/bots/helper"}, "studio", archiveread.Part{})} {
		if len(got) != 0 {
			t.Errorf("%s: %+v", what, got)
		}
	}
}
