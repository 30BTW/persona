package assembly

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/skillimport"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// AvailabilityPorts are the root questions the availability metrics component asks.
type AvailabilityPorts = availabilityPorts

type availabilityPorts struct {
	AssistantConversation func(machine, session string) bool
	CloseRound            func(machine, session string) (string, time.Time, bool)
	ConversationMachine   func(ctx context.Context, id string) string
	IsBackground          func(ctx context.Context, id string) bool
	IsLeader              func(ctx context.Context, id string) bool
	IsMain                func(ctx context.Context, id string) bool
	Models                func() *models.Component
	OpenRound             func(machine, session string) (string, time.Time, bool)
	OpenTasks             func() int
	QueuedConversations   func(ctx context.Context, now time.Time) []availability.QueuedNow
	RenameRound           func(machine, session, from, to string) bool
	StartRound            func(machine, session, source string, at time.Time)
	TaskAsks              func(ctx context.Context, since time.Time) []availability.TaskAsk
	WorkEvent             func(machine, session, kind string, detail map[string]any)
	WorkEvents            func(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error)
}

// NewAvailability constructs the availability metrics component on the root's narrow ports.
func NewAvailability(base platform.Base, routes platform.Routes, sessions platform.SessionLookup,
	p AvailabilityPorts) *availability.Component {
	requirePorts("NewAvailability",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"SessionLookup", sessions != nil},
		portCheck{"AssistantConversation", p.AssistantConversation != nil},
		portCheck{"CloseRound", p.CloseRound != nil},
		portCheck{"ConversationMachine", p.ConversationMachine != nil},
		portCheck{"IsBackground", p.IsBackground != nil},
		portCheck{"IsLeader", p.IsLeader != nil},
		portCheck{"IsMain", p.IsMain != nil},
		portCheck{"Models", p.Models != nil},
		portCheck{"OpenRound", p.OpenRound != nil},
		portCheck{"OpenTasks", p.OpenTasks != nil},
		portCheck{"QueuedConversations", p.QueuedConversations != nil},
		portCheck{"RenameRound", p.RenameRound != nil},
		portCheck{"StartRound", p.StartRound != nil},
		portCheck{"TaskAsks", p.TaskAsks != nil},
		portCheck{"WorkEvent", p.WorkEvent != nil},
		portCheck{"WorkEvents", p.WorkEvents != nil},
	)
	return availability.New(availabilityHost{Base: base, Routes: routes, SessionLookup: sessions, availabilityPorts: p})
}

type availabilityHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	availabilityPorts
}

func (h availabilityHost) AssistantConversation(machine, session string) bool {
	return h.availabilityPorts.AssistantConversation(machine, session)
}
func (h availabilityHost) CloseRound(machine, session string) (string, time.Time, bool) {
	return h.availabilityPorts.CloseRound(machine, session)
}
func (h availabilityHost) ConversationMachine(ctx context.Context, id string) string {
	return h.availabilityPorts.ConversationMachine(ctx, id)
}
func (h availabilityHost) IsBackground(ctx context.Context, id string) bool {
	return h.availabilityPorts.IsBackground(ctx, id)
}
func (h availabilityHost) IsLeader(ctx context.Context, id string) bool {
	return h.availabilityPorts.IsLeader(ctx, id)
}
func (h availabilityHost) IsMain(ctx context.Context, id string) bool {
	return h.availabilityPorts.IsMain(ctx, id)
}
func (h availabilityHost) Models() *models.Component { return h.availabilityPorts.Models() }
func (h availabilityHost) OpenRound(machine, session string) (string, time.Time, bool) {
	return h.availabilityPorts.OpenRound(machine, session)
}
func (h availabilityHost) OpenTasks() int { return h.availabilityPorts.OpenTasks() }
func (h availabilityHost) QueuedConversations(ctx context.Context, now time.Time) []availability.QueuedNow {
	return h.availabilityPorts.QueuedConversations(ctx, now)
}
func (h availabilityHost) RenameRound(machine, session, from, to string) bool {
	return h.availabilityPorts.RenameRound(machine, session, from, to)
}
func (h availabilityHost) StartRound(machine, session, source string, at time.Time) {
	h.availabilityPorts.StartRound(machine, session, source, at)
}
func (h availabilityHost) TaskAsks(ctx context.Context, since time.Time) []availability.TaskAsk {
	return h.availabilityPorts.TaskAsks(ctx, since)
}
func (h availabilityHost) WorkEvent(machine, session, kind string, detail map[string]any) {
	h.availabilityPorts.WorkEvent(machine, session, kind, detail)
}
func (h availabilityHost) WorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error) {
	return h.availabilityPorts.WorkEvents(ctx, since)
}

// HealthTellPorts are the root questions Tell Health asks.
type HealthTellPorts = healthTellPorts

type healthTellPorts struct {
	HealthDisabled    func() bool
	MachineID         func(ctx context.Context) string
	NoteReportTurn    func(session string)
	SendText          func(ctx context.Context, ref assistantwire.SessionRef, text, clientMsgID string) error
	StartUserSignedIn func(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
	TrainingChatOpen  func(ctx context.Context, machine, session string, ongoing bool) bool
	UserSpoke         func(ctx context.Context, ref assistantwire.SessionRef)
}

// NewHealthTell constructs Tell Health on the root's narrow ports and its claimed-tool surface. Required platform,
// claim, delivery, and Health-disabled gate ports are verified at construction time so none can be silently dropped.
func NewHealthTell(base platform.Base, claim healthtell.ClaimHost, p HealthTellPorts) *healthtell.Component {
	requireHealthTellPorts(base, claim, p)
	c := healthtell.New(
		healthTellHost{Base: base, healthTellPorts: p},
		healthtell.WithHealthDisabled(p.HealthDisabled),
	)
	c.SetClaimHost(claim)
	return c
}

func requireHealthTellPorts(base platform.Base, claim healthtell.ClaimHost, p HealthTellPorts) {
	requirePorts("NewHealthTell",
		portCheck{"Base", base != nil},
		portCheck{"ClaimHost", claim != nil},
		portCheck{"HealthDisabled", p.HealthDisabled != nil},
		portCheck{"MachineID", p.MachineID != nil},
		portCheck{"NoteReportTurn", p.NoteReportTurn != nil},
		portCheck{"SendText", p.SendText != nil},
		portCheck{"StartUserSignedIn", p.StartUserSignedIn != nil},
		portCheck{"TrainingChatOpen", p.TrainingChatOpen != nil},
		portCheck{"UserSpoke", p.UserSpoke != nil},
	)
}

type healthTellHost struct {
	platform.Base
	healthTellPorts
}

var _ healthtell.Host = healthTellHost{}

func (h healthTellHost) MachineID(ctx context.Context) string {
	return h.healthTellPorts.MachineID(ctx)
}
func (h healthTellHost) NoteReportTurn(session string) { h.healthTellPorts.NoteReportTurn(session) }
func (h healthTellHost) SendText(ctx context.Context, ref assistantwire.SessionRef, text, clientMsgID string) error {
	return h.healthTellPorts.SendText(ctx, ref, text, clientMsgID)
}
func (h healthTellHost) StartUserSignedIn(ctx context.Context, p assistantwire.StartParams) (proto.Session, error) {
	return h.healthTellPorts.StartUserSignedIn(ctx, p)
}
func (h healthTellHost) TrainingChatOpen(ctx context.Context, machine, session string, ongoing bool) bool {
	return h.healthTellPorts.TrainingChatOpen(ctx, machine, session, ongoing)
}
func (h healthTellHost) UserSpoke(ctx context.Context, ref assistantwire.SessionRef) {
	h.healthTellPorts.UserSpoke(ctx, ref)
}

// NorthStarPorts are the root questions the north-star readout asks.
type NorthStarPorts = northStarPorts

type northStarPorts struct {
	Build           func() string
	HistoryTimeout  func() time.Duration
	SessionTodo     func(ctx context.Context, machine, session string) (string, bool)
	StartEventWrite func(write func())
	WorkEvent       func(machine, session, kind string, detail map[string]any)
	WorkEventNow    func(ctx context.Context, machine, session, kind string, detail map[string]any)
}

// NewNorthStar constructs the north-star component on the root's narrow ports.
func NewNorthStar(base platform.Base, routes platform.Routes, p NorthStarPorts) *northstar.Component {
	requirePorts("NewNorthStar",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"Build", p.Build != nil},
		portCheck{"HistoryTimeout", p.HistoryTimeout != nil},
		portCheck{"SessionTodo", p.SessionTodo != nil},
		portCheck{"StartEventWrite", p.StartEventWrite != nil},
		portCheck{"WorkEvent", p.WorkEvent != nil},
		portCheck{"WorkEventNow", p.WorkEventNow != nil},
	)
	return northstar.New(northStarHost{Base: base, Routes: routes, northStarPorts: p})
}

type northStarHost struct {
	platform.Base
	platform.Routes
	northStarPorts
}

func (h northStarHost) Build() string { return h.northStarPorts.Build() }
func (h northStarHost) HistoryTimeout() time.Duration {
	return h.northStarPorts.HistoryTimeout()
}
func (h northStarHost) SessionTodo(ctx context.Context, machine, session string) (string, bool) {
	return h.northStarPorts.SessionTodo(ctx, machine, session)
}
func (h northStarHost) StartEventWrite(write func()) { h.northStarPorts.StartEventWrite(write) }
func (h northStarHost) WorkEvent(machine, session, kind string, detail map[string]any) {
	h.northStarPorts.WorkEvent(machine, session, kind, detail)
}
func (h northStarHost) WorkEventNow(ctx context.Context, machine, session, kind string, detail map[string]any) {
	h.northStarPorts.WorkEventNow(ctx, machine, session, kind, detail)
}

// SkillImportPorts are the root questions skill import asks.
type SkillImportPorts = skillImportPorts

type skillImportPorts struct {
	Ask                     func(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	AssistantMachine        func(ctx context.Context) string
	MissingAssistantMachine func(ctx context.Context) error
	AssistantCwd            func(d assistantwire.Device) string
	AssistantRel            func() string
	AssistantID             func() string
	SettingsChange          func() sync.Locker
}

// NewSkillImport constructs skill import on the root's narrow ports.
func NewSkillImport(base platform.Base, p SkillImportPorts) *skillimport.Component {
	requirePorts("NewSkillImport",
		portCheck{"Base", base != nil},
		portCheck{"Ask", p.Ask != nil},
		portCheck{"AssistantMachine", p.AssistantMachine != nil},
		portCheck{"MissingAssistantMachine", p.MissingAssistantMachine != nil},
		portCheck{"AssistantCwd", p.AssistantCwd != nil},
		portCheck{"AssistantRel", p.AssistantRel != nil},
		portCheck{"AssistantID", p.AssistantID != nil},
		portCheck{"SettingsChange", p.SettingsChange != nil},
	)
	return skillimport.New(&skillImportHost{Base: base, skillImportPorts: p})
}

type skillImportHost struct {
	platform.Base
	skillImportPorts
}

func (h *skillImportHost) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return h.skillImportPorts.Ask(ctx, ix)
}
func (h *skillImportHost) AssistantMachine(ctx context.Context) string {
	return h.skillImportPorts.AssistantMachine(ctx)
}
func (h *skillImportHost) MissingAssistantMachine(ctx context.Context) error {
	return h.skillImportPorts.MissingAssistantMachine(ctx)
}
func (h *skillImportHost) AssistantCwd(d assistantwire.Device) string {
	return h.skillImportPorts.AssistantCwd(d)
}
func (h *skillImportHost) AssistantRel() string { return h.skillImportPorts.AssistantRel() }
func (h *skillImportHost) AssistantID() string  { return h.skillImportPorts.AssistantID() }
func (h *skillImportHost) SettingsChange() sync.Locker {
	return h.skillImportPorts.SettingsChange()
}

// RegisterReporting registers the availability, north-star and skill-import entries.
func RegisterReporting(reg *seam.Registry, availability *availability.Component, northStar *northstar.Component,
	skillImport *skillimport.Component) {
	reg.Register(availabilityRoutes{component: availability})
	reg.Register(northStarRoutes{component: northStar})
	reg.Register(skillImportModule{component: skillImport})
}

type availabilityRoutes struct{ component *availability.Component }

func (m availabilityRoutes) Name() seam.ModuleName { return seam.NewModuleName("availability") }
func (m availabilityRoutes) Register(k seam.Kernel) {
	m.component.AvailabilityRoutesOn(kernelRoutes{k})
}

type northStarRoutes struct{ component *northstar.Component }

func (m northStarRoutes) Name() seam.ModuleName  { return seam.NewModuleName("north-star") }
func (m northStarRoutes) Register(k seam.Kernel) { m.component.RoutesOn(kernelRoutes{k}) }

type skillImportModule struct{ component *skillimport.Component }

func (m skillImportModule) Name() seam.ModuleName { return seam.NewModuleName("skill-import") }
func (m skillImportModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Tool(seam.NewTool("skill_import", func(ctx context.Context, raw json.RawMessage) (string, error) {
		machine, session := platform.ToolCallerFromContext(ctx)
		return m.component.Tool(ctx, machine, session, raw)
	}))
}
