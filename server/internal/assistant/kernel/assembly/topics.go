package assembly

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TopicsPorts are the conversation-link, settings, history, space and to-do questions the topics ask of the root.
// The exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type TopicsPorts = topicsPorts

type topicsPorts struct {
	ConversationLink           func(session, machine string) string
	AutoOn                     func(ctx context.Context) bool
	ContextOn                  func(ctx context.Context) bool
	ConversationEvent          func(ctx context.Context, conversation string, ev any)
	HistoryEligible            func(ctx context.Context, machine string, sid string) bool
	HistorySession             func(ctx context.Context, machine string, sid string) (proto.Session, bool)
	IsBackgroundSession        func(ctx context.Context, id string) bool
	IsGuest                    func(ctx context.Context, machine string, session string) bool
	KnowledgeModel             func() topics.JSONModel
	LogicalChanged             func()
	LogicalConversationSpace   func(ctx context.Context, c *db.LogicalConversation) (string, bool)
	LogicalFullItem            func(ctx context.Context, c *db.LogicalConversation, method string, p durablehistory.Params) (json.RawMessage, error)
	LogicalHistoryPage         func(ctx context.Context, st topics.LogicalStore, c *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error)
	NoteSpace                  func(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool
	Persistent                 func(ctx context.Context, machine string, id string) bool
	PhysicalAliases            func(machine string) []string
	PhysicalHistoryCall        func(ctx context.Context, machine string, method string, p any, out any) error
	PhysicalSameMachine        func(a string, b string) bool
	RecoverySpace              func(ctx context.Context, p assistantwire.ContextParams) (string, bool)
	RequestMachine             func(ctx context.Context, id string) string
	SourceExecutionIdentity    func(ctx context.Context, machine string, row proto.Session, listed bool) (engine, launcher string)
	SpaceConversationOnMachine func(ctx context.Context, machine string, id string, in *string) (proto.Session, error)
	TodoJourney                func(ctx context.Context, todoID string) (topicprogress.JourneyInput, error)
	TodoOpen                   func(ctx context.Context, todoID string) bool
	TodoViews                  func(ctx context.Context, rows []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection
	WithRequestDeviceMemo      func(ctx context.Context) context.Context
}

// NewTopics constructs the conversation topics component on the root's narrow ports.
func NewTopics(base platform.Base, routes platform.Routes, p TopicsPorts, opts ...topics.BridgeOption) *topics.Component {
	requirePorts("NewTopics",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"ConversationLink", p.ConversationLink != nil},
		portCheck{"AutoOn", p.AutoOn != nil},
		portCheck{"ContextOn", p.ContextOn != nil},
		portCheck{"ConversationEvent", p.ConversationEvent != nil},
		portCheck{"HistoryEligible", p.HistoryEligible != nil},
		portCheck{"HistorySession", p.HistorySession != nil},
		portCheck{"IsBackgroundSession", p.IsBackgroundSession != nil},
		portCheck{"IsGuest", p.IsGuest != nil},
		portCheck{"KnowledgeModel", p.KnowledgeModel != nil},
		portCheck{"LogicalChanged", p.LogicalChanged != nil},
		portCheck{"LogicalConversationSpace", p.LogicalConversationSpace != nil},
		portCheck{"LogicalFullItem", p.LogicalFullItem != nil},
		portCheck{"LogicalHistoryPage", p.LogicalHistoryPage != nil},
		portCheck{"NoteSpace", p.NoteSpace != nil},
		portCheck{"Persistent", p.Persistent != nil},
		portCheck{"PhysicalAliases", p.PhysicalAliases != nil},
		portCheck{"PhysicalHistoryCall", p.PhysicalHistoryCall != nil},
		portCheck{"PhysicalSameMachine", p.PhysicalSameMachine != nil},
		portCheck{"RecoverySpace", p.RecoverySpace != nil},
		portCheck{"RequestMachine", p.RequestMachine != nil},
		portCheck{"SourceExecutionIdentity", p.SourceExecutionIdentity != nil},
		portCheck{"SpaceConversationOnMachine", p.SpaceConversationOnMachine != nil},
		portCheck{"TodoJourney", p.TodoJourney != nil},
		portCheck{"TodoOpen", p.TodoOpen != nil},
		portCheck{"TodoViews", p.TodoViews != nil},
		portCheck{"WithRequestDeviceMemo", p.WithRequestDeviceMemo != nil},
	)
	return topics.New(topicsHost{Base: base, Routes: routes, topicsPorts: p}, opts...)
}

type topicsHost struct {
	platform.Base
	platform.Routes
	topicsPorts
}

var _ topics.Host = topicsHost{}

func (h topicsHost) ConversationLink(session, machine string) string {
	return h.topicsPorts.ConversationLink(session, machine)
}

func (h topicsHost) AutoOn(ctx context.Context) bool { return h.topicsPorts.AutoOn(ctx) }

func (h topicsHost) ContextOn(ctx context.Context) bool { return h.topicsPorts.ContextOn(ctx) }

func (h topicsHost) ConversationEvent(ctx context.Context, conversation string, ev any) {
	h.topicsPorts.ConversationEvent(ctx, conversation, ev)
}

func (h topicsHost) HistoryEligible(ctx context.Context, machine string, sid string) bool {
	return h.topicsPorts.HistoryEligible(ctx, machine, sid)
}

func (h topicsHost) HistorySession(ctx context.Context, machine string, sid string) (proto.Session, bool) {
	return h.topicsPorts.HistorySession(ctx, machine, sid)
}

func (h topicsHost) IsBackgroundSession(ctx context.Context, id string) bool {
	return h.topicsPorts.IsBackgroundSession(ctx, id)
}

func (h topicsHost) IsGuest(ctx context.Context, machine string, session string) bool {
	return h.topicsPorts.IsGuest(ctx, machine, session)
}

func (h topicsHost) KnowledgeModel() topics.JSONModel { return h.topicsPorts.KnowledgeModel() }

func (h topicsHost) LogicalChanged() { h.topicsPorts.LogicalChanged() }

func (h topicsHost) LogicalConversationSpace(ctx context.Context, c *db.LogicalConversation) (string, bool) {
	return h.topicsPorts.LogicalConversationSpace(ctx, c)
}

func (h topicsHost) LogicalFullItem(ctx context.Context, c *db.LogicalConversation, method string, p durablehistory.Params) (json.RawMessage, error) {
	return h.topicsPorts.LogicalFullItem(ctx, c, method, p)
}

func (h topicsHost) LogicalHistoryPage(ctx context.Context, st topics.LogicalStore, c *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error) {
	return h.topicsPorts.LogicalHistoryPage(ctx, st, c, p)
}

func (h topicsHost) NoteSpace(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool {
	return h.topicsPorts.NoteSpace(ctx, machine, id, row, listed)
}

func (h topicsHost) Persistent(ctx context.Context, machine string, id string) bool {
	return h.topicsPorts.Persistent(ctx, machine, id)
}

func (h topicsHost) PhysicalAliases(machine string) []string {
	return h.topicsPorts.PhysicalAliases(machine)
}

func (h topicsHost) PhysicalHistoryCall(ctx context.Context, machine string, method string, p any, out any) error {
	return h.topicsPorts.PhysicalHistoryCall(ctx, machine, method, p, out)
}

func (h topicsHost) PhysicalSameMachine(a string, b string) bool {
	return h.topicsPorts.PhysicalSameMachine(a, b)
}

func (h topicsHost) RecoverySpace(ctx context.Context, p assistantwire.ContextParams) (string, bool) {
	return h.topicsPorts.RecoverySpace(ctx, p)
}

func (h topicsHost) RequestMachine(ctx context.Context, id string) string {
	return h.topicsPorts.RequestMachine(ctx, id)
}

func (h topicsHost) SourceExecutionIdentity(ctx context.Context, machine string, row proto.Session, listed bool) (string, string) {
	return h.topicsPorts.SourceExecutionIdentity(ctx, machine, row, listed)
}

func (h topicsHost) SpaceConversationOnMachine(ctx context.Context, machine string, id string, in *string) (proto.Session, error) {
	return h.topicsPorts.SpaceConversationOnMachine(ctx, machine, id, in)
}

func (h topicsHost) TodoJourney(ctx context.Context, todoID string) (topicprogress.JourneyInput, error) {
	return h.topicsPorts.TodoJourney(ctx, todoID)
}

func (h topicsHost) TodoOpen(ctx context.Context, todoID string) bool {
	return h.topicsPorts.TodoOpen(ctx, todoID)
}

func (h topicsHost) TodoViews(ctx context.Context, rows []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
	return h.topicsPorts.TodoViews(ctx, rows)
}

func (h topicsHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return h.topicsPorts.WithRequestDeviceMemo(ctx)
}
