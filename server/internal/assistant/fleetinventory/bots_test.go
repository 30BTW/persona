package fleetinventory_test

import (
	"testing"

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
