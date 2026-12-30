package orcahost

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The chats of one bot (docs/integrations/orca.md "A bot's chats", #50238): agentbot.chats lists them,
// agentbot.chat.open opens a closed one again, and agentbot.chat.start starts a new one as Orca's own New chat does for
// the bot's owner. A new chat is never an ordinary Agent started in the bot's folder.
//
// Orca keeps no request id for the owner's new chat, and one asked for twice at once is two chats. So a start is an
// operation here: whoever asks for it again meanwhile waits for the same one, one that is done answers as it did, and a
// bot's starts go to Orca one after another. An operation whose outcome is not known (Orca did not answer, or the node
// that asked is gone) is never just sent again: what the bot's chats are now, against what they were before it, tells
// whether it made one.

// BotChats answers the calls. The zero value is ready.
type BotChats struct {
	mu     sync.Mutex
	starts map[proto.ClientOpID]*botStart  // by operation id, at most botStartsMax
	lanes  map[proto.OrcaRef]chan struct{} // one start of a bot at a time holds its lane
	// offers is what the runtime last asked (offers.runtime) said of its actions.
	offers botOffers
}

// botOffers says which actions a runtime has.
type botOffers struct {
	runtime     string
	start, open bool
}

// botStart is one start: done is closed when it is over. chat is the chat it led to, else err is why there is none.
type botStart struct {
	bot  proto.OrcaRef
	at   time.Time
	done chan struct{}
	chat proto.OrcaRef
	err  error
}

const (
	// botStartsMax bounds the starts remembered; the manager remembers what came of each for longer.
	botStartsMax = 200
	// botStartTimeout bounds a start from the wait for its bot's turn to Orca's answer.
	botStartTimeout = 50 * time.Second
	// botChatListed is how long an opened or started chat may take to be listed as a session, and botChatLook how often
	// that is looked at.
	botChatListed = 10 * time.Second
	botChatLook   = 100 * time.Millisecond
)

// Handle answers one of the calls. b is the running bridge, which lists Orca's chats as sessions: without one there is
// nowhere to open a chat, and every call is refused. rows are the sessions the node lists (nil: none).
func (s *BotChats) Handle(ctx context.Context, method string, raw json.RawMessage, c *orcart.Client, b *Bridge, rows iter.Seq[proto.Session]) (any, error) {
	var req proto.OrcaBotChatRequest
	if err := json.Unmarshal(raw, &req); err != nil || !validBotRef(string(req.BotID)) {
		return nil, agentBotRPCError("invalid", "invalid bot chat request")
	}
	if b == nil {
		return nil, agentBotRPCError("unsupported", "the computer lists no Orca chats")
	}
	switch method {
	case "agentbot.chats":
		return s.list(ctx, c, req.BotID, b.sessions(), rows)
	case "agentbot.chat.open":
		if !validBotRef(string(req.ChatID)) {
			return nil, agentBotRPCError("invalid", "invalid bot chat request")
		}
		chat, err := c.OpenBotChat(ctx, req.BotID, req.ChatID)
		if err != nil {
			return nil, botChatError(err)
		}
		return b.showChat(ctx, req.ChatID, chat)
	case "agentbot.chat.start":
		if req.OperationID == "" || len(req.OperationID) > 200 {
			return nil, agentBotRPCError("invalid", "invalid bot chat request")
		}
		chat, err := s.start(ctx, c, req)
		if err != nil {
			return nil, err
		}
		b.bots.noteStarted(req.BotID, string(chat))
		return b.showChat(ctx, chat, chat)
	}
	return nil, agentBotRPCError("invalid", "unsupported bot method")
}

// list is the bot's chats: Orca's, with the sessions the computer lists them under (sessions: Orca session → Persona
// session), and the runs the bot started by itself, which Orca leaves out and the node lists as its sessions (rows).
func (s *BotChats) list(ctx context.Context, c *orcart.Client, bot proto.OrcaRef, sessions map[string]string, rows iter.Seq[proto.Session]) (*proto.OrcaBotChats, error) {
	chats, err := c.AllBotChats(ctx, bot)
	if err != nil {
		return nil, botChatError(err)
	}
	offers := s.offered(ctx, c)
	own := map[string]bool{}
	for i := range chats {
		chat := &chats[i]
		chat.SessionID = wireids.SessionID(sessions[string(chat.ChatID)])
		chat.CanOpen = chat.Closed && offers.open
		own[string(chat.SessionID)] = true
	}
	if rows != nil {
		for row := range rows {
			if ref := row.Bot(); ref == nil || proto.OrcaRef(ref.ID) != bot || ref.Home || row.IsSubagent || own[row.SessionID] {
				continue
			}
			chats = append(chats, proto.OrcaBotChat{ChatID: proto.OrcaRef(row.SessionID), SessionID: wireids.SessionID(row.SessionID),
				Title: row.Title, Automatic: true, LastActiveMs: row.UpdatedAt.UnixMilli()})
		}
	}
	slices.SortFunc(chats, func(a, b proto.OrcaBotChat) int {
		if a.Home != b.Home {
			if a.Home {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.LastActiveMs, a.LastActiveMs), cmp.Compare(a.ChatID, b.ChatID))
	})
	return &proto.OrcaBotChats{BotID: bot, CanCreate: offers.start, Chats: chats}, nil
}

// offered are the actions the running Orca has, asked once for each runtime; none while it does not say.
func (s *BotChats) offered(ctx context.Context, c *orcart.Client) botOffers {
	id := c.RuntimeID()
	s.mu.Lock()
	known := s.offers
	s.mu.Unlock()
	if id != "" && known.runtime == id {
		return known
	}
	start, open, err := c.BotChatActions(ctx)
	if err != nil {
		return botOffers{}
	}
	now := botOffers{runtime: c.RuntimeID(), start: start, open: open}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.offers = now
	return now
}

// start is req's operation: the chat it led to. It goes on when the one asking goes away, so that asking again finds how
// it ended.
func (s *BotChats) start(ctx context.Context, c *orcart.Client, req proto.OrcaBotChatRequest) (proto.OrcaRef, error) {
	s.mu.Lock()
	op, asked := s.starts[req.OperationID]
	if asked && op.bot != req.BotID {
		s.mu.Unlock()
		return "", agentBotRPCError("conflict", "the operation is another bot's")
	}
	if asked && op.over() && op.chat == "" {
		req.Retry = req.Retry || agentBotErrorIs(op.err, "unknown")
		asked = false // it made none, or that is not known: this ask finds out
	}
	if !asked {
		op = &botStart{bot: req.BotID, at: time.Now(), done: make(chan struct{})}
		if s.starts == nil {
			s.starts = map[proto.ClientOpID]*botStart{}
		}
		s.starts[req.OperationID] = op
		s.prune()
		lane := s.lane(req.BotID)
		go func() {
			defer close(op.done)
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), botStartTimeout)
			defer cancel()
			select {
			case lane <- struct{}{}:
				defer func() { <-lane }()
				op.chat, op.err = s.startOnce(ctx, c, req)
			case <-ctx.Done():
				op.err = agentBotRPCError("unknown", "the bot's other new chats are not there yet")
			}
		}()
	}
	s.mu.Unlock()
	select {
	case <-op.done:
		return op.chat, op.err
	case <-ctx.Done():
		return "", agentBotRPCError("unknown", "the new chat is not there yet")
	}
}

// startOnce asks Orca for the chat, unless an earlier ask for the same operation may have made it: when nobody has written
// in any chat the bot did not have before then, the newest of them is it. One that somebody has written in may be it as
// well, or one of another ask or of the owner's in Orca; that is not guessed, and nothing is made.
func (s *BotChats) startOnce(ctx context.Context, c *orcart.Client, req proto.OrcaBotChatRequest) (proto.OrcaRef, error) {
	if req.Retry {
		chats, err := c.AllBotChats(ctx, req.BotID)
		if err != nil {
			return "", agentBotRPCError("unknown", "it is not known whether the chat was made")
		}
		chats = slices.DeleteFunc(chats, func(chat proto.OrcaBotChat) bool {
			return chat.Home || chat.Empty && chat.Closed || slices.Contains(req.Known, chat.ChatID)
		})
		slices.SortFunc(chats, func(a, b proto.OrcaBotChat) int {
			return cmp.Or(cmp.Compare(b.LastActiveMs, a.LastActiveMs), cmp.Compare(a.ChatID, b.ChatID))
		})
		if slices.ContainsFunc(chats, func(chat proto.OrcaBotChat) bool { return !chat.Empty }) {
			return "", agentBotRPCError("unresolved", "the chat may be one of the bot's newest")
		}
		if len(chats) > 0 {
			return chats[0].ChatID, nil
		}
	}
	chat, err := c.StartBotChat(ctx, req.BotID)
	if err != nil {
		return "", botChatError(err)
	}
	return chat, nil
}

// lane is where bot's starts queue. Callers hold mu.
func (s *BotChats) lane(bot proto.OrcaRef) chan struct{} {
	if s.lanes == nil {
		s.lanes = map[proto.OrcaRef]chan struct{}{}
	}
	if s.lanes[bot] == nil {
		s.lanes[bot] = make(chan struct{}, 1)
	}
	return s.lanes[bot]
}

// prune drops the oldest starts that are over beyond botStartsMax. Callers hold mu.
func (s *BotChats) prune() {
	if len(s.starts) <= botStartsMax {
		return
	}
	over := slices.DeleteFunc(slices.Collect(maps.Keys(s.starts)), func(id proto.ClientOpID) bool { return !s.starts[id].over() })
	slices.SortFunc(over, func(a, b proto.ClientOpID) int {
		return cmp.Or(s.starts[a].at.Compare(s.starts[b].at), cmp.Compare(a, b))
	})
	for _, id := range over[:min(len(over), len(s.starts)-botStartsMax)] {
		delete(s.starts, id)
	}
}

func (op *botStart) over() bool {
	select {
	case <-op.done:
		return true
	default:
		return false
	}
}

// botChatError is why Orca did not open or start a chat. What it turned down, and what never reached it, did nothing; of
// anything else that is not known.
func botChatError(err error) error {
	switch {
	case orcart.IsCode(err, "bot_not_found"):
		return agentBotRPCError("not_found", "bot is not on this computer")
	case orcaNoMethod(err):
		return agentBotRPCError("unsupported", "this Orca does not have it")
	case errors.Is(err, orcart.ErrNotRunning), errors.Is(err, orcart.ErrIncompatible):
		return agentBotRPCError("unavailable", "bot runtime is unavailable")
	case orcart.IsCode(err, "invalid_argument"): // "<bot> has no chat <id>"
		return agentBotRPCError("not_found", "the bot has no such chat")
	case orcart.Refused(err):
		return agentBotRPCError("refused", "bot runtime refused it")
	}
	return agentBotRPCError("unknown", "bot runtime did not answer")
}

// sessions are the chats the bridge lists now, open and closed, Orca session → Persona session.
func (b *Bridge) sessions() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]string, len(b.orcaOf))
	for persona, orca := range b.orcaOf {
		out[orca] = persona
	}
	return out
}

// showChat is the answer for chat, a chat of a bot's that Orca has just opened as the Orca session orca: it is listed at once,
// not at the bridge's next looks at the tabs and the bots, as an open chat of the bot's own, so that it does not first
// fold under the Home Chat like a run.
func (b *Bridge) showChat(ctx context.Context, chat, orca proto.OrcaRef) (*proto.OrcaBotChatOpened, error) {
	ctx, cancel := context.WithTimeout(ctx, botChatListed)
	defer cancel()
	b.bots.mu.Lock()
	if b.bots.own == nil {
		b.bots.own = map[string]time.Time{}
	}
	b.bots.own[string(orca)] = b.now()
	b.bots.mu.Unlock()
	for {
		session, owned := b.listsBotChat(string(orca))
		if session != "" && owned {
			return &proto.OrcaBotChatOpened{ChatID: chat, SessionID: wireids.SessionID(session)}, nil
		}
		b.refreshNow()
		select {
		case <-ctx.Done():
			if session == "" {
				return nil, agentBotRPCError("unlisted", "the chat is open in Orca and not listed yet")
			}
			return &proto.OrcaBotChatOpened{ChatID: chat, SessionID: wireids.SessionID(session)}, nil
		case <-time.After(botChatLook):
		}
	}
}

// listsBotChat is the session the open chat orca is listed under, "" while it is not, and whether it is kept apart as one
// of a bot's own chats, which waits for the bots to be read once. What is missing is read at the next refresh.
func (b *Bridge) listsBotChat(orca string) (session string, owned bool) {
	b.mu.Lock()
	for persona, listed := range b.orcaOf {
		if listed == orca && !b.closed[persona] {
			session = persona
		}
	}
	if session == "" {
		b.tabsAt = time.Time{} // a chat with no turn yet is among the tabs alone
	}
	b.mu.Unlock()
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	owned = b.bots.homes != nil && b.bots.homes.keep[session]
	if session != "" && !owned {
		b.bots.at = time.Time{}
	}
	return session, owned
}
