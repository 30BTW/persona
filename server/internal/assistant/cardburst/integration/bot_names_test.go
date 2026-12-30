package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// botChat is a computer with one chat of a bot, the rules on its directories, and the hub: every way the chat's card was
// told, in order, and whatever else carries a card.
type botChat struct {
	mu     sync.Mutex
	row    proto.Session
	rules  []proto.HiddenAgentDir
	cold   bool // the rules are not read yet
	told   []string
	sent   []string // the title of the card in each event, inventory, snapshot and push
	cards  map[time.Time]bool
	listed int // inventories
	ended  int
	pushed int
	news   chan struct{}
}

func (b *botChat) now() proto.Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.row
}

// note runs fn with the lock and wakes until.
func (b *botChat) note(fn func()) {
	b.mu.Lock()
	fn()
	b.mu.Unlock()
	select {
	case b.news <- struct{}{}:
	default:
	}
}

func (b *botChat) sees(cards ...proto.Interaction) {
	for _, ix := range cards {
		b.sent = append(b.sent, ix.SessionTitle)
	}
}

// until waits for cond, asked with the lock.
func (b *botChat) until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		b.mu.Lock()
		ok := cond()
		b.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-b.news:
		case <-timeout.C:
			b.mu.Lock()
			defer b.mu.Unlock()
			t.Fatalf("timed out: %s; told %q", what, b.told)
		}
	}
}

func (b *botChat) HiddenAgentDirs(context.Context, string) ([]proto.HiddenAgentDir, string, error) {
	rules, home, _ := b.CachedHiddenAgentDirs("")
	return rules, home, nil
}
func (b *botChat) CachedHiddenAgentDirs(string) ([]proto.HiddenAgentDir, string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.rules), "/home/u", !b.cold
}
func (b *botChat) EditHiddenAgentDirs(context.Context, string, func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error) {
	return nil, nil
}

// botDevices is the computer as the manager's Devices has it.
type botDevices struct {
	ports.Devices
	b *botChat
}

func (d botDevices) Sessions(string) ([]proto.Session, bool) {
	return []proto.Session{d.b.now()}, true
}
func (d botDevices) AppendSessions(dst []proto.Session, _ string) ([]proto.Session, bool) {
	return append(dst, d.b.now()), true
}
func (d botDevices) SessionsWhere(_ string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	if row := d.b.now(); keep(&row) {
		return []proto.Session{row}, true
	}
	return nil, true
}
func (d botDevices) Session(_, id string) (proto.Session, bool) {
	row := d.b.now()
	return row, row.SessionID == id
}

// botHub is the hub as the manager has it.
type botHub struct {
	*grouptest.Node
	b *botChat
}

func (h botHub) Tell(event string, payload any) error {
	h.b.note(func() {
		switch event {
		case assistantwire.EventFleetInteraction:
			ix := payload.(assistantwire.FleetInteraction).Interaction
			h.b.told = append(h.b.told, callName(ix.SessionTitle, ix.Bot))
			h.b.cards[ix.CreatedAt] = true
			h.b.sees(ix)
		case assistantwire.EventFleetInteractions:
			h.b.listed++
			h.b.sees(payload.(assistantwire.FleetInteractions).Interactions...)
		case assistantwire.EventFleetResolved:
			h.b.ended++
		}
	})
	return nil
}
func (h botHub) Snapshot(_ context.Context, snap assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	h.b.note(func() { h.b.sees(snap.Interactions...) })
	return assistantwire.SnapshotResult{}, nil
}
func (h botHub) NotifyRequest(_ context.Context, r assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	h.b.note(func() {
		h.b.pushed++
		if r.Notification.Interaction != nil {
			h.b.sees(*r.Notification.Interaction)
		}
	})
	return assistantwire.NotifyResult{OK: true}, nil
}

func callName(title string, bot *proto.BotRef) string {
	return fmt.Sprintf("%s of %s home=%t untitled=%t", title, bot.Name, bot.Home, bot.Untitled)
}

const botCwd = "/home/u/bots/helper"

func botRow(title, bot string, home, untitled bool) proto.Session {
	s := proto.Session{MachineID: "computer", SessionID: "chat", Title: title, Status: proto.StatusIdle, Cwd: botCwd, Agent: "claude", Host: proto.EngineOrca}
	s.SetBot(&proto.BotRef{ID: "bot-1", Name: bot, Home: home, Untitled: untitled})
	return s
}

// botManager is a manager of b's computer. change has the computer list its chat as to; ask has the chat's node raise the
// card, titled title, and waited gets what the node hears once it no longer waits.
type botManager struct {
	*botChat
	svc *assistant.Service
}

func manageBotChat(t *testing.T, b *botChat) botManager {
	t.Helper()
	t.Setenv(fleetinventory.EnvDirectionTreeBGThrottle, "0") // else a quiet change is told seconds later, with the next
	node := grouptest.Inventory("computer")
	st := &platformtest.MemStore{}
	b.note(func() { b.news, b.cards = make(chan struct{}, 1), map[time.Time]bool{} })
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: botHub{node, b}, Devices: botDevices{node.Fleet(), b}, AgentDirs: b, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf})
	t.Cleanup(svc.Close)
	m := botManager{b, svc}
	m.change(b.now())
	return m
}

func (m botManager) change(to proto.Session) {
	m.note(func() { m.row = to })
	m.svc.NodeEvent("computer", "sessions.changed", json.RawMessage(`{}`))
}

func (m botManager) ask(t *testing.T, ix proto.Interaction) (waited chan string, withdraw func()) {
	t.Helper()
	ix.ID, ix.SessionID, ix.Kind, ix.ExpiresAt = "ask", "chat", proto.IxQuestion, time.Now().Add(time.Hour).UTC()
	ix.CreatedAt = time.Now().UTC()
	ix.Bot = &proto.BotRef{ID: "bot-1", Name: "Helper", Home: true}
	ix.Questions = []proto.Question{{Question: "Which first?", Options: []proto.QuestionOption{{Label: "Front end"}, {Label: "Not now"}}}}
	raw, err := json.Marshal(map[string]any{"interaction": ix})
	if err != nil {
		t.Fatal(err)
	}
	asking, withdraw := context.WithCancel(t.Context())
	waited = make(chan string, 1)
	go func() {
		res, _, err := m.svc.NodeRequest(asking, "computer", "interaction.create", raw)
		waited <- fmt.Sprintf("%+v %v", res, err)
	}()
	t.Cleanup(withdraw)
	m.until(t, "the card told", func() bool { return len(m.told) > 0 })
	return waited, withdraw
}

// A bot's question waits while its chat stops being the Home Chat, is known to have no name of its own, gets one, and the
// bot another (#50482). The hub is told the card again under the names of each time, once for each, and not for what else
// changes in the row. It stays the one card it was: there is no second push, it does not end, and its node waits on.
func TestWaitingBotCardIsCalledWhatItsChatIs(t *testing.T) {
	m := manageBotChat(t, &botChat{row: botRow("Helper", "Helper", true, false)})
	waited, withdraw := m.ask(t, proto.Interaction{SessionTitle: "Helper"})
	m.until(t, "its push", func() bool { return m.pushed > 0 })
	m.note(func() { m.told = nil })
	want := []string{}
	busy := botRow("Release notes", "Helper", false, false)
	busy.Status, busy.LastText = proto.StatusWorking, "Reading."
	for _, to := range []proto.Session{
		botRow("Home", "Helper", false, false),
		botRow("Home", "Helper", false, true),
		botRow("Home", "Helper", false, false), // its owner calls it that
		botRow("Release notes", "Helper", false, false),
		busy, // not told
		botRow("Release notes", "Gardener", false, false),
	} {
		if name := callName(to.Title, to.Bot()); len(want) == 0 || want[len(want)-1] != name {
			want = append(want, name)
		}
		m.change(to)
		m.until(t, "told as "+want[len(want)-1], func() bool { return len(m.told) >= len(want) })
	}
	m.note(func() {
		if !slices.Equal(m.told, want) {
			t.Errorf("told %q, want %q", m.told, want)
		}
		if len(m.cards) != 1 || m.pushed != 1 || m.ended != 0 {
			t.Errorf("%d cards, %d pushes, ended %d times", len(m.cards), m.pushed, m.ended)
		}
	})
	select {
	case got := <-waited:
		t.Errorf("the node no longer waits: %s", got)
	default:
	}
	withdraw()
	<-waited
}

// kept are the ways the title policy keeps a session's title from its cards (resolveInteractionSessionTitleCached).
var kept = map[string]func(b *botChat, row *proto.Session, ix *proto.Interaction){
	"private":          func(_ *botChat, _ *proto.Session, ix *proto.Interaction) { ix.Private = true },
	"in a kept space":  func(_ *botChat, row *proto.Session, _ *proto.Interaction) { row.Space = assistant.SpaceHealth },
	"hidden":           func(_ *botChat, row *proto.Session, _ *proto.Interaction) { row.SetHiddenByDirectory(true) },
	"directory hidden": func(b *botChat, _ *proto.Session, _ *proto.Interaction) { b.rules = hideBots },
	"rules not read":   func(b *botChat, _ *proto.Session, _ *proto.Interaction) { b.cold = true },
	"no directory":     func(_ *botChat, row *proto.Session, _ *proto.Interaction) { row.Cwd = "" },
}

var hideBots = []proto.HiddenAgentDir{{Pattern: "/home/u/bots", Enabled: true, Action: proto.AgentDirHide}}

// What the title policy keeps back is on no card of a bot's chat (#50569): not when it is raised, not when the chat is renamed
// or the bot is, not in the inventory a hub reads that connects again, and not from a manager that started again. The card
// goes by the generic title it was raised with, or by none.
func TestBotCardKeepsBackWhatTheTitlePolicyDoes(t *testing.T) {
	for name, keep := range kept {
		for _, raised := range []string{"", "Claude Code"} {
			t.Run(name+", raised as "+raised, func(t *testing.T) {
				b := &botChat{}
				row := func(title, bot string) proto.Session {
					r := botRow(title, bot, false, false)
					keep(b, &r, &proto.Interaction{})
					return r
				}
				b.row = row("Synthetic one", "Helper")
				for _, start := range []string{"first", "again"} {
					m := manageBotChat(t, b)
					ix := proto.Interaction{SessionTitle: raised}
					keep(b, &proto.Session{}, &ix)
					waited, withdraw := m.ask(t, ix)
					m.change(row("Synthetic two "+start, "Helper"))
					m.change(row("Synthetic three "+start, "Gardener "+start))
					m.until(t, "told of the bot's name", func() bool { return strings.Contains(m.told[len(m.told)-1], " of Gardener "+start) })
					lists := m.listed
					m.svc.FleetUp(t.Context())
					m.until(t, "the inventory", func() bool { return m.listed > lists })
					withdraw()
					<-waited
					m.svc.Close()
				}
				b.mu.Lock()
				defer b.mu.Unlock()
				for _, title := range b.sent {
					if title != raised && title != "" {
						t.Fatalf("sent the title %q; all of them: %q", title, b.sent)
					}
				}
			})
		}
	}
}

// A chat whose title was on its card and is kept back from now on has the card told again without it, and once it may be shown
// again, with it. The rules being read counts as much as their being changed: nothing else of the chat is new.
func TestBotCardFollowsTheTitlePolicy(t *testing.T) {
	b := &botChat{row: botRow("Release notes", "Helper", false, false)}
	m := manageBotChat(t, b)
	m.ask(t, proto.Interaction{})
	shows := func(title string) {
		t.Helper()
		m.change(b.now())
		m.until(t, "the card with "+title, func() bool { return strings.HasPrefix(m.told[len(m.told)-1], title+" of Helper") })
	}
	shows("Release notes")
	m.note(func() { b.rules = hideBots })
	shows("")
	m.note(func() { b.rules = nil })
	shows("Release notes")
	m.note(func() { b.cold = true })
	shows("")
	m.note(func() { b.cold = false })
	shows("Release notes")
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.told) > 7 { // two as it is raised at most, then one for each change
		t.Errorf("told %d times: %q", len(b.told), b.told)
	}
}

// Whatever tells the card while a chat is renamed, kept back and shown again, the hub ends up without the title when it is
// kept back last, and with the last one when it is not.
func TestBotCardEndsAsTheTitlePolicyHasIt(t *testing.T) {
	b := &botChat{row: botRow("Release notes", "Helper", false, false)}
	m := manageBotChat(t, b)
	m.ask(t, proto.Interaction{SessionTitle: "Claude Code"}) // it may be shown then, so the card is held as "Release notes"
	for round := range 40 {
		title, hidden := fmt.Sprintf("Synthetic %d", round), round%2 == 0
		var wg sync.WaitGroup
		for _, tell := range []func(){
			func() { m.change(botRow(title, "Helper", false, false)) },
			func() { m.svc.HiddenAgentDirsChanged("computer") },
			func() { m.svc.FleetUp(t.Context()) },
		} {
			wg.Go(tell)
		}
		m.note(func() {
			if b.rules = nil; hidden {
				b.rules = hideBots
			}
		})
		wg.Wait()
		m.svc.HiddenAgentDirsChanged("computer") // as after each change of the rules
		m.until(t, fmt.Sprintf("round %d ends, hidden %t", round, hidden), func() bool {
			last := b.sent[len(b.sent)-1]
			return hidden && last == "" || !hidden && last == title
		})
	}
}

// The policy that a bot's row asks about the names of the chats that wait (#50636) is the one its cards go by: in every state
// of the chat it keeps the title back exactly where the card has none.
func TestTitlePolicyIsTheOneOfTheCards(t *testing.T) {
	states := map[string]func(b *botChat, row *proto.Session){
		"shown": func(*botChat, *proto.Session) {},
		"another folder's": func(b *botChat, _ *proto.Session) {
			b.rules = []proto.HiddenAgentDir{{Pattern: "/home/u/notes", Enabled: true}}
		},
		"a rule that is off": func(b *botChat, _ *proto.Session) { b.rules = []proto.HiddenAgentDir{{Pattern: "/home/u/bots"}} },
	}
	for name, keep := range kept {
		if name != "private" { // that is of the card, not of the chat
			states[name] = func(b *botChat, row *proto.Session) { keep(b, row, &proto.Interaction{}) }
		}
	}
	for name, set := range states {
		b := &botChat{row: botRow("Synthetic", "Helper", false, false)}
		set(b, &b.row)
		m := manageBotChat(t, b)
		_, withdraw := m.ask(t, proto.Interaction{})
		m.svc.FleetUp(t.Context())
		m.until(t, "the inventory", func() bool { return m.listed > 0 })
		_, listed, known, withheld := m.svc.TitlePolicy("computer", "chat", "")
		b.mu.Lock()
		titled := b.sent[len(b.sent)-1] != ""
		b.mu.Unlock()
		if !listed || titled != (known && !withheld) || titled != (kept[name] == nil) {
			t.Errorf("%s: the card is titled %t, the policy knows %t and keeps back %t", name, titled, known, withheld)
		}
		// A chat no list has is judged by the bot's folder, and one on a computer nobody knows as well.
		if _, listed, known, withheld := m.svc.TitlePolicy("computer", "gone", botCwd); listed || !known || withheld != (b.cold || slices.Equal(b.rules, hideBots)) {
			t.Errorf("%s, not listed: known %t, kept back %t", name, known, withheld)
		}
		withdraw()
	}
}
