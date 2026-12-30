package fleetinventory

import (
	"slices"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// Computers is what ListsBot reads of the manager's connections to the computers (ports.Devices).
type Computers interface {
	List() []devices.Summary
	SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool)
}

// NameCardBot puts on ix, a card sent to clients, the bot whose chat its session is and what the chat is called, as the
// session's row says now (row: a session of a machine): an older node's card names no bot, and either may have another name
// since the card was raised. A row that does not know the bot's id yet takes nothing from a card that does, and one without
// a title leaves the card the one it has. A title lent from a to-do stays: the chat's own names nothing.
func NameCardBot(ix proto.Interaction, row func(machine, session string) (proto.Session, bool)) proto.Interaction {
	sess, ok := row(ix.MachineID, ix.SessionID)
	if !ok || !sess.IsBot() {
		return ix
	}
	if sess.Bot().ID != "" || ix.Bot == nil {
		ix.Bot = sess.Bot().Clone()
	}
	if sess.Title != "" && ix.Titles.SessionTodo == "" {
		ix = ix.WithOwnTitle(sess.Title)
	}
	return ix
}

// PlaceCard puts on ix, a card sent to clients, all that follows its session's row: the bot and the chat's name
// (NameCardBot), and where the row folds (Fold.Placement), whose chat shows the card. It answers what the row calls the
// chat too, which cardbook keeps with a card that was told (Book.NoteNamed).
func PlaceCard(ix proto.Interaction, row func(machine, session string) (proto.Session, bool),
	fold func(machine, session string) (underMachine, under, as, side string)) (proto.Interaction, ChatName) {
	sess, ok := row(ix.MachineID, ix.SessionID)
	ix = NameCardBot(ix, func(string, string) (proto.Session, bool) { return sess, ok })
	ix.FoldedUnderMachineID, ix.FoldedUnder, ix.FoldedAs, ix.FoldedSide = fold(ix.MachineID, ix.SessionID)
	return ix, ChatNameOf(sess)
}

// ChatName is what the row of a bot's chat calls it: its title, and what it says of the bot. It is comparable. The zero
// ChatName is that of any other session, and of one that is not listed.
type ChatName struct {
	title string
	bot   proto.BotRef
}

// ChatNameOf is what row calls its chat.
func ChatNameOf(row proto.Session) ChatName {
	if !row.IsBot() {
		return ChatName{}
	}
	return ChatName{row.Title, *row.Bot()}
}

// ListsBot reports whether one of the computers lists a session of a bot (Session.Bot): it has bots, and Persona uses
// the engine they run in. The rows are read in place and none is copied out. A computer that is away counts with the
// sessions it listed last. Nil computers list nothing.
func ListsBot(computers Computers) bool {
	return computers != nil && slices.ContainsFunc(computers.List(), func(computer devices.Summary) bool {
		found := false
		computers.SessionsWhere(computer.ID, func(sess *proto.Session) bool {
			found = found || sess.IsBot()
			return false
		})
		return found
	})
}
