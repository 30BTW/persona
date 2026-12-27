package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// ModelsPorts are the fleet, logical-conversation, settings, start and task questions the models ask of the root.
// The exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type ModelsPorts = modelsPorts

type modelsPorts struct {
	AdmissionLauncherGroups    func(ctx context.Context) ([]models.LauncherGroup, bool)
	AgyNodeConfigureCall       func(ctx context.Context, machine string) (devicewire.NodeCall, bool)
	AssistantDefaultLauncher   func(ctx context.Context) string
	AssistantID                func() string
	ModelPurposeAllowed        func(ctx context.Context, purpose string) bool
	BotmuxOwnerNodeCall        func(ctx context.Context, machine string) (devicewire.NodeCall, bool)
	Canonical                  func(machine string) string
	ConversationMachine        func(ctx context.Context, sid string, machine string) string
	RootMachine                func(sid, machine string) string
	SameConversationMachine    func(sid, a, b string) bool
	DeviceLayer                func() models.DeviceLayer
	ExternalScope              func(ctx context.Context, machine string, sid string) bool
	ExternalStartScope         func(ctx context.Context, machine string, sid string, pick models.ModelPick) bool
	FleetOn                    func() bool
	GatewayPool                func(ctx context.Context, launcher string) (models.GatewayQuotaPool, bool)
	LauncherNow                func(ctx context.Context) string
	LogicalAdapterPick         func(ctx context.Context, machine string, row proto.Session, launcher string) error
	LogicalExecutionMachine    func(ctx context.Context, machine string, session string) string
	LogicalIndex               func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error)
	LogicalLiveTarget          func(machine string) (string, string, bool)
	LogicalPickConversation    func(ctx context.Context, machine string, session string) (*db.LogicalConversation, error)
	LogicalUpdatePick          func(ctx context.Context, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error)
	MachineByName              func(ctx context.Context, id string) (assistantwire.Device, bool)
	MachinePending             func(ctx context.Context, machine string) bool
	MainMachine                func(ctx context.Context) string
	NameDesktopStart           func(machine string, started assistantwire.StartedSession)
	NewLinkedTodo              func(ctx context.Context, title string, notes string, machine string, sid string, cwd string, agent string) (string, error)
	NodeSessionsWhere          func(machine string, keep func(*proto.Session) bool) ([]proto.Session, int)
	OrcaChatStarts             func(ctx context.Context, machine string) bool
	PhysicalDeviceLayer        func() models.DeviceLayer
	PlacementCandidate         func(ctx context.Context, machine string, rank *int)
	PlacementHit               func(ctx context.Context, machine string, key string, args i18n.Args)
	PlacementReason            func(ctx context.Context, key string)
	ProfileChanged             func(ctx context.Context)
	ModelPickChanged           func(ctx context.Context, sid string)
	ReportedModelsChanged      func(ctx context.Context, launcher string)
	SameMachine                func(a string, b string) bool
	SavedEffectiveLauncher     func(ctx context.Context) (string, bool)
	SavedLauncher              func(ctx context.Context) (string, bool)
	SecretRefs                 func() models.LauncherSecrets
	Settings                   func(ctx context.Context) models.SettingsView
	SettleDelay                func(ctx context.Context) time.Duration
	SpaceDispatchDefaults      func(ctx context.Context, space string) assistantwire.LaunchDefaultsInput
	Standalone                 func() bool
	StartEventWrite            func(write func())
	StartResolvedFrom          func(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error)
	StoreInstalled             func() bool
	SupervisionPickerLaunchers func(list []assistantwire.ConfiguredLauncher, unavailable []models.UnavailableLauncher, lang i18n.Lang) ([]assistantwire.ConfiguredLauncher, []models.UnavailableLauncher)
	TaskModelOn                func(ctx context.Context, machine string, inherited assistantwire.ModelBinding) (assistantwire.ModelBinding, error)
	TaskTierCandidates         func(ctx context.Context, tier string, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error)
	TaskViews                  func(ctx context.Context) []assistantwire.TaskView
	LimitOfTurn                func(sess proto.Session) proto.Session
	LatestTurnError            func(sess proto.Session) (text, kind string)
	LogicalRefusal             func(ctx context.Context, code string) error
	IsVisitorConversation      func(ctx context.Context, machine, sid string) bool
	SwitchAllConversation      func(ctx context.Context, machine, sid string) (title string, role assistantwire.ModelConversationRole, purpose string)
	DirectionLeads             func(ctx context.Context) []string
	IsDirectionLead            func(ctx context.Context, sid string) bool
	DirectionPinPick           func(ctx context.Context, machine, sid string) (models.ModelPick, bool)
	FollowAcrossAgents         func(ctx context.Context) bool
	HistoryTimeout             func() time.Duration
	TaskStartTimeout           func() time.Duration
	AgentStartListTimeout      func() time.Duration
	WithRequestDeviceMemo      func(ctx context.Context) context.Context
	WithoutRequestDeviceMemo   func(ctx context.Context) context.Context
	WithRequestDevices         func(ctx context.Context, devs ...assistantwire.Device) context.Context
	InRequestDeviceMemo        func(ctx context.Context) bool
	WorkflowBudgetController   func() *workflowbudget.Controller
	OnWorkflowBudgetResumed    func(ctx context.Context, wf assistantwire.WorkflowID)
}

// NewModels constructs the models component on the root's narrow ports. Required policy, budget, direction, and
// isolation ports are verified at construction time so none can be silently dropped.
func NewModels(base platform.Base, routes platform.Routes, sessions platform.SessionLookup, request platform.Request, p ModelsPorts) *models.Component {
	requireModelsPorts(base, routes, sessions, request, p)
	h := modelsHost{Base: base, Routes: routes, SessionLookup: sessions, Request: request, modelsPorts: p}
	return models.New(
		h,
		models.WithDirections(h),
		models.WithConversationPolicy(h),
		models.WithWorkflowBudget(h),
	)
}

func requireModelsPorts(base platform.Base, routes platform.Routes, sessions platform.SessionLookup, request platform.Request, p ModelsPorts) {
	requirePorts("NewModels",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"SessionLookup", sessions != nil},
		portCheck{"Request", request != nil},
		portCheck{"Settings", p.Settings != nil},
		portCheck{"ConversationMachine", p.ConversationMachine != nil},
		portCheck{"LogicalExecutionMachine", p.LogicalExecutionMachine != nil},
		portCheck{"LogicalRefusal", p.LogicalRefusal != nil},
		portCheck{"ExternalScope", p.ExternalScope != nil},
		portCheck{"ExternalStartScope", p.ExternalStartScope != nil},
		portCheck{"ModelPurposeAllowed", p.ModelPurposeAllowed != nil},
		portCheck{"IsVisitorConversation", p.IsVisitorConversation != nil},
		portCheck{"ModelPickChanged", p.ModelPickChanged != nil},
		portCheck{"ReportedModelsChanged", p.ReportedModelsChanged != nil},
		portCheck{"SwitchAllConversation", p.SwitchAllConversation != nil},
		portCheck{"FollowAcrossAgents", p.FollowAcrossAgents != nil},
		portCheck{"IsDirectionLead", p.IsDirectionLead != nil},
		portCheck{"DirectionLeads", p.DirectionLeads != nil},
		portCheck{"DirectionPinPick", p.DirectionPinPick != nil},
		portCheck{"WorkflowBudgetController", p.WorkflowBudgetController != nil},
		portCheck{"OnWorkflowBudgetResumed", p.OnWorkflowBudgetResumed != nil},
	)
}

type modelsHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request
	modelsPorts
}

var (
	_ models.Host                   = modelsHost{}
	_ models.DirectionPort          = modelsHost{}
	_ models.ConversationPolicyPort = modelsHost{}
	_ models.WorkflowBudgetPort     = modelsHost{}
)

func (h modelsHost) AdmissionLauncherGroups(ctx context.Context) ([]models.LauncherGroup, bool) {
	return h.modelsPorts.AdmissionLauncherGroups(ctx)
}

func (h modelsHost) AgyNodeConfigureCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	return h.modelsPorts.AgyNodeConfigureCall(ctx, machine)
}

func (h modelsHost) AssistantDefaultLauncher(ctx context.Context) string {
	return h.modelsPorts.AssistantDefaultLauncher(ctx)
}

func (h modelsHost) AssistantID() string { return h.modelsPorts.AssistantID() }

func (h modelsHost) ModelPurposeAllowed(ctx context.Context, purpose string) bool {
	return h.modelsPorts.ModelPurposeAllowed(ctx, purpose)
}

func (h modelsHost) BotmuxOwnerNodeCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	return h.modelsPorts.BotmuxOwnerNodeCall(ctx, machine)
}

func (h modelsHost) Canonical(machine string) string { return h.modelsPorts.Canonical(machine) }

func (h modelsHost) ConversationMachine(ctx context.Context, sid string, machine string) string {
	return h.modelsPorts.ConversationMachine(ctx, sid, machine)
}

func (h modelsHost) RootMachine(sid, machine string) string {
	return h.modelsPorts.RootMachine(sid, machine)
}

func (h modelsHost) SameConversationMachine(sid, a, b string) bool {
	return h.modelsPorts.SameConversationMachine(sid, a, b)
}

func (h modelsHost) DeviceLayer() models.DeviceLayer { return h.modelsPorts.DeviceLayer() }

func (h modelsHost) ExternalScope(ctx context.Context, machine string, sid string) bool {
	return h.modelsPorts.ExternalScope(ctx, machine, sid)
}

func (h modelsHost) ExternalStartScope(ctx context.Context, machine string, sid string, pick models.ModelPick) bool {
	return h.modelsPorts.ExternalStartScope(ctx, machine, sid, pick)
}

func (h modelsHost) FleetOn() bool { return h.modelsPorts.FleetOn() }

func (h modelsHost) GatewayPool(ctx context.Context, launcher string) (models.GatewayQuotaPool, bool) {
	return h.modelsPorts.GatewayPool(ctx, launcher)
}

func (h modelsHost) LauncherNow(ctx context.Context) string { return h.modelsPorts.LauncherNow(ctx) }

func (h modelsHost) LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error {
	return h.modelsPorts.LogicalAdapterPick(ctx, machine, row, launcher)
}

func (h modelsHost) LogicalExecutionMachine(ctx context.Context, machine string, session string) string {
	return h.modelsPorts.LogicalExecutionMachine(ctx, machine, session)
}

func (h modelsHost) LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return h.modelsPorts.LogicalIndex()
}

func (h modelsHost) LogicalLiveTarget(machine string) (string, string, bool) {
	return h.modelsPorts.LogicalLiveTarget(machine)
}

func (h modelsHost) LogicalPickConversation(ctx context.Context, machine string, session string) (*db.LogicalConversation, error) {
	return h.modelsPorts.LogicalPickConversation(ctx, machine, session)
}

func (h modelsHost) LogicalUpdatePick(ctx context.Context, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	return h.modelsPorts.LogicalUpdatePick(ctx, session, change)
}

func (h modelsHost) MachineByName(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.modelsPorts.MachineByName(ctx, id)
}

func (h modelsHost) MachinePending(ctx context.Context, machine string) bool {
	return h.modelsPorts.MachinePending(ctx, machine)
}

func (h modelsHost) MainMachine(ctx context.Context) string { return h.modelsPorts.MainMachine(ctx) }

func (h modelsHost) NameDesktopStart(machine string, started assistantwire.StartedSession) {
	h.modelsPorts.NameDesktopStart(machine, started)
}

func (h modelsHost) NewLinkedTodo(ctx context.Context, title string, notes string, machine string, sid string, cwd string, agent string) (string, error) {
	return h.modelsPorts.NewLinkedTodo(ctx, title, notes, machine, sid, cwd, agent)
}

func (h modelsHost) NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int) {
	return h.modelsPorts.NodeSessionsWhere(machine, keep)
}

func (h modelsHost) OrcaChatStarts(ctx context.Context, machine string) bool {
	return h.modelsPorts.OrcaChatStarts(ctx, machine)
}

func (h modelsHost) PhysicalDeviceLayer() models.DeviceLayer {
	return h.modelsPorts.PhysicalDeviceLayer()
}

func (h modelsHost) PlacementCandidate(ctx context.Context, machine string, rank *int) {
	h.modelsPorts.PlacementCandidate(ctx, machine, rank)
}

func (h modelsHost) PlacementHit(ctx context.Context, machine string, key string, args i18n.Args) {
	h.modelsPorts.PlacementHit(ctx, machine, key, args)
}

func (h modelsHost) PlacementReason(ctx context.Context, key string) {
	h.modelsPorts.PlacementReason(ctx, key)
}

func (h modelsHost) ProfileChanged(ctx context.Context) { h.modelsPorts.ProfileChanged(ctx) }

func (h modelsHost) ModelPickChanged(ctx context.Context, sid string) {
	h.modelsPorts.ModelPickChanged(ctx, sid)
}

func (h modelsHost) ReportedModelsChanged(ctx context.Context, launcher string) {
	h.modelsPorts.ReportedModelsChanged(ctx, launcher)
}

func (h modelsHost) SameMachine(a string, b string) bool { return h.modelsPorts.SameMachine(a, b) }

func (h modelsHost) SavedEffectiveLauncher(ctx context.Context) (string, bool) {
	return h.modelsPorts.SavedEffectiveLauncher(ctx)
}

func (h modelsHost) SavedLauncher(ctx context.Context) (string, bool) {
	return h.modelsPorts.SavedLauncher(ctx)
}

func (h modelsHost) SecretRefs() models.LauncherSecrets { return h.modelsPorts.SecretRefs() }

func (h modelsHost) Settings(ctx context.Context) models.SettingsView {
	return h.modelsPorts.Settings(ctx)
}

func (h modelsHost) SettleDelay(ctx context.Context) time.Duration {
	return h.modelsPorts.SettleDelay(ctx)
}

func (h modelsHost) SpaceDispatchDefaults(ctx context.Context, space string) assistantwire.LaunchDefaultsInput {
	return h.modelsPorts.SpaceDispatchDefaults(ctx, space)
}

func (h modelsHost) Standalone() bool { return h.modelsPorts.Standalone() }

func (h modelsHost) StartEventWrite(write func()) { h.modelsPorts.StartEventWrite(write) }

func (h modelsHost) StartResolvedFrom(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error) {
	return h.modelsPorts.StartResolvedFrom(ctx, r, params, origin)
}

func (h modelsHost) StoreInstalled() bool { return h.modelsPorts.StoreInstalled() }

func (h modelsHost) SupervisionPickerLaunchers(list []assistantwire.ConfiguredLauncher, unavailable []models.UnavailableLauncher, lang i18n.Lang) ([]assistantwire.ConfiguredLauncher, []models.UnavailableLauncher) {
	return h.modelsPorts.SupervisionPickerLaunchers(list, unavailable, lang)
}

func (h modelsHost) TaskModelOn(ctx context.Context, machine string, inherited assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	return h.modelsPorts.TaskModelOn(ctx, machine, inherited)
}

func (h modelsHost) TaskTierCandidates(ctx context.Context, tier string, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error) {
	return h.modelsPorts.TaskTierCandidates(ctx, tier, machine, candidates, requireCatalog)
}

func (h modelsHost) TaskViews(ctx context.Context) []assistantwire.TaskView {
	return h.modelsPorts.TaskViews(ctx)
}

func (h modelsHost) LimitOfTurn(sess proto.Session) proto.Session {
	return h.modelsPorts.LimitOfTurn(sess)
}

func (h modelsHost) LatestTurnError(sess proto.Session) (text, kind string) {
	return h.modelsPorts.LatestTurnError(sess)
}

func (h modelsHost) LogicalRefusal(ctx context.Context, code string) error {
	return h.modelsPorts.LogicalRefusal(ctx, code)
}

func (h modelsHost) IsVisitorConversation(ctx context.Context, machine, sid string) bool {
	return h.modelsPorts.IsVisitorConversation(ctx, machine, sid)
}

func (h modelsHost) SwitchAllConversation(ctx context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string) {
	return h.modelsPorts.SwitchAllConversation(ctx, machine, sid)
}

func (h modelsHost) DirectionLeads(ctx context.Context) []string {
	return h.modelsPorts.DirectionLeads(ctx)
}

func (h modelsHost) IsDirectionLead(ctx context.Context, sid string) bool {
	return h.modelsPorts.IsDirectionLead(ctx, sid)
}

func (h modelsHost) DirectionPinPick(ctx context.Context, machine, sid string) (models.ModelPick, bool) {
	return h.modelsPorts.DirectionPinPick(ctx, machine, sid)
}

func (h modelsHost) FollowAcrossAgents(ctx context.Context) bool {
	return h.modelsPorts.FollowAcrossAgents(ctx)
}

func (h modelsHost) HistoryTimeout() time.Duration { return h.modelsPorts.HistoryTimeout() }

func (h modelsHost) TaskStartTimeout() time.Duration { return h.modelsPorts.TaskStartTimeout() }

func (h modelsHost) AgentStartListTimeout() time.Duration {
	return h.modelsPorts.AgentStartListTimeout()
}

func (h modelsHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return h.modelsPorts.WithRequestDeviceMemo(ctx)
}

func (h modelsHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	return h.modelsPorts.WithoutRequestDeviceMemo(ctx)
}

func (h modelsHost) WithRequestDevices(ctx context.Context, devs ...assistantwire.Device) context.Context {
	return h.modelsPorts.WithRequestDevices(ctx, devs...)
}

func (h modelsHost) InRequestDeviceMemo(ctx context.Context) bool {
	return h.modelsPorts.InRequestDeviceMemo(ctx)
}

func (h modelsHost) WorkflowBudgetController() *workflowbudget.Controller {
	ctrl := h.modelsPorts.WorkflowBudgetController()
	if ctrl == nil {
		panic("assembly.modelsHost: nil WorkflowBudgetController collaborator")
	}
	return ctrl
}

func (h modelsHost) OnWorkflowBudgetResumed(ctx context.Context, wf assistantwire.WorkflowID) {
	h.modelsPorts.OnWorkflowBudgetResumed(ctx, wf)
}
