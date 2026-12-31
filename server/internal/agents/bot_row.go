package agents

import (
	"cmp"
	"reflect"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The row of an Orca bot (docs/integrations/orca.md "Bots found on a computer", #41188). The manager reads every
// computer's bots in one roster (extmgr/orcabots.go) and keeps what each one's row says (RowOfBot); a source bound to a
// bot answers with that, so a list asks no computer. What is decided about a bot (its status, its words as one line) is
// decided here for every client.

// BotRow is what a bot's row says, its title aside. A read that leaves it as it was (Same) is no news.
type BotRow struct {
	bot        proto.SessionBot
	said       string
	lastActive int64
	canSend    bool
	folder     string // where its chats run, as last known; no row shows it (Same)
}

// RowOfBot is the row of b, a bot on machine as its roster has it. machineName is "" when unknown; reachable is false
// while the computer is away or its Orca does not run.
func RowOfBot(machine wireids.MachineID, machineName string, b proto.OrcaBot, reachable bool) BotRow {
	row := BotRow{said: botLine(b.LastSaid), lastActive: b.LastActiveMs,
		// Its Home Chat runs in a workspace the computer lists: what agentbot.send asks for.
		canSend: reachable && b.Folder != "" && !b.Blocked,
		bot: proto.SessionBot{BotID: b.BotID, MachineID: machine, MachineName: machineName, SessionID: b.SessionID, Agent: b.Agent, AgentLabel: b.AgentLabel,
			Purpose: botLine(b.Specialty), Status: botStatus(b, reachable), NeedsYou: b.NeedsYou, OpenItems: b.Open, Blocked: b.Blocked}}
	if b.NeedsYou > 0 {
		row.bot.Ask = botLine(b.Ask)
	}
	for _, w := range b.Waiting {
		row.bot.Waiting = append(row.bot.Waiting, proto.SessionBotWaiting{ID: w.ID, SessionID: w.SessionID, ChatTitle: botLine(w.ChatTitle),
			Ask: botLine(w.Ask), Closed: w.Closed, TerminalOnly: w.OnlyInOrca})
	}
	return row
}

// WithChats is the row of a bot whose chats its computer lists, opens and starts now (available), or does not.
func (r BotRow) WithChats(available bool) BotRow {
	r.bot.ChatsAvailable = available
	return r
}

// Same: both rows say the same.
func (r BotRow) Same(o BotRow) bool {
	r.folder, o.folder = "", ""
	return reflect.DeepEqual(r, o)
}

// The order of the bots (#50238), the same in the whole list and in its pages, on every app and after every start: those
// that wait on the user, then the others; in both the pinned ones first, then the newest activity, then the id.
const (
	botPinned uint8 = 1 << iota
	botWaits
)

// botLead is how far ahead of the bots it is more recent than row goes. pins are the user's.
func botLead(row Session, pins []string) (lead uint8) {
	if row.Bot != nil && row.Bot.Status == proto.BotNeedsYou {
		lead |= botWaits
	}
	if slices.Contains(pins, row.ID) {
		lead |= botPinned
	}
	return lead
}

// botFolds are what the paged index reads the lead from, one shared by all the rows that have it.
var botFolds = [...]*sessionlist.Fold{nil, {Lead: botPinned}, {Lead: botWaits}, {Lead: botWaits | botPinned}}

// orderBots puts the bots of list in their order, in the places the bots have among the other rows.
func orderBots(list []Session, pins []string) {
	var at []int
	var bots []Session
	for i := range list {
		if list[i].Bot != nil {
			at, bots = append(at, i), append(bots, list[i])
		}
	}
	slices.SortFunc(bots, func(a, b Session) int {
		return cmp.Or(cmp.Compare(botLead(b, pins), botLead(a, pins)), cmp.Compare(b.RankTimeMs, a.RankTimeMs), cmp.Compare(a.ID, b.ID))
	})
	for n, i := range at {
		list[i] = bots[n]
	}
}

// BotLookup is the row of a bot on a computer as the manager keeps it; ok is false for one it has not read yet.
type BotLookup func(machineID, botID string) (row BotRow, ok bool)

// UseLookup has the sources made from now on take their rows from what was read last.
func (r *BotRegistry) UseLookup(last BotLookup) { r.last = last }

// UseHeld has the sources made from now on take their rows from held, which asks keeps and blocks of what it keeps; a list of
// a bot's chats asks blocks too. folders is what a bot is refused by (bot_blocked.go).
func (r *BotRegistry) UseHeld(held *HeldBots, keeps KeepsChatTitle, blocks BlocksSession, folders BlocksFolder) {
	held.useBlocks(blocks, folders)
	r.last, r.blocks, r.refuses = held.UseTitles(keeps), blocks, held.Refuses
}

// row is the bot's row as last read; ok is false for a source bound to a session and for a bot not read yet, which ask
// the computer.
func (s *BotSource) row() (row Session, ok bool) {
	if s.reg.BotID == "" || s.last == nil {
		return Session{}, false
	}
	held, ok := s.last(s.reg.MachineID, s.reg.BotID)
	if !ok {
		return Session{}, false
	}
	row = Wrap(s.Name(), AgentSession{SessionKey: BotSessionKey, AccountID: s.reg.ID, Provider: "bot", Title: s.reg.Title,
		Kind: "bot", CanSend: held.canSend, RankTimeMs: held.lastActive, PreviewText: held.said}, "")
	row.Bot = &held.bot
	return row, true
}

// reportsChanges: the manager tells the service of every change of a row it makes this way (Service.Updated), so the poll
// has none to find.
func (s *BotSource) reportsChanges() bool {
	_, ok := s.row()
	return ok
}

// botStatus is what a bot is doing: the first of proto's bot statuses that holds. An item waiting on the owner and a
// chat of the bot's that waits for an approval or an answer both need them.
func botStatus(b proto.OrcaBot, reachable bool) proto.BotStatus {
	switch {
	case !reachable || b.HomeSessionID == "":
		return proto.BotUnavailable
	case b.NeedsYou > 0 || b.State == proto.OrcaBotStateBlocked:
		return proto.BotNeedsYou
	case b.State == proto.OrcaBotStateWorking:
		return proto.BotWorking
	case b.Paused:
		return proto.BotPaused
	}
	return proto.BotIdle
}

// botLineMax is how long a bot's words get in its row.
const botLineMax = 200

// botLine is text as one plain line, without its Markdown marks; "" for a reply that only says there is nothing to say.
func botLine(text string) string {
	if SilentReply(text) {
		return ""
	}
	return textfmt.Clip(textfmt.OneLine(textfmt.PushText(text)), botLineMax)
}

// SilentReply: a bot's reply has no words, or only Orca's for having nothing to say. Refs #41190: that one is
// transcript.ReadOrcaReply's to tell, once it is on main.
func SilentReply(text string) bool {
	text = strings.TrimSpace(text)
	return text == "" || text == "NO_REPLY"
}
