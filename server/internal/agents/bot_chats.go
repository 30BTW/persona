package agents

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The chats of an Orca bot (docs/integrations/orca.md "A bot's chats", #50238): listing them, opening a closed one again
// and starting a new one, as the bot's owner. The bot's computer does it (orcahost/botchats.go); what came of a new chat
// is kept here, so that the same request, however often it comes, on whatever way its answer was lost, is one chat.

// The codes of what these calls refuse with (Error.Code).
const (
	// BotChatConflict: the clientId was used for another bot's chat, or the row is another bot's by now.
	BotChatConflict = "bot_chat_conflict"
	// BotChatUnresolved: an earlier try may have made the chat, and which one it is cannot be told. Nothing was made.
	BotChatUnresolved = "bot_chat_unresolved"
	// BotChatUnsupported: the bot, its computer or its Orca does not offer it, or has no such chat.
	BotChatUnsupported = "bot_chat_unsupported"
	// BotChatUnavailable: it did not work, or that is not known. The same request may be tried again.
	BotChatUnavailable = "bot_chat_unavailable"
)

// How long the calls take at the most. An app hears within botChatAnswer, whatever becomes of its chat, so that one that
// waits a minute never gives up on an answer that is still to come. A start goes on for as long as it takes: reading the
// chats, then the computer's turn for that bot, Orca's answer and the list (orcahost: 50 s, 10 s and 3 s).
const (
	botChatsTimeout = 20 * time.Second
	botChatAnswer   = 50 * time.Second
	botChatStarting = 65 * time.Second
)

func botChatFail(status int, code, msg string) error {
	return &Error{Status: status, Msg: "agents: " + msg, code: code}
}

// ErrorCode is the code of a refusal that has one, "" for any other error.
func ErrorCode(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.code
	}
	return ""
}

// botOf is the source of session id when it is a bot whose chats can be read now.
func (s *Service) botOf(id string) (*BotSource, error) {
	src, key, err := s.source(id)
	if err != nil {
		return nil, err
	}
	bot, ok := src.(*BotSource)
	if !ok || key != BotSessionKey {
		return nil, botChatFail(http.StatusNotFound, BotChatUnsupported, "the session has no chats of its own")
	}
	if err := bot.refused(); err != nil {
		return nil, err
	}
	if row, known := bot.row(); !known || !row.Bot.ChatsAvailable {
		return nil, botChatFail(http.StatusNotFound, BotChatUnsupported, "the bot's chats cannot be read now")
	}
	return bot, nil
}

// BotChats are the chats of the bot session id is. mayStart: the one asking may start a new one.
func (s *Service) BotChats(ctx context.Context, id string, mayStart bool) (*proto.SessionBotChats, error) {
	bot, err := s.botOf(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, botChatsTimeout)
	defer cancel()
	chats, err := bot.chats(ctx, "")
	if err != nil {
		return nil, err
	}
	chats.Chats = slices.DeleteFunc(chats.Chats, func(c proto.OrcaBotChat) bool { return bot.keepsOut(c.SessionID) })
	shown := chats.Chats[:min(len(chats.Chats), proto.SessionBotChatsMax)]
	out := &proto.SessionBotChats{MachineID: wireids.MachineID(bot.reg.MachineID), BotID: proto.OrcaRef(bot.reg.BotID),
		CanCreate: chats.CanCreate && mayStart, Chats: make([]proto.SessionBotChat, 0, len(shown))}
	for _, c := range shown {
		out.Chats = append(out.Chats, proto.SessionBotChat{ChatID: c.ChatID, SessionID: c.SessionID, Title: botLine(c.Title), Home: c.Home,
			Automatic: c.Automatic, Closed: c.Closed, CanOpen: c.CanOpen, LastActiveMs: c.LastActiveMs})
	}
	return out, nil
}

// OpenBotChat opens the chat req names, a closed one again, and answers the session it is listed under.
func (s *Service) OpenBotChat(ctx context.Context, id string, req proto.SessionBotChatRequest) (*proto.SessionBotChatReceipt, error) {
	bot, err := s.botOf(id)
	if err != nil {
		return nil, err
	}
	if err := bot.isTarget(req); err != nil {
		return nil, err
	}
	if req.ChatID == "" || len(req.ChatID) > 200 {
		return nil, fail(http.StatusBadRequest, "agents: chatId is required")
	}
	return bot.openChat(ctx, req.ChatID)
}

// StartBotChat starts a new chat of the bot for the user. The clientId is the request: asking again with it, at the same
// time or after the answer was lost, on a manager started again too, answers with the one chat it made. It goes on when
// the app asking goes away, or when it takes longer than an app is kept waiting (botChatAnswer): asking again joins it.
//
// What the request led to is looked up before the bot is. A bot that cannot be reached now says nothing of an earlier
// try: a request that has its chat gets it, and one whose outcome is not known hears just that (BotChatUnavailable), not
// that there is no such bot.
func (s *Service) StartBotChat(ctx context.Context, id string, req proto.SessionBotChatRequest) (*proto.SessionBotChatReceipt, error) {
	clientID := strings.ToLower(string(req.ClientID))
	if !uuidRe.MatchString(clientID) {
		return nil, fail(http.StatusBadRequest, "agents: clientId must be a UUID")
	}
	if req.MachineID == "" || req.BotID == "" {
		return nil, fail(http.StatusBadRequest, "agents: machineId and botId are required")
	}
	if src, _, err := s.source(id); err == nil && refusedSource(src) != nil {
		return nil, errBotBlocked // whatever an earlier try led to
	}
	return s.starts.start(ctx, botChatTarget{row: id, machine: req.MachineID, bot: req.BotID}, proto.ClientOpID(clientID), func() (*BotSource, error) {
		bot, err := s.botOf(id)
		if err != nil {
			return nil, err
		}
		return bot, bot.isTarget(req)
	})
}

// isTarget refuses a request for another bot than the row's: the client shows one that is gone, or mixed two up.
func (s *BotSource) isTarget(req proto.SessionBotChatRequest) error {
	if req.MachineID == "" || req.BotID == "" {
		return fail(http.StatusBadRequest, "agents: machineId and botId are required")
	}
	if string(req.MachineID) != s.reg.MachineID || string(req.BotID) != s.reg.BotID {
		return botChatFail(http.StatusConflict, BotChatConflict, "the session is another bot's")
	}
	return nil
}

// botChatTarget is the bot a request is for: the row it was made on, and the computer and the bot it named.
type botChatTarget struct {
	row     string
	machine wireids.MachineID
	bot     proto.OrcaRef
}

func (t botChatTarget) receipt(chat proto.OrcaRef, session wireids.SessionID) (*proto.SessionBotChatReceipt, error) {
	if chat == "" || session == "" {
		return nil, botChatFail(http.StatusBadGateway, BotChatUnavailable, "the bot's computer named no chat")
	}
	return &proto.SessionBotChatReceipt{MachineID: t.machine, BotID: t.bot, ChatID: chat, SessionID: session}, nil
}

// chats are the bot's chats, for the list or for start, the request that starts another ("": none).
func (s *BotSource) chats(ctx context.Context, start proto.ClientOpID) (*proto.OrcaBotChats, error) {
	var out proto.OrcaBotChats
	if err := s.chatCall(ctx, "agentbot.chats", proto.OrcaBotChatRequest{BotID: proto.OrcaRef(s.reg.BotID), OperationID: start}, &out); err != nil {
		return nil, botChatCallError(err)
	}
	return &out, nil
}

func (s *BotSource) openChat(ctx context.Context, chat proto.OrcaRef) (*proto.SessionBotChatReceipt, error) {
	ctx, cancel := context.WithTimeout(ctx, botChatAnswer)
	defer cancel()
	var opened proto.OrcaBotChatOpened
	if err := s.chatCall(ctx, "agentbot.chat.open", proto.OrcaBotChatRequest{BotID: proto.OrcaRef(s.reg.BotID), ChatID: chat}, &opened); err != nil {
		return nil, botChatCallError(err)
	}
	return botChatTarget{machine: wireids.MachineID(s.reg.MachineID), bot: proto.OrcaRef(s.reg.BotID)}.receipt(chat, opened.SessionID)
}

// chatCall is one call to the bot's computer, its error as it came.
func (s *BotSource) chatCall(ctx context.Context, method string, req proto.OrcaBotChatRequest, out any) error {
	if s.caller == nil {
		return &rpc.Error{Code: "unavailable", Message: "bot is unavailable"}
	}
	return s.caller.CallBot(ctx, s.reg.MachineID, method, req, out)
}

// botChatCallError is what a client is told of a failed call.
func botChatCallError(err error) error {
	var re *rpc.Error
	code := ""
	if errors.As(err, &re) {
		code = re.Code
	}
	switch code {
	case proto.CodeBotBlocked:
		return errBotBlocked
	case "not_found", "unsupported":
		return botChatFail(http.StatusNotFound, BotChatUnsupported, "the bot's computer does not have it")
	case "invalid":
		return fail(http.StatusBadRequest, "agents: invalid bot request")
	case "conflict":
		return botChatFail(http.StatusConflict, BotChatConflict, "the request is another bot's")
	case "unresolved":
		return botChatFail(http.StatusConflict, BotChatUnresolved, "the chat may be there already: see the bot's newest chats")
	}
	return botChatFail(http.StatusBadGateway, BotChatUnavailable, "the bot's computer did not do it; try again with the same clientId")
}

// errBotChatUndecided answers a request that was tried before, while nothing can be found out about that try.
var errBotChatUndecided = botChatFail(http.StatusBadGateway, BotChatUnavailable, "the bot cannot be reached, and it is not known whether its chat was made; try again with the same clientId")

// madeNothing: the computer said that the start did nothing, so the next try begins anew. Of any other error (no answer,
// the connection gone) that is not known.
func madeNothing(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && slices.Contains([]string{"not_found", "unsupported", "invalid", "refused", "unavailable", proto.CodeBotBlocked}, re.Code)
}

// botChatStart is one new chat asked for: by which request, of which bot, and the chat and session it led to once that
// is known. Until then Known are the chats the bot had before it was first asked for. It holds no words of the user's.
type botChatStart struct {
	Row       string            `json:"row"`
	MachineID wireids.MachineID `json:"machine_id"`
	BotID     proto.OrcaRef     `json:"bot_id"`
	Known     []proto.OrcaRef   `json:"known,omitempty"`
	ChatID    proto.OrcaRef     `json:"chat_id,omitempty"`
	SessionID wireids.SessionID `json:"session_id,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

func (r botChatStart) target() botChatTarget { return botChatTarget{r.Row, r.MachineID, r.BotID} }

const (
	botChatStartsKey = "agents.bot.chat_starts"
	botChatStartsMax = 500
)

// botChatStartBook keeps the starts by clientId, and the ones under way.
type botChatStartBook struct {
	mu      sync.Mutex
	kv      KV
	loaded  bool
	rows    map[proto.ClientOpID]botChatStart
	flights map[proto.ClientOpID]*botChatFlight
	now     func() time.Time // tests; nil is time.Now
}

// botChatFlight is a start under way: done is closed when receipt or err stands.
type botChatFlight struct {
	target  botChatTarget
	done    chan struct{}
	receipt *proto.SessionBotChatReceipt
	err     error
}

// start is the request clientID for target; reach is the bot when it can be asked now, else why it cannot.
func (b *botChatStartBook) start(ctx context.Context, target botChatTarget, clientID proto.ClientOpID, reach func() (*BotSource, error)) (*proto.SessionBotChatReceipt, error) {
	b.mu.Lock()
	flight := b.flights[clientID]
	if flight == nil {
		flight = &botChatFlight{target: target, done: make(chan struct{})}
		if b.flights == nil {
			b.flights = map[proto.ClientOpID]*botChatFlight{}
		}
		b.flights[clientID] = flight
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), botChatsTimeout+botChatStarting)
			defer cancel()
			flight.receipt, flight.err = b.run(ctx, target, clientID, reach)
			b.mu.Lock()
			delete(b.flights, clientID)
			b.mu.Unlock()
			close(flight.done)
		}()
	}
	b.mu.Unlock()
	if flight.target != target {
		return nil, botChatFail(http.StatusConflict, BotChatConflict, "clientId was already used for another bot")
	}
	waits, cancel := context.WithTimeout(ctx, botChatAnswer) // not ctx again: the start reads that one meanwhile (#50659)
	defer cancel()
	select {
	case <-flight.done:
		return flight.receipt, flight.err
	case <-waits.Done():
		return nil, botChatFail(http.StatusBadGateway, BotChatUnavailable, "the new chat is not there yet; try again with the same clientId")
	}
}

// run is one try of the start clientID. What is about to be asked for is stored first: when it is not known what came of
// it, the next try knows which chats the bot had before.
func (b *botChatStartBook) run(ctx context.Context, target botChatTarget, clientID proto.ClientOpID, reach func() (*BotSource, error)) (*proto.SessionBotChatReceipt, error) {
	row, tried, err := b.get(ctx, clientID)
	switch {
	case err != nil:
		return nil, err
	case tried && row.target() != target:
		return nil, botChatFail(http.StatusConflict, BotChatConflict, "clientId was already used for another bot")
	case row.ChatID != "":
		return target.receipt(row.ChatID, row.SessionID)
	}
	bot, err := reach()
	switch {
	case errors.Is(err, errBotBlocked):
		return nil, err // blocked meanwhile, which says nothing of an earlier try
	case err != nil && tried:
		return nil, errBotChatUndecided
	case err != nil:
		return nil, err
	case !tried:
		chats, err := bot.chats(ctx, clientID)
		if err != nil {
			return nil, err
		}
		if !chats.CanCreate {
			return nil, botChatFail(http.StatusNotFound, BotChatUnsupported, "the bot's computer does not start its chats")
		}
		row = botChatStart{Row: target.row, MachineID: target.machine, BotID: target.bot, CreatedAt: b.clock()}
		for _, c := range chats.Chats {
			row.Known = append(row.Known, c.ChatID)
		}
		if err := b.put(ctx, clientID, &row); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, botChatStarting)
	defer cancel()
	var opened proto.OrcaBotChatOpened
	err = bot.chatCall(ctx, "agentbot.chat.start", proto.OrcaBotChatRequest{BotID: proto.OrcaRef(bot.reg.BotID), OperationID: clientID,
		Known: append(slices.Clone(row.Known), b.madeFor(target, clientID)...), Retry: tried}, &opened)
	if err != nil {
		switch nothing := madeNothing(err); {
		case nothing && tried && botChatCallError(err) == errBotBlocked:
			return nil, errBotBlocked
		case nothing && tried: // now; of the try before that says nothing
			return nil, errBotChatUndecided
		case nothing:
			_ = b.put(ctx, clientID, nil) // else the next try only looks first
		}
		return nil, botChatCallError(err)
	}
	receipt, err := target.receipt(opened.ChatID, opened.SessionID)
	if err != nil {
		return nil, err
	}
	row.Known, row.ChatID, row.SessionID = nil, opened.ChatID, opened.SessionID
	_ = b.put(ctx, clientID, &row) // the chat is there: one that could not be kept is found again by the next try
	return receipt, nil
}

func (b *botChatStartBook) clock() time.Time {
	if b.now != nil {
		return b.now().UTC()
	}
	return time.Now().UTC()
}

// madeFor are the chats other requests made of the bot: none of them is clientID's.
func (b *botChatStartBook) madeFor(target botChatTarget, clientID proto.ClientOpID) []proto.OrcaRef {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.OrcaRef
	for id, row := range b.rows {
		if id != clientID && row.ChatID != "" && row.MachineID == target.machine && row.BotID == target.bot {
			out = append(out, row.ChatID)
		}
	}
	slices.Sort(out)
	return out
}

func (b *botChatStartBook) get(ctx context.Context, clientID proto.ClientOpID) (botChatStart, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		saved := map[proto.ClientOpID]botChatStart{}
		if b.kv != nil {
			if _, err := b.kv.Setting(ctx, botChatStartsKey, &saved); err != nil {
				return botChatStart{}, false, botChatFail(http.StatusBadGateway, BotChatUnavailable, "could not read the bot chats asked for")
			}
		}
		if saved == nil {
			saved = map[proto.ClientOpID]botChatStart{}
		}
		b.rows, b.loaded = saved, true
	}
	row, ok := b.rows[clientID]
	return row, ok, nil
}

// put stores row under clientID, or drops what is there (nil), and forgets the oldest beyond botChatStartsMax.
func (b *botChatStartBook) put(ctx context.Context, clientID proto.ClientOpID, row *botChatStart) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := maps.Clone(b.rows)
	if row == nil {
		delete(next, clientID)
	} else {
		next[clientID] = *row
	}
	if over := len(next) - botChatStartsMax; over > 0 {
		ids := slices.Collect(maps.Keys(next))
		slices.SortFunc(ids, func(x, y proto.ClientOpID) int {
			if c := next[x].CreatedAt.Compare(next[y].CreatedAt); c != 0 {
				return c
			}
			return cmp.Compare(x, y)
		})
		for _, id := range ids[:over] {
			delete(next, id)
		}
	}
	if b.kv != nil {
		if err := b.kv.PutSetting(ctx, botChatStartsKey, next); err != nil {
			return botChatFail(http.StatusBadGateway, BotChatUnavailable, "could not keep the bot chat asked for")
		}
	}
	b.rows = next
	return nil
}
