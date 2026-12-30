package fleetinventory

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// Computers is what ListsBot reads of the manager's connections to the computers (ports.Devices).
type Computers interface {
	List() []devices.Summary
	SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool)
}

// NameCardBot puts on ix, a card sent to clients, the bot whose chat its session is and what the chat is called now, by row,
// the session's: an older node's card names no bot, and either may have another name since the card was raised. A row that
// does not know the bot's id yet takes nothing from a card that does. A card of any other session is left to title.
//
// title is the manager's policy on what a card may call its session: it gives a card without a title one that clients may
// see. Nothing else puts a title on the card of a bot's chat (#50569), neither the row nor what the card was raised with, which
// may be the chat's title of then. Where the policy gives none, as it keeps the session's back or cannot tell yet, a generic
// title stays, since it names nothing, and any other goes.
func NameCardBot(ix proto.Interaction, row proto.Session, title func(proto.Interaction) proto.Interaction) (_ proto.Interaction, name ChatName) {
	if !row.IsBot() && ix.Bot == nil {
		return title(ix), ChatName{}
	}
	raised := ix.SessionTitle
	if ix = title(ix.WithOwnTitle("")); ix.Titles.SessionTodo == "" { // else it is a to-do's, lent to a chat that names nothing
		name.title = ix.SessionTitle
	}
	if ix.SessionTitle == "" && GenericTitle(raised) {
		ix.SessionTitle = raised
	}
	if !row.IsBot() {
		return ix, ChatName{} // not listed: the bot is the card's word
	}
	if name.bot = *row.Bot(); name.bot.ID != "" || ix.Bot == nil {
		ix.Bot = row.Bot().Clone()
	}
	return ix, name
}

// GenericTitle reports whether title is empty or a generic placeholder ("Persona", "Claude Code", "assistant") rather than
// the title of a real conversation, direction or task.
func GenericTitle(title string) bool {
	t := strings.TrimSpace(title)
	return t == "" || t == "." || strings.EqualFold(t, "persona") || strings.EqualFold(t, "claude code") || strings.EqualFold(t, "assistant")
}

// PlaceCard puts on ix, a card sent to clients, all that follows its session's row: the bot and the title within the policy
// title (NameCardBot), and where the row folds (Fold.Placement), whose chat shows the card. It answers what a bot's chat is
// called on it too, which cardbook keeps with a card that was told (Book.NoteNamed).
func PlaceCard(ix proto.Interaction, row func(machine, session string) (proto.Session, bool), title func(proto.Interaction) proto.Interaction,
	fold func(machine, session string) (underMachine, under, as, side string)) (proto.Interaction, ChatName) {
	sess, ok := row(ix.MachineID, ix.SessionID)
	if !ok {
		sess = proto.Session{}
	}
	ix, name := NameCardBot(ix, sess, title)
	ix.FoldedUnderMachineID, ix.FoldedUnder, ix.FoldedAs, ix.FoldedSide = fold(ix.MachineID, ix.SessionID)
	return ix, name
}

// ChatName is what a card calls the bot's chat it is in: the chat's own title, "" where the title policy gives the card none,
// and what the chat's row says of the bot. It is comparable. The zero ChatName is that of a card in any other session, or in one
// that is not listed.
type ChatName struct {
	title string
	bot   proto.BotRef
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
