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
	row := func(machine, session string) (proto.Session, bool) {
		got, ok := rows[session]
		return got, ok && machine == "mac"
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
		if got := fleetinventory.NameCardBot(proto.Interaction{MachineID: "mac", SessionID: tc.session, Bot: tc.said}, row).Bot; !got.Equal(tc.get) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.get)
		}
	}
}

// The card is called what its chat is called now: the Home Chat it was raised in goes by the bot's name, and by its own once
// the bot has another. A to-do's title lent to a chat that names nothing stays, and a row without a title gives none.
func TestNameCardBotGivesTheChatsNameOfNow(t *testing.T) {
	chat := func(title string) func(string, string) (proto.Session, bool) {
		row := proto.Session{Title: title}
		row.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper", Untitled: title == "Home"})
		return func(machine, session string) (proto.Session, bool) { return row, machine == "mac" && session == "old" }
	}
	raised := proto.Interaction{MachineID: "mac", SessionID: "old", Bot: &proto.BotRef{ID: "bot-1", Name: "Helper", Home: true}}.WithOwnTitle("Helper")
	for name, tc := range map[string]struct {
		card proto.Interaction
		row  string
		want string
	}{
		"replaced":                 {raised, "Home", "Home"},
		"renamed":                  {raised, "Release notes", "Release notes"},
		"no title":                 {raised, "", "Helper"},
		"lent a to-do's":           {raised.WithTodoTitle("Ship 2.4", "todo_1"), "Claude Code", "Ship 2.4"},
		"another computer's chat":  {func() proto.Interaction { ix := raised; ix.MachineID = "box"; return ix }(), "Home", "Helper"},
		"another chat of the same": {func() proto.Interaction { ix := raised; ix.SessionID = "new"; return ix }(), "Home", "Helper"},
	} {
		got := fleetinventory.NameCardBot(tc.card, chat(tc.row))
		if got.SessionTitle != tc.want || got.Titles.SessionTodo != tc.card.Titles.SessionTodo {
			t.Errorf("%s: %q (%+v), want %q", name, got.SessionTitle, got.Titles, tc.want)
		}
		if listed := tc.card.MachineID == "mac" && tc.card.SessionID == "old"; got.Bot.Home == listed || got.Bot.Untitled != (listed && tc.row == "Home") {
			t.Errorf("%s: %+v", name, got.Bot)
		}
	}
	if raised.SessionTitle != "Helper" || !raised.Bot.Home {
		t.Errorf("the held card changed: %+v", raised)
	}
}
