package meeting

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
)

func TestStopBotClosesArbiterAndBusWithoutLeak(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("stopbot-leak-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "322000001")
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	sess := sessionForTest(mgr, rec.MeetingID)
	if sess == nil || sess.arbiter == nil || sess.bus == nil {
		t.Fatal("missing session runtime")
	}
	arbiter := sess.arbiter
	job, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "start worker", IdempotencyKey: "stopbot-1"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, job.JobID, "sent")

	mgr.StopBot(bot.ID)
	select {
	case <-arbiter.runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("arbiter goroutine did not exit after StopBot")
	}
	arbiter.mu.Lock()
	closed := arbiter.closed
	arbiter.mu.Unlock()
	if !closed {
		t.Fatal("arbiter not marked closed after StopBot")
	}
	sess.bus.mu.Lock()
	busClosed := sess.bus.closed
	sess.bus.mu.Unlock()
	if !busClosed {
		t.Fatal("event bus not marked closed after StopBot")
	}
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return len(mgr.activeByBot[bot.ID]) == 0
	})
}

func TestEgressArbiterSeenRegistryBoundedAndTTL(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	var (
		nowMu   sync.Mutex
		curTime = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	)
	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("bounded-seen-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "322000002")
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	sess := sessionForTest(mgr, rec.MeetingID)
	arb := sess.arbiter

	// Pre-fill the idempotency registry to capacity with synthetic records.
	arb.mu.Lock()
	base := curTime
	for i := 0; i < maxEgressIdempotencyEntries; i++ {
		key := idempotencyScopeKey("minutes", fmt.Sprintf("old-%03d", i))
		arb.seen[key] = &seenEgressRecord{
			job: &egressJob{id: fmt.Sprintf("old-%03d", i), state: "sent"},
			at:  base.Add(-time.Duration(maxEgressIdempotencyEntries-i) * time.Millisecond),
		}
	}
	arb.mu.Unlock()
	job, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "new entry", IdempotencyKey: "new-key"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, job.JobID, "sent")
	arb.mu.Lock()
	size := len(arb.seen)
	_, oldestPresent := arb.seen[idempotencyScopeKey("minutes", "old-000")]
	_, newestPresent := arb.seen[idempotencyScopeKey("minutes", "old-511")]
	_, newPresent := arb.seen[idempotencyScopeKey("minutes", "new-key")]
	arb.mu.Unlock()
	if size > maxEgressIdempotencyEntries {
		t.Fatalf("seen registry size=%d exceeds bound %d", size, maxEgressIdempotencyEntries)
	}
	if oldestPresent || !newestPresent || !newPresent {
		t.Fatalf("unexpected eviction: oldest=%v newest=%v new=%v size=%d", oldestPresent, newestPresent, newPresent, size)
	}

	// Duplicate of a retained key is still deduplicated.
	dup, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "new entry", IdempotencyKey: "new-key"})
	if err != nil {
		t.Fatal(err)
	}
	if !dup.Duplicate || dup.JobID != job.JobID {
		t.Fatalf("retained key not deduplicated: %+v", dup)
	}

	// Advance beyond TTL: the retained entry must be pruned and accepted anew.
	nowMu.Lock()
	curTime = curTime.Add(egressIdempotencyTTL + time.Second)
	nowMu.Unlock()
	fresh, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "new entry", IdempotencyKey: "new-key"})
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Duplicate {
		t.Fatalf("TTL-expired key still deduplicated: %+v", fresh)
	}
	waitEgressState(t, mgr, fresh.JobID, "sent")
	arb.mu.Lock()
	ttlSize := len(arb.seen)
	arb.mu.Unlock()
	if ttlSize != 1 {
		t.Fatalf("TTL prune left %d entries, want 1", ttlSize)
	}
}

func TestManagerEgressJobRegistryAndTerminalLeaseBounded(t *testing.T) {
	var (
		nowMu   sync.Mutex
		curTime = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	)
	mgr := NewManager(nil, nil, nil)
	mgr.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}
	for i := 0; i < maxEgressJobRegistry+50; i++ {
		done := make(chan struct{})
		close(done)
		job := &egressJob{id: fmt.Sprintf("ej-%04d", i), state: "sent", done: done}
		mgr.registerEgressJob(job)
	}
	mgr.egressMu.Lock()
	jobCount := len(mgr.egressJobs)
	mgr.egressMu.Unlock()
	if jobCount > maxEgressJobRegistry {
		t.Fatalf("egress job registry=%d exceeds bound %d", jobCount, maxEgressJobRegistry)
	}
	// The newest job remains waitable, the oldest was evicted.
	if _, err := mgr.WaitEgress(context.Background(), fmt.Sprintf("ej-%04d", maxEgressJobRegistry+49)); err != nil {
		t.Fatalf("newest job missing: %v", err)
	}
	if _, err := mgr.WaitEgress(context.Background(), "ej-0000"); err == nil {
		t.Fatal("oldest job was not evicted")
	}
	nowMu.Lock()
	curTime = curTime.Add(egressJobRegistryTTL + time.Second)
	nowMu.Unlock()
	done := make(chan struct{})
	close(done)
	mgr.registerEgressJob(&egressJob{id: "ej-after-ttl", state: "sent", done: done})
	mgr.egressMu.Lock()
	ttlCount := len(mgr.egressJobs)
	mgr.egressMu.Unlock()
	if ttlCount != 1 {
		t.Fatalf("job registry TTL prune left %d, want 1", ttlCount)
	}

	for i := 1; i <= maxTerminalLeaseGens+50; i++ {
		mgr.markLeaseTerminal(uint64(i))
	}
	mgr.mu.Lock()
	genCount := len(mgr.terminalLeaseGens)
	_, newestTerminal := mgr.terminalLeaseGens[uint64(maxTerminalLeaseGens+50)]
	_, oldestTerminal := mgr.terminalLeaseGens[1]
	mgr.mu.Unlock()
	if genCount > maxTerminalLeaseGens {
		t.Fatalf("terminal lease map=%d exceeds bound %d", genCount, maxTerminalLeaseGens)
	}
	if !newestTerminal || oldestTerminal {
		t.Fatalf("unexpected terminal lease eviction: newest=%v oldest=%v", newestTerminal, oldestTerminal)
	}
	nowMu.Lock()
	curTime = curTime.Add(terminalLeaseTTL + time.Second)
	nowMu.Unlock()
	mgr.markLeaseTerminal(uint64(maxTerminalLeaseGens + 51))
	mgr.mu.Lock()
	ttlGenCount := len(mgr.terminalLeaseGens)
	mgr.mu.Unlock()
	if ttlGenCount != 1 {
		t.Fatalf("terminal lease TTL prune left %d, want 1", ttlGenCount)
	}
}

func TestEgressArbiterUsesConfiguredEgressInterval(t *testing.T) {
	t.Run("unset_falls_back_to_default", func(t *testing.T) {
		tf := newBusTestFeishu(t, false, 0)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = time.Hour
		bot := newHardeningBot("interval-default-bot")
		bot.Meeting.EgressIntervalMs = 0
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, _ := joinBusMeeting(t, mgr, bot, tf, "322000003")
		sess := sessionForTest(mgr, rec.MeetingID)
		if sess.arbiter.globalInterval != defaultEgressGlobalEvery {
			t.Fatalf("global interval=%s, want default %s", sess.arbiter.globalInterval, defaultEgressGlobalEvery)
		}
	})

	t.Run("configured_interval_applies", func(t *testing.T) {
		tf := newBusTestFeishu(t, false, 0)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = time.Hour
		bot := newHardeningBot("interval-custom-bot")
		bot.Meeting.EgressIntervalMs = 35
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, token := joinBusMeeting(t, mgr, bot, tf, "322000004")
		sess := sessionForTest(mgr, rec.MeetingID)
		if got := sess.arbiter.globalInterval; got != 35*time.Millisecond {
			t.Fatalf("global interval=%s, want 35ms", got)
		}
		if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
			return nil
		})); err != nil {
			t.Fatal(err)
		}
		first, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "one", IdempotencyKey: "ci-1"})
		if err != nil {
			t.Fatal(err)
		}
		waitEgressState(t, mgr, first.JobID, "sent")
		second, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "two", IdempotencyKey: "ci-2"})
		if err != nil {
			t.Fatal(err)
		}
		waitEgressState(t, mgr, second.JobID, "sent")
		msgs := tf.messagesSnapshot()
		if len(msgs) != 2 {
			t.Fatalf("messages=%d want 2", len(msgs))
		}
		gap := msgs[1].At.Sub(msgs[0].At)
		if gap < 25*time.Millisecond {
			t.Fatalf("configured 35ms interval not enforced: gap=%s", gap.Round(time.Millisecond))
		}
		if gap > 200*time.Millisecond {
			t.Fatalf("configured 35ms interval did not override default 250ms: gap=%s", gap.Round(time.Millisecond))
		}
	})
}

func TestEgressArbiterInFlightSummaryTerminalRace(t *testing.T) {
	tf := newBusTestFeishu(t, true, 0)
	fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Fallback authoritative summary." })
	st := newHardeningStore(t)
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.summaryPollEvery = 5 * time.Millisecond
	mgr.egressGlobalInterval = 0
	mgr.egressSummaryWait = 2 * time.Second
	bot := newHardeningBot("summary-race-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "322000005")
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishuEvent(rec.MeetingID, "race_line", "decision line"))
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", DisplayName: "Minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	summaryJob, err := mgr.SubmitEgress(EgressRequest{
		Token: token, RoleID: "minutes", Kind: EgressKindSummary, Text: "in-flight role summary", IdempotencyKey: "race-summary",
	})
	if err != nil {
		t.Fatal(err)
	}
	tf.waitEntered(t)
	done := make(chan error, 1)
	go func() {
		done <- mgr.Leave(context.Background(), bot.ID, rec.MeetingID)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Leave failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Leave blocked behind in-flight summary")
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	receipt, err := mgr.WaitEgress(context.Background(), summaryJob.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "canceled" && receipt.State != "failed" {
		t.Fatalf("in-flight summary state=%q, want canceled/failed", receipt.State)
	}
	if hubStarts.Load() != 1 {
		t.Fatalf("authoritative fallback summary count=%d, want 1", hubStarts.Load())
	}
	final, _ := st.FindMeeting(bot.ID, rec.ID)
	if final.Status != "ended" || final.Summary != "Fallback authoritative summary." {
		t.Fatalf("unexpected final record: %+v", final)
	}
	if got := tf.contents(); len(got) != 0 {
		t.Fatalf("canceled in-flight summary leaked outbound: %v", got)
	}
}

func TestEgressIdempotencyKeyScopedByRole(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("idem-scope-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	_, token := joinBusMeeting(t, mgr, bot, tf, "322000006")
	for _, role := range []string{"minutes", "reviewer"} {
		if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: role, DisplayName: role}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
			return nil
		})); err != nil {
			t.Fatal(err)
		}
	}
	sharedKey := "shared-idempotency-key"
	first, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "minutes text", IdempotencyKey: sharedKey})
	if err != nil {
		t.Fatal(err)
	}
	second, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "reviewer", Text: "reviewer text", IdempotencyKey: sharedKey})
	if err != nil {
		t.Fatal(err)
	}
	if first.Duplicate || second.Duplicate {
		t.Fatalf("cross-role same key wrongly deduplicated: first=%+v second=%+v", first, second)
	}
	waitEgressState(t, mgr, first.JobID, "sent")
	waitEgressState(t, mgr, second.JobID, "sent")
	dup, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "minutes text", IdempotencyKey: sharedKey})
	if err != nil {
		t.Fatal(err)
	}
	if !dup.Duplicate || dup.JobID != first.JobID {
		t.Fatalf("same-role duplicate not deduplicated: %+v", dup)
	}
	msgs := tf.messagesSnapshot()
	if len(msgs) != 2 {
		t.Fatalf("sent messages=%d want 2", len(msgs))
	}
	if msgs[0].UUID == msgs[1].UUID {
		t.Fatalf("cross-role egress UUID collided: %q", msgs[0].UUID)
	}
}

func TestEgressEchoSuppressedMetric(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("echo-metric-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "322000007")
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", DisplayName: "Minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	job, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "echo me", IdempotencyKey: "echo-metric-1"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, job.JobID, "sent")
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishuEvent(rec.MeetingID, "echo_metric_1", "[Minutes] echo me"))
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishuEvent(rec.MeetingID, "echo_metric_2", "echo me"))
	stats, err := mgr.MeetingBusStats(token)
	if err != nil {
		t.Fatal(err)
	}
	if stats.EgressEchoSuppressed < 2 {
		t.Fatalf("EgressEchoSuppressed=%d, want >=2 (stats=%+v)", stats.EgressEchoSuppressed, stats)
	}
}

func feishuEvent(meetingID, eventID, text string) feishu.MeetingActivityEvent {
	return feishu.MeetingActivityEvent{EventID: eventID, MeetingID: meetingID, SpeakerName: "Unknown", IsChat: true, Text: text, Source: "push"}
}
