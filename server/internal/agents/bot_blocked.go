package agents

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A bot whose folder a rule of its computer's blocks is handled in Orca alone (#51007, docs/protocol/protocol.md "A bot in a
// blocked folder"): its row stays and says so, and nothing is read, opened, started or sent for it. It is refused here before
// anything of the request is looked up or kept, and by the computer again, which may know better or have learned of the rule since.

// BlocksFolder: a rule of machine's Agent folders blocks folder. While the rules cannot be read, or it is not known where the bot
// lives, that is not known either, and false. With folder "" it says whether any folder may be blocked, true while they cannot be read.
type BlocksFolder func(machine, folder string) bool

// errBotBlocked refuses what a bot in a blocked folder is asked for.
var errBotBlocked = &Error{Status: http.StatusForbidden, Msg: "agents: the bot is handled in Orca only", code: proto.CodeBotBlocked,
	cause: i18n.Err("rpc-errors.bot_blocked")}

// Text is the error in language l, for one that a client shows.
func (e *Error) Text(l i18n.Lang) string {
	if words, ok := e.cause.(interface{ Text(i18n.Lang) string }); ok {
		return words.Text(l)
	}
	return e.Msg
}

// heldChat is whose Home Chat an Orca session is and where it runs: an endpoint may bind that instead of the bot.
type heldChat struct {
	bot     proto.OrcaRef
	folder  string
	blocked bool
}

// blocksBot: a bot of machine's that lives in folder is blocked. said is what its computer said when it was read last, which holds,
// as the computer follows links that nobody can from here, for as long as any rule there blocks something.
func (h *HeldBots) blocksBot(machine, folder string, said bool) bool {
	if h.folders == nil {
		return said
	}
	return folder != "" && h.folders(machine, folder) || said && h.folders(machine, "")
}

// noteHome remembers the Home Chat of b, just read of machine. h.mu is held.
func (h *HeldBots) noteHome(machine string, b proto.OrcaBot) {
	if b.HomeSessionID == "" || b.HomeSessionID == proto.OrcaHomeWithheld || b.Folder == "" {
		return
	}
	if h.chats == nil {
		h.chats = map[heldBotRef]heldChat{}
	}
	h.chats[heldBotRef{machine, b.HomeSessionID}] = heldChat{b.BotID, b.Folder, b.Blocked}
}

// Refuses: the bot that reg registers is blocked now, as far as it is known here. bot is which one that is: a computer said so of the
// session reg binds, "" while none has.
func (h *HeldBots) Refuses(reg BotRegistration) (bot proto.OrcaRef, blocked bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if reg.BotID != "" {
		held, ok := h.bots[heldBotRef{reg.MachineID, proto.OrcaRef(reg.BotID)}]
		return proto.OrcaRef(reg.BotID), ok && h.blocksBot(reg.MachineID, held.folder, held.bot.Blocked)
	}
	chat, ok := h.chats[heldBotRef{reg.MachineID, proto.OrcaRef(reg.SessionID)}]
	return chat.bot, ok && h.blocksBot(reg.MachineID, chat.folder, chat.blocked)
}

// refused is errBotBlocked while the source's bot is blocked.
func (s *BotSource) refused() error {
	if _, blocked := s.known(); blocked {
		return errBotBlocked
	}
	return nil
}

// known is which bot the source is and whether that is blocked, as far as the manager knows (HeldBots.Refuses).
func (s *BotSource) known() (bot proto.OrcaRef, blocked bool) {
	if s.refuses == nil {
		return proto.OrcaRef(s.reg.BotID), false
	}
	return s.refuses(s.reg)
}

// refusedSource is refused for a source that is a bot's.
func refusedSource(src Source) error {
	if bot, ok := src.(*BotSource); ok {
		return bot.refused()
	}
	return nil
}

// blockedTold is what is said of a chat bound by its session: whether it is blocked, and which bot is with all its chats, "" while nobody
// knows that and when only this chat is.
type blockedTold struct {
	bot     proto.OrcaRef
	blocked bool
}

// now is what a row of the source would say, without asking its computer: what the manager knows, of a Home Chat, and of any other
// chat what the computer said last.
func (s *BotSource) now() blockedTold {
	bot, blocked := s.known()
	if said := s.said.Load(); bot == "" && said != nil {
		return *said
	}
	return blockedTold{bot, blocked}
}

// boundBySession are the sources of machine's bots that an entry binds by a session, by name.
func (s *Service) boundBySession(machine string) map[string]*BotSource {
	s.srcMu.RLock()
	defer s.srcMu.RUnlock()
	bound := map[string]*BotSource{}
	for name, src := range s.sources {
		if bot, ok := src.(*BotSource); ok && bot.reg.MachineID == machine && bot.reg.SessionID != "" {
			bound[name] = bot
		}
	}
	return bound
}

// RetoldBots are the sources of machine's bots that are bound by a session and of which a row would say something else than the apps
// had word of last: that the bot is blocked, that it is not, or which bot it is. Each is named once for each change. The rows of the
// others are kept here and told by HeldBots.
func (s *Service) RetoldBots(machine string) (names []string) {
	for name, bot := range s.boundBySession(machine) {
		now := bot.now()
		if told := cmp.Or(bot.told.Swap(&now), &blockedTold{}); now.blocked != told.blocked || now.blocked && now.bot != told.bot {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// AskBots asks machine about each chat an entry binds that the manager cannot judge itself, as no Home Chat it was told of: a side
// chat, say. It answers RetoldBots after that.
func (s *Service) AskBots(ctx context.Context, machine string) []string {
	for _, bot := range s.boundBySession(machine) {
		if id, _ := bot.known(); id == "" {
			_, _ = bot.Sessions(ctx) // one that does not answer is as it was
		}
	}
	return s.RetoldBots(machine)
}

// blockedRow is what the row says of a blocked bot of which nothing is kept here (one bound by a session, or not read yet): that it is
// blocked, and which one it is, by the id that the session of each of its chats has too, so that a page that is open on one can tell.
// Without the id it is about the row's own chat alone.
// Nil while neither the manager knows it as blocked nor its computer says so on page.
func (s *BotSource) blockedRow(page *BotPage) *proto.SessionBot {
	bot, blocked := s.known()
	if !blocked && !page.Blocked {
		return nil
	}
	return &proto.SessionBot{BotID: cmp.Or(bot, page.BotID), MachineID: wireids.MachineID(s.reg.MachineID), Status: proto.BotIdle, Blocked: true}
}

// OneBot is why the assistant's tools cannot read or write to bot, a name or an id that the bots found go by.
func OneBot(bot string, found []proto.OrcaBot) error {
	switch {
	case len(found) == 0:
		return errors.New("no Orca bot " + bot + " on a connected computer; orca_bot_list shows them")
	case len(found) > 1:
		return errors.New("more than one bot is called " + bot + "; name the computer (machine) or the bot's id")
	case found[0].Blocked:
		return errors.New(found[0].Name + " is handled in Orca only, because the user blocked its folder in Persona. Tell them to use Orca")
	}
	return nil
}
