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

// NameCardBot puts on ix, a card sent to clients, the bot whose chat its session is, as the session's row names it now
// (row: a session of a machine): an older node's card names none, and the bot may have been renamed. A row that does not
// know the bot's id yet takes nothing from a card that does.
func NameCardBot(ix proto.Interaction, row func(machine, session string) (proto.Session, bool)) proto.Interaction {
	if sess, ok := row(ix.MachineID, ix.SessionID); ok && sess.IsBot() && (sess.Bot().ID != "" || ix.Bot == nil) {
		ix.Bot = sess.Bot().Clone()
	}
	return ix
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
