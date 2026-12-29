package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// FeedPorts are the conversation, to-do, schedule, later-ask and card questions the feed asks. The exported alias
// names an unexported constructor record, keeping the composition API explicit without adding an exported-field
// record to the domain ratchet.
type FeedPorts = feedPorts

type feedPorts struct {
	ConversationMachine        func(ctx context.Context, sid string, machine string) string
	ConversationSpace          func(ctx context.Context, id string) (string, bool)
	EnsureTodosLoaded          func(ctx context.Context) error
	ExtensionHides             func(ctx context.Context, space string) bool
	ExtensionHidesConversation func(ctx context.Context, c proto.Session) bool
	InteractionStore           func(machine string) (feed.InteractionStore, string)
	IsAssistantRow             func(c proto.Session) bool
	IsLogicalOfflineRow        func(row proto.Session) bool
	KeptFeed                   func(conversation string, w feed.Window) ([]assistantwire.FeedItem, map[string]bool)
	LaterTodos                 func(ctx context.Context) (map[string]string, bool)
	LogicalRowSpace            func(ctx context.Context, row proto.Session) (string, bool)
	MachineAllowed             func(ctx context.Context, machine string, id string) bool
	NotedSpaces                func(ctx context.Context, ids []string) map[string]string
	PendingInteractions        func() []proto.Interaction
	RoutineSessions            func(ctx context.Context) (map[string]string, bool)
	SessionTodos               func(want map[[2]string]bool) map[[2]string][]string
	Shown                      func(ctx context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem
	Todo                       func(id string) (kept, open bool)
	TodosHidden                func(ctx context.Context, ids []string) map[string]bool
}

// NewFeed constructs the conversation feed component on the root's narrow ports.
func NewFeed(base platform.Base, p FeedPorts) *feed.Component {
	requirePorts("NewFeed",
		portCheck{"Base", base != nil},
		portCheck{"ConversationMachine", p.ConversationMachine != nil},
		portCheck{"ConversationSpace", p.ConversationSpace != nil},
		portCheck{"EnsureTodosLoaded", p.EnsureTodosLoaded != nil},
		portCheck{"ExtensionHides", p.ExtensionHides != nil},
		portCheck{"ExtensionHidesConversation", p.ExtensionHidesConversation != nil},
		portCheck{"InteractionStore", p.InteractionStore != nil},
		portCheck{"IsAssistantRow", p.IsAssistantRow != nil},
		portCheck{"IsLogicalOfflineRow", p.IsLogicalOfflineRow != nil},
		portCheck{"KeptFeed", p.KeptFeed != nil},
		portCheck{"LaterTodos", p.LaterTodos != nil},
		portCheck{"LogicalRowSpace", p.LogicalRowSpace != nil},
		portCheck{"MachineAllowed", p.MachineAllowed != nil},
		portCheck{"NotedSpaces", p.NotedSpaces != nil},
		portCheck{"PendingInteractions", p.PendingInteractions != nil},
		portCheck{"RoutineSessions", p.RoutineSessions != nil},
		portCheck{"SessionTodos", p.SessionTodos != nil},
		portCheck{"Shown", p.Shown != nil},
		portCheck{"Todo", p.Todo != nil},
		portCheck{"TodosHidden", p.TodosHidden != nil},
	)
	return feed.New(feedHost{Base: base, feedPorts: p})
}

type feedHost struct {
	platform.Base
	feedPorts
}

var _ feed.Host = feedHost{}

func (h feedHost) ConversationMachine(ctx context.Context, sid string, machine string) string {
	return h.feedPorts.ConversationMachine(ctx, sid, machine)
}

func (h feedHost) ConversationSpace(ctx context.Context, id string) (string, bool) {
	return h.feedPorts.ConversationSpace(ctx, id)
}

func (h feedHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.feedPorts.EnsureTodosLoaded(ctx)
}

func (h feedHost) ExtensionHides(ctx context.Context, space string) bool {
	return h.feedPorts.ExtensionHides(ctx, space)
}

func (h feedHost) ExtensionHidesConversation(ctx context.Context, c proto.Session) bool {
	return h.feedPorts.ExtensionHidesConversation(ctx, c)
}

func (h feedHost) InteractionStore(machine string) (feed.InteractionStore, string) {
	return h.feedPorts.InteractionStore(machine)
}

func (h feedHost) IsAssistantRow(c proto.Session) bool { return h.feedPorts.IsAssistantRow(c) }

func (h feedHost) IsLogicalOfflineRow(row proto.Session) bool {
	return h.feedPorts.IsLogicalOfflineRow(row)
}

func (h feedHost) KeptFeed(conversation string, w feed.Window) ([]assistantwire.FeedItem, map[string]bool) {
	return h.feedPorts.KeptFeed(conversation, w)
}

func (h feedHost) LaterTodos(ctx context.Context) (map[string]string, bool) {
	return h.feedPorts.LaterTodos(ctx)
}

func (h feedHost) LogicalRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	return h.feedPorts.LogicalRowSpace(ctx, row)
}

func (h feedHost) MachineAllowed(ctx context.Context, machine string, id string) bool {
	return h.feedPorts.MachineAllowed(ctx, machine, id)
}

func (h feedHost) NotedSpaces(ctx context.Context, ids []string) map[string]string {
	return h.feedPorts.NotedSpaces(ctx, ids)
}

func (h feedHost) PendingInteractions() []proto.Interaction { return h.feedPorts.PendingInteractions() }

func (h feedHost) RoutineSessions(ctx context.Context) (map[string]string, bool) {
	return h.feedPorts.RoutineSessions(ctx)
}

func (h feedHost) SessionTodos(want map[[2]string]bool) map[[2]string][]string {
	return h.feedPorts.SessionTodos(want)
}

func (h feedHost) Shown(ctx context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem {
	return h.feedPorts.Shown(ctx, conversation, items)
}

func (h feedHost) Todo(id string) (kept, open bool) { return h.feedPorts.Todo(id) }

func (h feedHost) TodosHidden(ctx context.Context, ids []string) map[string]bool {
	return h.feedPorts.TodosHidden(ctx, ids)
}
