// Package schedule is the assistant's scheduler (docs/assistant/assistant.md "Scheduled tasks"): the tasks, routines
// and follow-ups and their runs, the delayed waits that outlive a restart, a task's execution, delivery, grant and
// consent, quiet runs, streaks and failure notices, the run_if checks, the wake-ons and the linked to-do's assessment.
// It moved out of the root package as one component (#23799): it reaches the rest of the assistant only through its
// Host, and the root reaches it only through its exported methods.
//
//persona:layer application
package schedule

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the schedule takes from the rest of the assistant: the platform's base, and what it asks of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). The root's schedule_wire.go implements it.
type Host interface {
	platform.Base

	// AcceptLoaded is Service.acceptLoaded (1 uses).
	AcceptLoaded() bool
	// ActiveExternalWatchWake is the watch of Service.activeExternalWatchWake's mark (1 uses).
	ActiveExternalWatchWake(machine string, session string, now time.Time) (assistantwire.ExternalWatchID, bool)
	// AgentOutside is Service.agentOutside (1 uses).
	AgentOutside(c proto.Session, now time.Time) bool
	// ArmFanoutWake is Service.armFanoutWake (1 uses).
	ArmFanoutWake(w DelayedWait, persisted bool)
	// ArmPageRoutine is Service.armPageRoutine (1 uses).
	ArmPageRoutine(ctx context.Context, id string, routineID string, now time.Time)
	// ArmReceiptRecheck is Service.armReceiptRecheck (1 uses).
	ArmReceiptRecheck(w DelayedWait, persisted bool)
	// Ask is Service.ask (1 uses).
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	// BotLang is Service.botLang (2 uses).
	BotLang(ctx context.Context) i18n.Lang
	// BriefFallback is Service.briefFallback (1 uses).
	BriefFallback(ctx context.Context, scheduled ScheduleRun, t Task, m assistantwire.Device)
	// BriefNotStarted is Service.briefNotStarted (1 uses).
	BriefNotStarted(ctx context.Context, t Task, failed ScheduleRun, retry bool)
	// BriefReached is Service.briefReached (1 uses).
	BriefReached(session string)
	// BriefSent is Service.briefSent (1 uses).
	BriefSent(run ScheduleRun)
	// BriefingOn is Service.briefingOn (4 uses).
	BriefingOn() bool
	// CleanOrphanPageRoutines is Service.cleanOrphanPageRoutines (1 uses).
	CleanOrphanPageRoutines(ctx context.Context)
	// ClearConversationOriginDevice is Service.clearConversationOriginDevice (2 uses).
	ClearConversationOriginDevice(sid string)
	// ConfirmOutboundOrErr is Service.confirmOutboundOrErr (2 uses).
	ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	// CrossSpaceDenied is Service.crossSpaceDenied (6 uses).
	CrossSpaceDenied(ctx context.Context, callerSpace string, targetSpace string) bool
	// DecoratedSession is Service.decoratedSession (2 uses).
	DecoratedSession(machine string, sid string) (proto.Session, bool)
	// DefaultPermissionMode is Service.defaultPermissionMode (2 uses).
	DefaultPermissionMode(ctx context.Context) string
	// DirectionClearInProgress is Service.directionClearInProgress (1 uses).
	DirectionClearInProgress(ctx context.Context, machine string, id string) bool
	// DirectionTaskPrompt is Service.directionTaskPrompt (1 uses).
	DirectionTaskPrompt(ctx context.Context, t Task, due time.Time, now time.Time, loc *time.Location, manual bool, kb bool) string
	// EnsureFanoutLoaded is Service.ensureFanoutLoaded (1 uses).
	EnsureFanoutLoaded(ctx context.Context)
	// ExitRedact is Service.exitRedact (4 uses).
	ExitRedact(ctx context.Context, text string, sid string, space string) bool
	// FanoutSenderWindow is Service.fanoutSenderWindow (2 uses).
	FanoutSenderWindow(sender string, now time.Time) map[string]time.Time
	// GateRun is Service.gateRun (1 uses).
	GateRun(ctx context.Context, t Task) error
	// HandedOver is Service.handedOver (1 uses).
	HandedOver(id string) bool
	// Handle is Service.handle (19 uses).
	Handle(pattern string, fn http.HandlerFunc)
	// HumanSentFirst is Service.humanSentFirst (1 uses).
	HumanSentFirst(session string, text string, line string) bool
	// HumanSentHas is Service.humanSentHas (2 uses).
	HumanSentHas(session string, id string, text string, picture bool, line string) bool
	// InboxBookLoaded is Service.inboxBookLoaded (1 uses).
	InboxBookLoaded() bool
	// InboxHasBriefingUpdates is Service.inboxHasBriefingUpdates (1 uses).
	InboxHasBriefingUpdates(since time.Time) bool
	// IsGuest is Service.isGuest (2 uses).
	IsGuest(ctx context.Context, machine string, session string) bool
	// IsInboxAgent is Service.isInboxAgent (1 uses).
	IsInboxAgent(sessionID string) bool
	// IsInboxModelCall is Service.isInboxModelCall (1 uses).
	IsInboxModelCall(ctx context.Context, machine string, session string, originHint string) bool
	// IsInternalScheduleCaller is Service.isInternalScheduleCaller (2 uses).
	IsInternalScheduleCaller(ctx context.Context, machine string, session string) bool
	// IsPageRoutineSession is Service.isPageRoutineSession (1 uses).
	IsPageRoutineSession(ctx context.Context, session string) bool
	// IsStopping is Service.isStopping (7 uses).
	IsStopping() bool
	// KbReady is Service.kbReady (2 uses).
	KbReady(ctx context.Context) bool
	// KeepNoticeLater is Service.keepNoticeLater (2 uses).
	KeepNoticeLater(to string, src string, title string, text string) (int, bool)
	// KeepTrainingChat is Service.keepTrainingChat (1 uses).
	KeepTrainingChat(ctx context.Context, day string, ref assistantwire.SessionRef, replace bool)
	// KeepWorkoutReceipt is Service.keepWorkoutReceipt (2 uses).
	KeepWorkoutReceipt(ctx context.Context, t Task) error
	// Knowledge is the knowledge component itself, Service.knowledge (2 uses): a task's knowledge-base hint names its
	// Dir, and the evening briefing's preflight checks that Get answers.
	Knowledge() *knowledge.Component
	// KnownMain is Service.knownMain (4 uses).
	KnownMain(ctx context.Context) (string, bool)
	// LastTurnItems is Service.lastTurnItems (4 uses).
	LastTurnItems(ctx context.Context, machine string, sid string) ([]proto.Item, bool)
	// LoadWork is Service.loadWork (1 uses).
	LoadWork(ctx context.Context) bool
	// MachineFallbackScheduleMachine is Service.machineFallbackScheduleMachine (1 uses).
	MachineFallbackScheduleMachine(ctx context.Context, defMachine string, now time.Time) string
	// ManagerCardsOf is Service.managerCardsOf (1 uses).
	ManagerCardsOf(machine string, id string) (int, bool)
	// ManagerOriginDecision is Service.managerOriginDecision (1 uses).
	ManagerOriginDecision(ctx context.Context, machine string, session string, startOrigin string, newConversation bool) (string, bool)
	// MissingAssistantMachine is Service.missingAssistantMachine (1 uses).
	MissingAssistantMachine(ctx context.Context) error
	// Models is the models component itself, Service.models (60 uses of 30 of its methods): a task's model record,
	// launchers and tiers, and the models' lock (LockModels, UnlockModels) the schedule holds around a task's model
	// edit, as it did before the move. With Knowledge, it is the one place a component reaches a sibling component.
	Models() *models.Component
	// Muted is Service.muted (2 uses).
	Muted(machineID string, sessionID string) bool
	// NodeCall is Service.nodeCall (1 uses).
	NodeCall(ctx context.Context, machine string, method string, params any, out any) error
	// NodeLayer is Service.nodeLayer (1 uses).
	NodeLayer() bool
	// NodeSession is Service.nodeSession (1 uses).
	NodeSession(machine string, id string) (proto.Session, bool)
	// NoteAsked is Service.noteAsked (1 uses).
	NoteAsked(session string)
	// NoteReportTurn is Service.noteReportTurn (1 uses).
	NoteReportTurn(session string)
	// ObserveStoreWriteErr is Service.observeStoreWriteErr (12 uses).
	ObserveStoreWriteErr(err error)
	// OwnQuestionOut is Service.ownQuestionOut (1 uses).
	OwnQuestionOut(machine string, id string) bool
	// OwnersPresent is Service.ownersPresent (1 uses).
	OwnersPresent(now time.Time) map[string]time.Time
	// PageContentChanged is Service.pageContentChanged (3 uses).
	PageContentChanged(id string)
	// PageRoutineTask is Service.pageRoutineTask (1 uses).
	PageRoutineTask(ctx context.Context, id string) (Task, bool)
	// PageRoutineUnbound is Service.pageRoutineUnbound (2 uses).
	PageRoutineUnbound(ctx context.Context, routineID string)
	// PageStatusChanged is Service.pageStatusChanged (9 uses).
	PageStatusChanged(id string)
	// PreparePageRoutineRun is Service.preparePageRoutineRun (1 uses).
	PreparePageRoutineRun(ctx context.Context, t Task) (string, error)
	// PrepareRoutineFacts is Service.prepareRoutineFacts (3 uses).
	PrepareRoutineFacts(ctx context.Context, task *Task, at time.Time, skip func() bool) bool
	// PrepareSpace is Service.prepareSpace (3 uses).
	PrepareSpace(ctx context.Context, machine string, space string) (string, error)
	// PublishSessions is Service.publishSessions (1 uses).
	PublishSessions(machine string)
	// PushRoutine is Service.pushRoutine (4 uses).
	PushRoutine(ctx context.Context, src string, n assistantwire.Notification, taskID string, taskTitle string, runID string, runStatus assistantwire.NotificationRunStatus, space string, spaceKnown bool) error
	// QuietRow is Service.quietRow (1 uses).
	QuietRow(c proto.Session) func(proto.Session) bool
	// QuietRowAt is Service.quietRowAt (1 uses).
	QuietRowAt(rev int64, seen time.Time) func(proto.Session) bool
	// RaiseScheduledTodo is Service.raiseScheduledTodo (1 uses).
	RaiseScheduledTodo(ctx context.Context, task Task, run ScheduleRun, result ScheduleTodoAssessment) (ScheduleTodoProgress, bool)
	// ReadSourceSyncFacts is Service.readSourceSyncFacts (1 uses).
	ReadSourceSyncFacts(ctx context.Context, now time.Time, lang i18n.Lang, brief bool) ([]string, error)
	// RedactedNotice is Service.redactedNotice (4 uses).
	RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string)
	// RedrawPageOffer is Service.redrawPageOffer (3 uses).
	RedrawPageOffer(ctx context.Context, p *db.AssistantPageRow, v *wire.View)
	// RequestLang is Service.requestLang (8 uses).
	RequestLang(r *http.Request) i18n.Lang
	// RetargetFormerMainTask is Service.retargetFormerMainTask (1 uses).
	RetargetFormerMainTask(ctx context.Context, t *Task, run *ScheduleRun)
	// RoutinePage is Service.routinePage (2 uses).
	RoutinePage(ctx context.Context, machine string, self string, id string) (RoutinePages, *db.AssistantPageRow, string, error)
	// RoutinePages is Service.routinePages (1 uses).
	RoutinePages() (RoutinePages, bool)
	// RunRetry is Service.runRetry (4 uses).
	RunRetry() time.Duration
	// ScheduleFailureTarget is Service.scheduleFailureTarget (2 uses).
	ScheduleFailureTarget(ctx context.Context, t Task) (string, bool)
	// ScheduledTodoSnapshot is Service.scheduledTodoSnapshot (2 uses).
	ScheduledTodoSnapshot(ctx context.Context, task Task, run ScheduleRun) (ScheduleTodoSnapshot, bool)
	// ScheduledWake is Service.scheduledWake (2 uses).
	ScheduledWake(id string, now time.Time)
	// SelfSpace is Service.selfSpace (2 uses).
	SelfSpace(ctx context.Context, self string) (string, bool)
	// SendModel is Service.sendModel (1 uses).
	SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error
	// SessionsMuted is Service.sessionsMuted (1 uses).
	SessionsMuted(ctx context.Context, machine string) ([]proto.Session, map[string]bool, error)
	// SettingsMachineID is Service.settingsMachineID (6 uses).
	SettingsMachineID(ctx context.Context) string
	// SettingsMain is Service.settings(ctx).Main with settingsLastGood fallback (1 use).
	SettingsMain(ctx context.Context) string
	// SignalScheduledTodoSaveFailed is Service.signalScheduledTodoSaveFailed (1 uses).
	SignalScheduledTodoSaveFailed(task Task, run ScheduleRun, detail string)
	// SkillCatalogFor is Service.skillCatalogFor (1 uses).
	SkillCatalogFor(ctx context.Context, machine string, sid string, params map[string]any) (assistantskills.Catalog, error)
	// SkillOwner is Service.skillOwner (1 uses).
	SkillOwner() string
	// SnapshotOld is Service.snapshotOld (5 uses).
	SnapshotOld()
	// SpaceCwd is Service.spaceCwd (4 uses).
	SpaceCwd(ctx context.Context, d assistantwire.Device, space string) string
	// SpaceTracked is Service.spaceTracked (1 uses).
	SpaceTracked(ctx context.Context, space string) bool
	// StartTaskConversation is Service.startTaskConversation (1 uses).
	StartTaskConversation(ctx context.Context, t Task, text string, ex TaskExecution, newSessionID string) (proto.Session, error)
	// StoreInstalled is Service.storeInstalled (1 uses).
	StoreInstalled() bool
	// TaskOwnOrigin is Service.taskOwnOrigin (1 uses).
	TaskOwnOrigin(ctx context.Context, t Task) bool
	// TitleFixed is Service.titleFixed (1 uses).
	TitleFixed(machine string, id string, started time.Time, kind string, topic string)
	// TodosLoaded is Service.todosLoaded (1 uses).
	TodosLoaded() bool
	// TrainingChat is Service.trainingChat (1 uses).
	TrainingChat(ctx context.Context, day string) (assistantwire.SessionRef, bool)
	// TransientTriageOn is Service.transientTriageOn (1 uses).
	TransientTriageOn(ctx context.Context) bool
	// UserOpened is Service.userOpened (1 uses).
	UserOpened(ctx context.Context, id string) bool
	// ValidateScheduleTodo is Service.validateScheduleTodo (2 uses).
	ValidateScheduleTodo(ctx context.Context, self string, id *string) error
	// ValidateTaskSelections is Service.validateTaskSelections (2 uses).
	ValidateTaskSelections(ctx context.Context, machine string, sid string, params map[string]any, promptSelections bool) error
	// WaitKey is Service.waitKey (1 uses).
	WaitKey(machine string, session string, c proto.Session) string
	// WaitPreparedCard is Service.waitPreparedCard (1 uses).
	WaitPreparedCard(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error)
	// WorkEntry is Service.workEntry (2 uses).
	WorkEntry(k [2]string) (db.SessionWork, bool)
	// WorkoutPromptNow is Service.workoutPromptNow (1 uses).
	WorkoutPromptNow(ctx context.Context, t Task) (Task, string)
	// WriteAgedDecisionBrief is Service.writeAgedDecisionBrief (1 uses).
	WriteAgedDecisionBrief(run ScheduleRun, task Task)
	// WriteRoutineContributionNotice is Service.writeRoutineContributionNotice (1 uses).
	WriteRoutineContributionNotice(run ScheduleRun, task Task)
	// The root's rules and shared constants the schedule asks for (schedule.map's c.host ident lines).
	// AgentState is the state a session row shows (fleet.go).
	AgentState(sess proto.Session, seenAt time.Time) string
	// AnswerLanguage is the language an answer to a locale is written in (start.go).
	AnswerLanguage(locale string) string
	// DecorateLimit: fills in a usage limit the session's turn error names (usage_limit.go).
	DecorateLimit(sess *proto.Session)
	// HandoffLine is the transcript line a person's send is recorded under (secret_handoff.go).
	HandoffLine(id string) string
	// LimitContinueAt is when work stopped by a usage limit that resets at reset goes on (usage_limit.go).
	LimitContinueAt(reset, now time.Time) time.Time
	// ListScopeIncludes: scope lists raw (conversations.go).
	ListScopeIncludes(scope spaceprofile.ListScope, raw string) bool
	// LogicalDeliveryState is a logical conversation's delivery state (logical_undelivered.go).
	LogicalDeliveryState(row proto.Session) string
	// NewGuestSessionID is a new conversation id the assistant picks itself (guest.go).
	NewGuestSessionID() string
	// NextFanoutSlot is the next time sender may wake a conversation (conversation_fanout.go).
	NextFanoutSlot(actual map[string]time.Time, waits []DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time
	// NodeDelivered is what err says the node did with a send (tools.go).
	NodeDelivered(err error) string
	// PageWriteError is a page store's error as the page tool words it (views/pages_tool.go).
	PageWriteError(err error) error
	// ProfileRefused is the node refused a profile only Claude Code takes (start_profile.go).
	ProfileRefused(err error) bool
	// ProviderRecoveryAt is when a provider's outage named in a turn error is over (usage_limit.go).
	ProviderRecoveryAt(raw, decorated proto.Session, text string, anchor, now time.Time) (time.Time, bool)
	// RunHold is how long a run waits for the owner to be away (relay_presence.go).
	RunHold(present map[string]time.Time, t Task, due, now time.Time) time.Duration
	// SameTurn: c is still at the turn that began at turnAt (agents_work.go).
	SameTurn(c proto.Session, turnAt time.Time) bool
	// SendUnknown: err leaves unknown whether a send went out (tools.go).
	SendUnknown(err error) bool
	// SessionTurnErrorCode is the code of c's turn error (fleet.go).
	SessionTurnErrorCode(c proto.Session) string
	// SignedOut: c's runtime is signed out (fleet.go).
	SignedOut(c proto.Session) bool
	// SilentTurnErrorIn is the error a turn without output records, in l (tasks_follow.go).
	SilentTurnErrorIn(l i18n.Lang) string
	// SkillReferenceError is the error for a skill reference a task may not carry (skill_mentions.go).
	SkillReferenceError() error
	// StateWithBackground: sess's state with its background work (fleet.go).
	StateWithBackground(host string, sess proto.Session) (string, bool)
	// TurnErrorCode is the code of a turn error text (fleet.go).
	TurnErrorCode(text string) string
	// TurnErrorTransient: c's turn error is a transient one (agents_work_turns.go).
	TurnErrorTransient(c proto.Session) bool
	// Unsupported: err says the app does not support the call (inbox_group.go).
	Unsupported(err error) bool
	// UsageLimitReset is when the usage limit sess hit resets (usage_limit.go).
	UsageLimitReset(sess proto.Session) (time.Time, bool)
	// WithTaskViewMemo is ctx with a memo of the task views (devices_list_cache.go).
	WithTaskViewMemo(ctx context.Context) context.Context
	// FullRole says the request came from a device that may do everything, or from a test (service.go).
	FullRole(r *http.Request) bool
	// WithoutContext is text without the context the manager added to it (secret_handoff.go).
	WithoutContext(text string) string
	// MaxSettingCASAttempts is how many times a settings compare-and-swap is replayed (state_cas.go).
	MaxSettingCASAttempts() int
	// MeetingProfile is the profile a meeting's conversation starts with (start_profile.go).
	MeetingProfile() string
	// SettingCardWait is how long a settings card waits for the owner (settings_tool.go).
	SettingCardWait() time.Duration
	// TitleTask is the title kind of a scheduled run's conversation (titles.go).
	TitleTask() string
	// HandoffTurnMost is the most items a handoff's turn is read for (secret_handoff.go).
	HandoffTurnMost() int
	// ErrNotReady is why a run whose inputs were not ready was skipped (schedule_ready.go).
	ErrNotReady() error
	// CardBriefFallback is the card source of a briefing whose run failed (card_layers.go).
	CardBriefFallback() string
	// CardScheduleFailed is the card source of a failed scheduled run (card_layers.go).
	CardScheduleFailed() string
	// CardScheduleLimitRetry is the card source of a run waiting out a usage limit (card_layers.go).
	CardScheduleLimitRetry() string
	// CardScheduleRecovered is the card source of a task that completed after an alerted failure (card_layers.go).
	CardScheduleRecovered() string
	// CardScheduleSkipped is the card source of a skipped scheduled run (card_layers.go).
	CardScheduleSkipped() string
	// CardScheduleStreak is the card source of scheduled runs failing in a row (card_layers.go).
	CardScheduleStreak() string
}

// Component is the assistant's scheduler, with the state that was the Service's.
type Component struct {
	host Host

	sched                    Schedule   // schedule.go
	delayedMu                sync.Mutex // delayed_waits.go: one local writer to the durable wait backlog
	delayedRecoveryMu        sync.Mutex // one restore pass; tracks entries already armed by this incarnation
	delayedReceiptsRecovered bool       // initial receipt-claim requeue has completed for this incarnation
	delayedRestored          map[string]bool
	delayedRestoredDone      atomic.Bool // true once restoreDelayedWaits succeeded for this incarnation
	routineChecks            routinecheck.ApprovalBook
	wakeOns                  wakeOnBook   // schedule_wake_on.go: the chats follow-ups wait on for a reply
	quietRuns                QuietRunBook // scheduled runs with nothing to report (schedule_quiet.go)
	// retryNow is the clock a due retry checks the task's time against (retryStillDue; nil: time.Now, tests set it).
	retryNow func() time.Time
	// failureNoticeNow is the clock failure-notice settlement and backoff read (schedule_failure_notices.go; nil:
	// time.Now, tests set it).
	failureNoticeNow func() time.Time
	// turnPoll is how often a run's watcher reads its turn (0: TurnPollInterval; tests shorten it).
	turnPoll time.Duration
}

// New is the schedule component on h, its books empty as the Service's were.
func New(h Host) *Component { return &Component{host: h} }

// logf, lang, location and store are the Host's base under the names they had as the Service's methods, which
// schedule_todo.go still reads them by, so that git sees the file moved from the root's (#23799).
func (c *Component) logf(format string, args ...any)             { c.host.Logf(format, args...) }
func (c *Component) lang(ctx context.Context) i18n.Lang          { return c.host.Lang(ctx) }
func (c *Component) location(ctx context.Context) *time.Location { return c.host.Location(ctx) }
func (c *Component) store() platform.Store                       { return c.host.Store() }
