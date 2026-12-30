package orcahost

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What the bots' calls say of chats that run in a blocked Agent folder (docs/protocol/protocol.md "Agent directory
// visibility"): a call that lists bots or chats says nothing of them (agents.WithoutBlockedChats has what stays of the
// bot). A call somebody makes for one bot is answered as before: its history, its items, a message to it, and opening or
// starting a chat.

// BlocksChat: the Agent folder rules keep out session, a Persona session of a bot's chat, which runs in folder. Either is
// "" while it is not known.
type BlocksChat func(session, folder string) bool

// BlocksChats is that for a node that knows whether a session which works in a folder is blocked, where some sessions work,
// and whether any folder is blocked. While one is, so is a chat that runs nobody knows where.
func BlocksChats(blocked func(session, folder string) bool, worksIn func(session string) string, any func() bool) BlocksChat {
	return func(session, folder string) bool {
		if !any() {
			return blocked(session, "") // a rule on something else than the folder
		}
		own := worksIn(session)
		return blocked(session, folder) || blocked(session, own) || folder == "" && own == ""
	}
}

// withoutBlocked is answer, what method came to, without what blocked keeps out. sessions are the Orca chats this computer
// lists, Orca session → Persona session.
func (n *NodeBots) withoutBlocked(method string, raw json.RawMessage, answer any, sessions map[string]string, blocked BlocksChat) any {
	if blocked == nil {
		return answer
	}
	switch got := answer.(type) {
	case *proto.OrcaBotRoster:
		for i, b := range got.Bots {
			got.Bots[i] = agents.WithoutBlockedChats(b, n.roster.folder(b.BotID), func(session wireids.SessionID, folder string) bool { return blocked(session.String(), folder) })
		}
	case *proto.OrcaBotChats:
		var req proto.OrcaBotChatRequest
		_ = json.Unmarshal(raw, &req) // it has been answered
		chats := []proto.OrcaBotChat{}
		for _, c := range got.Chats {
			switch {
			case !blocked(c.SessionID.String(), n.roster.folder(got.BotID)):
				chats = append(chats, c)
			case req.OperationID != "" && !c.Automatic: // for a start, which tells the chat it makes from these
				chats = append(chats, proto.OrcaBotChat{ChatID: c.ChatID})
			}
		}
		got.Chats = chats
	case *agentBotPageWithFence:
		if method != "agentbot.describe" || !blocked(sessions[got.SessionID], got.folder) {
			break
		}
		got.Messages = []agents.Message{}
		var req agents.BotHistoryRequest
		if _ = json.Unmarshal(raw, &req); req.Row {
			got.SessionID = "" // else a send goes to it
		}
	}
	return answer
}

// handedBack has each of roster's chats whose request was handed back, or ran out, say that only Orca takes the answer: its
// card is not put up again.
func (b *Bridge) handedBack(roster *proto.OrcaBotRoster) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	up, back := map[string]bool{}, map[string]bool{}
	for _, a := range b.asks {
		if a.back {
			back[a.orca] = true
		} else {
			up[a.orca] = true
		}
	}
	for _, bot := range roster.Bots {
		for i := range bot.Waiting {
			if chat, ok := strings.CutPrefix(string(bot.Waiting[i].ID), proto.OrcaWaitingChat); ok && back[chat] && !up[chat] {
				bot.Waiting[i].OnlyInOrca = true
			}
		}
	}
}

// folder is the home folder of bot as last read, "" while no read had it.
func (r *BotRoster) folder(bot proto.OrcaRef) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.folders[bot]
}

// noteFolder keeps where b's home folder is: where its Home Chat runs, or the workspace Orca names as its home, which it is
// also while no chat is open there.
func (r *BotRoster) noteFolder(b *proto.OrcaBot, home string, trees []Worktree) {
	folder := b.Folder
	for _, w := range trees {
		if folder == "" && home != "" && w.WorktreeID == home {
			folder = w.Path
		}
	}
	if folder == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.folders == nil {
		r.folders = map[proto.OrcaRef]string{}
	}
	r.folders[b.BotID] = folder
}
