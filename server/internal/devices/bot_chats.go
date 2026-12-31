package devices

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Which sessions of a computer are chats of a bot's, and where they and the bots work: what the folder rules are held against for a
// chat that no list has now (bot_blocked.go). The computer's lists say it, and it is kept, since a manager that starts while a bot is
// blocked gets no list with its chats. Of a session from before this was kept the computer is asked (LearnBotChats). Nothing here goes by a
// title, a name or the folder of a session that nobody has said it of.

// botChatsKept bounds the chats kept of a computer's bots: those seen last stay.
const botChatsKept = 4096

// botChatSeenEvery is how exactly it is kept when a chat was seen: no list is written down for that alone more often.
const botChatSeenEvery = 7 * 24 * time.Hour

// botChatsAgain is how long the store, or the computer, is not asked again after it did not answer.
const botChatsAgain = 30 * time.Second

func botChatsKey(machine string) string { return "bot_chats/" + machine }

// botChat is a chat of a bot's, the folder it works in and when a list had it.
type botChat struct {
	Bot    proto.BotRef `json:"bot"`
	Folder string       `json:"folder,omitempty"`
	Seen   time.Time    `json:"seen"`
}

// botChatBook is what is kept: the chats by Persona session, and where each bot's Home Chat works.
type botChatBook struct {
	Chats map[string]botChat     `json:"chats"`
	Homes map[proto.BotID]string `json:"homes,omitempty"`
}

// botChats is a computer's book, as read and as its lists have changed it since.
type botChats struct {
	mu   sync.Mutex
	book botChatBook
	// read: what was kept is in book. readAgain is when a store that did not answer is asked again.
	read      bool
	readAgain time.Time
	// changed: book has what the store does not. writing: a goroutine writes it.
	changed, writing bool
	// asked is the connection on which the computer was asked (LearnBotChats), and askAgain when it is asked again after no answer.
	asked    *rpc.Peer
	askAgain time.Time
}

// put notes chat for session, and home as its bot's folder; one with neither anything new nor long unseen changes nothing. c.mu is held.
func (c *botChats) put(session string, chat botChat, home string) {
	if c.book.Chats == nil {
		c.book.Chats = map[string]botChat{}
	}
	if c.book.Homes == nil {
		c.book.Homes = map[proto.BotID]string{}
	}
	was, known := c.book.Chats[session]
	if chat.Folder == "" {
		chat.Folder = was.Folder
	}
	if !known || was.Bot != chat.Bot || was.Folder != chat.Folder || chat.Seen.Sub(was.Seen) >= botChatSeenEvery {
		c.book.Chats[session], c.changed = chat, true
	}
	if home != "" && c.book.Homes[chat.Bot.ID] != home {
		c.book.Homes[chat.Bot.ID], c.changed = home, true
	}
	if len(c.book.Chats) > botChatsKept {
		old := slices.MinFunc(slices.Collect(maps.Keys(c.book.Chats)), func(a, b string) int { return c.book.Chats[a].Seen.Compare(c.book.Chats[b].Seen) })
		delete(c.book.Chats, old)
	}
}

// folders are where session's chat and its bot live; none when it is not known as a bot's.
func (c *botChats) folders(session string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	chat, ok := c.book.Chats[session]
	if !ok {
		return nil
	}
	return []string{chat.Folder, c.book.Homes[chat.Bot.ID]}
}

// each tells f every chat with its folders.
func (c *botChats) each(f func(session string, folders ...string)) {
	c.mu.Lock()
	chats, homes := maps.Clone(c.book.Chats), maps.Clone(c.book.Homes)
	c.mu.Unlock()
	for session, chat := range chats {
		f(session, chat.Folder, homes[chat.Bot.ID])
	}
}

// bot is whose chat session is; the zero one when it is not known as a bot's.
func (c *botChats) bot(session string) proto.BotRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.book.Chats[session].Bot
}

// noteBotChats takes the bots' chats out of a list of the computer's sessions.
func (m *Machine) noteBotChats(list []proto.Session) {
	c, now := &m.botChats, time.Now().UTC().Truncate(time.Second)
	c.mu.Lock()
	for i := range list {
		if bot := list[i].Bot(); bot != nil && bot.ID != "" {
			home := ""
			if bot.Home {
				home = list[i].Cwd
			}
			c.put(list[i].SessionID, botChat{Bot: *bot, Folder: list[i].Cwd, Seen: now}, home)
		}
	}
	changed := c.changed
	c.mu.Unlock()
	if changed {
		m.keepBotChats()
	}
}

// knownBotChats is the computer's book with what was kept of it. What a list has said since stands. A store that does not answer leaves
// what the lists have said.
func (m *Machine) knownBotChats(ctx context.Context) *botChats {
	c := &m.botChats
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read || time.Now().Before(c.readAgain) {
		return c
	}
	var kept botChatBook
	if st := m.d.opts.Store; st != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), blockedAgentDirsWait)
		defer cancel()
		if _, err := st.Setting(ctx, botChatsKey(m.cfg.ID), &kept); err != nil {
			c.readAgain = time.Now().Add(botChatsAgain)
			m.d.logf("[%s] the bots' chats: %v", m.cfg.ID, err)
			return c
		}
	}
	since := c.book
	c.book, c.read = kept, true
	for session, chat := range since.Chats {
		c.put(session, chat, since.Homes[chat.Bot.ID])
	}
	return c
}

// keepBotChats writes the book down, off the caller's goroutine, one write at a time. What cannot be written is with the next change.
func (m *Machine) keepBotChats() {
	st, c := m.d.opts.Store, &m.botChats
	c.mu.Lock()
	busy := c.writing || st == nil
	c.writing = c.writing || !busy
	c.mu.Unlock()
	if busy {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), heldStoreWait)
		defer cancel()
		for {
			m.knownBotChats(ctx)
			c.mu.Lock()
			if !c.read || !c.changed || ctx.Err() != nil {
				c.writing = false
				c.mu.Unlock()
				return
			}
			book := botChatBook{maps.Clone(c.book.Chats), maps.Clone(c.book.Homes)}
			c.changed = false
			c.mu.Unlock()
			if err := st.PutSetting(ctx, botChatsKey(m.cfg.ID), book); err != nil {
				c.mu.Lock()
				c.changed, c.writing = true, false
				c.mu.Unlock()
				m.d.logf("[%s] the bots' chats are not kept: %v", m.cfg.ID, err)
				return
			}
		}
	}()
}

// LearnBotChats asks the computer id, while a folder is blocked there, whose chats the sessions are that something is kept of here and that
// no list has been noted of: kept names those with an archive record, and those with a held message are added. It is asked once on each
// connection, and again after a while when it does not answer, as an older one does not. The rows are told anew when it knows of one.
func (d *Devices) LearnBotChats(id string, kept func() []string) {
	m, ctx := d.machineByID(id), context.Background()
	if m == nil || !m.blocksFolder(ctx, "") {
		return
	}
	m.mu.Lock()
	peer := m.peer
	m.mu.Unlock()
	if c := m.knownBotChats(ctx); c.asks(peer, time.Now()) {
		go func() {
			if !m.askBotChats(ctx, kept) {
				c.unanswered(time.Now())
			}
		}()
	}
}

// asks reports whether the computer is asked now, on connection peer, and that it was is noted then.
func (c *botChats) asks(peer *rpc.Peer, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if peer == nil || !c.read || c.asked == peer || now.Before(c.askAgain) {
		return false
	}
	c.asked = peer
	return true
}

func (c *botChats) unanswered(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked, c.askAgain = nil, now.Add(botChatsAgain)
}

// askBotChats is LearnBotChats' question; false when the computer has not answered.
func (m *Machine) askBotChats(ctx context.Context, kept func() []string) bool {
	ctx, cancel := context.WithTimeout(ctx, botChatsAgain)
	defer cancel()
	m.d.heldLoad(ctx) // a manager that has just started
	c, asked := &m.botChats, map[string]bool{}
	var req proto.SessionsBotsRequest
	for _, session := range append(kept(), m.d.heldSessions(m.cfg.ID)...) {
		if !asked[session] && c.bot(session) == (proto.BotRef{}) {
			asked[session], req.Sessions = true, append(req.Sessions, wireids.SessionID(session))
		}
	}
	if len(req.Sessions) == 0 {
		return true
	}
	var got proto.SessionsBots
	if m.call(ctx, proto.MethodSessionsBots, req, &got) != nil {
		return false
	}
	now, learned := time.Now().UTC().Truncate(time.Second), false
	c.mu.Lock()
	for _, chat := range got.Chats {
		if session := chat.SessionID.String(); asked[session] && chat.Bot.ID != "" {
			c.put(session, botChat{Bot: chat.Bot, Folder: chat.Folder, Seen: now}, chat.Home)
			learned = true
		}
	}
	c.mu.Unlock()
	if learned {
		m.keepBotChats()
		if f := m.d.opts.HiddenAgentDirsChanged; f != nil {
			f(m.cfg.ID)
		}
	}
	return true
}

// heldSessions are the sessions of machine with a message that is held here.
func (d *Devices) heldSessions(machine string) (sessions []string) {
	h := &d.held
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.rows[machine] {
		sessions = append(sessions, r.SessionID)
	}
	return sessions
}
