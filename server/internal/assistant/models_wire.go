package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// models is the Service's models component (internal/assistant/models). New makes it; a Service a test builds as a
// literal gets one at its first use, with the empty books the Service's own fields had before the move (#23574).
func (s *Service) models() *models.Component {
	if c := s.modelsComponent.Load(); c != nil {
		return c
	}
	s.modelsComponent.CompareAndSwap(nil, models.New(modelsHost{s}))
	return s.modelsComponent.Load()
}

// modelsHost is the models component's Host: the Service it forwards to.
type modelsHost struct{ *Service }

var _ models.Host = modelsHost{}

func (h modelsHost) AdmissionLauncherGroups(ctx context.Context) ([]models.LauncherGroup, bool) {
	return h.admissionLauncherGroups(ctx)
}

func (h modelsHost) AgyNodeConfigureCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	return h.agyNodeConfigureCall(ctx, machine)
}

func (h modelsHost) AssistantDefaultLauncher(ctx context.Context) string {
	return h.assistantDefaultLauncher(ctx)
}

func (h modelsHost) AssistantID() string { return h.id }

func (h modelsHost) BotmuxOwnerNodeCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	return h.botmuxOwnerNodeCall(ctx, machine)
}

func (h modelsHost) Canonical(machine string) string { return h.canonical(machine) }

func (h modelsHost) ConversationMachine(ctx context.Context, sid string, machine string) string {
	return h.conversationMachine(ctx, sid, machine)
}

func (h modelsHost) DeviceLayer() models.DeviceLayer { return h.devs }

func (h modelsHost) ExternalScope(ctx context.Context, machine string, sid string) bool {
	return h.externalScope(ctx, machine, sid)
}

func (h modelsHost) ExternalStartScope(ctx context.Context, machine string, sid string, pick models.ModelPick) bool {
	return h.externalStartScope(ctx, machine, sid, pick)
}

func (h modelsHost) FleetOn() bool { return h.fleetOn() }

func (h modelsHost) GatewayPool(ctx context.Context, launcher string) (models.GatewayQuotaPool, bool) {
	return h.gatewayPool(ctx, launcher)
}

func (h modelsHost) Handle(pattern string, fn http.HandlerFunc) { h.handle(pattern, fn) }

func (h modelsHost) LauncherNow(ctx context.Context) string { return h.launcherNow(ctx) }

func (h modelsHost) LogicalAdapterPick(ctx context.Context, machine string, row proto.Session, launcher string) error {
	return h.logicalAdapterPick(ctx, machine, row, launcher)
}

func (h modelsHost) LogicalExecutionMachine(ctx context.Context, machine string, session string) string {
	return h.logicalExecutionMachine(ctx, machine, session)
}

func (h modelsHost) LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return h.logicalIndex()
}

func (h modelsHost) LogicalLiveTarget(machine string) (string, string, bool) {
	return h.logicalLiveTarget(machine)
}

func (h modelsHost) LogicalPickConversation(ctx context.Context, machine string, session string) (*db.LogicalConversation, error) {
	return h.logicalPickConversation(ctx, machine, session)
}

func (h modelsHost) LogicalUpdatePick(ctx context.Context, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	return h.logicalUpdatePick(ctx, session, change)
}

func (h modelsHost) MachineByName(ctx context.Context, id string) (Device, bool) {
	return h.machineByName(ctx, id)
}

func (h modelsHost) MachinePending(ctx context.Context, machine string) bool {
	return h.machinePending(ctx, machine)
}

func (h modelsHost) MainMachine(ctx context.Context) string { return h.mainMachine(ctx) }

func (h modelsHost) NameDesktopStart(machine string, started StartedSession) {
	h.nameDesktopStart(machine, started)
}

func (h modelsHost) NewLinkedTodo(ctx context.Context, title string, notes string, machine string, sid string, cwd string, agent string) (string, error) {
	return h.newLinkedTodo(ctx, title, notes, machine, sid, cwd, agent)
}

func (h modelsHost) NodeSession(machine string, id string) (proto.Session, bool) {
	return h.nodeSession(machine, id)
}

func (h modelsHost) NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int) {
	return h.nodeSessionsWhere(machine, keep)
}

func (h modelsHost) OrcaChatDefault(ctx context.Context, m Device, def map[string]any, host string) map[string]any {
	return h.orcaChatDefault(ctx, m, def, host)
}

func (h modelsHost) PhysicalDeviceLayer() models.DeviceLayer { return h.physicalDevices() }

func (h modelsHost) PlacementCandidate(ctx context.Context, machine string, rank *int) {
	h.placementCandidate(ctx, machine, rank)
}

func (h modelsHost) PlacementHit(ctx context.Context, machine string, key string, args i18n.Args) {
	h.placementHit(ctx, machine, key, args)
}

func (h modelsHost) PlacementReason(ctx context.Context, key string) { h.placementReason(ctx, key) }

func (h modelsHost) ProfileChanged(p0 context.Context) { h.Service.ProfileChanged(p0) }

func (h modelsHost) RequestLang(r *http.Request) i18n.Lang { return h.requestLang(r) }

func (h modelsHost) SameMachine(a string, b string) bool { return h.sameMachine(a, b) }

func (h modelsHost) SavedEffectiveLauncher(ctx context.Context) (string, bool) {
	return h.savedEffectiveLauncher(ctx)
}

func (h modelsHost) SavedLauncher(ctx context.Context) (string, bool) { return h.savedLauncher(ctx) }

func (h modelsHost) SecretRefs() models.LauncherSecrets { return h.refs }

func (h modelsHost) SendOnPick(ctx context.Context, machine string, sid string, p map[string]any, pick models.ModelPick, lang i18n.Lang) error {
	return h.sendOnPick(ctx, machine, sid, p, pick, lang)
}

func (h modelsHost) Settings(ctx context.Context) models.SettingsView { return h.modelSettings(ctx) }

func (h modelsHost) SettleDelay(ctx context.Context) time.Duration { return h.settleDelay(ctx) }

func (h modelsHost) SpaceDispatchDefaults(ctx context.Context, space string) assistantwire.LaunchDefaultsInput {
	return h.spaceDispatchDefaults(ctx, space)
}

func (h modelsHost) Standalone() bool { return h.standalone() }

func (h modelsHost) StartEventWrite(write func()) { h.startEventWrite(write) }

func (h modelsHost) StartResolvedFrom(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error) {
	return h.startResolvedFrom(ctx, r, params, origin)
}

func (h modelsHost) StoreInstalled() bool { return h.storeInstalled() }

func (h modelsHost) SupervisionPickerLaunchers(list []ConfiguredLauncher, unavailable []models.UnavailableLauncher, lang i18n.Lang) ([]ConfiguredLauncher, []models.UnavailableLauncher) {
	return h.supervisionPickerLaunchers(list, unavailable, lang)
}

func (h modelsHost) TaskModelBaseline(ctx context.Context, machine string) (ModelBinding, error) {
	return h.taskModelBaseline(ctx, machine)
}

func (h modelsHost) TaskTierCandidates(ctx context.Context, tier string, machine string, candidates []assistantwire.TierCandidate, requireCatalog bool) ([]assistantwire.TierCandidate, error) {
	return h.taskTierCandidates(ctx, tier, machine, candidates, requireCatalog)
}

func (h modelsHost) TaskViews(ctx context.Context) []TaskView { return h.taskViews(ctx) }

func (h modelsHost) LimitOfTurn(sess proto.Session) proto.Session { return limitOfTurn(sess) }

func (h modelsHost) UsageLimitReset(sess proto.Session) (time.Time, bool) {
	return usageLimitReset(sess)
}

func (h modelsHost) LatestTurnError(sess proto.Session) (text, kind string) {
	return latestTurnError(sess)
}

func (h modelsHost) MissingCode(text string) string { return missingCode(text) }

func (h modelsHost) TransientStartErr(err error) bool { return transientStartErr(err) }

func (h modelsHost) LogicalRefusal(ctx context.Context, code string) error {
	return logicalRefusal(ctx, code)
}

func (h modelsHost) HistoryTimeout() time.Duration { return historyTimeout }

func (h modelsHost) TaskStartTimeout() time.Duration { return taskStartTimeout }

func (h modelsHost) AgentStartListTimeout() time.Duration { return agentStartListTimeout }

func (h modelsHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return withRequestDeviceMemo(ctx)
}

func (h modelsHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	return withoutRequestDeviceMemo(ctx)
}

func (h modelsHost) WithRequestDevices(ctx context.Context, devs ...Device) context.Context {
	return withRequestDevices(ctx, devs...)
}

func (h modelsHost) InRequestDeviceMemo(ctx context.Context) bool {
	_, ok := ctx.Value(requestDeviceMemoKey{}).(*requestDeviceMemo)
	return ok
}
