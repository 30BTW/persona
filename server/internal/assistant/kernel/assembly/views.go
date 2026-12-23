package assembly

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// ViewsPorts are the settings, fleet, task-plan, schedule, history and send questions the cards, pages and timeline
// ask of the root. The exported alias names an unexported constructor record, keeping the composition API explicit
// without adding an exported-field record to the domain ratchet.
type ViewsPorts = viewsPorts

type viewsPorts struct {
	AgentCallerSpace                     func(ctx context.Context, machine string, self string) string
	ArmPageRoutine                       func(ctx context.Context, id string, routineID string, now time.Time)
	AssistantID                          func() string
	BroadcastFeedItem                    func(ctx context.Context, conversation string, item assistantwire.FeedItem)
	BusyTaskRun                          func(ctx context.Context, id string, err error) (proto.Session, bool)
	CanonicalMachine                     func(machine string) string
	ConfirmOutboundOrErr                 func(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	ConversationAvailable                func(ctx context.Context, machine string, id string) error
	ConversationEvent                    func(ctx context.Context, conversation string, ev any)
	ConversationSpace                    func(ctx context.Context, id string) (string, bool)
	DashboardsSetting                    func(ctx context.Context) bool
	DenyMainRead                         func(ctx context.Context, space string) bool
	DetachPendingApprovalsOnOwnerMessage func(machine string, session string)
	ExitRedacts                          func(ctx context.Context, text string, sid string, space string) bool
	GuestOf                              func(ctx context.Context, machine string, session string) ([]string, bool, error)
	HealthCardAction                     func(w http.ResponseWriter, r *http.Request, st views.ViewActionStore, conversation string, key string, in wire.ViewActionInput)
	IsBackground                         func(ctx context.Context, id string) bool
	IsTimelineImportanceEligible         func(ctx context.Context, machine string, sid string) bool
	LastTurnAPIError                     func(ctx context.Context, machine string, sid string) string
	LoadHighlightItemMeta                func(ctx context.Context, machine string, session string, history string, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary
	MainChat                             func(ctx context.Context) (string, string)
	OpenTaskPlansForSession              func(ctx context.Context, session string) []time.Time
	OutwardReader                        func(ctx context.Context, machine string, session string) bool
	OwnerInterjects                      func(id string, params map[string]any)
	OwnerWordsProgress                   func() modapi.OwnerWordsProgressPort
	PageRoutineAccessChanged             func(ctx context.Context)
	PageRoutineDeleted                   func(ctx context.Context, id string, routineID string)
	PageRoutineGrant                     func(ctx context.Context, machine string, session string, id string, routinePage string, action string, pageID string, listing bool) (*db.AssistantPageRow, string, string, string, error)
	PageRoutineOf                        func(ctx context.Context, machine string, session string) (string, string, bool, error)
	PageRoutineRemoved                   func(ctx context.Context, id string, routineID string)
	PageRoutineRestored                  func(ctx context.Context, id string, routineID string)
	PageRoutineRule                      func(ctx context.Context, id string, l i18n.Lang) string
	PageRoutineTimes                     func(ctx context.Context, id string) (time.Time, time.Time, time.Time, bool)
	PendingInteractionsForSession        func(machine string, session string) []proto.Interaction
	PushPageAlert                        func(ctx context.Context, n assistantwire.Notification)
	ReadTimelineImportanceItems          func(ctx context.Context, machine string, sid string, wantHistory string, wantTurns int, allowLiveFallback bool) (string, []proto.Item, bool)
	RedactedNotice                       func(ctx context.Context, l i18n.Lang, space string) (string, string)
	RoutineConversation                  func(ctx context.Context, machine string, session string) (bool, error)
	RunTaskNow                           func(ctx context.Context, id string, now time.Time) (proto.Session, error)
	SameMachine                          func(a string, b string) bool
	SendModel                            func(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error
	SendOnce                             func(ctx context.Context, machine string, params map[string]any) error
	ShowInSidebar                        func(ctx context.Context, keys []string) error
	StartingPageScope                    func(ctx context.Context, machine, session string) (outward, routine, starting bool)
	SupervisionHoldKey                   func(ctx context.Context, self string) string
	TimelineHighlightsEnabled            func(ctx context.Context) bool
	TimelineImportanceFingerprint        func(ctx context.Context) (string, error)
	TimelineImportancePurposeModel       func() *ai.Client
	UserSpoke                            func(ctx context.Context, r assistantwire.SessionRef)
	ViewActionRetryable                  func(l i18n.Lang, err error) (bool, string)
	WaitTurnEndTracked                   func(ctx context.Context, machine string, sid string, onReady func(), rebuilt bool, baselines ...scheduledrun.Baseline) (bool, bool)
	ZoneName                             func(ctx context.Context) string

	InfoTagFailure func(err error) string
	ModelPaused    func(err error) (paused, quota bool)
}

// NewViews constructs the views component on the root's narrow ports.
func NewViews(base platform.Base, routes platform.Routes, sessions platform.SessionLookup, p ViewsPorts) *views.Component {
	return views.New(viewsHost{Base: base, Routes: routes, SessionLookup: sessions, viewsPorts: p})
}

type viewsHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	viewsPorts
}

var (
	_ views.Host = viewsHost{}
	// The page tool and the owner pause/resume action reach these through optional assertions, so the main Host does
	// not require them. The old root adapter implemented both and they must stay present.
	_ interface {
		StartingPageScope(ctx context.Context, machine, session string) (outward, routine, starting bool)
	} = viewsHost{}
	_ interface {
		PageRoutineAccessChanged(ctx context.Context)
	} = viewsHost{}
)

func (h viewsHost) AgentCallerSpace(ctx context.Context, machine string, self string) string {
	return h.viewsPorts.AgentCallerSpace(ctx, machine, self)
}

func (h viewsHost) ArmPageRoutine(ctx context.Context, id string, routineID string, now time.Time) {
	h.viewsPorts.ArmPageRoutine(ctx, id, routineID, now)
}

func (h viewsHost) AssistantID() string { return h.viewsPorts.AssistantID() }

func (h viewsHost) BroadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem) {
	h.viewsPorts.BroadcastFeedItem(ctx, conversation, item)
}

func (h viewsHost) BusyTaskRun(ctx context.Context, id string, err error) (proto.Session, bool) {
	return h.viewsPorts.BusyTaskRun(ctx, id, err)
}

func (h viewsHost) CanonicalMachine(machine string) string {
	return h.viewsPorts.CanonicalMachine(machine)
}

func (h viewsHost) ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error {
	return h.viewsPorts.ConfirmOutboundOrErr(ctx, machine, self, targetMachine, targetSession, tool, text, summary, args, nothing)
}

func (h viewsHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.viewsPorts.ConversationAvailable(ctx, machine, id)
}

func (h viewsHost) ConversationEvent(ctx context.Context, conversation string, ev any) {
	h.viewsPorts.ConversationEvent(ctx, conversation, ev)
}

func (h viewsHost) ConversationSpace(ctx context.Context, id string) (string, bool) {
	return h.viewsPorts.ConversationSpace(ctx, id)
}

func (h viewsHost) DashboardsSetting(ctx context.Context) bool {
	return h.viewsPorts.DashboardsSetting(ctx)
}

func (h viewsHost) DenyMainRead(ctx context.Context, space string) bool {
	return h.viewsPorts.DenyMainRead(ctx, space)
}

func (h viewsHost) DetachPendingApprovalsOnOwnerMessage(machine string, session string) {
	h.viewsPorts.DetachPendingApprovalsOnOwnerMessage(machine, session)
}

func (h viewsHost) ExitRedacts(ctx context.Context, text string, sid string, space string) bool {
	return h.viewsPorts.ExitRedacts(ctx, text, sid, space)
}

func (h viewsHost) GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error) {
	return h.viewsPorts.GuestOf(ctx, machine, session)
}

func (h viewsHost) HealthCardAction(w http.ResponseWriter, r *http.Request, st views.ViewActionStore, conversation string, key string, in wire.ViewActionInput) {
	h.viewsPorts.HealthCardAction(w, r, st, conversation, key, in)
}

func (h viewsHost) InfoTagFailure(err error) string { return h.viewsPorts.InfoTagFailure(err) }

func (h viewsHost) IsBackground(ctx context.Context, id string) bool {
	return h.viewsPorts.IsBackground(ctx, id)
}

func (h viewsHost) IsTimelineImportanceEligible(ctx context.Context, machine string, sid string) bool {
	return h.viewsPorts.IsTimelineImportanceEligible(ctx, machine, sid)
}

func (h viewsHost) LastTurnAPIError(ctx context.Context, machine string, sid string) string {
	return h.viewsPorts.LastTurnAPIError(ctx, machine, sid)
}

func (h viewsHost) LoadHighlightItemMeta(ctx context.Context, machine string, session string, history string, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary {
	return h.viewsPorts.LoadHighlightItemMeta(ctx, machine, session, history, inputs, stars)
}

func (h viewsHost) MainChat(ctx context.Context) (string, string) { return h.viewsPorts.MainChat(ctx) }

func (h viewsHost) ModelPaused(err error) (paused, quota bool) {
	return h.viewsPorts.ModelPaused(err)
}

func (h viewsHost) OpenTaskPlansForSession(ctx context.Context, session string) []time.Time {
	return h.viewsPorts.OpenTaskPlansForSession(ctx, session)
}

func (h viewsHost) OutwardReader(ctx context.Context, machine string, session string) bool {
	return h.viewsPorts.OutwardReader(ctx, machine, session)
}

func (h viewsHost) OwnerInterjects(id string, params map[string]any) {
	h.viewsPorts.OwnerInterjects(id, params)
}

func (h viewsHost) OwnerWordsProgress() modapi.OwnerWordsProgressPort {
	return h.viewsPorts.OwnerWordsProgress()
}

func (h viewsHost) PageRoutineAccessChanged(ctx context.Context) {
	h.viewsPorts.PageRoutineAccessChanged(ctx)
}

func (h viewsHost) PageRoutineDeleted(ctx context.Context, id string, routineID string) {
	h.viewsPorts.PageRoutineDeleted(ctx, id, routineID)
}

func (h viewsHost) PageRoutineGrant(ctx context.Context, machine string, session string, id string, routinePage string, action string, pageID string, listing bool) (*db.AssistantPageRow, string, string, string, error) {
	return h.viewsPorts.PageRoutineGrant(ctx, machine, session, id, routinePage, action, pageID, listing)
}

func (h viewsHost) PageRoutineOf(ctx context.Context, machine string, session string) (string, string, bool, error) {
	return h.viewsPorts.PageRoutineOf(ctx, machine, session)
}

func (h viewsHost) PageRoutineRemoved(ctx context.Context, id string, routineID string) {
	h.viewsPorts.PageRoutineRemoved(ctx, id, routineID)
}

func (h viewsHost) PageRoutineRestored(ctx context.Context, id string, routineID string) {
	h.viewsPorts.PageRoutineRestored(ctx, id, routineID)
}

func (h viewsHost) PageRoutineRule(ctx context.Context, id string, l i18n.Lang) string {
	return h.viewsPorts.PageRoutineRule(ctx, id, l)
}

func (h viewsHost) PageRoutineTimes(ctx context.Context, id string) (time.Time, time.Time, time.Time, bool) {
	return h.viewsPorts.PageRoutineTimes(ctx, id)
}

func (h viewsHost) PendingInteractionsForSession(machine string, session string) []proto.Interaction {
	return h.viewsPorts.PendingInteractionsForSession(machine, session)
}

func (h viewsHost) PushPageAlert(ctx context.Context, n assistantwire.Notification) {
	h.viewsPorts.PushPageAlert(ctx, n)
}

func (h viewsHost) ReadTimelineImportanceItems(ctx context.Context, machine string, sid string, wantHistory string, wantTurns int, allowLiveFallback bool) (string, []proto.Item, bool) {
	return h.viewsPorts.ReadTimelineImportanceItems(ctx, machine, sid, wantHistory, wantTurns, allowLiveFallback)
}

func (h viewsHost) RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string) {
	return h.viewsPorts.RedactedNotice(ctx, l, space)
}

func (h viewsHost) RoutineConversation(ctx context.Context, machine string, session string) (bool, error) {
	return h.viewsPorts.RoutineConversation(ctx, machine, session)
}

func (h viewsHost) RunTaskNow(ctx context.Context, id string, now time.Time) (proto.Session, error) {
	return h.viewsPorts.RunTaskNow(ctx, id, now)
}

func (h viewsHost) SameMachine(a string, b string) bool { return h.viewsPorts.SameMachine(a, b) }

func (h viewsHost) SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error {
	return h.viewsPorts.SendModel(ctx, machine, sid, p, lang)
}

func (h viewsHost) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return h.viewsPorts.SendOnce(ctx, machine, params)
}

func (h viewsHost) ShowInSidebar(ctx context.Context, keys []string) error {
	return h.viewsPorts.ShowInSidebar(ctx, keys)
}

func (h viewsHost) StartingPageScope(ctx context.Context, machine, session string) (outward, routine, starting bool) {
	return h.viewsPorts.StartingPageScope(ctx, machine, session)
}

func (h viewsHost) SupervisionHoldKey(ctx context.Context, self string) string {
	return h.viewsPorts.SupervisionHoldKey(ctx, self)
}

func (h viewsHost) TimelineHighlightsEnabled(ctx context.Context) bool {
	return h.viewsPorts.TimelineHighlightsEnabled(ctx)
}

func (h viewsHost) TimelineImportanceFingerprint(ctx context.Context) (string, error) {
	return h.viewsPorts.TimelineImportanceFingerprint(ctx)
}

func (h viewsHost) TimelineImportancePurposeModel() *ai.Client {
	return h.viewsPorts.TimelineImportancePurposeModel()
}

func (h viewsHost) UserSpoke(ctx context.Context, r assistantwire.SessionRef) {
	h.viewsPorts.UserSpoke(ctx, r)
}

func (h viewsHost) ViewActionRetryable(l i18n.Lang, err error) (bool, string) {
	return h.viewsPorts.ViewActionRetryable(l, err)
}

func (h viewsHost) WaitTurnEndTracked(ctx context.Context, machine string, sid string, onReady func(), rebuilt bool, baselines ...scheduledrun.Baseline) (bool, bool) {
	return h.viewsPorts.WaitTurnEndTracked(ctx, machine, sid, onReady, rebuilt, baselines...)
}

func (h viewsHost) ZoneName(ctx context.Context) string { return h.viewsPorts.ZoneName(ctx) }
