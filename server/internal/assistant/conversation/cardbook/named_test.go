package cardbook_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// place tells a card on a computer's one chat by row, nil when that is not listed, under a policy that shows every title.
func place(machine string, row *proto.Session) func(proto.Interaction) (proto.Interaction, fleetinventory.ChatName) {
	return func(ix proto.Interaction) (proto.Interaction, fleetinventory.ChatName) {
		if row == nil || ix.MachineID != machine {
			return ix, fleetinventory.ChatName{}
		}
		return fleetinventory.NameCardBot(ix, *row, func(ix proto.Interaction) proto.Interaction { return ix.WithOwnTitle(row.Title) })
	}
}

// Only a waiting card whose chat or bot goes by another name than the apps were told last is told again: not for what else
// the row says, nor one of an ordinary session, of a chat that is not listed, of another computer, or that has its answer.
func TestRenamedCards(t *testing.T) {
	row := func(title string, bot *proto.BotRef) *proto.Session {
		s := &proto.Session{Title: title}
		s.SetBot(bot)
		return s
	}
	helper := proto.BotRef{ID: "bot-1", Name: "Helper"}
	home, untitled, other := helper, helper, helper
	home.Home, untitled.Untitled, other.Name = true, true, "Notes"
	busy := row("Paint", &helper)
	busy.Status, busy.LastText = proto.StatusWorking, "Which blue?"
	for title, tc := range map[string]struct {
		told, now *proto.Session // nil: not listed then
		claimed   bool
		want      bool
	}{
		"the same":              {told: row("Paint", &helper), now: row("Paint", &helper)},
		"it works now":          {told: row("Paint", &helper), now: busy},
		"another title":         {told: row("Paint", &helper), now: row("Colors", &helper), want: true},
		"no longer the Home":    {told: row("Helper", &home), now: row("Helper", &helper), want: true},
		"known to have no name": {told: row("Home", &helper), now: row("Home", &untitled), want: true},
		"named by its owner":    {told: row("Home", &untitled), now: row("Home", &helper), want: true},
		"the bot renamed":       {told: row("Paint", &helper), now: row("Paint", &other), want: true},
		"told before its row":   {now: row("Paint", &helper), want: true},
		"no more listed":        {told: row("Paint", &helper)},
		"never listed":          {},
		"an ordinary session":   {told: row("Paint", nil), now: row("Colors", nil)},
		"it has its answer":     {told: row("Paint", &helper), now: row("Colors", &helper), claimed: true},
	} {
		var book cardbook.Book
		ix := proto.Interaction{ID: "ask", MachineID: "mac", SessionID: "chat"}
		cardbooktest.Pend(&book, cardbooktest.Card{Ix: ix, Claimed: tc.claimed})
		cardbooktest.Pend(&book, cardbooktest.Card{Ix: proto.Interaction{ID: "elsewhere", MachineID: "box", SessionID: "chat"}})
		if tc.told != nil {
			_, name := place("mac", tc.told)(ix)
			book.NoteNamed(ix, name)
		}
		got := book.Renamed("mac", func(ix proto.Interaction) (proto.Interaction, fleetinventory.ChatName) {
			book.Has("ask") // the book is not locked now
			return place("mac", tc.now)(ix)
		})
		if want := []string{"ask"}; tc.want != slices.Equal(got, want) || !tc.want && len(got) != 0 {
			t.Errorf("%s: %v, want it told again %t", title, got, tc.want)
		}
	}
}
