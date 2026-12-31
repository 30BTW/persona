package agents

import (
	"cmp"
	"hash/maphash"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A computer sends nothing of the sessions that run in a blocked Agent folder (docs/protocol/protocol.md "Agent directory
// visibility"). A bot whose home folder is one stays listed as the bot it is: its name and what it is for, what it is
// doing, how much waits on its owner, and when it was last active. What its chats say, and which sessions they are, is left
// out (WithoutBlockedChats). Its computer does that, and the manager does it again (HeldBots): for an older computer, for
// what was read before the folder was blocked, and for an answer that was on its way then.

// BlocksSession: machine's Agent folder rules keep out session, a Persona session that runs in folder. Either is "" while
// it is not known. A session the rules never keep out is not kept out here.
type BlocksSession func(machine, session, folder string) bool

// WithoutBlockedChats is b without what blocked keeps out of its chats, by their Persona session and their folder, each ""
// while not known. folder is the bot's home folder, where its chats run. What waits in a chat that is kept out is still
// counted and listed, as something only Orca takes the answer to: there is no card of it to open. Done twice it is as done
// once. Of a bot that is itself blocked (proto.OrcaBot.Blocked) every chat is kept out.
func WithoutBlockedChats(b proto.OrcaBot, folder string, blocked func(session wireids.SessionID, folder string) bool) proto.OrcaBot {
	if b.Blocked {
		blocked = func(wireids.SessionID, string) bool { return true }
	}
	home, withheld, asked := blocked(b.SessionID, folder), false, false
	b.Waiting = slices.Clone(b.Waiting)
	for i, w := range b.Waiting {
		from, at := w.Origin(b.SessionID)
		if blocked(w.SessionID, folder) || (from != "" || at != "") && blocked(from, cmp.Or(at, folder)) {
			b.Waiting[i], withheld = proto.OrcaBotWaiting{ID: withheldWait(w.ID), OnlyInOrca: true}, true
		} else {
			asked = asked || w.Ask == b.Ask
		}
	}
	if (home || withheld) && !asked { // Ask is the question of one of those that wait
		b.Ask = ""
	}
	if home {
		b.LastSaid, b.HomeTitle, b.SessionID = "", "", ""
		if b.HomeSessionID != "" {
			b.HomeSessionID = proto.OrcaHomeWithheld
		}
	}
	return b
}

var withheldSeed = maphash.MakeSeed()

// withheldWait is id for something that waits in a chat that is kept out. The id of a chat that stands on a request has the
// chat's own in it: another one takes its place, which names nothing and is the same as long as this process runs.
func withheldWait(id proto.OrcaRef) proto.OrcaRef {
	if !strings.HasPrefix(string(id), proto.OrcaWaitingChat) {
		return id
	}
	return proto.OrcaRef("withheld/" + strconv.FormatUint(maphash.String(withheldSeed, string(id)), 36))
}

func (h *HeldBots) useBlocks(blocks BlocksSession, folders BlocksFolder) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.blocks, h.folders = blocks, folders
}

// withoutBlocked is b as it may be told and kept: without what machine's rules keep out now, so that lifting a rule brings
// nothing back but what is read again, and with whether they block the bot itself. at is where the bot's chats run now, else
// where they were known to (last).
func (h *HeldBots) withoutBlocked(machine string, b proto.OrcaBot, last string) (told proto.OrcaBot, at string) {
	at = cmp.Or(b.Folder, last)
	b.Blocked = h.blocksBot(machine, at, b.Blocked)
	if h.blocks == nil {
		return b, at
	}
	return WithoutBlockedChats(b, at, func(session wireids.SessionID, folder string) bool {
		return h.blocks(machine, session.String(), folder)
	}), at
}

// Withhold takes out of roster, just read of machine, what the rules keep out. Which Home Chat a bot has stays, for the
// manager alone: an endpoint registered by hand may bind it (BoundByHand).
func (h *HeldBots) Withhold(machine string, roster *proto.OrcaBotRoster) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, b := range roster.Bots {
		h.noteHome(machine, b)
		roster.Bots[i], _ = h.withoutBlocked(machine, b, h.bots[heldBotRef{machine, b.BotID}].folder)
		roster.Bots[i].HomeSessionID = b.HomeSessionID
	}
}

// keepsOut: session, a chat of the bot's, is kept out of the list of them ("": it is listed under none).
func (s *BotSource) keepsOut(session wireids.SessionID) bool {
	if s.blocks == nil || s.last == nil {
		return false
	}
	row, _ := s.last(s.reg.MachineID, s.reg.BotID)
	return s.blocks(s.reg.MachineID, session.String(), row.folder)
}

// BoundChats are the Orca sessions that endpoints bind on machine, for its node to go by (proto.OrcaBotRosterRequest).
func BoundChats(endpoints []BotRegistration, machine string) []proto.OrcaRef {
	bound := []proto.OrcaRef{} // null would be an older manager's
	for _, e := range endpoints {
		if e.MachineID == machine && e.SessionID != "" {
			bound = append(bound, proto.OrcaRef(e.SessionID))
		}
	}
	return bound
}

// BoundByHand is the id of the endpoint that binds b on machine, by its bot or by its Home Chat's session, and "" for none.
func BoundByHand(endpoints []BotRegistration, machine string, b proto.OrcaBot) (id string) {
	for _, e := range endpoints {
		if e.MachineID == machine && (e.BotID != "" && e.BotID == string(b.BotID) || e.SessionID != "" && e.SessionID == string(b.HomeSessionID)) {
			id = e.ID
		}
	}
	return id
}

// LeaveOutUnsure takes out of roster, just read of machine, the bots that an endpoint may bind while nobody can tell: a node
// that does not go by BoundChats says of none whose Home Chat it withholds whether it is one of them. Listed, such a bot
// could be there twice, and what is sent to it go the wrong way.
func LeaveOutUnsure(endpoints []BotRegistration, machine string, roster *proto.OrcaBotRoster) {
	if roster.Bound || len(BoundChats(endpoints, machine)) == 0 {
		return
	}
	roster.Bots = slices.DeleteFunc(roster.Bots, func(b proto.OrcaBot) bool {
		return b.HomeSessionID == proto.OrcaHomeWithheld && BoundByHand(endpoints, machine, b) == ""
	})
}
