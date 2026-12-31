package fleetinventory

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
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

// BlocksChat says whether session of machine, which runs in folder ("": not known), is a chat of a bot in a blocked folder, as far as
// folder and the lists of the computer tell, and whose chat it is, the zero bot when no list has said that.
type BlocksChat func(machine, session, folder string) (bot proto.BotRef, blocked bool)

// PlaceCard puts on ix, a card sent to clients, all that follows its session's row: the bot and the title within the policy
// title (NameCardBot), and where the row folds (Fold.Placement), whose chat shows the card. It answers what a bot's chat is
// called on it too, which cardbook keeps with a card that was told (Book.NoteNamed).
//
// Of a card of a bot whose folder is blocked only that something waits there is left, in the words of hint (waitingOnly). All that is
// sent to anybody is made from what PlaceCard answers. The card itself stays as it is with whoever has it.
func PlaceCard(ix proto.Interaction, row func(machine, session string) (proto.Session, bool), title func(proto.Interaction) proto.Interaction,
	fold func(machine, session string) (underMachine, under, as, side string), blocks BlocksChat, hint func() string) (proto.Interaction, ChatName) {
	sess, ok := row(ix.MachineID, ix.SessionID)
	if !ok {
		sess = proto.Session{}
	}
	ix, name := NameCardBot(ix, sess, title)
	if bot, blocked := blockedBot(ix, cmp.Or(ix.Cwd, sess.Cwd), blocks); blocked {
		ix, name.blocked = waitingOnly(ix, bot, hint()), true
	}
	ix.FoldedUnderMachineID, ix.FoldedUnder, ix.FoldedAs, ix.FoldedSide = fold(ix.MachineID, ix.SessionID)
	return ix, name
}

// blockedBot is the bot that ix, a card from a chat in folder, is of, when that is blocked. The card or its row says which bot it is. An
// older computer's card may not, and its row is gone from the list by then: the lists before had it. A card that was placed as a
// blocked bot's already stays one.
func blockedBot(ix proto.Interaction, folder string, blocks BlocksChat) (proto.BotRef, bool) {
	if ix.Bot != nil && ix.Bot.Blocked {
		return *ix.Bot, true
	}
	if blocks == nil {
		return proto.BotRef{}, false
	}
	bot, blocked := blocks(ix.MachineID, ix.SessionID, folder)
	if ix.Bot != nil {
		bot = *ix.Bot
	}
	return bot, blocked && bot != (proto.BotRef{})
}

// waitingOnly is what is told of ix, a card of bot's whose folder is blocked: that something waits, since when and until when, whose it
// is, and that Orca alone takes the answer. Its question, options, plan, command, titles, folder and the rest are not. It names what
// stays, so that a field added to cards is left out until somebody decides otherwise. hint is in the place of the question, since an app
// from before shows what is there.
func waitingOnly(ix proto.Interaction, bot proto.BotRef, hint string) proto.Interaction {
	bot.Blocked = true
	told := proto.Interaction{ID: ix.ID, Manager: ix.Manager, MachineID: ix.MachineID, SessionID: ix.SessionID, TodoID: ix.TodoID, Bot: &bot, Agent: ix.Agent,
		AgentLabel: ix.AgentLabel, Kind: ix.Kind, CreatedAt: ix.CreatedAt, ExpiresAt: ix.ExpiresAt, SeenAt: ix.SeenAt, SeenTTLSeconds: ix.SeenTTLSeconds,
		Private: ix.Private, Resumable: ix.Resumable, Delegating: ix.Delegating, MirrorOf: ix.MirrorOf, MirrorMain: ix.MirrorMain,
		TerminalOnly: true, AnswerIn: proto.AnswerAppOrca}
	switch ix.Kind {
	case proto.IxQuestion:
		told.Questions = []proto.Question{{Question: hint, Options: []proto.QuestionOption{}}}
	case proto.IxPlan:
		told.Plan = hint
	case proto.IxScreen:
		told.Screen = hint
	default:
		told.Summary = hint
	}
	return told
}

// InOrcaOnly: ix, as PlaceCard has it, is the card of a bot in a blocked folder. Nobody is alerted to it, and no channel gets it.
func InOrcaOnly(ix proto.Interaction) bool { return ix.Bot != nil && ix.Bot.Blocked }

// Outgoing is ix, a card as it is held, for whoever gets one without place, how a card is told (PlaceCard): the card itself, and of a
// blocked bot's what is told of it.
func Outgoing(ix proto.Interaction, place func(proto.Interaction) (proto.Interaction, ChatName), blocks BlocksChat) proto.Interaction {
	if _, blocked := blockedBot(ix, ix.Cwd, blocks); blocked {
		ix, _ = place(ix)
	}
	return ix
}

// BlockedChats is how PlaceCard asks devices, the manager's connections to the computers. Nil for devices that do not know (tests).
func BlockedChats(devices any) BlocksChat {
	if d, ok := devices.(interface {
		BlockedBotChat(machine, session, folder string) (proto.BotRef, bool)
	}); ok {
		return d.BlockedBotChat
	}
	return nil
}

// BlockedBots are the keys of the chats of bots in a blocked folder on machine, which nobody is given a row of: not in a list, not
// archived, and not by its id. Their computer leaves them out itself. This is for the moment before it does, for one that is away or
// older, and for the rows that are made here of what is kept of a chat. The devices know the chats that were ever listed, and a listed
// row says itself whether it is a bot's.
func BlockedBots(devices any, machine string, groups ...[]proto.Session) map[[2]string]bool {
	var keys map[[2]string]bool
	add := func(session string) {
		if keys == nil {
			keys = map[[2]string]bool{}
		}
		keys[[2]string{machine, session}] = true
	}
	if d, ok := devices.(interface{ BlockedBotChats(machine string) []string }); ok {
		for _, session := range d.BlockedBotChats(machine) {
			add(session)
		}
	}
	blocks := BlockedChats(devices)
	for _, rows := range groups {
		for i := range rows {
			if blocks != nil && rows[i].IsBot() {
				if _, blocked := blocks(machine, rows[i].SessionID, rows[i].Cwd); blocked {
					add(rows[i].SessionID)
				}
			}
		}
	}
	return keys
}

// WithoutBlockedBots is list, machine's sessions, without those (BlockedBots). list is not changed.
func WithoutBlockedBots(machine string, list []proto.Session, devices any) []proto.Session {
	return FilterVisibleSessions(machine, list, BlockedBots(devices, machine, list), nil)
}

// ArchivedBots are the bots' chats among the rows that machine's archive alone has, which are made only when they are told
// (archiveread.Part.Keys). None while no folder is blocked there: BlockedBots looks at them, and nobody else. A record from before records
// said whose chat it is does not: devices ask machine about the ones from its Orca that they do not know (devices.LearnBotChats).
func ArchivedBots(devices any, machine string, part archiveread.Part) (rows []proto.Session) {
	d, ok := devices.(interface{ BlocksAgentFolder(id, folder string) bool })
	if !ok || !d.BlocksAgentFolder(machine, "") {
		return nil
	}
	if d, ok := devices.(interface {
		LearnBotChats(machine string, kept func() []string)
	}); ok {
		d.LearnBotChats(machine, func() (sessions []string) {
			defer part.Read()()
			for _, rec := range part.Records {
				if kept := &rec.Session; kept.MachineID == machine && kept.SourceKind == proto.SourceRuntime && kept.SourceInstanceID == proto.EngineOrca {
					sessions = append(sessions, kept.SessionID)
				}
			}
			return sessions
		})
	}
	defer part.Read()()
	for _, key := range part.Keys {
		if part.Records[key].OfBot() {
			rows = append(rows, archiveread.Row(part.Records[key]))
		}
	}
	return rows
}

// ChatName is what a card calls the bot's chat it is in: the chat's own title, "" where the title policy gives the card none,
// what the chat's row says of the bot, and whether the bot is blocked. It is comparable. The zero ChatName is that of a card in any
// other session, or in one that is not listed.
type ChatName struct {
	title   string
	bot     proto.BotRef
	blocked bool
}

// Blocked: the card was told as one that only Orca takes the answer to, as its bot's folder is blocked.
func (n ChatName) Blocked() bool { return n.blocked }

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
