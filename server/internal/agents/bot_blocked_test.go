package agents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// folderRules are the rules of each computer, as the manager has them: the folder whose inside is blocked.
type folderRules struct {
	blocked    map[string]string
	unreadable bool
}

func (r *folderRules) blocks(machine, folder string) bool {
	if folder == "" {
		return r.unreadable || r.blocked[machine] != ""
	}
	return !r.unreadable && r.blocked[machine] != "" && strings.HasPrefix(folder, r.blocked[machine])
}

// ruledComputers are two computers with a bot of the same id each. Each does what it is asked, or, with refuses set, refuses it
// as one that knows a rule of its own.
type ruledComputers struct {
	mu      sync.Mutex
	calls   []string
	refuses bool
	says    bool          // describe says that the bot is blocked
	of      proto.OrcaRef // and which bot that is
	away    bool          // it does not answer
	start   error         // what a start answers
}

func (c *ruledComputers) CallBot(_ context.Context, machine, method string, _, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, machine+" "+method)
	page := testBotPage()
	page.SessionID = "home"
	switch {
	case c.away:
		return &rpc.Error{Code: "unavailable", Message: "gone"}
	case method == "agentbot.describe" && (c.says || c.refuses):
		return botTestDecode(out, BotPage{Blocked: true, RankTimeMs: 100, BotID: c.of})
	case c.refuses:
		return proto.BotBlockedRefusal("/bots/helper is blocked")
	case method == "agentbot.send":
		return botTestDecode(out, map[string]any{"accepted": true})
	case method == "agentbot.chats":
		return botTestDecode(out, proto.OrcaBotChats{BotID: "bot-1", CanCreate: true, Chats: []proto.OrcaBotChat{{ChatID: "c1", SessionID: "home", Home: true}}})
	case method == "agentbot.chat.start" && c.start != nil:
		return c.start
	case strings.HasPrefix(method, "agentbot.chat."):
		return botTestDecode(out, proto.OrcaBotChatOpened{ChatID: "chat-new", SessionID: "session-new"})
	}
	return botTestDecode(out, page)
}

// asked are the calls since the last look.
func (c *ruledComputers) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls := c.calls
	c.calls = nil
	return calls
}

// ruledBots is a manager with the rules and, on each of two computers, the bot found there and the same one bound by hand.
type ruledBots struct {
	*Service
	t         *testing.T
	held      *HeldBots
	rules     *folderRules
	computers *ruledComputers
	found     string // studio's bot, as found
	byHand    string // and as bound by hand
	laptop    string // laptop's bot, as found
}

func newRuledBots(t *testing.T, kv KV) *ruledBots {
	t.Helper()
	FollowUps = nil
	b := &ruledBots{t: t, held: &HeldBots{}, rules: &folderRules{blocked: map[string]string{}}, computers: &ruledComputers{}}
	registry := NewBotRegistry(kv, b.computers)
	registry.UseHeld(b.held, nil, func(machine, _, folder string) bool { return b.rules.blocks(machine, folder) }, b.rules.blocks)
	b.Service = NewService(kv, nil, nil)
	add := func(reg BotRegistration) string {
		src, err := registry.Source(reg)
		if err != nil || !b.Add(src) {
			t.Fatal(err)
		}
		return src.Name() + ":" + BotSessionKey
	}
	b.found, b.laptop = add(DiscoveredBot("studio", "bot-1", "Helper")), add(DiscoveredBot("laptop", "bot-1", "Helper"))
	b.byHand = add(BotRegistration{ID: "mine", Provider: "orca", Title: "My helper", MachineID: "studio", SessionID: "chat-home"})
	b.read("studio")
	b.read("laptop")
	return b
}

// read takes what machine answers about its bots.
func (b *ruledBots) read(machine string) []string {
	bot := helperBot()
	bot.SessionID = "home"
	bot.Folder, bot.Blocked = "/bots/helper", b.computers.refuses
	roster := proto.OrcaBotRoster{Bots: []proto.OrcaBot{bot}, Chats: true}
	b.held.Withhold(machine, &roster)
	return b.held.Hold(machine, "", roster, true, map[proto.OrcaRef][]string{"bot-1": {"bot_" + machine}})
}

// rule sets the rule of machine and has its bots told of again, as the manager does (extmgr orcaBotsChanged); "" lifts it.
func (b *ruledBots) rule(machine, folder string) {
	if b.rules.blocked[machine] = folder; folder == "" {
		delete(b.rules.blocked, machine)
	}
	b.UpdatedBots(append(b.held.Retitle(machine), b.RetoldBots(machine)...))
}

const botRequest = "00000000-0000-4000-8000-0000000000"

// ways are all that a client can ask of the bot id on machine, each by a request id of its own that ends in n.
func (b *ruledBots) ways(id, machine, n string) map[string]error {
	ctx := b.t.Context()
	out := map[string]error{}
	_, out["its messages"] = b.Messages(ctx, id, "", 5)
	_, out["a message"] = b.Send(ctx, id, botRequest+map[bool]string{true: "2", false: "0"}[id == b.byHand]+n, "hello", "test")
	if id != b.byHand {
		req := proto.SessionBotChatRequest{MachineID: wireids.MachineID(machine), BotID: "bot-1", ClientID: proto.ClientOpID(botRequest + "1" + n)}
		_, out["its chats"] = b.BotChats(ctx, id, true)
		_, out["a new chat"] = b.StartBotChat(ctx, id, req)
		req.ChatID, req.ClientID = "c1", ""
		_, out["a chat opened"] = b.OpenBotChat(ctx, id, req)
	}
	return out
}

// want fails the test unless every way of ways is refused as a blocked bot's, or, with blocked false, none is.
func (b *ruledBots) want(what string, ways map[string]error, blocked bool) {
	b.t.Helper()
	for way, err := range ways {
		var refusal *Error
		if got := errors.As(err, &refusal) && ErrorCode(err) == proto.CodeBotBlocked; got != blocked || !blocked && err != nil {
			b.t.Errorf("%s: %s: %v", what, way, err)
		} else if blocked && (HTTPStatus(err) != http.StatusForbidden || strings.Contains(err.Error(), "/bots") || !strings.Contains(refusal.Text(i18n.En), "Orca")) {
			b.t.Errorf("%s: %s: %d %q", what, way, HTTPStatus(err), refusal.Text(i18n.En))
		}
	}
}

// A blocked bot is refused all that is asked of it, found or bound by hand, before its computer hears of it. The same bot on
// another computer is not, nor is this one by a rule on another folder or once the rule is lifted.
func TestABlockedBotIsRefusedEverything(t *testing.T) {
	b := newRuledBots(t, &memKV{m: map[string][]byte{}})
	studio := func(n string) map[string]error {
		ways := b.ways(b.found, "studio", n)
		for way, err := range b.ways(b.byHand, "studio", n) {
			ways[way+" (by hand)"] = err
		}
		return ways
	}
	b.want("no rule", studio("0"), false)
	b.rule("studio", "/work")
	b.want("another folder blocked", studio("1"), false)
	b.rules.blocked["studio"] = "/bots"
	b.computers.asked()
	b.want("blocked", studio("2"), true)
	b.want("blocked, what it did before asked for again", studio("0"), true)
	if calls := b.computers.asked(); len(calls) != 0 {
		t.Errorf("its computer was asked: %v", calls)
	}
	if rows := b.Outbox(t.Context(), b.found, 0); len(rows) != 2 {
		t.Errorf("a refused message was kept: %+v", rows)
	}
	b.want("the same bot on another computer", b.ways(b.laptop, "laptop", "3"), false)
	b.rules.unreadable = true
	b.computers.refuses = true
	b.UpdatedBots(append(b.read("studio"), b.RetoldBots("studio")...)) // its computer has news
	b.want("the rules cannot be read, and the computer refuses", studio("4"), true)
	b.rules.unreadable, b.computers.refuses = false, false
	b.rule("studio", "")
	b.computers.asked()
	b.want("lifted", studio("5"), false)
	if got, err := b.Send(t.Context(), b.found, botRequest+"02", "hello", "test"); err != nil || got.Duplicate {
		t.Errorf("a message refused while it was blocked is as new: %+v %v", got, err)
	}
}

// What a computer says of its bot holds here for as long as some rule of its may be the reason: it follows links that nobody can
// from here. The bot on its row, blocked and not, is told of once.
func TestWhatItsComputerSaysOfABlockedBotHolds(t *testing.T) {
	b := newRuledBots(t, nil)
	row := func() Session {
		t.Helper()
		src, _, err := b.source(b.found)
		if err != nil {
			t.Fatal(err)
		}
		got, err := src.Sessions(t.Context())
		if err != nil || len(got) != 1 {
			t.Fatalf("its row %+v %v", got, err)
		}
		return got[0]
	}
	open := row()
	if open.Bot.Blocked || !open.CanSend || !open.Bot.ChatsAvailable || open.PreviewText == "" {
		t.Fatalf("the row with no rule %+v", open)
	}
	say := func(blocked bool) []string {
		bot := helperBot()
		bot.Folder, bot.Blocked, bot.SessionID = "/linked/helper", blocked, "home"
		return b.held.Hold("studio", "", proto.OrcaBotRoster{Bots: []proto.OrcaBot{bot}, Chats: true}, true, map[proto.OrcaRef][]string{"bot-1": {"bot_a"}})
	}
	b.rules.blocked["studio"] = "/real"
	if say(false); row().Bot.Blocked {
		t.Error("blocked by a rule on another folder")
	}
	if told := say(true); !slices.Equal(told, []string{"bot_a"}) {
		t.Errorf("told of %v", told)
	}
	if told := say(true); told != nil {
		t.Errorf("told again of %v", told)
	}
	shut := row()
	if !shut.Bot.Blocked || shut.CanSend || shut.Bot.ChatsAvailable || shut.PreviewText != "" || shut.Bot.SessionID != "" || shut.Bot.Ask != "" ||
		shut.Bot.NeedsYou != open.Bot.NeedsYou || shut.Bot.OpenItems != open.Bot.OpenItems || shut.RankTimeMs != open.RankTimeMs || shut.Title != open.Title {
		t.Errorf("the row of the blocked bot %+v, before %+v", shut, open)
	}
	b.want("its computer says so", b.ways(b.found, "studio", "0"), true)
	if src, _, err := b.source(b.found); err != nil || src.(*BotSource).session(&BotPage{CanSend: true}).CanSend {
		t.Errorf("it can be written to, as an older computer says: %v", err)
	}
	b.rules.unreadable = true
	if b.held.Retitle("studio"); !row().Bot.Blocked {
		t.Error("rules that cannot be read lifted it")
	}
	b.held.Hold("studio", "", proto.OrcaBotRoster{}, true, map[proto.OrcaRef][]string{"bot-1": {"bot_a"}}) // its computer went away
	b.rules.unreadable = false
	if !row().Bot.Blocked {
		t.Error("a computer that is away lifted it")
	}
	b.want("and it is away", b.ways(b.found, "studio", "1"), true)
	delete(b.rules.blocked, "studio")
	if told := b.held.Retitle("studio"); !slices.Equal(told, []string{"bot_a"}) || row().Bot.Blocked {
		t.Errorf("no rule is left: told of %v", told)
	}
}

// rowOf is the row of the session id as a client gets it when its computer is asked now.
func (b *ruledBots) rowOf(id string) Session {
	b.t.Helper()
	src, _, err := b.source(id)
	if err != nil {
		b.t.Fatal(err)
	}
	got, err := src.Sessions(b.t.Context())
	if err != nil || len(got) != 1 {
		b.t.Fatalf("its row %+v %v", got, err)
	}
	return got[0]
}

// The row of a bot bound by its session says that it is blocked, and which bot that is, as soon as the rule does, though it is asked of
// its computer. The apps have word of each change once, whoever reads the row meanwhile.
func TestABlockedBotBoundByItsSession(t *testing.T) {
	b := newRuledBots(t, nil)
	told := func(what string, want ...string) {
		t.Helper()
		if got := b.RetoldBots("studio"); !slices.Equal(got, want) || b.RetoldBots("studio") != nil || b.RetoldBots("laptop") != nil {
			t.Errorf("%s: told of %v, want %v", what, got, want)
		}
	}
	if got := b.rowOf(b.byHand); got.Bot != nil || !got.CanSend {
		t.Fatalf("no rule: %+v", got)
	}
	told("no rule")
	b.rules.blocked["studio"] = "/bots"
	got := b.rowOf(b.byHand)
	raw, _ := json.Marshal(got)
	if got.Bot == nil || !got.Bot.Blocked || got.CanSend || strings.Contains(string(raw), "chat-home") || strings.Contains(string(raw), "/bots") {
		t.Errorf("its row %s", raw)
	} else if got.Bot.BotID != "bot-1" || got.Bot.MachineID != "studio" {
		t.Errorf("its row does not say which bot of which computer it is: %s", raw)
	}
	told("the rule is set", "bot_mine")
	delete(b.rules.blocked, "studio")
	if got := b.rowOf(b.byHand); got.Bot != nil {
		t.Errorf("the rule is lifted: %+v", got.Bot)
	}
	told("the rule is lifted", "bot_mine")
}

// Of a chat that is no Home Chat only its computer can tell, which is asked when it has news. An entry may bind a side chat, and a manager
// that has just started knows of none. No name is taken for the bot while nobody says which it is.
func TestABlockedBotBoundByASideChat(t *testing.T) {
	b := newRuledBots(t, nil)
	b.held.chats = nil // no roster has named the chat as a bot's Home Chat
	ask := func(what string, want ...string) {
		t.Helper()
		b.computers.asked()
		if got := b.AskBots(t.Context(), "studio"); !slices.Equal(got, want) || b.AskBots(t.Context(), "studio") != nil {
			t.Errorf("%s: told of %v, want %v", what, got, want)
		}
		if calls := b.computers.asked(); !slices.Equal(calls, []string{"studio agentbot.describe", "studio agentbot.describe"}) {
			t.Errorf("%s: asked %v", what, calls)
		}
	}
	bot := func(what string, id proto.OrcaRef) {
		t.Helper()
		if got := b.rowOf(b.byHand); got.Bot == nil || !got.Bot.Blocked || got.CanSend || got.Bot.BotID != id || got.Bot.MachineID != "studio" {
			t.Errorf("%s: %+v", what, got.Bot)
		}
	}
	ask("no rule")
	b.computers.says = true // an older one does not say which bot
	ask("its folder is blocked", "bot_mine")
	bot("its folder is blocked", "")
	if _, err := b.Send(t.Context(), b.byHand, botRequest+"31", "hello", "test"); ErrorCode(err) != proto.CodeBotBlocked || HTTPStatus(err) != http.StatusForbidden {
		t.Errorf("a message, when only its computer knows: %v", err)
	}
	b.computers.of = "bot-1"
	ask("its computer says which bot it is", "bot_mine")
	bot("its computer says which bot it is", "bot-1")
	b.computers.away = true
	ask("its computer does not answer")
	b.computers.away, b.computers.says = false, false
	ask("the rule is lifted", "bot_mine")
	if got := b.rowOf(b.byHand); got.Bot != nil || !got.CanSend {
		t.Errorf("the rule is lifted: %+v", got)
	}
	b.read("studio") // the chat is a Home Chat now: the manager judges it by itself
	b.computers.asked()
	if got := b.AskBots(t.Context(), "studio"); got != nil || b.computers.asked() != nil {
		t.Errorf("a Home Chat it knows is asked about: %v", got)
	}
	b.rules.blocked["studio"] = "/bots"
	if got := b.RetoldBots("studio"); !slices.Equal(got, []string{"bot_mine"}) {
		t.Errorf("the manager's own rule: told of %v", got)
	}
	bot("the manager's own rule", "bot-1")
}

// A start whose answer was lost is asked about again under its id. That the bot is blocked by then says nothing of the first try, and
// once the rule is lifted the same request finds out.
func TestABlockedBotAndAnEarlierStart(t *testing.T) {
	b := newRuledBots(t, &memKV{m: map[string][]byte{}})
	req := proto.SessionBotChatRequest{MachineID: "studio", BotID: "bot-1", ClientID: botRequest + "19"}
	b.computers.start = &rpc.Error{Code: "unknown", Message: "lost"}
	if _, err := b.StartBotChat(t.Context(), b.found, req); err == nil || ErrorCode(err) == proto.CodeBotBlocked {
		t.Fatalf("the lost start %v", err)
	}
	b.computers.start, b.computers.refuses = nil, true // the computer learned of the rule before the manager did
	if _, err := b.StartBotChat(t.Context(), b.found, req); ErrorCode(err) != proto.CodeBotBlocked {
		t.Errorf("asked again: %v", err)
	}
	b.computers.refuses = false
	if got, err := b.StartBotChat(t.Context(), b.found, req); err != nil || got.SessionID != "session-new" {
		t.Errorf("lifted: %+v %v", got, err)
	}
	starts := 0
	for _, call := range b.computers.asked() {
		if call == "studio agentbot.chat.start" {
			starts++
		}
	}
	if starts < 2 {
		t.Errorf("the computer was asked %d times", starts)
	}
}

// The assistant's tools reach one bot that is not blocked, and say why they do not reach another.
func TestOneBot(t *testing.T) {
	open, shut := proto.OrcaBot{Name: "Helper"}, proto.OrcaBot{Name: "Helper", Blocked: true}
	for _, c := range []struct {
		found []proto.OrcaBot
		want  string
	}{
		{nil, "no Orca bot"}, {[]proto.OrcaBot{open}, ""}, {[]proto.OrcaBot{shut}, "in Orca only"}, {[]proto.OrcaBot{open, shut}, "more than one"},
	} {
		if err := OneBot("helper", c.found); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%d found: %v, want %q", len(c.found), err, c.want)
		}
	}
}
