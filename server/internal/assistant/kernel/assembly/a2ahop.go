package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A2AHopPorts are the settings, fleet, session, relay-book, launch and policy questions the A2A hop engine asks of
// the root. The exported alias names an unexported constructor record, keeping the composition API explicit without
// adding an exported-field record to the domain ratchet.
type A2AHopPorts = a2aHopPorts

type a2aHopPorts struct {
	Settings                      func(ctx context.Context) a2ahop.SettingsView
	TrackPolicy                   func(ctx context.Context, space string) a2ahop.TrackPolicyView
	SpaceTrack                    func(ctx context.Context, slug string) (a2ahop.TrackInfo, bool)
	ComputerState                 func(machine string) a2ahop.ComputerStateView
	WorkdirCatalog                func(ctx context.Context, dev a2ahop.Device) spaceprofileadapt.Catalog
	AssistantConversation         func(ctx context.Context, id string) (proto.Session, error)
	Models                        func() *models.Component
	MachineByName                 func(ctx context.Context, id string) (a2ahop.Device, bool)
	MachineKnown                  func(ctx context.Context, machine string) bool
	LogicalExecutionMachine       func(ctx context.Context, machine, session string) string
	FleetOn                       func() bool
	SessionNow                    func(ctx context.Context, machine, session string) (proto.Session, bool, error)
	LogicalPickConversation       func(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
	PhysicalDevices               func() any
	GuestOf                       func(ctx context.Context, machine, session string) ([]string, bool, error)
	SelfSpace                     func(ctx context.Context, self string) (string, bool)
	NodeExecutable                func(ctx context.Context, machine string) string
	IsA2ASubagent                 func(ctx context.Context, ref a2ahop.Ref) bool
	ArchivedRow                   func(ctx context.Context, machine, sid string) (proto.Session, bool, error)
	DeletedConversation           func(ctx context.Context, machine, id string) (a2ahop.DeletedConvView, bool, error)
	ConversationAvailable         func(ctx context.Context, machine, id string) error
	HiddenByDirectory             func(machine string, sess proto.Session) bool
	IsArchived                    func(id string) bool
	IsBackground                  func(ctx context.Context, id string) bool
	ConversationModelPurpose      func(ctx context.Context, machine, sid string) string
	ProbeUnlistedSession          func(ctx context.Context, machine, id string, matchPrefix bool) a2ahop.SessionPresenceView
	PendingInteractionsForSession func(machine, session string) []proto.Interaction
	MachinePending                func(ctx context.Context, machine string) bool
	JustMeNow                     func(machine, session string) bool
	IsAssistantRow                func(c proto.Session) bool
	IsAside                       func(ctx context.Context, id string) bool
	OutwardReader                 func(ctx context.Context, machine, session string) bool
	AssistantCaller               func(ctx context.Context, machine, session string) bool
	ListedAssistant               func(machine, session string) bool
	IsShadowedAssistant           func(ctx context.Context, machine, sid string) bool
	SessionSpacePolicyBlocked     func(ctx context.Context, hintMachine, sid string) bool
	QuoteWords                    func(ctx context.Context, quote any) any
	RelayText                     func(m a2ahop.Conv, words any) string
	CardShownInTurnWithPrev       func(to, id string, at time.Time, forWake bool) (time.Time, time.Time, bool)
	CommitCardShownInTurnWake     func(to, id string, at time.Time)
	UndoCardShownInTurn           func(to, id string, at, prevSince, prevInTurn time.Time) bool
	OwnerTurnActive               func(sessionID string, now time.Time) bool
	CheckHop                      func(ctx context.Context, from, to a2ahop.Ref, now time.Time, fromMain bool, maxHops int, verify a2ahop.HopVerifier) (hop int, answer bool, err error)
	ConsumeHopAnswer              func(ctx context.Context, fromSession string)
	RecordDeliveredHop            func(ctx context.Context, t *a2ahop.Task, e a2ahop.Event)
	TakeQueued                    func(conversation string, durable, reserve bool, drop func(a2ahop.Conv) bool) []a2ahop.Conv
	RestoreQueued                 func(conversation string, msgs []a2ahop.Conv) bool
	QueuedFor                     func(id string) int
	RelayDelivered                func(ctx context.Context, to string, m a2ahop.Conv)
	QueueFind                     func(id string, pred func(a2ahop.Conv) bool) (a2ahop.Conv, bool)
	RelayCanExpandEvent           func(ctx context.Context, machine, session string) bool
	BudgetSystemEvent             func(ctx context.Context, machine, session string, event a2ahop.SystemEventView) (string, error)
	PublishSessions               func(machine string)
	PutConversationCategories     func(ctx context.Context, machine, sid string, params map[string]any)
	DismissAgentSendReplyTarget   func(self string, ref a2ahop.SessionRef, at time.Time)
	NotifyMCPChanges              func()
	CredentialRevoked             func(ctx context.Context, id string) (bool, error)
	ManagerID                     func() string
	AdoptedTaskEntry              func(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff
	StartResolved                 func(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody a2ahop.CustodyMeta) (proto.Session, error)
	PrepareSpace                  func(ctx context.Context, machine, space string) (string, error)
	AgentWorkdirBlocked           func(ctx context.Context, m a2ahop.Device, cwd string) bool
	CallerCwd                     func(ctx context.Context, machine, session string) string
	CallerCapabilityCeiling       func(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string)
	CheckDispatchCapacity         func(ctx context.Context, from a2ahop.Ref, now time.Time, surface string) error
	DispatchAdmitLock             func()
	DispatchAdmitUnlock           func()
	AgentStartListTimeout         func() time.Duration
	StartResultUnknown            func(err error) bool
	SendUnknown                   func(err error) bool
	RecordA2ASubagent             func(t *a2ahop.Task)
	ForgetA2ASubagent             func(taskID string)
	A2ACanSendMessage             func(ctx context.Context, from, to a2ahop.Ref, text string) error
	AdmitA2ALaunchBudget          func(ctx context.Context, from a2ahop.Ref, taskID string) error
	AdmitA2AStopLoss              func(ctx context.Context, from, to a2ahop.Ref, launcher, model string) error
	PropagateA2ATaint             func(ctx context.Context, from a2ahop.Ref, extra *proto.ContentTaint, text string, sessionScoped bool) *proto.ContentTaint
	RecordSessionContentTaint     func(machine, session string, ct *proto.ContentTaint)
}

// NewA2AHop constructs the stateful A2A engine on the root's narrow ports. The wake and in-turn books stay shared
// with the Service because relay delivery and the root's relay callers read the same entries.
func NewA2AHop(base platform.Base, sessions platform.SessionLookup, wakes *a2ahop.WakeBook,
	inTurn *inturn.Book[a2ahop.Note], p A2AHopPorts) *a2ahop.Engine {
	return a2ahop.New(a2aHopHost{Base: base, SessionLookup: sessions, a2aHopPorts: p}, wakes, inTurn)
}

type a2aHopHost struct {
	platform.Base
	platform.SessionLookup
	a2aHopPorts
}

var (
	_ a2ahop.Deps = a2aHopHost{}
	// The engine probes these through optional assertions, so the main Deps interface does not require them. The old
	// root adapter implemented all four and they must stay present.
	_ interface {
		AdmitA2ALaunchBudget(ctx context.Context, from a2ahop.Ref, taskID string) error
	} = a2aHopHost{}
	_ interface {
		AdmitA2AStopLoss(ctx context.Context, from, to a2ahop.Ref, launcher, model string) error
	} = a2aHopHost{}
	_ interface {
		PropagateA2ATaint(ctx context.Context, from a2ahop.Ref, extra *proto.ContentTaint, text string, sessionScoped bool) *proto.ContentTaint
		RecordSessionContentTaint(machine, session string, ct *proto.ContentTaint)
	} = a2aHopHost{}
)

func (h a2aHopHost) Settings(ctx context.Context) a2ahop.SettingsView {
	return h.a2aHopPorts.Settings(ctx)
}

func (h a2aHopHost) TrackPolicy(ctx context.Context, space string) a2ahop.TrackPolicyView {
	return h.a2aHopPorts.TrackPolicy(ctx, space)
}

func (h a2aHopHost) SpaceTrack(ctx context.Context, slug string) (a2ahop.TrackInfo, bool) {
	return h.a2aHopPorts.SpaceTrack(ctx, slug)
}

func (h a2aHopHost) ComputerState(machine string) a2ahop.ComputerStateView {
	return h.a2aHopPorts.ComputerState(machine)
}

func (h a2aHopHost) WorkdirCatalog(ctx context.Context, dev a2ahop.Device) spaceprofileadapt.Catalog {
	return h.a2aHopPorts.WorkdirCatalog(ctx, dev)
}

func (h a2aHopHost) AssistantConversation(ctx context.Context, id string) (proto.Session, error) {
	return h.a2aHopPorts.AssistantConversation(ctx, id)
}

func (h a2aHopHost) Models() *models.Component {
	return h.a2aHopPorts.Models()
}

func (h a2aHopHost) MachineByName(ctx context.Context, id string) (a2ahop.Device, bool) {
	return h.a2aHopPorts.MachineByName(ctx, id)
}

func (h a2aHopHost) MachineKnown(ctx context.Context, machine string) bool {
	return h.a2aHopPorts.MachineKnown(ctx, machine)
}

func (h a2aHopHost) LogicalExecutionMachine(ctx context.Context, machine, session string) string {
	return h.a2aHopPorts.LogicalExecutionMachine(ctx, machine, session)
}

func (h a2aHopHost) FleetOn() bool {
	return h.a2aHopPorts.FleetOn()
}

func (h a2aHopHost) SessionNow(ctx context.Context, machine, session string) (proto.Session, bool, error) {
	return h.a2aHopPorts.SessionNow(ctx, machine, session)
}

func (h a2aHopHost) LogicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return h.a2aHopPorts.LogicalPickConversation(ctx, machine, session)
}

func (h a2aHopHost) PhysicalDevices() any {
	return h.a2aHopPorts.PhysicalDevices()
}

func (h a2aHopHost) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return h.a2aHopPorts.GuestOf(ctx, machine, session)
}

func (h a2aHopHost) SelfSpace(ctx context.Context, self string) (string, bool) {
	return h.a2aHopPorts.SelfSpace(ctx, self)
}

func (h a2aHopHost) NodeExecutable(ctx context.Context, machine string) string {
	return h.a2aHopPorts.NodeExecutable(ctx, machine)
}

func (h a2aHopHost) IsA2ASubagent(ctx context.Context, ref a2ahop.Ref) bool {
	return h.a2aHopPorts.IsA2ASubagent(ctx, ref)
}

func (h a2aHopHost) ArchivedRow(ctx context.Context, machine, sid string) (proto.Session, bool, error) {
	return h.a2aHopPorts.ArchivedRow(ctx, machine, sid)
}

func (h a2aHopHost) DeletedConversation(ctx context.Context, machine, id string) (a2ahop.DeletedConvView, bool, error) {
	return h.a2aHopPorts.DeletedConversation(ctx, machine, id)
}

func (h a2aHopHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.a2aHopPorts.ConversationAvailable(ctx, machine, id)
}

func (h a2aHopHost) HiddenByDirectory(machine string, sess proto.Session) bool {
	return h.a2aHopPorts.HiddenByDirectory(machine, sess)
}

func (h a2aHopHost) IsArchived(id string) bool {
	return h.a2aHopPorts.IsArchived(id)
}

func (h a2aHopHost) IsBackground(ctx context.Context, id string) bool {
	return h.a2aHopPorts.IsBackground(ctx, id)
}

func (h a2aHopHost) ConversationModelPurpose(ctx context.Context, machine, sid string) string {
	return h.a2aHopPorts.ConversationModelPurpose(ctx, machine, sid)
}

func (h a2aHopHost) ProbeUnlistedSession(ctx context.Context, machine, id string, matchPrefix bool) a2ahop.SessionPresenceView {
	return h.a2aHopPorts.ProbeUnlistedSession(ctx, machine, id, matchPrefix)
}

func (h a2aHopHost) PendingInteractionsForSession(machine, session string) []proto.Interaction {
	return h.a2aHopPorts.PendingInteractionsForSession(machine, session)
}

func (h a2aHopHost) MachinePending(ctx context.Context, machine string) bool {
	return h.a2aHopPorts.MachinePending(ctx, machine)
}

func (h a2aHopHost) JustMeNow(machine, session string) bool {
	return h.a2aHopPorts.JustMeNow(machine, session)
}

func (h a2aHopHost) IsAssistantRow(c proto.Session) bool {
	return h.a2aHopPorts.IsAssistantRow(c)
}

func (h a2aHopHost) IsAside(ctx context.Context, id string) bool {
	return h.a2aHopPorts.IsAside(ctx, id)
}

func (h a2aHopHost) OutwardReader(ctx context.Context, machine, session string) bool {
	return h.a2aHopPorts.OutwardReader(ctx, machine, session)
}

func (h a2aHopHost) AssistantCaller(ctx context.Context, machine, session string) bool {
	return h.a2aHopPorts.AssistantCaller(ctx, machine, session)
}

func (h a2aHopHost) ListedAssistant(machine, session string) bool {
	return h.a2aHopPorts.ListedAssistant(machine, session)
}

func (h a2aHopHost) IsShadowedAssistant(ctx context.Context, machine, sid string) bool {
	return h.a2aHopPorts.IsShadowedAssistant(ctx, machine, sid)
}

func (h a2aHopHost) SessionSpacePolicyBlocked(ctx context.Context, hintMachine, sid string) bool {
	return h.a2aHopPorts.SessionSpacePolicyBlocked(ctx, hintMachine, sid)
}

func (h a2aHopHost) QuoteWords(ctx context.Context, quote any) any {
	return h.a2aHopPorts.QuoteWords(ctx, quote)
}

func (h a2aHopHost) RelayText(m a2ahop.Conv, words any) string {
	return h.a2aHopPorts.RelayText(m, words)
}

func (h a2aHopHost) CardShownInTurnWithPrev(to, id string, at time.Time, forWake bool) (time.Time, time.Time, bool) {
	return h.a2aHopPorts.CardShownInTurnWithPrev(to, id, at, forWake)
}

func (h a2aHopHost) CommitCardShownInTurnWake(to, id string, at time.Time) {
	h.a2aHopPorts.CommitCardShownInTurnWake(to, id, at)
}

func (h a2aHopHost) UndoCardShownInTurn(to, id string, at, prevSince, prevInTurn time.Time) bool {
	return h.a2aHopPorts.UndoCardShownInTurn(to, id, at, prevSince, prevInTurn)
}

func (h a2aHopHost) OwnerTurnActive(sessionID string, now time.Time) bool {
	return h.a2aHopPorts.OwnerTurnActive(sessionID, now)
}

func (h a2aHopHost) CheckHop(ctx context.Context, from, to a2ahop.Ref, now time.Time, fromMain bool, maxHops int, verify a2ahop.HopVerifier) (hop int, answer bool, err error) {
	return h.a2aHopPorts.CheckHop(ctx, from, to, now, fromMain, maxHops, verify)
}

func (h a2aHopHost) ConsumeHopAnswer(ctx context.Context, fromSession string) {
	h.a2aHopPorts.ConsumeHopAnswer(ctx, fromSession)
}

func (h a2aHopHost) RecordDeliveredHop(ctx context.Context, t *a2ahop.Task, e a2ahop.Event) {
	h.a2aHopPorts.RecordDeliveredHop(ctx, t, e)
}

func (h a2aHopHost) TakeQueued(conversation string, durable, reserve bool, drop func(a2ahop.Conv) bool) []a2ahop.Conv {
	return h.a2aHopPorts.TakeQueued(conversation, durable, reserve, drop)
}

func (h a2aHopHost) RestoreQueued(conversation string, msgs []a2ahop.Conv) bool {
	return h.a2aHopPorts.RestoreQueued(conversation, msgs)
}

func (h a2aHopHost) QueuedFor(id string) int {
	return h.a2aHopPorts.QueuedFor(id)
}

func (h a2aHopHost) RelayDelivered(ctx context.Context, to string, m a2ahop.Conv) {
	h.a2aHopPorts.RelayDelivered(ctx, to, m)
}

func (h a2aHopHost) QueueFind(id string, pred func(a2ahop.Conv) bool) (a2ahop.Conv, bool) {
	return h.a2aHopPorts.QueueFind(id, pred)
}

func (h a2aHopHost) RelayCanExpandEvent(ctx context.Context, machine, session string) bool {
	return h.a2aHopPorts.RelayCanExpandEvent(ctx, machine, session)
}

func (h a2aHopHost) BudgetSystemEvent(ctx context.Context, machine, session string, event a2ahop.SystemEventView) (string, error) {
	return h.a2aHopPorts.BudgetSystemEvent(ctx, machine, session, event)
}

func (h a2aHopHost) PublishSessions(machine string) {
	h.a2aHopPorts.PublishSessions(machine)
}

func (h a2aHopHost) PutConversationCategories(ctx context.Context, machine, sid string, params map[string]any) {
	h.a2aHopPorts.PutConversationCategories(ctx, machine, sid, params)
}

func (h a2aHopHost) DismissAgentSendReplyTarget(self string, ref a2ahop.SessionRef, at time.Time) {
	h.a2aHopPorts.DismissAgentSendReplyTarget(self, ref, at)
}

func (h a2aHopHost) NotifyMCPChanges() {
	h.a2aHopPorts.NotifyMCPChanges()
}

func (h a2aHopHost) CredentialRevoked(ctx context.Context, id string) (bool, error) {
	return h.a2aHopPorts.CredentialRevoked(ctx, id)
}

func (h a2aHopHost) ManagerID() string {
	return h.a2aHopPorts.ManagerID()
}

func (h a2aHopHost) AdoptedTaskEntry(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff {
	return h.a2aHopPorts.AdoptedTaskEntry(ctx, machine, c)
}

func (h a2aHopHost) StartResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody a2ahop.CustodyMeta) (proto.Session, error) {
	return h.a2aHopPorts.StartResolved(ctx, r, params, custody)
}

func (h a2aHopHost) PrepareSpace(ctx context.Context, machine, space string) (string, error) {
	return h.a2aHopPorts.PrepareSpace(ctx, machine, space)
}

func (h a2aHopHost) AgentWorkdirBlocked(ctx context.Context, m a2ahop.Device, cwd string) bool {
	return h.a2aHopPorts.AgentWorkdirBlocked(ctx, m, cwd)
}

func (h a2aHopHost) CallerCwd(ctx context.Context, machine, session string) string {
	return h.a2aHopPorts.CallerCwd(ctx, machine, session)
}

func (h a2aHopHost) CallerCapabilityCeiling(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string) {
	return h.a2aHopPorts.CallerCapabilityCeiling(ctx, machine, sessionID, assistantEntry...)
}

func (h a2aHopHost) CheckDispatchCapacity(ctx context.Context, from a2ahop.Ref, now time.Time, surface string) error {
	return h.a2aHopPorts.CheckDispatchCapacity(ctx, from, now, surface)
}

func (h a2aHopHost) DispatchAdmitLock() {
	h.a2aHopPorts.DispatchAdmitLock()
}

func (h a2aHopHost) DispatchAdmitUnlock() {
	h.a2aHopPorts.DispatchAdmitUnlock()
}

func (h a2aHopHost) AgentStartListTimeout() time.Duration {
	return h.a2aHopPorts.AgentStartListTimeout()
}

func (h a2aHopHost) StartResultUnknown(err error) bool {
	return h.a2aHopPorts.StartResultUnknown(err)
}

func (h a2aHopHost) SendUnknown(err error) bool {
	return h.a2aHopPorts.SendUnknown(err)
}

func (h a2aHopHost) RecordA2ASubagent(t *a2ahop.Task) {
	h.a2aHopPorts.RecordA2ASubagent(t)
}

func (h a2aHopHost) ForgetA2ASubagent(taskID string) {
	h.a2aHopPorts.ForgetA2ASubagent(taskID)
}

func (h a2aHopHost) A2ACanSendMessage(ctx context.Context, from, to a2ahop.Ref, text string) error {
	return h.a2aHopPorts.A2ACanSendMessage(ctx, from, to, text)
}

func (h a2aHopHost) AdmitA2ALaunchBudget(ctx context.Context, from a2ahop.Ref, taskID string) error {
	return h.a2aHopPorts.AdmitA2ALaunchBudget(ctx, from, taskID)
}

func (h a2aHopHost) AdmitA2AStopLoss(ctx context.Context, from, to a2ahop.Ref, launcher, model string) error {
	return h.a2aHopPorts.AdmitA2AStopLoss(ctx, from, to, launcher, model)
}

func (h a2aHopHost) PropagateA2ATaint(ctx context.Context, from a2ahop.Ref, extra *proto.ContentTaint, text string, sessionScoped bool) *proto.ContentTaint {
	return h.a2aHopPorts.PropagateA2ATaint(ctx, from, extra, text, sessionScoped)
}

func (h a2aHopHost) RecordSessionContentTaint(machine, session string, ct *proto.ContentTaint) {
	h.a2aHopPorts.RecordSessionContentTaint(machine, session, ct)
}
