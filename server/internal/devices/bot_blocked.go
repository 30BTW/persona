package devices

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A bot whose folder a rule of its computer's blocks is handled in the app it runs in alone (#51007, docs/protocol/protocol.md "A
// bot in a blocked folder"). The node refuses what is asked of its chats, and so does the manager, by its own copy of the rules:
// at once when a rule is set, for a computer that is away, and for an older node. Its chats are in no list then, so what the
// manager goes by is the lists it had of the computer before.

// botChatsKept bounds the chats remembered of a computer's bots.
const botChatsKept = 4096

// botChat is a chat of a bot's and the folder it runs in.
type botChat struct {
	bot    proto.BotRef
	folder string
}

// botChats are the chats of a computer's bots, as its lists had them since this manager runs.
type botChats struct {
	mu    sync.Mutex
	chats map[string]botChat     // by Persona session
	homes map[proto.BotID]string // where the bot's Home Chat runs
}

// note takes the bots' chats out of a list of the computer's sessions.
func (c *botChats) note(list []proto.Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range list {
		bot := list[i].Bot()
		if bot == nil || bot.ID == "" {
			continue
		}
		if c.chats == nil || len(c.chats) >= botChatsKept {
			c.chats, c.homes = map[string]botChat{}, map[proto.BotID]string{}
		}
		c.chats[list[i].SessionID] = botChat{*bot.Clone(), list[i].Cwd}
		if bot.Home && list[i].Cwd != "" {
			c.homes[bot.ID] = list[i].Cwd
		}
	}
}

func (c *botChats) none() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.chats) == 0
}

// folders are where session's chat and its bot live; none when it is not known as a bot's.
func (c *botChats) folders(session string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	chat, ok := c.chats[session]
	if !ok {
		return nil
	}
	return []string{chat.folder, c.homes[chat.bot.ID]}
}

// each tells f every chat with its folders.
func (c *botChats) each(f func(session string, folders ...string)) {
	c.mu.Lock()
	chats, homes := maps.Clone(c.chats), maps.Clone(c.homes)
	c.mu.Unlock()
	for session, chat := range chats {
		f(session, chat.folder, homes[chat.bot.ID])
	}
}

// bot is whose chat session is; the zero one when it is not known as a bot's.
func (c *botChats) bot(session string) proto.BotRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.chats[session].bot
}

// blocksFolder: a rule of the computer's blocks folder, which is false while the rules cannot be read. With folder "" it says
// whether one may block any, which is true then: what the computer itself said of a bot stands.
func (m *Machine) blocksFolder(ctx context.Context, folder string) bool {
	ctx, cancel := context.WithTimeout(ctx, blockedAgentDirsWait)
	defer cancel()
	rules, err := m.hiddenAgentDirs(ctx)
	patterns := proto.BlockedAgentDirPatterns(rules)
	if folder == "" {
		return err != nil || len(patterns) > 0
	}
	if len(patterns) == 0 {
		return false
	}
	m.mu.Lock()
	home, real := m.info.Home, m.info.HomeReal
	m.mu.Unlock()
	return proto.DirPatternMatchedOn(folder, home, real, patterns) != ""
}

// BlocksAgentFolder is blocksFolder for the computer id, for what the manager keeps of its bots (agents.BlocksFolder).
func (d *Devices) BlocksAgentFolder(id, folder string) bool {
	m := d.machineByID(id)
	return m != nil && m.blocksFolder(context.Background(), folder)
}

// blockedBotChat: session is a chat of a bot in a blocked folder, as far as it is known here.
func (m *Machine) blockedBotChat(ctx context.Context, session string) bool {
	if session == "" || !m.blocksFolder(ctx, "") {
		return false
	}
	return slices.ContainsFunc(m.botChats.folders(session), func(folder string) bool { return folder != "" && m.blocksFolder(ctx, folder) })
}

// BlockedBotChat is blockedBotChat for the computer id, and whose chat it is, the zero bot when that is not known; folder is where the
// chat runs when that is known otherwise, as from a card.
func (d *Devices) BlockedBotChat(id, session, folder string) (proto.BotRef, bool) {
	m := d.machineByID(id)
	if m == nil {
		return proto.BotRef{}, false
	}
	return m.botChats.bot(session), m.blockedBotChat(context.Background(), session) || folder != "" && m.blocksFolder(context.Background(), folder)
}

// BlockedBotChats are all such chats of the computer id. A chat the computer lists no more is one too: its archive record or a held
// message still makes a row of it. A held message that the block ended says so itself, which counts while no list has had the chat since
// this manager runs.
func (d *Devices) BlockedBotChats(id string) (sessions []string) {
	m, ctx := d.machineByID(id), context.Background()
	if m == nil || !m.blocksFolder(ctx, "") {
		return nil
	}
	blocks := map[string]bool{"": false} // a folder has many chats
	m.botChats.each(func(session string, folders ...string) {
		if slices.ContainsFunc(folders, func(folder string) bool {
			if _, known := blocks[folder]; !known {
				blocks[folder] = m.blocksFolder(ctx, folder)
			}
			return blocks[folder]
		}) {
			sessions = append(sessions, session)
		}
	})
	for _, session := range d.heldEndedByBlock(id) {
		if m.botChats.folders(session) == nil {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

// heldEndedByBlock are the sessions of machine with a held message that heldBlock, or the refusal of a try, ended.
func (d *Devices) heldEndedByBlock(machine string) (sessions []string) {
	h, reason := &d.held, i18n.T(i18n.Default, "rpc-errors.bot_blocked")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rows[machine] {
		if r.State == db.HeldFailed && r.Error == reason {
			sessions = append(sessions, r.SessionID)
		}
	}
	return sessions
}

// refuseBlockedBot refuses a call about such a chat, before anything of it goes to the node or is kept to go later.
func (m *Machine) refuseBlockedBot(ctx context.Context, method string, params any) error {
	if !proto.RefusedForBlockedBot(method) || m.botChats.none() || !m.blocksFolder(ctx, "") {
		return nil
	}
	if slices.ContainsFunc(proto.SessionsOfCall(params), func(session string) bool { return m.blockedBotChat(ctx, session) }) {
		return proto.BotBlockedRefusal(i18n.T(i18n.From(ctx), "rpc-errors.bot_blocked"))
	}
	return nil
}

// heldBlock ends the wait of the messages held for the chats of machine's bots that are blocked now: they go neither when the
// computer is back nor when the rule is lifted, but when the owner says so (HeldRetry). One that may have arrived stays one that
// may have.
func (d *Devices) heldBlock(ctx context.Context, m *Machine) {
	h, machine := &d.held, m.cfg.ID
	h.mu.Lock()
	var waiting []heldRow
	for _, r := range h.rows[machine] {
		if r.State == db.HeldWaiting && !r.taken() {
			waiting = append(waiting, *r)
		}
	}
	h.mu.Unlock()
	st, changed := d.heldStore(), false
	for _, r := range waiting {
		if st == nil || !m.blockedBotChat(ctx, r.SessionID) {
			continue
		}
		failure, reason := db.HeldRefused, i18n.T(i18n.Default, "rpc-errors.bot_blocked")
		if r.Failure == db.HeldUnclear {
			failure, reason = db.HeldUnclear, ""
		}
		sctx, cancel := heldStoreCtx(ctx)
		ok, err := st.SettleHeldOperation(sctx, r.Seq, db.HeldWaiting, db.HeldFailed, failure, reason)
		cancel()
		if err != nil {
			d.logf("[%s] %s: a held message for a blocked bot not ended: %v", machine, r.SessionID, err)
			continue // refused when it is about to go
		}
		if !ok {
			d.heldSync(ctx, machine, r.Seq) // it went meanwhile, or the owner changed it
			continue
		}
		h.mu.Lock()
		if row := h.rowLocked(machine, r.Seq); row != nil && row.State == db.HeldWaiting {
			row.State, row.Failure, row.Error, changed = db.HeldFailed, failure, reason, true
		}
		h.mu.Unlock()
	}
	if changed {
		d.heldChanged(machine)
	}
}
