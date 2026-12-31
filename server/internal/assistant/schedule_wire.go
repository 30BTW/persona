package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) schedule() *schedule.Component {
	if c := s.backgroundComponents.schedule.Load(); c != nil {
		return c
	}
	host := scheduleHost{s, s, s, s, s}
	c := schedule.NewWithFeatures(host, scheduleBriefing{s}, s.pageRoutine(), s.pushRoutine,
		schedule.WithOwnedSlotResolver(schedule.OwnedSlotResolver(&s.moduleRuntime)),
		schedule.WithWaits(cardWaits{s}, &s.questions, s.fleetOn),
		schedule.WithConversationWaits(host),
		schedule.WithDirectionSource(host),
		schedule.WithMachineFallback(host),
		schedule.WithReadyGate(host),
		schedule.WithTodoBook(host),
		askround.ScheduleChecks(s, &s.askTodos, &s.live.asked, s.routineChecks, s.privateSeats, s.outwardReader, s.toolVisibilityRefusal))
	c.SetParkWake(s.listParkWakeOns, s.applyParkWakeOn)
	c.SetScriptNodeCapable(func(m string) bool { return routinecheck.ScheduledScriptCapable(m, s.devs) })
	s.backgroundComponents.schedule.CompareAndSwap(nil, c)
	return s.backgroundComponents.schedule.Load()
}
func (s *Service) ScheduleComponent() *schedule.Component { return s.schedule() }

type scheduleHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request
	s *Service
}

var _ schedule.Host = scheduleHost{}
var _ schedule.ConclusionRelayHost = scheduleHost{}
var _ schedule.LauncherFallbackHost = scheduleHost{}

func (h scheduleHost) ActiveExternalWatchWake(machine string, session string, now time.Time) (assistantwire.ExternalWatchID, bool) {
	mark, ok := h.s.activeExternalWatchWake(machine, session, now)
	return mark.watchID, ok
}
func (h scheduleHost) ArchiveQuietScheduledConversation(ctx context.Context, machine, sid string, rev int64, updated time.Time) (bool, error) {
	return h.s.archive().CheckQuiet(ctx, h.s.store(), h.s.supervisors(ctx), h.s.Session, machine, sid, rev, updated)
}
func (h scheduleHost) ArmFanoutWake(w schedule.DelayedWait, persisted bool) {
	h.s.armFanoutWake(w, persisted)
}
func (h scheduleHost) ArmReceiptRecheck(w schedule.DelayedWait, persisted bool) {
	h.s.armReceiptRecheck(w, persisted)
}
func (h scheduleHost) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	if r, ok := h.s.tryAutonomousRoutineCheck(ctx, ix); ok {
		return r, nil
	}
	return h.s.ask(ctx, ix)
}
func (h scheduleHost) ClearConversationOriginDevice(sid string) {
	h.s.clearConversationOriginDevice(sid)
}
func (h scheduleHost) ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error {
	return h.s.confirmOutboundOrErr(ctx, machine, self, targetMachine, targetSession, tool, text, summary, args, nothing)
}
func (h scheduleHost) CrossSpaceDenied(ctx context.Context, callerSpace string, targetSpace string) bool {
	return h.s.crossSpaceDenied(ctx, callerSpace, targetSpace)
}
func (h scheduleHost) DefaultPermissionMode(ctx context.Context) string {
	return h.s.defaultPermissionMode(ctx)
}
func (h scheduleHost) DeviceWithErr(ctx context.Context, id string) (assistantwire.Device, bool, error) {
	return h.s.deviceWithErr(ctx, id)
}
func (h scheduleHost) DirectionClearInProgress(ctx context.Context, machine, id string) bool {
	return h.s.logicalHistory().DirectionClearInProgress(ctx, machine, id)
}
func (h scheduleHost) RefusalStops(ctx context.Context, machine, id string) bool {
	return h.s.refusalStops(ctx, machine, id)
}
func (h scheduleHost) DispatchOverlapTodo(err error) (string, bool) {
	var ov dispatchOverlap
	if errors.As(err, &ov) && ov.todoID != "" {
		return ov.todoID, true
	}
	return "", false
}
func (h scheduleHost) IsDirectionLeader(ctx context.Context, sessionID string) bool {
	return h.s.isLeader(ctx, sessionID)
}
func (h scheduleHost) UnassignedDirectionTodos(ctx context.Context, lead string) string {
	return h.s.directionUnassignedTodos(ctx, lead)
}
func (h scheduleHost) EnsureFanoutLoaded(ctx context.Context) { h.s.ensureFanoutLoaded(ctx) }
func (h scheduleHost) ExitRedact(ctx context.Context, text string, sid string, space string) bool {
	return h.s.exitRedact(ctx, text, sid, space)
}
func (h scheduleHost) FanoutSenderWindow(sender string, now time.Time) map[string]time.Time {
	return h.s.fanoutSenderWindow(sender, now)
}

func (h scheduleHost) HandedOver(id string) bool { return h.s.handedOver(id) }

func (h scheduleHost) HumanSentFirst(session string, text string, line string) bool {
	return h.s.humanSentFirst(session, text, line)
}

func (h scheduleHost) HumanSentHas(session string, id string, text string, picture bool, line string) bool {
	return h.s.humanSentHas(session, id, text, picture, line)
}

func (h scheduleHost) IsGuest(ctx context.Context, machine string, session string) bool {
	return h.s.isGuest(ctx, machine, session)
}

func (h scheduleHost) IsInboxAgent(sessionID string) bool { return h.s.isInboxAgent(sessionID) }

func (h scheduleHost) IsInboxModelCall(ctx context.Context, machine string, session string, originHint string) bool {
	return h.s.isInboxModelCall(ctx, machine, session, originHint)
}

func (h scheduleHost) IsInternalScheduleCaller(ctx context.Context, machine string, session string) bool {
	return h.s.notifyGate().IsInternalScheduleCaller(ctx, machine, session)
}

func (h scheduleHost) IsStopping() bool { return h.s.isStopping() }

func (h scheduleHost) KeepNoticeLater(to string, src string, title string, text string) (int, bool) {
	return h.s.keepNoticeLater(to, src, title, text)
}

func (h scheduleHost) KeepWorkoutReceipt(ctx context.Context, t schedule.Task) error {
	return h.s.workouts().KeepReceipt(ctx, t)
}

func (h scheduleHost) KnownMain(ctx context.Context) (string, bool) { return h.s.knownMain(ctx) }

func (h scheduleHost) SchedulesPaused(ctx context.Context) bool {
	v, _ := h.s.settingsLastGood(ctx)
	return v.Schedules.Paused()
}

func (h scheduleHost) LastTurnItems(ctx context.Context, machine string, sid string) ([]proto.Item, bool) {
	return h.s.lastTurnItems(ctx, machine, sid)
}

func (h scheduleHost) PageRoutineRunEvidence(ctx context.Context, task schedule.Task, run schedule.ScheduleRun) (string, db.AssistantPageWriter, time.Time, int64) {
	run.MachineID = h.s.canonical(run.MachineID)
	task.RunMachineID = h.s.canonical(task.RunMachineID)
	return h.s.schedule().PageRoutineRunEvidence(ctx, task, run)
}

func (h scheduleHost) PageRoutineRunStore() schedule.PageRoutineRunStore {
	store, _ := h.s.viewsComp().PageStore()
	return store
}

func (h scheduleHost) LoadWork(ctx context.Context) bool { return h.s.loadWork(ctx) }

func (h scheduleHost) MachineFallbackConfig(ctx context.Context) ([]string, time.Duration) {
	cfg := h.s.settings(ctx)
	return cfg.Fallbacks.Machines(), machineFallbackThreshold(cfg)
}
func (h scheduleHost) MachinePhysicallyOffline(ctx context.Context, machine string) bool {
	return h.s.machinePhysicallyOffline(ctx, machine)
}
func (h scheduleHost) MachinePhysicallyOnline(ctx context.Context, machine string) bool {
	return h.s.machinePhysicallyOnline(ctx, machine)
}
func (h scheduleHost) MachineOfflineSince(machine string) (time.Time, bool) {
	return h.s.nodeOfflineSince(machine)
}

func (h scheduleHost) ManagerOriginDecision(ctx context.Context, machine string, session string, startOrigin string, newConversation bool) (string, bool) {
	return h.s.managerOriginDecision(ctx, machine, session, startOrigin, newConversation)
}

func (h scheduleHost) MissingAssistantMachine(ctx context.Context) error {
	return h.s.missingAssistantMachine(ctx)
}

func (h scheduleHost) OwnerFindingDropRequest(r *http.Request) bool {
	return ownerFindingDropRequest(r)
}

func (h scheduleHost) Models() *models.Component { return h.s.models() }

func (h scheduleHost) Muted(machineID string, sessionID string) bool {
	return h.s.muted(machineID, sessionID)
}

func (h scheduleHost) NodeCall(ctx context.Context, machine string, method string, params any, out any) error {
	return h.s.nodeCall(ctx, machine, method, params, out)
}

func (h scheduleHost) NodeLayer() bool { return h.s.nodeLayer() }

func (h scheduleHost) NoteAsked(session string) { h.s.fleet.done.NoteAsked(session, time.Now()) }

func (h scheduleHost) NoteReportTurn(session string) {
	h.s.fleet.done.NoteReportTurn(session, time.Now())
}

func (h scheduleHost) ObserveStoreWriteErr(err error) { h.s.observeStoreWriteErr(err) }

func (h scheduleHost) OwnerHold(now time.Time) func(schedule.Task, time.Time) time.Duration {
	present := h.s.ownersPresent(now)
	limits := h.s.relays.timings()
	return func(task schedule.Task, due time.Time) time.Duration { return limits.runHold(present, task, due, now) }
}

func (h scheduleHost) PrepareSpace(ctx context.Context, machine string, space string) (string, error) {
	return h.s.prepareSpace(ctx, machine, space)
}

func (h scheduleHost) PrepareWorkoutRun(ctx context.Context, t schedule.Task) (schedule.Task, schedule.WorkoutRouting, error) {
	t, day := h.s.workouts().PromptNow(ctx, t)
	return h.s.healthTell().RouteWorkout(ctx, t, day)
}

func (h scheduleHost) PublishSessions(machine string) { h.s.publishSessions(machine) }

func (h scheduleHost) RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string) {
	return h.s.redactedNotice(ctx, l, space)
}

func (h scheduleHost) RetargetFormerMainTask(ctx context.Context, t *schedule.Task, run *schedule.ScheduleRun) {
	h.s.retargetFormerMainTask(ctx, t, run)
}

func (h scheduleHost) RunRetry() time.Duration { return h.s.runRetry }

func (h scheduleHost) SpaceDisabled(space string) bool {
	return space == SpaceHealth && !h.s.healthOn()
}
func (h scheduleHost) HealthWorkoutsDisabled() bool {
	return !h.s.healthClaimed(context.Background())
}

func (h scheduleHost) ScheduleConclusionRelay(ctx context.Context) bool {
	v, _ := h.s.settingsLastGood(ctx) // not settings: its hello would ask the nodes after every run
	return v.Schedules.ConclusionRelay(v.Permissions.SavedAutonomous())
}
func (h scheduleHost) MainBackgroundToNotifications(ctx context.Context) bool {
	v, _ := h.s.settingsLastGood(ctx)
	return v.MainBackground.ToNotifications()
}

func (h scheduleHost) ConversationLink(ctx context.Context, machine, sid string) (string, string) {
	return h.s.openLink(ctx, machine, sid)
}

func (h scheduleHost) KeepConclusionLater(to, src, title, text, onceID string) (int, bool) {
	return h.s.keepRelayLater(to, relayMsg{From: src, FromTitle: title, Tool: src, Text: text, OnceID: onceID, At: time.Now().UTC()})
}

func (h scheduleHost) ScheduleLauncherFallback(ctx context.Context) bool {
	v, _ := h.s.settingsLastGood(ctx) // not settings: its hello would ask the nodes on every failed run
	return v.Schedules.LauncherFallback(v.Permissions.SavedAutonomous())
}

func (h scheduleHost) FallbackLaunchers(ctx context.Context, tier, machine string) []assistantwire.ModelBinding {
	return h.s.schedule().FallbackLaunchers(ctx, tier, machine)
}

func (h scheduleHost) EscalateScheduleFailure(ctx context.Context, machine, session, title, text string) {
	a := inboxPostArgs{Title: title, Summary: text, Tier: record.TierAction, Reason: title}
	if _, err := h.s.postToInbox(ctx, machine, session, a, time.Now()); err != nil {
		h.s.logf("schedule escalation: Inbox row: %v", err)
	}
}

func (h scheduleHost) ScheduleFailureTarget(ctx context.Context, t schedule.Task) (string, bool) {
	return h.s.scheduleFailureTarget(ctx, t)
}

func (h scheduleHost) ScheduledWake(id string, now time.Time) { h.s.scheduledWake(id, now) }

func (h scheduleHost) SelfSpace(ctx context.Context, self string) (string, bool) {
	return h.s.selfSpace(ctx, self)
}

func (h scheduleHost) SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error {
	return h.s.sendModel(ctx, machine, sid, p, lang)
}

func (h scheduleHost) SettingsMachineID(ctx context.Context) string {
	return h.s.settingsMachineID(ctx)
}

func (h scheduleHost) SkillCatalogFor(ctx context.Context, machine string, sid string, params map[string]any) (assistantskills.Catalog, error) {
	return h.s.skillCatalogFor(ctx, machine, sid, params)
}

func (h scheduleHost) SkillOwner() string { return h.s.skillOwner() }

func (h scheduleHost) SnapshotOld() { h.s.snapshotOld() }

func (h scheduleHost) SpaceCwd(ctx context.Context, d Device, space string) string {
	return h.s.spaceCwd(ctx, d, space)
}

func (h scheduleHost) CheckSpaceTaskCwd(ctx context.Context, machine, space, cwd string) error {
	return h.s.checkSpaceTaskCwd(ctx, machine, space, cwd)
}

func (h scheduleHost) StartTaskConversation(ctx context.Context, t schedule.Task, text string, ex schedule.TaskExecution, newSessionID string) (proto.Session, error) {
	return h.s.startTaskConversation(ctx, t, text, ex, newSessionID)
}

func (h scheduleHost) PageRoutineRunRecorded(ctx context.Context, routine, runID, machine, session string) {
	h.s.pageRoutineRunRecorded(ctx, routine, runID, machine, session)
}

func (s *Service) pageRoutineRunRecorded(ctx context.Context, routine, runID, machine, session string) {
	s.pageRoutine().RunRecorded(ctx, routine, runID, machine, session)
}

func (h scheduleHost) StoreInstalled() bool { return h.s.storeInstalled() }

func (h scheduleHost) TaskKnowledge(ctx context.Context) (string, bool) {
	if !h.s.kbReady(ctx) {
		return "", false
	}
	return h.s.knowledge.Dir(), true
}

func (h scheduleHost) TaskOwnOrigin(ctx context.Context, t schedule.Task) bool {
	// The saved destination belongs to an ordinary task conversation.
	o, _ := h.s.origins().Of(ctx, t.RunSessionID)
	return o.Is(conversationhistory.OriginTask) && (o.Ref() == "" || o.Ref() == t.ID) && o.Names(t.RunMachineID)
}

func (h scheduleHost) TitleFixed(machine, id string, started time.Time, topic string) {
	h.s.titleFixed(machine, id, started, titleTask, topic)
}

func (h scheduleHost) TransientTriageOn(ctx context.Context) bool { return h.s.transientTriageOn(ctx) }

func (h scheduleHost) UserOpened(ctx context.Context, id string) bool { return h.s.userOpened(ctx, id) }

func (h scheduleHost) ValidateTaskSelections(ctx context.Context, machine string, sid string, params map[string]any, promptSelections bool) error {
	return h.s.validateTaskSelections(ctx, machine, sid, params, promptSelections)
}

func (h scheduleHost) WorkEntry(k [2]string) (db.SessionWork, bool) { return h.s.workEntry(k) }

func (scheduleHost) AgentState(sess proto.Session, seenAt time.Time) string {
	return fleetstate.AgentState(sess, seenAt)
}
func (scheduleHost) NewGuestSessionID() string { return newGuestSessionID() }
func (scheduleHost) NextFanoutSlot(actual map[string]time.Time, waits []schedule.DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time {
	return nextFanoutSlot(actual, waits, sender, excludeID, beforeAt, now)
}
func (scheduleHost) SameTurn(c proto.Session, turnAt time.Time) bool { return sameTurn(c, turnAt) }
func (scheduleHost) SendUnknown(err error) bool                      { return sendUnknown(err) }
func (scheduleHost) StateWithBackground(host string, sess proto.Session) (string, bool) {
	return fleetstate.StateWithBackground(host, sess)
}
func (scheduleHost) WithTaskViewMemo(ctx context.Context) context.Context {
	return withTaskViewMemo(ctx)
}
func (scheduleHost) SettingCardWait() time.Duration { return settingCardWait }

func (h scheduleHost) ReadinessAssess(ctx context.Context, probe bool, wait time.Duration) readiness.Readiness {
	return h.s.readiness().Assess(ctx, probe, wait)
}

// RoutinesWaiting implements the readiness owner's compare-and-set of the scheduled-routines-waiting mark. The
// schedule decides when the mark is set/cleared and when the recovery notice is written; the record and its storage
// stay with readiness (the stored JSON shape is unchanged).
func (h scheduleHost) RoutinesWaiting(ctx context.Context, on bool) (changed bool) {
	r := h.s.readiness()
	cur := r.RecordNow(ctx).RoutinesWaiting
	if on == (cur != nil) {
		return false
	}
	took := false
	if err := r.Update(ctx, func(rec *readiness.Record) {
		switch {
		case on && rec.RoutinesWaiting == nil:
			now := time.Now().UTC()
			rec.RoutinesWaiting = &now
		case !on && rec.RoutinesWaiting != nil:
			rec.RoutinesWaiting, took = nil, true
		}
	}); err != nil {
		h.s.logf("assistant: readiness: %v", err)
		return false
	}
	return took
}

func (h scheduleHost) MainConversationID(ctx context.Context) string { return h.s.settings(ctx).Main }

func (h scheduleHost) SpaceRedacts(ctx context.Context, space string) bool {
	return h.s.trackPolicy(ctx, space).Redacts()
}

func (h scheduleHost) AppendFeedNotice(ctx context.Context, conversation, text string) error {
	_, err := h.s.appendFeedAt(ctx, conversation, feedNotice, "", noticeBody{Text: text}, time.Now())
	return err
}

// Scheduled to-do seam: the root todo book is still the row/ledger owner. These are narrow named operations over it;
// the schedule keeps the evidence, validation and escalation rules. Switch to book.Book when that owner lands.
func (h scheduleHost) EnsureScheduledTodos(ctx context.Context) error {
	return h.s.ensureTodosLoaded(ctx)
}

func (h scheduleHost) ScheduledTodo(id string) (schedule.ScheduledTodo, bool) {
	t, ok := h.s.todoNow(id)
	if !ok {
		return nil, false
	}
	t = h.s.withBrief(t)
	return scheduledTodoView{t}, true
}

// scheduledTodoView adapts the root to-do row to the narrow read interface the schedule rules use. Its fields are
// unexported, so it is not another exported record; the root book keeps ownership.
type scheduledTodoView struct{ t Todo }

func (v scheduledTodoView) ID() string              { return v.t.ID }
func (v scheduledTodoView) Origin() string          { return v.t.Origin }
func (v scheduledTodoView) Title() string           { return v.t.Title }
func (v scheduledTodoView) WaitingKind() string     { return v.t.WaitingKind }
func (v scheduledTodoView) DoneAt() *time.Time      { return v.t.DoneAt }
func (v scheduledTodoView) CancelledAt() *time.Time { return v.t.CancelledAt }
func (v scheduledTodoView) Agents() []schedule.ScheduledTodoAgent {
	out := make([]schedule.ScheduledTodoAgent, 0, len(v.t.Agents))
	for _, a := range v.t.Agents {
		out = append(out, todoAgentView{
			machine: a.MachineID, session: a.SessionID, released: a.ReleasedAt, dismissed: a.DismissedAt,
		})
	}
	return out
}
func (v scheduledTodoView) Lineage() []schedule.ScheduledTodoLineage {
	out := make([]schedule.ScheduledTodoLineage, 0, len(v.t.Lineage))
	for _, l := range v.t.Lineage {
		out = append(out, todoLineageView{id: l.TodoID, superseded: l.SupersededBy})
	}
	return out
}
func (v scheduledTodoView) Supervision() schedule.ScheduledTodoSupervision {
	if v.t.Supervision == nil {
		return nil
	}
	return todoSupervisionView{v.t.Supervision}
}

type todoAgentView struct {
	machine, session    string
	released, dismissed *time.Time
}

func (v todoAgentView) MachineID() string      { return v.machine }
func (v todoAgentView) SessionID() string      { return v.session }
func (v todoAgentView) ReleasedAt() *time.Time { return v.released }
func (v todoAgentView) DismissedAt() *time.Time {
	return v.dismissed
}

type todoLineageView struct{ id, superseded string }

func (v todoLineageView) TodoID() string       { return v.id }
func (v todoLineageView) SupersededBy() string { return v.superseded }

type todoCriterionView struct{ criterion, state string }

func (v todoCriterionView) Criterion() string { return v.criterion }
func (v todoCriterionView) State() string     { return v.state }

type todoProgressView struct {
	kind, text, detail string
	step, steps        int
}

func (v todoProgressView) Kind() string   { return v.kind }
func (v todoProgressView) Text() string   { return v.text }
func (v todoProgressView) Detail() string { return v.detail }
func (v todoProgressView) Step() int      { return v.step }
func (v todoProgressView) Steps() int     { return v.steps }

type todoReviewView struct {
	at                time.Time
	verdict, by, note string
}

func (v todoReviewView) At() time.Time   { return v.at }
func (v todoReviewView) Verdict() string { return v.verdict }
func (v todoReviewView) By() string      { return v.by }
func (v todoReviewView) Note() string    { return v.note }

type todoParkingView struct {
	until                  time.Time
	nextActor, interaction string
}

func (v todoParkingView) Until() time.Time      { return v.until }
func (v todoParkingView) NextActor() string     { return v.nextActor }
func (v todoParkingView) InteractionID() string { return v.interaction }

type todoSupervisionView struct{ s *Supervision }

func (v todoSupervisionView) Supervisor() string { return v.s.Supervisor }
func (v todoSupervisionView) State() string      { return v.s.State }
func (v todoSupervisionView) ExpectMinutes() int { return v.s.ExpectMinutes }
func (v todoSupervisionView) Criteria() []schedule.ScheduledCriterion {
	out := make([]schedule.ScheduledCriterion, 0, len(v.s.Criteria))
	for _, c := range v.s.Criteria {
		out = append(out, todoCriterionView{criterion: c.Criterion, state: c.State})
	}
	return out
}
func (v todoSupervisionView) Progress() schedule.ScheduledProgressReport {
	p := v.s.Progress
	if p == nil {
		return nil
	}
	return todoProgressView{kind: p.Kind, text: p.Text, detail: p.Detail, step: p.Step, steps: p.Steps}
}
func (v todoSupervisionView) Reviews() []schedule.ScheduledReview {
	out := make([]schedule.ScheduledReview, 0, len(v.s.Reviews))
	for _, r := range v.s.Reviews {
		out = append(out, todoReviewView{at: r.At, verdict: r.Verdict, by: r.By, note: r.Note})
	}
	return out
}
func (v todoSupervisionView) Parking() schedule.ScheduledParking {
	p := v.s.Parking()
	if p == nil || p.Evidence == nil {
		return nil
	}
	return todoParkingView{until: p.Until, nextActor: p.Evidence.NextActor, interaction: p.Evidence.InteractionID}
}

func (h scheduleHost) CanSuperviseScheduledTodo(ctx context.Context, self, id string) bool {
	t, ok := h.s.todoNow(id)
	if !ok {
		return false
	}
	t = h.s.withBrief(t)
	return t.Origin == self || t.Supervision.Supervisor == self || h.s.isMain(ctx, self) ||
		h.s.backgroundSupervises(ctx, self, t) || h.s.mayReviewForLeader(ctx, self, t)
}

func (h scheduleHost) ScheduledTodoAgent(id string) (string, string) {
	t, ok := h.s.todoNow(id)
	if !ok {
		return "", ""
	}
	t = h.s.withBrief(t)
	ag := scheduleAgent(t)
	return ag.MachineID, ag.SessionID
}

func (h scheduleHost) SignalScheduledCheck(todoID, report, key, detail string, at time.Time, minutes int64, machine, session string) {
	h.s.signal(superviseSignal{
		Todo: todoID, Kind: sigCheck, Report: report, Key: key, At: at,
		Detail: detail, Minutes: int(minutes), Machine: machine, Session: session,
	})
}

func (h scheduleHost) BackfillScheduledReview(ctx context.Context, todoID string, at time.Time, note, verdict string) error {
	_, _, err := h.s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
		n := len(v.Reviews)
		if v.State == todobook.ReviewNeedsUser && n > 0 {
			r := &v.Reviews[n-1]
			if r.At.Equal(at) && r.Note == note && r.Verdict == verdict && r.By == "" {
				r.By = roundbind.ReviewByScheduleCheck
				return true
			}
		}
		return false
	})
	return err
}

func (h scheduleHost) RaiseScheduledDecision(ctx context.Context, supervisor string, args json.RawMessage) error {
	_, err := h.s.toolTaskReview(ctx, supervisor, args)
	return err
}

func (h scheduleHost) SavedPermissionPolicy(ctx context.Context) string {
	return h.s.settings(ctx).Permissions.SavedPolicy()
}

func (h scheduleHost) ResolveScheduledTodoSupervisor(ctx context.Context, id string) string {
	t, ok := h.s.todoNow(id)
	if !ok {
		return ""
	}
	t = h.s.withBrief(t)
	supervisor := t.Supervision.Supervisor
	if h.s.agentSupervised(t) {
		supervisor, _ = h.s.supervisorAboveTask(ctx, t)
	} else if supervisor == "" {
		supervisor = t.Origin
	}
	return supervisor
}

func (h scheduleHost) TaskOrigins(_ context.Context) (map[string]schedule.TaskOrigin, bool) {
	all, read := h.s.origins().All(context.Background())
	out := make(map[string]schedule.TaskOrigin, len(all))
	for sid, o := range all {
		out[sid] = taskOriginView{machine: o.Machine(), isTask: o.Is(conversationhistory.OriginTask), ref: o.Ref()}
	}
	return out, read
}

type taskOriginView struct {
	machine string
	isTask  bool
	ref     string
}

func (v taskOriginView) Machine() string { return v.machine }
func (v taskOriginView) IsTask() bool    { return v.isTask }
func (v taskOriginView) Ref() string     { return v.ref }

func (h scheduleHost) ScheduledAskAfterOverride() time.Duration { return h.s.todoAskAfter }

// quietTaskTurn: session is a quiet task's own conversation whose turn may go unpushed now
// (assistantwire.QuietTaskFinish): the channels' mirror leaves it out, as the hub's finished push does.
func (s *Service) quietTaskTurn(ctx context.Context, machine, session string) bool {
	if s.meetingHooks().TurnNow(machine, session) { // a meeting's batch started it: a side exchange, mirrored nowhere (meeting_turns.go)
		return true
	}
	if end, ok := ctx.Value(supervisionEndKey{}).(supervisionEnd); ok && !end.hold.At.IsZero() {
		sess, ok := s.session(ctx, machine, session)
		return ok && assistantwire.SupervisedFinish(sess, true) && s.endedSupervisionMatches(ctx, session, end)
	}
	sess, ok := s.session(ctx, machine, session)
	if !ok {
		return false
	}
	if s.conversationAttention().SilentReaction(ctx, machine, sess) || s.schedule().QuietScheduledInput(ctx, machine, sess) {
		return true
	}
	if _, quiet := s.schedule().QuietRunTurn(ctx, machine, sess); quiet { // nothing to report (schedule_quiet.go)
		return true
	}
	return s.schedule().QuietTaskOwnFinish(ctx, sess)
}

// knownMain is the main conversation's id, and whether the settings could be read to say: a read that failed is not
// "no main conversation" (savedSettings' zero value is that).
func (s *Service) knownMain(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	if !ok {
		return "", false
	}
	return s.effective(ctx, v).Main, true
}

func taskStartParams(t schedule.Task, text string, ex schedule.TaskExecution) startParams {
	return startParams{modelSource: modelhttp.Source{Role: "routine", Todo: t.TodoID, Routine: t.ID}, Text: text, Source: schedule.TaskMessageSource(t), PermissionMode: t.PermissionMode,
		Purpose: "task." + t.ID, Space: t.Space, Origin: conversationhistory.OriginTask, OriginRef: t.ID, MachineID: ex.MachineID, Cwd: ex.Cwd,
		TaskExecution: true, LegacyTaskExecution: ex.LegacyCompatible, PromptSelections: t.PromptSelections, Visitor: t.Visitor, DMVisitor: t.DMVisitor,
		TaskModel: &ModelBinding{Provider: models.LauncherProvider(ex.Launcher), Model: ex.Model, Effort: ex.Effort, PermissionMode: ex.PermissionMode}}
}

// grantScheduleKind adds t's kind (trustKey, now that admission fixed the folder that runs) to schedule id's grant.
// Only startPlan's owner Start reaches here. A schedule that is gone or in the health space gets nothing.
func (s *Service) grantScheduleKind(ctx context.Context, id string, t PlanTask) {
	if t.ScheduleBasis == "" {
		return
	}
	s.schedule().GrantScheduleBasisKind(ctx, id, t.ScheduleBasis, trustKey(t))
}

// scheduleGrantCover is what the grant of t, whose round task_plan is called in, lets start without the card: nil when
// t has no live grant or the round is not clean.
func (s *Service) scheduleGrantCover(ctx context.Context, t schedule.Task, machine, session string) func(PlanTask) bool {
	have, ok := s.schedule().ScheduleGrantKinds(ctx, t, machine, session)
	if !ok {
		return nil
	}
	homes := s.trustHomes(ctx)
	return func(p PlanTask) bool {
		return !p.Readonly && (trustCovers(have, homes, trustKey(p)) || trustCovers(have, homes, trustFolderKey(p)))
	}
}

// startTaskConversation starts task t's run in a new conversation with text, as ex says it runs; newSessionID, when
// set, is the id the conversation is asked to take (a clean round's).
func (s *Service) startTaskConversation(ctx context.Context, t schedule.Task, text string, ex schedule.TaskExecution, newSessionID string) (proto.Session, error) {
	sp := taskStartParams(t, text, ex)
	sp.NewSessionID = newSessionID
	if text == "" {
		sp.Text, sp.Source = "", nil // a native thread is created before its first prompt; no provenance block yet
	}
	sess, err := s.startConversation(ctx, sp)
	if err != nil {
		return sess, err
	}
	// A briefing can create its native thread before sending any input.
	if sess.Agent == "codex" {
		s.agentNaming().NameCodexTask(sess, t.Label(), t.Title != "", s.cachedSpaceBlocked(runSpace(sess)))
	}
	return s.seedTaskConversationPick(ctx, sess, t, ex), nil
}

// Seed a new task chat from what actually ran so the composer and manual replies agree.
// The task's scheduled rounds keep their explicit binding. Never overwrite an existing pick.
func (s *Service) seedTaskConversationPick(ctx context.Context, sess proto.Session, t schedule.Task, ex schedule.TaskExecution) proto.Session {
	if sess.SessionID == "" || sess.MachineID == "" || sess.Launcher == "" || ex.Launcher == "" {
		return sess
	}
	explicit, err := s.schedule().HasOwnModel(ctx, t)
	if err != nil {
		s.logf("task %s: read its model record before seeding the conversation pick: %v", t.ID, err)
		return sess
	}
	if !explicit {
		return sess
	}
	if _, ok, err := s.models().ReadModelPick(ctx, sess.MachineID, sess.SessionID); err != nil {
		s.logf("task %s: read the conversation pick before seeding: %v", t.ID, err)
		return sess
	} else if ok {
		return sess
	}
	// Use the session's settled values rather than ex's asked ones: FinishModel may normalize an effort variant or
	// drop a model the launcher does not carry, and KeepStartPick only persists a pick that matches what ran. It also
	// stamps sess.ModelPick for the immediate push.
	s.models().KeepStartPick(ctx, &sess, sess.Launcher, sess.Model, sess.Effort, "", "", true)
	if sess.ModelPick == nil {
		s.logf("task %s: its start settled off the asked %s/%s; no conversation pick seeded", t.ID, ex.Launcher, ex.Model)
	}
	return sess
}

// callDevice makes a device call: through the logical conversation layer, the local fleet or the hub. It retries only
// the transport's explicit pre-delivery compatibility refusals of a task execution's call, which the schedule waits out
// (WaitTaskExecution). Everything before this point (model preparation, origin decisions and conversation bookkeeping)
// happens once, with the same request bytes.
func (s *Service) callDevice(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	once := func() (res json.RawMessage, err error) {
		var finish func(json.RawMessage, error)
		if devicewire.IsSessionStart(call.Method) {
			finish = s.beginPlacementBind(ctx, call.Device, call.Params)
			defer func() { finish(res, err) }()
		}
		var ok bool
		res, ok, err = s.logicalCall(ctx, call.Device, call.Method, call.Params)
		if !ok {
			if err = s.checkRoutedWake(ctx, call.Method); err != nil {
				return nil, err
			}
			res, err = roundbind.DoSend(ctx, func(fctx context.Context) (_ json.RawMessage, err error) {
				if out, handled, derr := s.localFleetDeviceCall(fctx, call); handled {
					return out, derr
				}
				if call.Params, err = devicewire.ResolveIfImmediate(fctx, s.hub, call.Method, call.Params); err != nil {
					return nil, beforeNodeWrite(devicewire.SessionPolicyMethod(call.Method), err)
				}
				return s.hub.DeviceCall(fctx, call)
			})
		}
		return res, err
	}
	if !devicewire.TaskExecutionWaitEnabled(ctx) || !schedule.TaskExecutionRequest(call) {
		return once()
	}
	return s.schedule().WaitTaskExecution(ctx, call, once)
}

// isStopping: the assistant is shutting down.
func (s *Service) isStopping() bool { return s.stopping.Load() }

// nodeLayer: the assistant reaches the machines through its device layer (s.devs), not only the hub's calls.
func (s *Service) nodeLayer() bool { return s.devs != nil }

// fanoutSenderWindow is when sender's fanout wakes went out lately, by target (sendFanout.SenderWindow).
func (s *Service) fanoutSenderWindow(sender string, now time.Time) map[string]time.Time {
	return s.sendFanout.SenderWindow(sender, now)
}

// settingsMachineID is the machine the settings name the assistant's.
func (s *Service) settingsMachineID(ctx context.Context) string { return s.settings(ctx).MachineID }

// defaultPermissionMode is the settings' permission mode for a new run.
func (s *Service) defaultPermissionMode(ctx context.Context) string {
	return s.settings(ctx).Permissions.DefaultMode()
}

// transientTriageOn: the triage retries a turn that failed for a transient reason.
func (s *Service) transientTriageOn(ctx context.Context) bool {
	return s.triageSwitches(ctx).transientOn()
}

// exitRedact: text, leaving the assistant from conversation sid in space, must not show on the lock screen.
func (s *Service) exitRedact(ctx context.Context, text, sid, space string) bool {
	return s.exitPolicy(ctx, text, sid, space).Redacts()
}

// humanSentHas and humanSentFirst: a person sent this line of session (humanSends.has, humanSends.hasFirst).
func (s *Service) humanSentHas(session, id, text string, picture bool, line string) bool {
	return s.humanSent.has(session, id, text, picture, line)
}

func (s *Service) humanSentFirst(session, text, line string) bool {
	return s.humanSent.hasFirst(session, text, line)
}

// keepNoticeLater keeps a scheduled run's notice, from the card source src under title, for conversation to.
func (s *Service) keepNoticeLater(to, src, title, text string) (int, bool) {
	return s.keepRelayLater(to, relayMsg{
		From:      src,
		FromTitle: title,
		Tool:      src,
		Text:      text,
		At:        time.Now().UTC(),
	})
}

// pushRoutine sends and records the scheduled task's notice with its run and space.
func (s *Service) pushRoutine(ctx context.Context, src string, n Notification, taskID, taskTitle, runID string,
	runStatus assistantwire.NotificationRunStatus, space string, spaceKnown bool) error {
	if n.RelatedKey == "" {
		n.RelatedKey = "schedule:" + taskID + ":" + src + ":" + runID
	}
	res, err := s.pushResult(withCard(ctx, src), n)
	if err == nil {
		s.recordNotification(ctx, notificationEntry{
			id:         n.ID,
			kind:       assistantwire.NotificationKindRoutinePush,
			source:     src,
			title:      n.Title,
			body:       n.Body,
			machineID:  n.DeviceID,
			sessionID:  n.SessionID,
			taskID:     taskID,
			taskTitle:  taskTitle,
			runID:      runID,
			runStatus:  runStatus,
			space:      space,
			spaceKnown: spaceKnown,
			held:       res.Held,
			heldReason: res.Reason,
		})
	}
	return err
}

type scheduleBriefing struct{ s *Service }

func (hook scheduleBriefing) Prepare(ctx context.Context, task *schedule.Task, at time.Time, skip func() bool) bool {
	return hook.s.prepareRoutineFacts(ctx, task, at, skip)
}

func (hook scheduleBriefing) InputsQuiet(ctx context.Context, task schedule.Task, at time.Time) bool {
	service := hook.s
	if !service.accept.Loaded() || !service.todosLoaded() || !service.inboxBookLoaded() || service.inboxHasBriefingUpdates(at.Add(-24*time.Hour)) {
		return false
	}
	if !briefingadapt.ExternalInputsAbsent(ctx, service.appCall) {
		return false
	}
	alerts, err := service.readSourceSyncFacts(ctx, at, service.botLang(ctx), true)
	if err != nil || len(alerts) != 0 {
		return false
	}
	if task.ID == "evening" && service.kbReady(ctx) {
		if _, err := service.knowledge.Get(ctx); err != nil {
			return false
		}
	}
	if task.RunSessionID != "" && service.schedule().SessionBusy(ctx, task.RunMachineID, task.RunSessionID) {
		return false
	}
	devices := service.devices(ctx)
	if len(devices) == 0 {
		return false
	}
	for _, device := range devices {
		if !hook.agentsQuiet(ctx, device.ID, at) {
			return false
		}
	}
	return ctx.Err() == nil
}

func (hook scheduleBriefing) agentsQuiet(ctx context.Context, machine string, at time.Time) bool {
	list, muted, err := hook.s.sessionsMuted(ctx, machine)
	if err != nil {
		return false
	}
	for _, session := range list {
		if session.Assistant || muted[session.SessionID] || session.HiddenByDirectory() || session.FoldedUnder() != "" || session.IsSubagent || session.IsCodexSubagent() {
			continue
		}
		session.State = session.FoldedState()
		if snapshotAgentGroup(session, at) != snapshotAgentOutside {
			return false
		}
	}
	return true
}

func (hook scheduleBriefing) Sent(run schedule.ScheduleRun, task schedule.Task) {
	if task.PreparedBriefing {
		hook.s.briefSent(run)
	}
	hook.s.writeAgedDecisionBrief(run, task)
	hook.s.writeRoutineContributionNotice(run, task)
}

func (hook scheduleBriefing) Reached(session string) { hook.s.briefReached(session) }

func (hook scheduleBriefing) NotStarted(ctx context.Context, task schedule.Task, run schedule.ScheduleRun, retry bool) {
	hook.s.briefNotStarted(ctx, task, run, retry)
}

func (hook scheduleBriefing) Fallback(ctx context.Context, run schedule.ScheduleRun, task schedule.Task, device Device) {
	hook.s.briefFallback(ctx, run, task, device)
}
