package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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

// botChat is a computer with one chat of a bot, and the hub: every way the chat's card was told, in order.
type botChat struct {
	mu     sync.Mutex
	row    proto.Session
	told   []string
	cards  map[time.Time]bool
	ended  int
	pushed int
	news   chan struct{}
}

// tell wakes until.
func (b *botChat) tell() {
	select {
	case b.news <- struct{}{}:
	default:
	}
}

func (b *botChat) now() proto.Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.row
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
	h.b.mu.Lock()
	defer h.b.mu.Unlock()
	switch event {
	case assistantwire.EventFleetInteraction:
		ix := payload.(assistantwire.FleetInteraction).Interaction
		h.b.told = append(h.b.told, callName(ix.SessionTitle, ix.Bot))
		h.b.cards[ix.CreatedAt] = true
	case assistantwire.EventFleetResolved:
		h.b.ended++
	}
	h.b.tell()
	return nil
}
func (h botHub) NotifyRequest(context.Context, assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	h.b.mu.Lock()
	defer h.b.mu.Unlock()
	h.b.pushed++
	h.b.tell()
	return assistantwire.NotifyResult{OK: true}, nil
}

func callName(title string, bot *proto.BotRef) string {
	return fmt.Sprintf("%s of %s home=%t untitled=%t", title, bot.Name, bot.Home, bot.Untitled)
}

// until waits until the card was told n times and its owner pushed.
func (b *botChat) until(t *testing.T, n int) (told []string) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		b.mu.Lock()
		told = slices.Clone(b.told)
		pushed := b.pushed > 0
		b.mu.Unlock()
		if len(told) >= n && pushed {
			return told
		}
		select {
		case <-b.news:
		case <-timeout.C:
			t.Fatalf("told %d times, want %d: %q", len(told), n, told)
		}
	}
}

// A bot's question waits while its chat stops being the Home Chat, is known to have no name of its own, gets one, and the
// bot another (#50482). The hub is told the card again under the names of each time, once for each, and not for what else
// changes in the row. It stays the one card it was: there is no second push, it does not end, and its node waits on.
func TestWaitingBotCardIsCalledWhatItsChatIs(t *testing.T) {
	t.Setenv(fleetinventory.EnvDirectionTreeBGThrottle, "0") // else a quiet change is told seconds later, with the next
	node := grouptest.Inventory("computer")
	b := &botChat{cards: map[time.Time]bool{}, news: make(chan struct{}, 1)}
	row := func(title, bot string, home, untitled bool) proto.Session {
		s := proto.Session{MachineID: "computer", SessionID: "chat", Title: title, Status: proto.StatusIdle, Cwd: "/home/u/bots/helper", Agent: "claude", Host: proto.EngineOrca}
		s.SetBot(&proto.BotRef{ID: "bot-1", Name: bot, Home: home, Untitled: untitled})
		return s
	}
	st := &platformtest.MemStore{}
	b.row = row("Helper", "Helper", true, false)
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: botHub{node, b}, Devices: botDevices{node.Fleet(), b}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf})
	t.Cleanup(svc.Close)
	change := func(to proto.Session) {
		b.mu.Lock()
		b.row = to
		b.mu.Unlock()
		svc.NodeEvent("computer", "sessions.changed", json.RawMessage(`{}`))
	}
	change(b.row)
	ask, err := json.Marshal(map[string]any{"interaction": proto.Interaction{ID: "ask", SessionID: "chat", Kind: proto.IxQuestion, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
		SessionTitle: "Helper", Bot: &proto.BotRef{ID: "bot-1", Name: "Helper", Home: true}, Questions: []proto.Question{{Question: "Which first?", Options: []proto.QuestionOption{{Label: "Front end"}, {Label: "Not now"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	asking, withdraw := context.WithCancel(t.Context())
	waited := make(chan string, 1)
	go func() {
		res, _, err := svc.NodeRequest(asking, "computer", "interaction.create", ask)
		waited <- fmt.Sprintf("%+v %v", res, err)
	}()
	defer withdraw()
	b.until(t, 1)
	b.mu.Lock()
	b.told = b.told[:0]
	b.mu.Unlock()
	want := []string{}
	busy := row("Release notes", "Helper", false, false)
	busy.Status, busy.LastText = proto.StatusWorking, "Reading."
	for _, to := range []proto.Session{
		row("Home", "Helper", false, false),
		row("Home", "Helper", false, true),
		row("Home", "Helper", false, false), // its owner calls it that
		row("Release notes", "Helper", false, false),
		busy, // not told
		row("Release notes", "Gardener", false, false),
	} {
		if name := callName(to.Title, to.Bot()); len(want) == 0 || want[len(want)-1] != name {
			want = append(want, name)
		}
		change(to)
		b.until(t, len(want))
	}
	if told := b.until(t, len(want)); !slices.Equal(told, want) {
		t.Errorf("told %q, want %q", told, want)
	}
	b.mu.Lock()
	if len(b.cards) != 1 || b.pushed != 1 || b.ended != 0 {
		t.Errorf("%d cards, %d pushes, ended %d times", len(b.cards), b.pushed, b.ended)
	}
	b.mu.Unlock()
	select {
	case got := <-waited:
		t.Errorf("the node no longer waits: %s", got)
	default:
	}
	withdraw()
	<-waited
}
