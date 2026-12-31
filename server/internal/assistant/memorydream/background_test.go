package memorydream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type backgroundDreamHost struct {
	*fakeHost
	model *models.Component
	kb    *knowledge.Component
	style *ownerstyle.Component
}

func (h backgroundDreamHost) Models() *models.Component         { return h.model }
func (h backgroundDreamHost) Knowledge() *knowledge.Component   { return h.kb }
func (h backgroundDreamHost) OwnerStyle() *ownerstyle.Component { return h.style }
func (backgroundDreamHost) InboxConfig(context.Context, bool) (assistantwire.InboxConfig, error) {
	return assistantwire.InboxConfig{}, nil
}
func (backgroundDreamHost) HasBotInboxItem(context.Context, ownerstyle.Target, []*kb.Chat, map[string]bool) bool {
	return false
}
func (backgroundDreamHost) JustMeNow(string, string) bool { return false }
func (backgroundDreamHost) OriginRecord(context.Context, string, *assistantwire.InboxVisibilityConfig) (bool, string, string, bool, bool, bool) {
	return false, "", "", false, false, false
}
func (backgroundDreamHost) ReadNotedSpaces(context.Context, []string) (map[string]string, error) {
	return map[string]string{"main": ""}, nil
}
func (backgroundDreamHost) OriginPolicy(context.Context, string) (bool, string, bool, error) {
	return false, "", false, nil
}

type dreamModelHost struct {
	models.Host
	base *platformtest.FakeBase
}

func (h dreamModelHost) Store() platform.Store                         { return h.base.Store() }
func (h dreamModelHost) Hello(ctx context.Context) assistantwire.Hello { return h.base.Hello(ctx) }
func (h dreamModelHost) Lang(ctx context.Context) i18n.Lang            { return h.base.Lang(ctx) }
func (h dreamModelHost) Logf(format string, args ...any)               { h.base.Logf(format, args...) }
func (dreamModelHost) Settings(context.Context) models.SettingsView    { return models.SettingsView{} }

func newBackgroundDreamHost(t *testing.T, dreaming bool, onModel func()) *backgroundDreamHost {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		onModel()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"{\"body\":\"Prefers short replies.\"}"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	base := platformtest.NewBase(t)
	hello := base.Hello(t.Context())
	hello.Models.AI = ai.Config{BaseURL: srv.URL, APIKey: "test", Model: "test-model", API: "chat"}
	base.SetHello(hello)
	base.SetDevices(assistantwire.Device{ID: "server", Online: true})
	base.SetSessions("server", proto.Session{SessionID: "main", Assistant: true, Status: proto.StatusDone})
	binding := NewBinding("server", "main", dreaming, func(context.Context) string { return "server" }).
		WithExecution(nil, func(context.Context, string, string) bool { return false },
			func(context.Context, assistantwire.Device, string) string { return "/home/example" })
	return &backgroundDreamHost{
		fakeHost: &fakeHost{FakeBase: base, binding: binding, allowKB: true, rowSpaceKnown: true},
		model:    models.New(dreamModelHost{base: base}),
	}
}

type dreamKnowledgeHost struct {
	knowledge.Host
	base *platformtest.FakeBase
}

func (h dreamKnowledgeHost) Hello(ctx context.Context) assistantwire.Hello  { return h.base.Hello(ctx) }
func (h dreamKnowledgeHost) Store() platform.Store                          { return h.base.Store() }
func (h dreamKnowledgeHost) Logf(format string, args ...any)                { h.base.Logf(format, args...) }
func (dreamKnowledgeHost) EventPublisher() knowledge.EventPublisher         { return nil }
func (dreamKnowledgeHost) SavedZone(context.Context) (*time.Location, bool) { return time.UTC, true }
func (dreamKnowledgeHost) Owner(context.Context) string                     { return "Example" }
func (dreamKnowledgeHost) PurposeModel(string) *ai.Client                   { return ai.New(ai.Config{}) }
func (dreamKnowledgeHost) RecordingHook(*kb.Engine)                         {}
func (dreamKnowledgeHost) RecordingWait(time.Duration)                      {}
func (dreamKnowledgeHost) AttendResume(*kb.Engine)                          {}

type dreamOwnerStyleHost struct{ ownerstyle.Host }

func (dreamOwnerStyleHost) ConversationVisibilityExcluded(context.Context, ownerstyle.Target, []*kb.Chat, map[string]bool, *assistantwire.InboxVisibilityConfig) bool {
	return false
}

type dreamSentStore struct {
	*platformtest.MemStore
	rows []db.SentAsUser
}

func (s dreamSentStore) SentAsUsers(context.Context, int64, int, string) ([]db.SentAsUser, int64, error) {
	return s.rows, 0, nil
}

func seedDreamStyleEdits(t *testing.T, h *backgroundDreamHost) string {
	t.Helper()
	ctx := t.Context()
	hello := h.Hello(ctx)
	hello.KB = &assistantwire.KBSettings{}
	h.SetHello(hello)
	h.kb = knowledge.New(dreamKnowledgeHost{base: h.FakeBase}, knowledge.Options{Dir: t.TempDir()})
	t.Cleanup(h.kb.End)
	h.style = ownerstyle.New(dreamOwnerStyleHost{})
	e, err := h.kb.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	chatID := kb.ChatID("lark", "f_test")
	if err := e.Store.PutChat(&kb.Chat{ID: chatID, Source: "lark", SourceID: "f_test", Kind: "group", Name: "Project chat"}); err != nil {
		t.Fatal(err)
	}
	row := db.SentAsUser{
		ID: 2, At: time.Now(), Connector: "lark", Action: "message_send",
		Text:       "Hi Alice, updated proposal below.",
		Target:     json.RawMessage(`{"chat":"f_test","identity":"user"}`),
		Origin:     json.RawMessage(`{"machine_id":"server","session_id":"main"}`),
		LetThrough: json.RawMessage(`{"kind":"card","outcome":"sent","edited_from":"Dear Alice, please find attached the updated proposal."}`),
	}
	older := row
	older.ID = 1
	older.Text = "Let me know if anything looks off."
	older.LetThrough = json.RawMessage(`{"kind":"card","outcome":"sent","edited_from":"Please do not hesitate to reach out if you have any questions."}`)
	h.store = &dreamSentStore{MemStore: h.MemStore(), rows: []db.SentAsUser{row, older}}
	return kb.KindChat + ":" + chatID
}

func TestBackgroundDreamingAndAutoMemory(t *testing.T) {
	t.Setenv("PERSONA_MEMORYLAB", "")
	for _, tc := range []struct {
		name        string
		config      string
		dreaming    bool
		preferences int
	}{
		{"dreaming on, auto memory omitted", `{"assistant":{}}`, true, 1},
		{"dreaming on, auto memory on", `{"assistant":{"auto_memory":true}}`, true, 1},
		{"dreaming on, auto memory off", `{"assistant":{"auto_memory":false}}`, true, 0},
		{"dreaming off, auto memory on", `{"assistant":{"auto_memory":true}}`, false, 0},
		{"both off", `{"assistant":{"auto_memory":false}}`, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var models atomic.Int32
			h := newBackgroundDreamHost(t, tc.dreaming, func() { models.Add(1) })
			var config ownconfig.Config
			if err := json.Unmarshal([]byte(tc.config), &config); err != nil {
				t.Fatal(err)
			}
			h.SetHello(config.Over(h.Hello(ctx)))
			entity := seedDreamStyleEdits(t, h)
			var reads, writes int
			h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
				if method == assistantwire.DeviceSessionItems {
					return Page{Items: []proto.Item{preferenceOwnerMessage(1, "user-1", "I prefer short replies.")}}, nil
				}
				switch op := params.(map[string]any)["op"]; op {
				case "dream-read":
					reads++
					return Snapshot{Transactional: true, Revision: "initial"}, nil
				case "dream-apply":
					writes++
					return WriteResult{State: Applied}, nil
				default:
					t.Fatalf("unexpected device call %s (%v)", method, op)
					return nil, nil
				}
			})
			New(h).memoryDreamTick(ctx)
			if reads != tc.preferences || int(models.Load()) != tc.preferences || writes != tc.preferences {
				t.Errorf("preference reads/models/writes = %d/%d/%d, want %d each", reads, models.Load(), writes, tc.preferences)
			}
			proposals, err := ProposalsAt(h.Store()).ListPending(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.dreaming && (len(proposals) != 1 || proposals[0].EntityKey != entity) {
				t.Fatalf("style proposals = %+v, want one for %s", proposals, entity)
			}
			if !tc.dreaming && len(proposals) != 0 {
				t.Fatalf("dreaming off created style proposals: %+v", proposals)
			}
		})
	}
}

type backgroundSwitchHost struct {
	*fakeHost
	dreaming atomic.Bool
	reads    chan struct{}
	hellos   chan struct{}
}

func (h *backgroundSwitchHost) Binding(ctx context.Context) Binding {
	b := h.fakeHost.Binding(ctx)
	b.dreaming = h.dreaming.Load()
	h.reads <- struct{}{}
	return b
}

// Hello reports each loop evaluation before the standby decision, so a test can wait until the loop is parked on
// standby before releasing it.
func (h *backgroundSwitchHost) Hello(ctx context.Context) assistantwire.Hello {
	hello := h.fakeHost.Hello(ctx)
	select {
	case h.hellos <- struct{}{}:
	default:
	}
	return hello
}

type backgroundTestLoop struct {
	host         *backgroundSwitchHost
	base         *platformtest.FakeBase
	comp         *Component
	done         chan struct{}
	cancel       context.CancelFunc
	timerCreated chan struct{}
	recovered    chan struct{}
	timers       atomic.Int32
	recover      atomic.Int32
	ticks        atomic.Int32
}

func newBackgroundTestLoop(t *testing.T) *backgroundTestLoop {
	t.Helper()
	l := newBackgroundTestHarness(t)
	l.start(t)
	return l
}

func newBackgroundTestHarness(t *testing.T) *backgroundTestLoop {
	t.Helper()
	base := platformtest.NewBase(t)
	h := &backgroundSwitchHost{fakeHost: &fakeHost{FakeBase: base}, reads: make(chan struct{}, 16), hellos: make(chan struct{}, 16)}
	c := New(h)
	b := c.Background()
	b.interval = time.Hour
	loop := &backgroundTestLoop{
		host:         h,
		base:         base,
		comp:         c,
		done:         make(chan struct{}),
		timerCreated: make(chan struct{}, 4),
		recovered:    make(chan struct{}, 4),
	}
	b.newTimer = func(d time.Duration) *time.Timer {
		loop.timers.Add(1)
		select {
		case loop.timerCreated <- struct{}{}:
		default:
		}
		return time.NewTimer(d)
	}
	b.recover = func(context.Context) {
		loop.recover.Add(1)
		loop.recovered <- struct{}{}
	}
	b.tick = func(context.Context) { loop.ticks.Add(1) }
	return loop
}

// useRealRecovery keeps the journal/proposal recovery instead of the counting stub and reports when it finished.
func (l *backgroundTestLoop) useRealRecovery() {
	l.comp.Background().recover = func(ctx context.Context) {
		l.comp.recoverMemoryDreamRuns(ctx)
		l.recover.Add(1)
		l.recovered <- struct{}{}
	}
}

func (l *backgroundTestLoop) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	l.cancel = cancel
	go func() {
		defer close(l.done)
		l.comp.Background().Loop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-l.done
	})
}

func waitBackgroundSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func (l *backgroundTestLoop) waitRead(t *testing.T) {
	t.Helper()
	waitBackgroundSignal(t, l.host.reads, "a background binding read")
}

// waitRead waits for one Binding read. Standby evaluations return before Binding, so a test that starts on standby
// observes its first pass through the recovery signal after the release wake.

func (l *backgroundTestLoop) stop(t *testing.T) {
	t.Helper()
	l.cancel()
	waitBackgroundSignal(t, l.done, "background loop exit")
}

func (l *backgroundTestLoop) setStandby(standby bool) {
	hello := l.base.Hello(context.Background())
	hello.Assistant.Standby = standby
	l.base.SetHello(hello)
}

func TestBackgroundOffHasNoTimerTickRecoveryOrWrite(t *testing.T) {
	l := newBackgroundTestHarness(t)
	l.useRealRecovery()
	before := l.base.MemStore().Puts()
	l.start(t)
	l.waitRead(t)
	waitBackgroundSignal(t, l.recovered, "startup settlement scan")
	l.comp.Background().Wake()
	l.waitRead(t)
	l.stop(t)
	if got := l.timers.Load(); got != 0 {
		t.Fatalf("off loop created %d timers, want 0", got)
	}
	if got := l.recover.Load(); got != 1 {
		// One scan settles runs left by a restart; with an empty journal it only reads, and a repeated wake does not
		// scan again. "No recovery" here means no model generation, not skipping durable crash settlement.
		t.Fatalf("off loop ran %d recovery scans across a repeated wake, want 1", got)
	}
	if got := l.ticks.Load(); got != 0 {
		t.Fatalf("off loop ticked %d times, want 0", got)
	}
	if got := l.base.MemStore().Puts(); got != before {
		t.Fatalf("recovery with no interrupted work made %d store writes, want 0", got-before)
	}
}

// seedInterruptedApproval is a proposal whose apply was claimed and whose journal run was prepared before the
// manager restarted. The new Component has no in-flight operation, exactly the crash boundary recovery owns.
func seedInterruptedApproval(t *testing.T, l *backgroundTestLoop, now time.Time) assistantwire.MemoryDreamProposalID {
	t.Helper()
	ctx := t.Context()
	st := l.base.MemStore()
	ps := ProposalsAt(st)
	rec := assistantwire.MemoryDreamProposalRecord{MemoryDreamProposal: assistantwire.MemoryDreamProposal{
		ID: "prop-interrupted", Scope: assistantwire.MemoryDreamProposalScopeGlobalBoundary,
		Status: assistantwire.MemoryDreamProposalStatusPending, After: "answer briefly",
		Pairs:   []assistantwire.MemoryDreamFewShotPair{{Before: "old", After: "new"}},
		Summary: "interrupted approval", CreatedAt: now.Format(time.RFC3339),
	}}
	if _, changed, err := ps.UpsertPending(ctx, rec); err != nil || !changed {
		t.Fatalf("UpsertPending = (%v, %v)", changed, err)
	}
	runID := NewOperationID(now.Add(-time.Hour), "crash-run")
	if _, err := ps.ClaimApplying(ctx, rec.ID, runID); err != nil {
		t.Fatalf("ClaimApplying: %v", err)
	}
	run, err := At(st).BeginWithID(ctx, assistantwire.MemoryDreamKindPreferences, runID, now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("BeginWithID: %v", err)
	}
	if err := At(st).Prepare(ctx, run, Change{
		ProposalID: rec.ID, Before: "old rule", After: "new rule", Summary: "interrupted",
		Cwd: "/home/me", Progress: &Progress{Machine: "server", Session: "main"},
	}); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return rec.ID
}

func TestBackgroundOffSettlesInterruptedApprovalWithoutGenerating(t *testing.T) {
	for _, releaseFromStandby := range []bool{false, true} {
		name := "startup"
		if releaseFromStandby {
			name = "standby release"
		}
		t.Run(name, func(t *testing.T) {
			l := newBackgroundTestHarness(t)
			l.useRealRecovery()
			if releaseFromStandby {
				l.setStandby(true)
			}
			now := time.Now().UTC()
			proposalID := seedInterruptedApproval(t, l, now)
			if _, err := RejectProposal(t.Context(), l.base.MemStore(), memoryDreamStyleKey, proposalID, now); !errors.Is(err, ErrProposalConflict) {
				t.Fatalf("reject while the stale claim is held = %v, want ErrProposalConflict", err)
			}
			l.base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
				if method != assistantwire.DeviceAssistantMemory {
					t.Errorf("unexpected device method %s", method)
				}
				return WriteResult{State: Missing}, nil // the node never accepted the delayed apply
			})
			l.start(t)
			if releaseFromStandby {
				waitBackgroundSignal(t, l.host.hellos, "startup standby evaluation")
				l.setStandby(false)
				l.comp.Background().Wake()
			}
			l.waitRead(t)
			waitBackgroundSignal(t, l.recovered, "interrupted run recovery")
			l.stop(t)

			active, err := At(l.base.MemStore()).Active(t.Context())
			if err != nil || active != nil {
				t.Fatalf("recovery left active run %+v, err=%v", active, err)
			}
			rec, ok, err := ProposalsAt(l.base.MemStore()).Get(t.Context(), proposalID)
			if err != nil || !ok || rec.ApplyingRunID != "" {
				t.Fatalf("recovered proposal = (%+v, ok=%v, err=%v), want no applying claim", rec, ok, err)
			}
			if _, err := l.comp.rejectMemoryDreamProposal(t.Context(), proposalID); err != nil {
				t.Fatalf("reject through the review route after recovery: %v", err)
			}
			if got := l.timers.Load(); got != 0 {
				t.Fatalf("off recovery created %d timers, want 0", got)
			}
			if got := l.ticks.Load(); got != 0 {
				t.Fatalf("off recovery ran %d model ticks, want 0", got)
			}
			pending, err := ProposalsAt(l.base.MemStore()).ListPending(t.Context())
			if err != nil || len(pending) != 0 {
				t.Fatalf("proposals after rejection = %+v, err=%v", pending, err)
			}
		})
	}
}

func TestBackgroundOffFinishesPendingUndo(t *testing.T) {
	l := newBackgroundTestHarness(t)
	l.useRealRecovery()
	ctx := t.Context()
	entry := Entry{
		MemoryDreamRunIntent: Run{
			ID: "run-pending-undo", Kind: assistantwire.MemoryDreamKindPreferences,
			Change: &Change{
				Before: "old rule", After: "new rule", Cwd: "/home/example",
				Progress: &Progress{Machine: "server", Session: "main"},
			},
		},
		State: assistantwire.MemoryDreamStateChanged,
		Undo:  assistantwire.MemoryDreamUndoPending,
	}
	if err := l.base.MemStore().PutSetting(ctx, settingKey, book{History: []Entry{entry}}); err != nil {
		t.Fatal(err)
	}
	l.base.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
		return WriteResult{State: Undone}, nil
	})
	l.start(t)
	l.waitRead(t)
	waitBackgroundSignal(t, l.recovered, "pending undo recovery")
	l.stop(t)
	pending, err := At(l.base.MemStore()).PendingUndos(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending undos after recovery = %d, err=%v", len(pending), err)
	}
	if got := l.timers.Load(); got != 0 {
		t.Fatalf("off undo recovery created %d timers, want 0", got)
	}
	if got := l.ticks.Load(); got != 0 {
		t.Fatalf("off undo recovery ran %d model ticks, want 0", got)
	}
}

func TestBackgroundWakeAfterStandbyReleaseRecoversAndSchedules(t *testing.T) {
	for _, dreaming := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "dreaming on"}[dreaming], func(t *testing.T) {
			l := newBackgroundTestHarness(t)
			l.useRealRecovery()
			l.setStandby(true)
			l.host.dreaming.Store(dreaming)
			before := l.base.MemStore().Puts()
			l.start(t)
			waitBackgroundSignal(t, l.host.hellos, "startup standby evaluation")
			// No settings write and no settingsChanged: the hello merge that clears standby is the wake source.
			l.setStandby(false)
			l.comp.Background().Wake()
			l.waitRead(t)
			waitBackgroundSignal(t, l.recovered, "standby release recovery")
			if dreaming {
				waitBackgroundSignal(t, l.timerCreated, "enabled timer after standby release")
			}
			l.stop(t)
			if got := l.recover.Load(); got != 1 {
				t.Fatalf("standby release ran recovery %d times, want 1", got)
			}
			wantTimers := int32(0)
			if dreaming {
				wantTimers = 1
			}
			if got := l.timers.Load(); got != wantTimers {
				t.Fatalf("standby release created %d timers, want %d", got, wantTimers)
			}
			if got := l.ticks.Load(); got != 0 {
				t.Fatalf("standby release ticked %d times, want 0", got)
			}
			if got := l.base.MemStore().Puts(); got != before {
				t.Fatalf("standby release without pending work made %d store writes, want 0", got-before)
			}
		})
	}
}

func TestBackgroundWakeStartsEnabledLoopOnce(t *testing.T) {
	l := newBackgroundTestLoop(t)
	l.waitRead(t)
	waitBackgroundSignal(t, l.recovered, "startup recovery") // active manager settles even while off
	l.host.dreaming.Store(true)
	l.comp.Background().Wake()
	l.waitRead(t)
	waitBackgroundSignal(t, l.recovered, "enable recovery")
	waitBackgroundSignal(t, l.timerCreated, "enabled timer")
	l.stop(t)
	if got := l.recover.Load(); got != 2 {
		t.Fatalf("startup and enabling ran recovery %d times, want 2", got)
	}
	if got := l.timers.Load(); got != 1 {
		t.Fatalf("enabled wake created %d timers, want 1", got)
	}
	if got := l.ticks.Load(); got != 0 {
		t.Fatalf("one-hour test timer fired %d times", got)
	}
}

func TestBackgroundEnabledWakeAfterStartupDoesNotRecoverTwice(t *testing.T) {
	l := newBackgroundTestLoop(t)
	l.waitRead(t) // active but dreaming off: the one startup recovery already ran
	waitBackgroundSignal(t, l.recovered, "startup recovery")
	l.host.dreaming.Store(true)
	l.comp.Background().Wake()
	l.waitRead(t)
	waitBackgroundSignal(t, l.recovered, "enable recovery")
	waitBackgroundSignal(t, l.timerCreated, "enabled timer")
	l.comp.Background().Wake()
	l.waitRead(t)
	l.stop(t)
	if got := l.recover.Load(); got != 2 {
		t.Fatalf("off startup plus enabling ran recovery %d times, want 2", got)
	}
	if got := l.ticks.Load(); got != 0 {
		t.Fatalf("repeated enabled wake ticked %d times, want 0", got)
	}
}
