package feed

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the feed's Host in its tests: the platform's fake, and the spaces, to-dos, plans, kept feed, pending
// cards and cards' store a test gives it. What it is not given it does not have: no space hidden, no to-do judged, no
// feed kept, no card pending, no store.
type fakeHost struct {
	*platformtest.FakeBase
	hiddenSpaces    map[string]bool   // the spaces extensions may not see
	hiddenTodos     map[string]bool   // the to-dos judged, true for hidden
	hiddenCalls     [][]string        // ids asked through TodosHidden
	titles          map[string]string // to-do → its title
	todosErr        error             // the to-dos cannot be read
	openTodos       map[string]bool   // the to-dos in memory and not done
	noted           map[string]string // conversation → its noted space
	spaces          map[string]string // conversation → its space as ConversationSpace tells it
	machines        map[string]string // conversation → its machine
	assistantRows   map[string]bool   // the sessions a computer lists as the assistant's
	kept            []assistantwire.FeedItem
	plans           map[string]keptPlan
	shown           []string // the conversations Shown was asked for, in order
	pending         []proto.Interaction
	interactions    InteractionStore  // the cards' store; nil: the manager keeps none
	fleetNames      map[string]string // an id → the id of the computer the fleet names by it
	sessionReads    []string          // the machines whose sessions were read, in order
	routineSessions map[string]string // routine id → conversation id
	scheduleFailed  bool              // simulate schedule read failure (RoutineSessions returns ok=false)
}

// keptPlan is a plan of the feed kept without a database: its last change and whether it is open.
type keptPlan struct {
	at   time.Time
	open bool
}

var _ Host = (*fakeHost)(nil)

func (h *fakeHost) ConversationMachine(_ context.Context, sid, machine string) string {
	if m, ok := h.machines[sid]; ok {
		return m
	}
	return machine
}

func (h *fakeHost) ConversationSpace(_ context.Context, id string, notedOnly bool) (string, bool) {
	if notedOnly {
		sp, ok := h.noted[id]
		return sp, ok
	}
	sp, ok := h.spaces[id]
	return sp, ok
}

func (h *fakeHost) said(texts []string) [][]string {
	return taskview.Said(texts, maps.All(h.titles))
}

func (h *fakeHost) EnsureTodosLoaded(context.Context) error { return h.todosErr }

func (h *fakeHost) ExtensionHides(_ context.Context, space string) bool { return h.hiddenSpaces[space] }

func (h *fakeHost) ExtensionHidesConversation(_ context.Context, c proto.Session) bool {
	return h.hiddenSpaces["category:"+c.SessionID]
}

func (h *fakeHost) InteractionStore(machine string) (InteractionStore, string) {
	if id, ok := h.fleetNames[machine]; ok {
		machine = id
	}
	return h.interactions, machine
}

func (h *fakeHost) AssistantRow(c proto.Session) (bool, bool) {
	return h.assistantRows[c.SessionID], false
}

func (h *fakeHost) KeptFeed(conversation string, w Window) ([]assistantwire.FeedItem, map[string]bool) {
	var items []assistantwire.FeedItem
	var openPlans map[string]bool
	if w.cursor == nil {
		openPlans = map[string]bool{}
	}
	for _, it := range h.kept {
		if it.Conversation != conversation {
			continue
		}
		var at *time.Time
		p, ok := h.plans[it.Ref]
		if ok {
			at = &p.at
		}
		if w.keep(it, at, ok && p.open, openPlans) {
			items = append(items, it)
		}
	}
	return items, openPlans
}

func (h *fakeHost) LaterTodos(context.Context) (map[string]string, bool) {
	return map[string]string{}, true
}

func (h *fakeHost) LogicalRowSpace(context.Context, proto.Session) (string, bool, bool) {
	return "", false, false
}

func (h *fakeHost) MachineAllowed(context.Context, string, string) bool { return true }

func (h *fakeHost) PendingInteractions() []proto.Interaction { return h.pending }

func (h *fakeHost) RoutineSessions(context.Context) (map[string]string, bool) {
	if h.scheduleFailed {
		return nil, false
	}
	if h.routineSessions == nil {
		return map[string]string{}, true
	}
	return h.routineSessions, true
}

func (h *fakeHost) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	h.sessionReads = append(h.sessionReads, machine)
	return h.FakeBase.Sessions(ctx, machine)
}

func (h *fakeHost) SessionTodos(map[[2]string]bool) map[[2]string][]string {
	return map[[2]string][]string{}
}

func (h *fakeHost) PresentItem(_ context.Context, item assistantwire.FeedItem) assistantwire.FeedItem {
	return item
}

func (h *fakeHost) CardDoneAt(context.Context, []string, bool) map[string]time.Time {
	return map[string]time.Time{}
}

func (h *fakeHost) ArchivedFeed(_ context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem {
	h.shown = append(h.shown, conversation)
	return items
}

func (h *fakeHost) Todo(id string) (kept, open bool) { return h.openTodos[id], h.openTodos[id] }

func (h *fakeHost) TodosHidden(_ context.Context, ids []string) map[string]bool {
	h.hiddenCalls = append(h.hiddenCalls, slices.Clone(ids))
	out := map[string]bool{}
	for _, id := range ids {
		if hidden, judged := h.hiddenTodos[id]; judged {
			out[id] = hidden
		}
	}
	return out
}

// The component is made from a Host alone and reads the feed through the Host's store: a store that cannot page the
// feed is an error for a page, and one that cannot read the open cards leaves a bounded read's page as it is.
func TestNewTakesNoService(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	c := New(h)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	ctx, now := context.Background(), time.Now()
	if _, _, err := c.Page(ctx, "conv", now.Add(-time.Hour), "", now, nil, false); err == nil {
		t.Fatal("a page from a store that cannot page the feed: no error")
	}
	page := []assistantwire.FeedItem{{ID: "a", Conversation: "conv", At: now}}
	got, err := c.OpenFeed(ctx, "conv", now.Add(-time.Hour), nil, page)
	if err != nil || !slices.Equal(ids(got), []string{"a"}) {
		t.Fatalf("open cards from a store that cannot read them: %v, %v; want the page as it is", ids(got), err)
	}
	if len(h.shown) != 0 {
		t.Fatalf("Shown asked for %v without a card read", h.shown)
	}
}

// ids is the ids of items, in order.
func ids(items []assistantwire.FeedItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}
