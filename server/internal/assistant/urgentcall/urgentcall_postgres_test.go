package urgentcall

// Real-Postgres regression tests for urgent-call gates, push-first escalation durability,
// CAS persistence for runtime and settings, freshness enforcement, and auto-tightening undo.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

type pgTestHost struct {
	*proactiveTestHost
	database *db.DB
}

func (h *pgTestHost) Store() platform.Store { return h.database }

func openUrgentPG(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set: skipping Postgres urgentcall regression tests")
	}
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return database
}

func bootPGUrgent(t *testing.T, database *db.DB, loc *time.Location) (*Component, *pgTestHost) {
	t.Helper()
	_, inner := newProactiveTestEnv(t)
	inner.FakeBase.SetLocation(loc)
	h := &pgTestHost{proactiveTestHost: inner, database: database}
	return New(h), h
}

func seedUrgentPGSettings(t *testing.T, database *db.DB, mut func(*CallSettings)) {
	t.Helper()
	set := defaultSettings()
	set.Enabled = true
	set.Triggers[assistantwire.UrgentTriggerOncall] = assistantwire.UrgentCallTriggerConfig{
		Enabled: true, PushWindowMinutes: 3, MinSeverity: connectorwire.OncallSeverityP1,
		TrustedSenders: []string{"cli_example_oncall"},
	}
	if mut != nil {
		mut(&set)
	}
	if err := set.Check(); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSetting(t.Context(), SettingsKey, set); err != nil {
		t.Fatal(err)
	}
}

func equalTrigger(a, b assistantwire.UrgentCallTriggerConfig) bool {
	return a.Enabled == b.Enabled && a.PushWindowMinutes == b.PushWindowMinutes && a.MinSeverity == b.MinSeverity &&
		slices.Equal(a.TrustedSenders, b.TrustedSenders) && slices.Equal(a.TrustedChats, b.TrustedChats)
}

func freshOncallInput(key string, sev connectorwire.OncallSeverity, sentAt time.Time) assistantwire.UrgentCallOncallInput {
	return assistantwire.UrgentCallOncallInput{
		ItemKey: key, Source: "larkcli", Title: "Example alert", Summary: "Example service errors",
		SenderApp: "cli_example_oncall", Chat: "oc_oncall", ChatName: "Example Oncall",
		Severity: sev, Assigned: true, SentAt: sentAt,
	}
}

func TestPGQuietHoursP1NeverRings(t *testing.T) {
	ctx := context.Background()
	loc := time.FixedZone("UTC+8", 8*3600)
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		s.Quiet = &Quiet{Start: "23:00", End: "07:00"}
		s.OncallP0BreakQuiet = true
	})
	c, h := bootPGUrgent(t, database, loc)
	night := time.Date(2026, 12, 16, 23, 30, 0, 0, loc)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:p1", connectorwire.OncallSeverityP1, night.Add(-time.Minute))}, night)
	c.processPendingEscalations(ctx, night.Add(3*time.Minute))
	if len(h.ringer.rings) != 0 {
		t.Fatalf("P1 rang during quiet hours: rings=%d", len(h.ringer.rings))
	}
	edge := time.Date(2026, 12, 17, 22, 57, 0, 0, loc)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:p1-edge", connectorwire.OncallSeverityP1, edge.Add(-time.Minute))}, edge)
	c.processPendingEscalations(ctx, edge.Add(3*time.Minute))
	if len(h.ringer.rings) != 0 {
		t.Fatalf("P1 escalation due at quiet start rang: rings=%d", len(h.ringer.rings))
	}
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:p0", connectorwire.OncallSeverityP0, night.Add(-time.Minute))}, night)
	c.processPendingEscalations(ctx, night.Add(3*time.Minute))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("P0 with quiet-hours override did not ring: rings=%d", len(h.ringer.rings))
	}
}

func TestPGDailyCapSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) { s.DailyCap = 2 })
	day := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	for i, id := range []string{"call_cap_a", "call_cap_b"} {
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv",
			Matter: "oncall:old" + id, Title: "t", Why: WhyRule, RuleID: "oncall", State: CallEnded, Attempt: 1,
			CreatedAt: day.Add(time.Duration(-3+i) * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, h := bootPGUrgent(t, database, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:cap", connectorwire.OncallSeverityP0, day.Add(-time.Minute))}, day)
	c.processPendingEscalations(ctx, day.Add(3*time.Minute))
	if len(h.ringer.rings) != 0 {
		t.Fatalf("cap of 2 with 2 calls today still rang after restart: rings=%d", len(h.ringer.rings))
	}
	if len(h.pushes) < 2 {
		t.Fatalf("capped escalation did not fall back to push: pushes=%d", len(h.pushes))
	}
}

func TestPGPendingEscalationSurvivesRestartAndDeduplicatesAcrossDays(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c1, h1 := bootPGUrgent(t, database, time.UTC)
	c1.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:restart", connectorwire.OncallSeverityP1, t0.Add(-time.Minute))}, t0)
	if len(h1.pushes) != 1 || len(h1.ringer.rings) != 0 {
		t.Fatalf("push first: pushes=%d rings=%d", len(h1.pushes), len(h1.ringer.rings))
	}
	c2, h2 := bootPGUrgent(t, database, time.UTC)
	if next := c2.processPendingEscalations(ctx, t0.Add(2*time.Minute)); !next.Equal(t0.Add(3 * time.Minute)) {
		t.Fatalf("restart lost escalation deadline: next=%v", next)
	}
	c2.processPendingEscalations(ctx, t0.Add(3*time.Minute))
	if len(h2.ringer.rings) != 1 {
		t.Fatalf("pending escalation after restart: rings=%d, want 1", len(h2.ringer.rings))
	}
	c3, h3 := bootPGUrgent(t, database, time.UTC)
	c3.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:restart", connectorwire.OncallSeverityP1, t0.Add(9*time.Minute))}, t0.Add(10*time.Minute))
	c3.processPendingEscalations(ctx, t0.Add(30*time.Minute))
	if len(h3.ringer.rings) != 0 {
		t.Fatalf("replayed alert rang again: rings=%d", len(h3.ringer.rings))
	}
	c4, h4 := bootPGUrgent(t, database, time.UTC)
	later := t0.Add(50 * time.Hour)
	c4.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:restart", connectorwire.OncallSeverityP1, later.Add(-time.Minute))}, later)
	c4.processPendingEscalations(ctx, later.Add(3*time.Minute))
	if len(h4.ringer.rings) != 0 {
		t.Fatalf("same item key 50h later rang again: rings=%d, want 0", len(h4.ringer.rings))
	}
}

func TestPGAutoTightenRestartAndUndo(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) { s.OncallP0BreakQuiet = true; s.DailyCap = 5 })
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	for _, id := range []string{"call_t1", "call_t2", "call_missed"} {
		state := CallEnded
		if id == "call_missed" {
			state = CallMissed
		}
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv", Matter: "oncall:" + id,
			Title: "t", Why: WhyRule, RuleID: string(assistantwire.UrgentTriggerOncall), State: state, Attempt: 1, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c1, _ := bootPGUrgent(t, database, time.UTC)
	before, err := c1.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c1.RecordCallFeedback(ctx, "call_t1", assistantwire.CallFeedbackPushEnough, now); err != nil || r.AutoTightened != nil {
		t.Fatalf("first answer tightened: %+v %v", r, err)
	}
	if r, err := c1.RecordCallFeedback(ctx, "call_t1", assistantwire.CallFeedbackPushEnough, now); err != nil || r.AutoTightened != nil {
		t.Fatalf("repeat answer on same call tightened: %+v %v", r, err)
	}
	c2, _ := bootPGUrgent(t, database, time.UTC)
	r, err := c2.RecordCallFeedback(ctx, "call_t2", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r.AutoTightened == nil || r.AutoTightened.Action != assistantwire.UrgentTightenSeverityP0Only {
		t.Fatalf("streak did not survive restart: %+v %v", r, err)
	}
	c3, _ := bootPGUrgent(t, database, time.UTC)
	tight, _ := c3.Settings(ctx)
	if tight.OncallTrigger().MinSeverity != connectorwire.OncallSeverityP0 || !tight.OncallP0BreakQuiet || !tight.Enabled ||
		tight.DailyCap != before.DailyCap || tight.OncallTrigger().PushWindowMinutes != before.OncallTrigger().PushWindowMinutes {
		t.Fatalf("tightening changed more than one step: %+v", tight)
	}
	undone, ok, err := c3.UndoAutoTighten(ctx, "oncall")
	if err != nil || !ok {
		t.Fatalf("undo: ok=%v err=%v", ok, err)
	}
	if !equalTrigger(undone.OncallTrigger(), before.OncallTrigger()) || undone.OncallP0BreakQuiet != before.OncallP0BreakQuiet ||
		undone.DailyCap != before.DailyCap || len(undone.AutoTightenings) != 0 {
		t.Fatalf("undo did not restore exactly: before=%+v after=%+v", before.OncallTrigger(), undone.OncallTrigger())
	}
	c4, _ := bootPGUrgent(t, database, time.UTC)
	persisted, _ := c4.Settings(ctx)
	if !equalTrigger(persisted.OncallTrigger(), before.OncallTrigger()) {
		t.Fatalf("undo not persisted: %+v", persisted.OncallTrigger())
	}
	if _, err := c4.RecordCallFeedback(ctx, "call_missed", assistantwire.CallFeedbackPushEnough, now); err == nil {
		t.Fatalf("feedback on missed call must be refused")
	}
}

type pgFlakyStore struct {
	*db.DB
	mu               sync.Mutex
	failRuntimeNext  int
	failSettingsNext int
	failCallsNext    int
}

func (f *pgFlakyStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	f.mu.Lock()
	fail := false
	switch key {
	case runtimeSettingsKey:
		if f.failRuntimeNext > 0 {
			f.failRuntimeNext--
			fail = true
		}
	case SettingsKey:
		if f.failSettingsNext > 0 {
			f.failSettingsNext--
			fail = true
		}
	}
	f.mu.Unlock()
	if fail {
		return false, context.DeadlineExceeded
	}
	return f.DB.Setting(ctx, key, out)
}

func (f *pgFlakyStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	f.mu.Lock()
	fail := false
	switch key {
	case runtimeSettingsKey:
		if f.failRuntimeNext > 0 {
			f.failRuntimeNext--
			fail = true
		}
	case SettingsKey:
		if f.failSettingsNext > 0 {
			f.failSettingsNext--
			fail = true
		}
	}
	f.mu.Unlock()
	if fail {
		return 0, false, context.DeadlineExceeded
	}
	return f.DB.SettingWithRevision(ctx, key, out)
}

func (f *pgFlakyStore) UrgentCallsSince(ctx context.Context, since time.Time) ([]db.UrgentCall, error) {
	f.mu.Lock()
	fail := false
	if f.failCallsNext > 0 {
		f.failCallsNext--
		fail = true
	}
	f.mu.Unlock()
	if fail {
		return nil, errors.New("transient calls read failure")
	}
	return f.DB.UrgentCallsSince(ctx, since)
}

type pgFlakyHost struct {
	*proactiveTestHost
	store *pgFlakyStore
}

func (h *pgFlakyHost) Store() platform.Store { return h.store }

func bootPGFlaky(t *testing.T, database *db.DB) (*Component, *pgFlakyHost) {
	t.Helper()
	_, inner := newProactiveTestEnv(t)
	h := &pgFlakyHost{proactiveTestHost: inner, store: &pgFlakyStore{DB: database}}
	return New(h), h
}

func pendingKeys(t *testing.T, c *Component) []string {
	t.Helper()
	rt, err := c.loadRuntime(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(rt.Pending))
	for _, p := range rt.Pending {
		keys = append(keys, p.Key)
	}
	return keys
}

func TestPGRuntimeReadErrorKeepsPendingEscalations(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:first", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	h.store.mu.Lock()
	h.store.failRuntimeNext = 1
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:second", connectorwire.OncallSeverityP0, t0)}, t0.Add(time.Minute))
	if keys := pendingKeys(t, c); len(keys) != 2 {
		t.Fatalf("after transient runtime read failure pending=%v, want both lark:first and lark:second", keys)
	}
}

func TestPGDueEscalationSurvivesFailedSettingsRead(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:due-settings", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	h.store.mu.Lock()
	h.store.failSettingsNext = 1
	h.store.mu.Unlock()
	next := c.processPendingEscalations(ctx, t0.Add(3*time.Minute))
	if next.IsZero() || !next.Equal(t0.Add(3*time.Minute+escalationRetryBackoff)) {
		t.Fatalf("expected backoff retry deadline, got %v", next)
	}
	c.processPendingEscalations(ctx, t0.Add(3*time.Minute+escalationRetryBackoff))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("after one failed settings read: rings=%d pending=%v pushes=%d, want 1 ring",
			len(h.ringer.rings), pendingKeys(t, c), len(h.pushes)-1)
	}
}

func TestPGDueEscalationSurvivesFailedCallsReadAndFallsBackAfterMaxAttempts(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:due-calls", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	h.store.mu.Lock()
	h.store.failCallsNext = 1
	h.store.mu.Unlock()
	c.processPendingEscalations(ctx, t0.Add(3*time.Minute))
	c.processPendingEscalations(ctx, t0.Add(3*time.Minute+escalationRetryBackoff))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("after one failed calls read: rings=%d pending=%v, want 1 ring", len(h.ringer.rings), pendingKeys(t, c))
	}

	// Persistent failures past maxEscalationAttempts drop from pending and send a fallback P0 push.
	t1 := t0.Add(20 * time.Minute)
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:exhausted", connectorwire.OncallSeverityP0, t1.Add(-time.Minute))}, t1)
	pushesBefore := len(h.pushes)
	h.store.mu.Lock()
	h.store.failCallsNext = maxEscalationAttempts
	h.store.mu.Unlock()
	for i := range maxEscalationAttempts {
		c.processPendingEscalations(ctx, t1.Add(3*time.Minute+time.Duration(i)*escalationRetryBackoff))
	}
	if keys := pendingKeys(t, c); len(keys) != 0 {
		t.Fatalf("exhausted escalation remained pending: %v", keys)
	}
	if len(h.pushes) != pushesBefore+1 {
		t.Fatalf("exhausted escalation did not send fallback P0 push: pushesBefore=%d after=%d", pushesBefore, len(h.pushes))
	}
}

func TestPGConcurrentRuntimeWritersKeepAllUpdates(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	const procs, each = 2, 30
	var wg sync.WaitGroup
	for p := range procs {
		c, _ := bootPGUrgent(t, database, time.UTC)
		for i := range each {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c.saveContextPacket(ctx, assistantwire.OutboundCallContextPacket{
					CallID: assistantwire.UrgentCallID(fmt.Sprintf("call_p%d_%02d", p, i)), Title: "t",
				})
			}()
		}
	}
	wg.Wait()
	c, _ := bootPGUrgent(t, database, time.UTC)
	rt, err := c.loadRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rt.Packets) != procs*each || len(rt.PacketOrder) != procs*each {
		t.Fatalf("concurrent writers lost updates: packets=%d order=%d, want %d", len(rt.Packets), len(rt.PacketOrder), procs*each)
	}
}

func TestPGConcurrentSettingsCASPreservesRemovedTrustedSender(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		tr := s.OncallTrigger()
		tr.TrustedSenders = []string{"cli_bot_a", "cli_bot_b"}
		s.Triggers[assistantwire.UrgentTriggerOncall] = tr
	})
	cPut, _ := bootPGUrgent(t, database, time.UTC)
	cRules, _ := bootPGUrgent(t, database, time.UTC)

	// Concurrently remove cli_bot_b via Settings PUT while adding rules via EditRules.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		cur, err := cPut.Settings(ctx)
		if err != nil {
			t.Errorf("Settings: %v", err)
			return
		}
		tr := cur.OncallTrigger()
		tr.TrustedSenders = []string{"cli_bot_a"}
		cur.Triggers[assistantwire.UrgentTriggerOncall] = tr
		body, _ := json.Marshal(cur)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/urgent-call", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		cPut.putUrgentSettings(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("PUT status=%d body=%s", rec.Code, rec.Body.String())
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 5 {
			if _, err := cRules.AddRule(ctx, fmt.Sprintf("r_cas_%d", i), fmt.Sprintf("Custom rule %d", i)); err != nil {
				t.Errorf("AddRule %d: %v", i, err)
			}
		}
	}()
	wg.Wait()

	final, err := cPut.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(final.OncallTrigger().TrustedSenders, "cli_bot_b") {
		t.Fatalf("removed trusted sender cli_bot_b was written back under concurrent rule edits: %v", final.OncallTrigger().TrustedSenders)
	}
}

func TestPGOncallGatesAndZeroSentAtPushesOnly(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	night := time.Date(2026, 12, 16, 23, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		mut      func(*CallSettings)
		in       func(*assistantwire.UrgentCallOncallInput)
		presence assistantwire.UrgentCallPresence
		at       time.Time
		wantRing int
		wantPush int
	}{
		{name: "positive control", at: day, wantRing: 1, wantPush: 1},
		{name: "master switch off", mut: func(s *CallSettings) { s.Enabled = false }, at: day},
		{name: "oncall trigger off", mut: func(s *CallSettings) {
			tr := s.OncallTrigger()
			tr.Enabled = false
			s.Triggers[assistantwire.UrgentTriggerOncall] = tr
		}, at: day},
		{name: "whitelist empty", mut: func(s *CallSettings) {
			tr := s.OncallTrigger()
			tr.TrustedSenders = nil
			s.Triggers[assistantwire.UrgentTriggerOncall] = tr
		}, at: day},
		{name: "sender not in whitelist", in: func(in *assistantwire.UrgentCallOncallInput) { in.SenderApp = "cli_example_other" }, at: day},
		{name: "trusted sender outside trusted_chats", mut: func(s *CallSettings) {
			tr := s.OncallTrigger()
			tr.TrustedChats = []string{"oc_example_oncall_room"}
			s.Triggers[assistantwire.UrgentTriggerOncall] = tr
		}, at: day},
		{name: "external connector source", in: func(in *assistantwire.UrgentCallOncallInput) { in.Source = "lark" }, at: day},
		{name: "P1 below min severity P0", mut: func(s *CallSettings) {
			tr := s.OncallTrigger()
			tr.MinSeverity = connectorwire.OncallSeverityP0
			s.Triggers[assistantwire.UrgentTriggerOncall] = tr
		}, in: func(in *assistantwire.UrgentCallOncallInput) { in.Severity = connectorwire.OncallSeverityP1 }, at: day},
		{name: "not addressed", in: func(in *assistantwire.UrgentCallOncallInput) { in.Assigned, in.Mentioned = false, false }, at: day},
		{name: "replayed card sent 2h ago pushes only", in: func(in *assistantwire.UrgentCallOncallInput) { in.SentAt = day.Add(-2 * time.Hour) }, at: day, wantPush: 1},
		{name: "zero SentAt treated as stale and pushes only", in: func(in *assistantwire.UrgentCallOncallInput) { in.SentAt = time.Time{} }, at: day, wantPush: 1},
		{name: "at the computer", presence: assistantwire.UrgentCallPresence{DesktopActive: true}, at: day, wantPush: 2},
		{name: "in a meeting", presence: assistantwire.UrgentCallPresence{InMeeting: true}, at: day, wantPush: 2},
		{name: "handled in Persona meanwhile", presence: assistantwire.UrgentCallPresence{ItemHandled: true}, at: day, wantPush: 1},
		{name: "P0 in quiet hours with break-quiet default off", mut: func(s *CallSettings) {
			s.Quiet = &Quiet{Start: "22:00", End: "07:00"}
		}, at: night, wantPush: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := openUrgentPG(t)
			seedUrgentPGSettings(t, database, func(s *CallSettings) {
				if s.OncallP0BreakQuiet {
					t.Fatalf("P0 break-quiet is on by default")
				}
				if tc.mut != nil {
					tc.mut(s)
				}
			})
			c, h := bootPGUrgent(t, database, time.UTC)
			h.presence = tc.presence
			in := freshOncallInput("lark:gate", connectorwire.OncallSeverityP0, tc.at.Add(-time.Minute))
			if tc.in != nil {
				tc.in(&in)
			}
			c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{in}, tc.at)
			c.processPendingEscalations(ctx, tc.at.Add(5*time.Minute))
			if len(h.ringer.rings) != tc.wantRing {
				t.Fatalf("rings=%d want %d (pushes=%d)", len(h.ringer.rings), tc.wantRing, len(h.pushes))
			}
			if tc.wantPush > 0 && len(h.pushes) != tc.wantPush {
				t.Fatalf("pushes=%d want %d", len(h.pushes), tc.wantPush)
			}
		})
	}
}

type pgSettingEntry struct {
	actions []string
	get     func(context.Context) (string, error)
	prepare func(ctx context.Context, action string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error)
}

func pgCollectSettingEntries(c *Component) map[string]pgSettingEntry {
	out := map[string]pgSettingEntry{}
	c.SettingEntries(func(key string, actions []string, get func(context.Context) (string, error),
		prepare func(ctx context.Context, action string, raw json.RawMessage) (string, string, string, func(i18n.Lang) string, func(context.Context) (string, error), error)) {
		out[key] = pgSettingEntry{actions: actions, get: get, prepare: prepare}
	})
	return out
}

func pgReadStoredSettings(t *testing.T, database *db.DB) CallSettings {
	t.Helper()
	var set CallSettings
	if _, err := database.Setting(t.Context(), SettingsKey, &set); err != nil {
		t.Fatal(err)
	}
	return set
}

func TestPGObserveSurvivesFailedSettingsRead(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	h.store.mu.Lock()
	h.store.failSettingsNext = 1
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:observe-settings", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	c.processPendingEscalations(ctx, t0.Add(4*time.Minute))
	if len(h.pushes) == 0 && len(pendingKeys(t, c)) == 0 && len(h.ringer.rings) == 0 {
		t.Fatalf("failed settings read while observing fresh trusted P0 card dropped it completely")
	}
	c.processPendingEscalations(ctx, t0.Add(8*time.Minute))
	if len(h.ringer.rings) != 1 {
		t.Fatalf("retried observation did not escalate to call: rings=%d pushes=%d pending=%v", len(h.ringer.rings), len(h.pushes), pendingKeys(t, c))
	}
}

func TestPGObserveSurvivesFailedRuntimeReadAndExhaustedSendsBodyFreePush(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, h := bootPGFlaky(t, database)
	t0 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	h.store.mu.Lock()
	h.store.failRuntimeNext = 2
	h.store.mu.Unlock()
	c.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{freshOncallInput("lark:observe-runtime", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))}, t0)
	c.processPendingEscalations(ctx, t0.Add(4*time.Minute))
	if len(h.pushes) == 0 && len(pendingKeys(t, c)) == 0 && len(h.ringer.rings) == 0 {
		t.Fatalf("failed runtime reads while observing fresh trusted P0 card dropped it completely")
	}

	// Exhausting observation retries sends a generic body-free P0 fallback push without leaking card text.
	t.Run("exhausted retries send body-free P0 push", func(t *testing.T) {
		db2 := openUrgentPG(t)
		seedUrgentPGSettings(t, db2, nil)
		c2, h2 := bootPGFlaky(t, db2)
		t1 := time.Date(2026, 12, 16, 13, 30, 0, 0, time.UTC)
		in := freshOncallInput("lark:observe-exhausted", connectorwire.OncallSeverityP0, t1.Add(-time.Minute))
		in.Title, in.Summary, in.ChatName = "PrivateTitleABC", "PrivateSummaryABC", "PrivateChatABC"
		h2.store.mu.Lock()
		h2.store.failSettingsNext = maxObserveRetries
		h2.store.mu.Unlock()
		c2.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{in}, t1)
		for i := 1; i < maxObserveRetries; i++ {
			c2.processPendingEscalations(ctx, t1.Add(time.Duration(i)*observeRetryBackoff))
		}
		if len(h2.pushes) != 1 {
			t.Fatalf("exhausted observation retries did not send fallback P0 push: pushes=%d", len(h2.pushes))
		}
		fb := h2.pushes[0]
		if fb.Body != "" || strings.Contains(fb.Title, "PrivateTitleABC") || strings.Contains(fb.Title, "PrivateChatABC") {
			t.Fatalf("fallback push leaked card text: %+v", fb)
		}
	})
}

func TestPGUndoCardNamesConcreteEffect(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		s.OncallP0BreakQuiet = true
		tr := s.OncallTrigger()
		tr.MinSeverity = connectorwire.OncallSeverityP0
		tr.PushWindowMinutes = OncallPushWindowMax
		s.Triggers[assistantwire.UrgentTriggerOncall] = tr
	})
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	for _, id := range []string{"call_q1", "call_q2"} {
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv",
			Matter: "oncall:" + id, Title: "t", Why: WhyRule, RuleID: string(assistantwire.UrgentTriggerOncall),
			State: CallEnded, Attempt: 1, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := bootPGUrgent(t, database, time.UTC)
	_, _ = c.RecordCallFeedback(ctx, "call_q1", assistantwire.CallFeedbackPushEnough, now)
	r, err := c.RecordCallFeedback(ctx, "call_q2", assistantwire.CallFeedbackPushEnough, now)
	if err != nil || r.AutoTightened == nil || r.AutoTightened.Action != assistantwire.UrgentTightenQuietOverrideOff {
		t.Fatalf("setup: want quiet_override_off, got %+v %v", r, err)
	}
	e := pgCollectSettingEntries(c)[settings.UrgentCallAutoTighteningsKey]
	_, _, after, card, apply, err := e.prepare(ctx, "remove", json.RawMessage(fmt.Sprintf(`{"id":%q}`, r.AutoTightened.Entry)))
	if err != nil || card == nil || apply == nil {
		t.Fatalf("remove prepare: %v", err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		text := card(lang)
		if strings.Contains(text, "quiet_override_off") {
			t.Errorf("lang=%s undo card exposed raw internal enum: %q", lang, text)
		}
	}
	en := strings.ToLower(card(i18n.En) + " " + after)
	if !strings.Contains(en, "quiet hours") || !strings.Contains(en, "p0_break_quiet=true") {
		t.Errorf("undo card did not clearly state quiet-hours P0 effect: card=%q after=%q", card(i18n.En), after)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatal(err)
	}
	if !pgReadStoredSettings(t, database).OncallP0BreakQuiet {
		t.Fatalf("undo did not turn break-quiet back on")
	}
}

func TestPGStaleUndoChangesNothing(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, func(s *CallSettings) {
		s.Rules = append(s.Rules, Rule{ID: "r_example", Text: "Example production outage"})
	})
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	for i, rule := range []string{string(assistantwire.UrgentTriggerOncall), string(assistantwire.UrgentTriggerOncall), "r_example", "r_example"} {
		id := fmt.Sprintf("call_s%d", i)
		if err := database.InsertUrgentCall(ctx, db.UrgentCall{
			ID: id, MachineID: "hub-box", Conversation: "main_conv",
			Matter: "m:" + id, Title: "t", Why: WhyRule, RuleID: rule, State: CallEnded, Attempt: 1, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := bootPGUrgent(t, database, time.UTC)
	var first *assistantwire.UrgentCallAutoTighten
	for i := range 4 {
		r, err := c.RecordCallFeedback(ctx, fmt.Sprintf("call_s%d", i), assistantwire.CallFeedbackPushEnough, now)
		if err != nil {
			t.Fatal(err)
		}
		if r.AutoTightened != nil && first == nil {
			first = r.AutoTightened
		}
	}
	if _, ok, err := c.UndoAutoTightenEntry(ctx, first.Entry, ""); err != nil || !ok {
		t.Fatalf("first undo: %v %v", ok, err)
	}
	_, ok, err := c.UndoAutoTightenEntry(ctx, first.Entry, "")
	left := pgReadStoredSettings(t, database).AutoTightenings
	if err != nil || ok || len(left) != 1 {
		t.Fatalf("repeated undo of %s modified another tightening: ok=%v err=%v remaining=%+v", first.Entry, ok, err, left)
	}
}

func TestPGTrustedSendersRejectsInvalidValuesAndFormatsEmptyAsArray(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c, _ := bootPGUrgent(t, database, time.UTC)
	e := pgCollectSettingEntries(c)[settings.UrgentCallOncallTrustedSendersKey]

	var tooMany []string
	for i := range 40 {
		tooMany = append(tooMany, fmt.Sprintf("cli_bot_%02d", i))
	}
	for _, tc := range []struct {
		what string
		list []string
	}{
		{"empty and blank strings", []string{"", "   ", "cli_example_oncall"}},
		{"overlong entry", []string{"cli_example_oncall", "cli_" + strings.Repeat("x", 90)}},
		{"more than 32 entries", tooMany},
		{"1 MB entry", []string{strings.Repeat("y", 1<<20)}},
		{"human open_id", []string{"ou_example_peer"}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			raw, _ := json.Marshal(tc.list)
			if _, _, _, _, _, err := e.prepare(ctx, "set", raw); err == nil {
				t.Errorf("%s: expected validation error, got nil", tc.what)
			}
		})
	}

	// Clearing trusted_senders renders [] (never null) in preview and card text.
	_, _, after, card, apply, err := e.prepare(ctx, "set", json.RawMessage(`[]`))
	if err != nil || after != "[]" || strings.Contains(card(i18n.En), "null") {
		t.Fatalf("empty list preview = %q card = %q err = %v, want []", after, card(i18n.En), err)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatal(err)
	}
}

type pgLogCaptureHost struct {
	*pgFlakyHost
	mu    sync.Mutex
	lines []string
}

func (h *pgLogCaptureHost) Logf(format string, args ...any) {
	h.mu.Lock()
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
	h.mu.Unlock()
}

func TestPGSettingChangesRequireOwnerCardAndLogsCarryNoCardText(t *testing.T) {
	ctx := context.Background()
	database := openUrgentPG(t)
	seedUrgentPGSettings(t, database, nil)
	c1, _ := bootPGUrgent(t, database, time.UTC)
	c2, _ := bootPGUrgent(t, database, time.UTC)
	_, _, _, _, applyA, errA := pgCollectSettingEntries(c1)[settings.UrgentCallOncallP0BreakQuietKey].prepare(ctx, "set", json.RawMessage(`true`))
	_, _, _, _, applyB, errB := pgCollectSettingEntries(c2)[settings.UrgentCallOncallTrustedSendersKey].prepare(ctx, "set", json.RawMessage(`["cli_example_oncall","cli_example_second"]`))
	_, _, _, _, applyC, errC := pgCollectSettingEntries(c2)[settings.UrgentCallOncallPushWindowKey].prepare(ctx, "set", json.RawMessage(`4`))
	if errA != nil || errB != nil || errC != nil {
		t.Fatal(errA, errB, errC)
	}
	if pgReadStoredSettings(t, database).OncallP0BreakQuiet {
		t.Fatal("prepare must not mutate stored settings before approval card applies")
	}
	var wg sync.WaitGroup
	for _, fn := range []func(context.Context) (string, error){applyA, applyB, applyC} {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = fn(ctx) }()
	}
	wg.Wait()
	got := pgReadStoredSettings(t, database)
	if !got.OncallP0BreakQuiet || len(got.OncallTrigger().TrustedSenders) != 2 || got.OncallTrigger().PushWindowMinutes != 4 {
		t.Fatalf("concurrent setting writers lost updates: %+v", got)
	}

	// Verify logs never include card title, summary, chat name, or ticket.
	_, inner := bootPGFlaky(t, database)
	lh := &pgLogCaptureHost{pgFlakyHost: inner}
	lc := New(lh)
	t0 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	secrets := []string{"SecretTitleXYZ", "SecretSummaryXYZ", "SecretChatXYZ", "TICKET-XYZ-9"}
	in := freshOncallInput("lark:privacy", connectorwire.OncallSeverityP0, t0.Add(-time.Minute))
	in.Title, in.Summary, in.ChatName, in.TicketRef = secrets[0], secrets[1], secrets[2], secrets[3]
	lc.ObserveOncallInbox(ctx, []assistantwire.UrgentCallOncallInput{in}, t0)
	lh.store.mu.Lock()
	lh.store.failCallsNext = 3
	lh.store.mu.Unlock()
	for i := range 4 {
		lc.processPendingEscalations(ctx, t0.Add(3*time.Minute+time.Duration(i)*escalationRetryBackoff))
	}
	lh.mu.Lock()
	defer lh.mu.Unlock()
	if len(lh.lines) == 0 {
		t.Fatal("expected urgent-call log lines")
	}
	for _, line := range lh.lines {
		for _, s := range secrets {
			if strings.Contains(line, s) {
				t.Errorf("log line leaked card text %q: %s", s, line)
			}
		}
	}
}
