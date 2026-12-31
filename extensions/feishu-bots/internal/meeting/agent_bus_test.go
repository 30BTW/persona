package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

type sentMeetingMessage struct {
	Content string
	UUID    string
	At      time.Time
}

type busTestFeishu struct {
	server *httptest.Server

	mu          sync.Mutex
	messages    []sentMeetingMessage
	messageCall atomic.Int32
	leaveCalls  atomic.Int32
	activeSends atomic.Int32
	maxActive   atomic.Int32

	blockFirst  bool
	blockSecond bool
	delay       time.Duration
	release     chan struct{}
	releaseOne  sync.Once
	entered     chan struct{}
	enteredOne  sync.Once
}

func newBusTestFeishu(t *testing.T, blockFirst bool, delay time.Duration) *busTestFeishu {
	t.Helper()
	tf := &busTestFeishu{
		blockFirst: blockFirst,
		delay:      delay,
		release:    make(chan struct{}),
		entered:    make(chan struct{}, 1),
	}
	tf.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_bus", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			var body struct {
				JoinIdentify struct {
					MeetingNo string `json:"meeting_no"`
				} `json:"join_identify"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			no := body.JoinIdentify.MeetingNo
			if no == "" {
				no = "bus"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_bus_" + no}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"meeting": map[string]any{"status": "ongoing"},
				"items":   []any{},
			}})
		case r.URL.Path == "/open-apis/vc/v1/bots/message":
			call := tf.messageCall.Add(1)
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if tf.blockFirst && call == 1 {
				tf.enteredOne.Do(func() { tf.entered <- struct{}{} })
				select {
				case <-tf.release:
				case <-r.Context().Done():
					return
				}
			}
			if tf.blockSecond && call == 2 {
				tf.entered <- struct{}{}
				<-r.Context().Done()
				return
			}
			active := tf.activeSends.Add(1)
			defer tf.activeSends.Add(-1)
			for {
				prev := tf.maxActive.Load()
				if active <= prev || tf.maxActive.CompareAndSwap(prev, active) {
					break
				}
			}
			if tf.delay > 0 {
				select {
				case <-time.After(tf.delay):
				case <-r.Context().Done():
					return
				}
			}
			tf.mu.Lock()
			tf.messages = append(tf.messages, sentMeetingMessage{Content: body["content"], UUID: body["uuid"], At: time.Now()})
			tf.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			tf.leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(tf.server.Close)
	return tf
}

func (tf *busTestFeishu) client(bot store.BotConfig) *feishu.Client {
	return feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(tf.server.URL)
}

func (tf *busTestFeishu) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-tf.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked outbound send did not start")
	}
}

func (tf *busTestFeishu) releaseFirst() {
	tf.releaseOne.Do(func() { close(tf.release) })
}

func (tf *busTestFeishu) contents() []string {
	tf.mu.Lock()
	defer tf.mu.Unlock()
	out := make([]string, len(tf.messages))
	for i, m := range tf.messages {
		out[i] = m.Content
	}
	return out
}

func (tf *busTestFeishu) messagesSnapshot() []sentMeetingMessage {
	tf.mu.Lock()
	defer tf.mu.Unlock()
	return append([]sentMeetingMessage(nil), tf.messages...)
}

func joinBusMeeting(t *testing.T, mgr *Manager, bot store.BotConfig, tf *busTestFeishu, no string) (store.MeetingRecord, LeaseToken) {
	t.Helper()
	rec, err := mgr.JoinByNumber(context.Background(), bot, tf.client(bot), no, "", "Agent Bus Test")
	if err != nil {
		t.Fatal(err)
	}
	token, ok := mgr.LeaseToken(bot.ID, rec.MeetingID)
	if !ok || token.Generation == 0 {
		t.Fatalf("missing lease token: %+v ok=%v", token, ok)
	}
	return rec, token
}

func waitEgressState(t *testing.T, mgr *Manager, jobID, want string) EgressReceipt {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	receipt, err := mgr.WaitEgress(ctx, jobID)
	if err != nil {
		t.Fatalf("wait egress %s: %v", jobID, err)
	}
	if receipt.State != want {
		t.Fatalf("egress %s state=%q want %q (receipt=%+v)", jobID, receipt.State, want, receipt)
	}
	return receipt
}

func TestMeetingAgentBusFanoutIsolationAndFilters(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := store.BotConfig{
		ID: "bus-fanout-bot", Name: "PlaceholderBot", Enabled: true, AppID: "cli_bus_fanout", AppSecret: "sec_bus_fanout",
		Meeting: store.MeetingConfig{Roles: []store.MeetingRoleConfig{
			{ID: "minutes", DisplayName: "Minutes", EventTypes: []string{"message", "caption", "share", "participant", "manual_control"}, QueueSize: 32},
			{ID: "reviewer", DisplayName: "Reviewer", QueueSize: 2},
			{ID: "share-watch", EventTypes: []string{"share"}},
			{ID: "control-watch", EventTypes: []string{"manual_control"}},
		}},
	}
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000001")

	var (
		fastMu      sync.Mutex
		fastSeen    []MeetingBusEvent
		slowStart   = make(chan struct{}, 1)
		slowRelease = make(chan struct{})
		slowCount   atomic.Int32
	)
	fastAgent := RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		fastMu.Lock()
		fastSeen = append(fastSeen, ev)
		fastMu.Unlock()
		return nil
	})
	slowAgent := RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		slowCount.Add(1)
		select {
		case slowStart <- struct{}{}:
		default:
		}
		<-slowRelease
		return nil
	})
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes"}, fastAgent); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "reviewer"}, slowAgent); err != nil {
		t.Fatal(err)
	}
	shareCh := make(chan MeetingBusEvent, 4)
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "share-watch"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		shareCh <- ev
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	controlCh := make(chan MeetingBusEvent, 4)
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "control-watch"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		controlCh <- ev
		return nil
	})); err != nil {
		t.Fatal(err)
	}

	// Block the slow reviewer on the first event; the physical meeting loop and
	// the fast minutes role must continue to receive all following events.
	mgr.OnMeetingActivity(bot.ID, "ou_bot", "PlaceholderBot", feishu.MeetingActivityEvent{
		EventID: "bus_fan_1", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
		Text: "first human line", Source: "push",
	})
	select {
	case <-slowStart:
	case <-time.After(2 * time.Second):
		t.Fatal("slow role never started")
	}
	for i := 0; i < 6; i++ {
		mgr.OnMeetingActivity(bot.ID, "ou_bot", "PlaceholderBot", feishu.MeetingActivityEvent{
			EventID: fmt.Sprintf("bus_fan_more_%d", i), MeetingID: rec.MeetingID, SpeakerName: "Bob", SpeakerOpenID: "ou_bob",
			Text: fmt.Sprintf("message %d", i), Source: "push",
		})
	}
	mgr.OnMeetingActivity(bot.ID, "ou_bot", "PlaceholderBot", feishu.MeetingActivityEvent{
		EventID: "bus_fan_share", MeetingID: rec.MeetingID, ActivityType: "share_started", IsSubActivity: true,
		Text: "screen share", Source: "push",
	})
	if err := mgr.PublishManualControl(token, "mute_request", "ask speaker"); err != nil {
		t.Fatal(err)
	}
	// Non-terminal share/manual control must not end the meeting.
	if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status != "active" {
		t.Fatalf("manual control/share ended meeting: %+v", cur)
	}
	waitUntil(t, 2*time.Second, func() bool {
		fastMu.Lock()
		defer fastMu.Unlock()
		return len(fastSeen) >= 8
	})
	select {
	case ev := <-shareCh:
		if ev.Type != BusEventShare || ev.ActivityType != "share_started" {
			t.Fatalf("share filter got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("share-watch role did not receive share event")
	}
	select {
	case ev := <-controlCh:
		if ev.Type != BusEventManualControl || ev.ManualAction != "mute_request" {
			t.Fatalf("manual control event mismatch: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("control-watch role did not receive manual control event")
	}
	stats, err := mgr.MeetingBusStats(token)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Published < 9 || stats.Dropped == 0 {
		t.Fatalf("expected fanout + slow-role queue drop, got %+v", stats)
	}
	var reviewerStats, minutesStats RoleBusStats
	for _, rs := range stats.Roles {
		switch rs.RoleID {
		case "reviewer":
			reviewerStats = rs
		case "minutes":
			minutesStats = rs
		}
	}
	if reviewerStats.Delivered == 0 || reviewerStats.Blocked != true {
		t.Fatalf("slow reviewer should be blocked with queued events: %+v", reviewerStats)
	}
	if minutesStats.Handled < 8 || minutesStats.Blocked {
		t.Fatalf("fast minutes role should keep handling while reviewer is blocked: %+v", minutesStats)
	}
	// Bot-authored echo must not enter the bus at all.
	before := len(func() []MeetingBusEvent {
		fastMu.Lock()
		defer fastMu.Unlock()
		return append([]MeetingBusEvent(nil), fastSeen...)
	}())
	mgr.OnMeetingActivity(bot.ID, "ou_bot", "PlaceholderBot", feishu.MeetingActivityEvent{
		EventID: "bus_fan_echo", MeetingID: rec.MeetingID, SpeakerName: "PlaceholderBot", IsBot: true, IsChat: true,
		Text: "minutes echo", Source: "push",
	})
	time.Sleep(30 * time.Millisecond)
	fastMu.Lock()
	after := len(fastSeen)
	fastMu.Unlock()
	if after != before {
		t.Fatalf("bot echo reached role bus: %d -> %d", before, after)
	}
	close(slowRelease)
	waitUntil(t, 2*time.Second, func() bool {
		stats, err := mgr.MeetingBusStats(token)
		if err != nil {
			return false
		}
		for _, rs := range stats.Roles {
			if rs.RoleID == "reviewer" && rs.Handled >= 1 {
				return true
			}
		}
		return false
	})
	if slowCount.Load() < 1 {
		t.Fatal("slow role did not resume after release")
	}
}

func TestEgressArbiterSignaturePriorityIdempotencyAndEcho(t *testing.T) {
	tf := newBusTestFeishu(t, true, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("egress-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000002")

	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", DisplayName: "Minutes", Priority: 1}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "reviewer", SignaturePrefix: "[Reviewer] ", Priority: 3}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	var (
		obsMu   sync.Mutex
		obsSeen []MeetingBusEvent
	)
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "observer", EventTypes: []string{"message"}}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		obsMu.Lock()
		obsSeen = append(obsSeen, ev)
		obsMu.Unlock()
		return nil
	})); err != nil {
		t.Fatal(err)
	}

	blocker, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "blocker", IdempotencyKey: "k-blocker"})
	if err != nil {
		t.Fatal(err)
	}
	tf.waitEntered(t)
	low, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "low priority", IdempotencyKey: "k-low"})
	if err != nil {
		t.Fatal(err)
	}
	high, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "reviewer", Text: "high priority", IdempotencyKey: "k-high"})
	if err != nil {
		t.Fatal(err)
	}
	dup, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "reviewer", Text: "high priority", IdempotencyKey: "k-high"})
	if err != nil {
		t.Fatal(err)
	}
	if !dup.Duplicate || dup.JobID != high.JobID {
		t.Fatalf("duplicate idempotency key not deduplicated: %+v", dup)
	}
	tf.releaseFirst()
	waitEgressState(t, mgr, blocker.JobID, "sent")
	waitEgressState(t, mgr, high.JobID, "sent")
	waitEgressState(t, mgr, low.JobID, "sent")
	got := tf.contents()
	want := []string{"[Minutes] blocker", "[Reviewer] high priority", "[Minutes] low priority"}
	if len(got) != len(want) {
		t.Fatalf("sent messages=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("send order/content[%d]=%q want %q (all=%v)", i, got[i], want[i], got)
		}
	}
	// Cross-role echo receipts for either signed or raw role text must never
	// re-enter the bus or trigger any logical role.
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "egress_echo_signed", MeetingID: rec.MeetingID, SpeakerName: "Unknown",
		IsChat: true, Text: "[Reviewer] high priority", Source: "push",
	})
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "egress_echo_raw", MeetingID: rec.MeetingID, SpeakerName: "Unknown",
		IsChat: true, Text: "low priority", Source: "push",
	})
	time.Sleep(40 * time.Millisecond)
	obsMu.Lock()
	echoCount := len(obsSeen)
	obsMu.Unlock()
	if echoCount != 0 {
		t.Fatalf("role egress echo re-entered bus: %d events", echoCount)
	}
	// A genuine human message still reaches subscribed roles.
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "egress_human", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
		IsChat: true, Text: "genuine human message", Source: "push",
	})
	waitUntil(t, 2*time.Second, func() bool {
		obsMu.Lock()
		defer obsMu.Unlock()
		return len(obsSeen) == 1
	})
	stats, err := mgr.MeetingBusStats(token)
	if err != nil {
		t.Fatal(err)
	}
	if stats.EgressSent != 3 || stats.EgressDuplicate != 1 || stats.EgressQueued != 3 {
		t.Fatalf("unexpected egress stats: %+v", stats)
	}
}

func TestEgressArbiterGlobalAndRoleThrottle(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 45 * time.Millisecond
	bot := newHardeningBot("throttle-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	_, token := joinBusMeeting(t, mgr, bot, tf, "321000003")
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", MinInterval: 70 * time.Millisecond}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	first, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "one", IdempotencyKey: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, first.JobID, "sent")
	second, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "two", IdempotencyKey: "t2"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, second.JobID, "sent")
	msgs := tf.messagesSnapshot()
	if len(msgs) != 2 {
		t.Fatalf("messages=%d want 2", len(msgs))
	}
	if gap := msgs[1].At.Sub(msgs[0].At); gap < 55*time.Millisecond {
		t.Fatalf("per-role/global throttle not enforced: gap=%s", gap.Round(time.Millisecond))
	}
}

func TestEgressArbiterGenerationFenceAndTerminalReject(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	shutdownCtx, cancel := context.WithCancel(context.Background())
	mgr1 := NewManager(st, nil, nil)
	mgr1.SetShutdownContext(shutdownCtx)
	mgr1.pollInterval = time.Hour
	mgr1.egressGlobalInterval = 0
	bot := newHardeningBot("fence-bot")
	client := tf.client(bot)
	t.Cleanup(func() { mgr1.StopBot(bot.ID) })
	rec, token1 := joinBusMeeting(t, mgr1, bot, tf, "321000004")
	cancel()
	waitUntil(t, 2*time.Second, func() bool {
		mgr1.mu.Lock()
		defer mgr1.mu.Unlock()
		return len(mgr1.activeByBot) == 0
	})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	mgr2 := NewManager(st, nil, nil)
	mgr2.SetShutdownContext(ctx2)
	mgr2.pollInterval = time.Hour
	mgr2.egressGlobalInterval = 0
	t.Cleanup(func() { mgr2.StopBot(bot.ID) })
	if resumed := mgr2.RecoverActiveMeetings(ctx2, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
		t.Fatalf("recovery resumed=%d want 1", resumed)
	}
	token2, ok := mgr2.LeaseToken(bot.ID, rec.MeetingID)
	if !ok || token2.Generation <= token1.Generation {
		t.Fatalf("handover token unexpected: old=%+v new=%+v ok=%v", token1, token2, ok)
	}
	if err := mgr2.RegisterRoleAgent(token2, RoleSpec{ID: "minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	// Old generation role registration, egress, and manual control are fenced.
	if err := mgr2.RegisterRoleAgent(token1, RoleSpec{ID: "stale"}, nil); !errors.Is(err, ErrStaleEgressLease) {
		t.Fatalf("stale RegisterRoleAgent err=%v", err)
	}
	if _, err := mgr2.SubmitEgress(EgressRequest{Token: token1, RoleID: "minutes", Text: "stale", IdempotencyKey: "s1"}); !errors.Is(err, ErrStaleEgressLease) {
		t.Fatalf("stale SubmitEgress err=%v", err)
	}
	if err := mgr2.PublishManualControl(token1, "mute", ""); !errors.Is(err, ErrStaleEgressLease) {
		t.Fatalf("stale PublishManualControl err=%v", err)
	}
	// Current generation sends normally.
	job, err := mgr2.SubmitEgress(EgressRequest{Token: token2, RoleID: "minutes", Text: "current gen", IdempotencyKey: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr2, job.JobID, "sent")
	if err := mgr2.LeaveLease(context.Background(), token2); err != nil {
		t.Fatal(err)
	}
	waitBotSessionIdle(t, mgr2, bot.ID)
	if _, err := mgr2.SubmitEgress(EgressRequest{Token: token2, RoleID: "minutes", Text: "after end", IdempotencyKey: "c2"}); !errors.Is(err, ErrTerminalEgress) {
		t.Fatalf("terminal SubmitEgress err=%v", err)
	}
	if err := mgr2.PublishManualControl(token2, "mute", ""); !errors.Is(err, ErrTerminalEgress) {
		t.Fatalf("terminal PublishManualControl err=%v", err)
	}
	if err := mgr2.RegisterRoleAgent(token2, RoleSpec{ID: "late"}, nil); !errors.Is(err, ErrTerminalEgress) {
		t.Fatalf("terminal RegisterRoleAgent err=%v", err)
	}
	if got := tf.contents(); len(got) != 1 || got[0] != "[minutes] current gen" {
		t.Fatalf("unexpected outbound after fence test: %v", got)
	}
}

func TestEgressArbiterTerminalCancelsPendingAndSendsSingleSummary(t *testing.T) {
	tf := newBusTestFeishu(t, true, 0)
	fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Single authoritative summary." })
	st := newHardeningStore(t)
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.summaryPollEvery = 5 * time.Millisecond
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("terminal-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000005")
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "terminal_line", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
		Text: "important decision", Source: "push",
	})
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", SignaturePrefix: "[Minutes] "}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	blocker, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "blocked in-flight", IdempotencyKey: "tb"})
	if err != nil {
		t.Fatal(err)
	}
	tf.waitEntered(t)
	pending1, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "pending one", IdempotencyKey: "tp1"})
	if err != nil {
		t.Fatal(err)
	}
	pending2, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "pending two", IdempotencyKey: "tp2"})
	if err != nil {
		t.Fatal(err)
	}
	pendingSummary, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Kind: EgressKindSummary, Text: "queued role summary", IdempotencyKey: "ts"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
		t.Fatal(err)
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	waitEgressState(t, mgr, pending1.JobID, "canceled")
	waitEgressState(t, mgr, pending2.JobID, "canceled")
	waitEgressState(t, mgr, pendingSummary.JobID, "canceled")
	waitEgressState(t, mgr, blocker.JobID, "canceled")
	if got := tf.contents(); len(got) != 0 {
		t.Fatalf("terminal cancellation leaked outbound role speech: %v", got)
	}
	if hubStarts.Load() != 1 {
		t.Fatalf("authoritative summary count=%d want 1", hubStarts.Load())
	}
	final, _ := st.FindMeeting(bot.ID, rec.ID)
	if final.Status != "ended" || final.Summary != "Single authoritative summary." {
		t.Fatalf("unexpected final record: %+v", final)
	}
	// Post-terminal submissions and a second summary are rejected.
	if _, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Kind: EgressKindSummary, Text: "late summary", IdempotencyKey: "late"}); !errors.Is(err, ErrTerminalEgress) {
		t.Fatalf("post-terminal summary err=%v", err)
	}
}

func TestEgressArbiterRoleSummaryOwnsSingleSlot(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Should not be generated." })
	st := newHardeningStore(t)
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.summaryPollEvery = 5 * time.Millisecond
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("role-summary-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000006")
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "role_sum_line", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
		Text: "line for summary", Source: "push",
	})
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", DisplayName: "Minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	first, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Kind: EgressKindSummary, Text: "role summary once", IdempotencyKey: "rs1"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, first.JobID, "sent")
	if _, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Kind: EgressKindSummary, Text: "second summary", IdempotencyKey: "rs2"}); !errors.Is(err, ErrDuplicateSummary) {
		t.Fatalf("second summary err=%v", err)
	}
	if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
		t.Fatal(err)
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	if hubStarts.Load() != 0 {
		t.Fatalf("final summary generated after role summary already sent: %d", hubStarts.Load())
	}
	final, _ := st.FindMeeting(bot.ID, rec.ID)
	if final.Status != "ended" {
		t.Fatalf("unexpected final: %+v", final)
	}
	msgs := tf.contents()
	if len(msgs) != 1 || msgs[0] != "[Minutes] role summary once" {
		t.Fatalf("unexpected outbound: %v", msgs)
	}
}

func TestEgressArbiterSerializesConcurrentRoles(t *testing.T) {
	tf := newBusTestFeishu(t, false, 6*time.Millisecond)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("serial-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	_, token := joinBusMeeting(t, mgr, bot, tf, "321000007")
	roles := []string{"minutes", "reviewer", "actions"}
	for _, role := range roles {
		if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: role, DisplayName: role}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	jobIDs := make(chan string, 15)
	for _, role := range roles {
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func(role string, i int) {
				defer wg.Done()
				receipt, err := mgr.SubmitEgress(EgressRequest{
					Token: token, RoleID: role, Text: fmt.Sprintf("%s-%d", role, i),
					IdempotencyKey: fmt.Sprintf("%s-%d", role, i),
				})
				if err != nil {
					t.Errorf("submit %s-%d: %v", role, i, err)
					return
				}
				jobIDs <- receipt.JobID
			}(role, i)
		}
	}
	wg.Wait()
	close(jobIDs)
	for id := range jobIDs {
		waitEgressState(t, mgr, id, "sent")
	}
	if tf.maxActive.Load() != 1 {
		t.Fatalf("egress arbiter allowed %d concurrent physical sends, want 1", tf.maxActive.Load())
	}
	if got := len(tf.contents()); got != 15 {
		t.Fatalf("sent=%d want 15", got)
	}
}

func TestDefaultSingleBotZeroConfigUnchanged(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	bot := newHardeningBot("default-bot") // Meeting.Roles empty
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000008")
	stats, err := mgr.MeetingBusStats(token)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Roles) != 0 {
		t.Fatalf("default bot should not register roles: %+v", stats.Roles)
	}
	// No role means role registration is required only when explicitly requested.
	if _, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "minutes", Text: "x", IdempotencyKey: "x"}); !errors.Is(err, ErrRoleNotRegistered) {
		t.Fatalf("unregistered role err=%v", err)
	}
	if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
		t.Fatal(err)
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	if final, _ := st.FindMeeting(bot.ID, rec.ID); final.Status != "ended" {
		t.Fatalf("default leave failed: %+v", final)
	}
}

func TestFinalizedMeetingPersistsSentRoleSummaryBody(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Should not be generated." })
	st := newHardeningStore(t)
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.summaryPollEvery = 5 * time.Millisecond
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("role-summary-persist-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000016")
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "persist_sum_line", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
		Text: "decision to persist", Source: "push",
	})
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", DisplayName: "Minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	const body = "authoritative role summary body"
	summaryJob, err := mgr.SubmitEgress(EgressRequest{
		Token: token, RoleID: "minutes", Kind: EgressKindSummary, Text: body, IdempotencyKey: "persist-summary",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, summaryJob.JobID, "sent")
	if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
		t.Fatal(err)
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	if hubStarts.Load() != 0 {
		t.Fatalf("final summary generated after role summary already sent: %d", hubStarts.Load())
	}
	final, ok := st.FindMeeting(bot.ID, rec.ID)
	if !ok || final.Status != "ended" || final.Summary != body {
		t.Fatalf("final meeting summary = %q status=%q ok=%v, want %q", final.Summary, final.Status, ok, body)
	}
	listed := st.ListMeetings(bot.ID)
	found := false
	for _, mr := range listed {
		if mr.ID == rec.ID {
			found = true
			if mr.Summary != body {
				t.Fatalf("ListMeetings summary = %q, want %q", mr.Summary, body)
			}
		}
	}
	if !found {
		t.Fatalf("ListMeetings missing finalized record %s", rec.ID)
	}
	if got := tf.contents(); len(got) != 1 || got[0] != "[Minutes] "+body {
		t.Fatalf("unexpected outbound: %v", got)
	}
}

func TestEgressArbiterWakeInterruptsRoleThrottleForHigherPriority(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("throttle-wake-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000017")
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "low", DisplayName: "Low", Priority: 1, MinInterval: 5 * time.Second}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "high", DisplayName: "High", Priority: 3}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	first, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "low", Text: "low first", IdempotencyKey: "low-1"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, first.JobID, "sent")
	second, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "low", Text: "low second", IdempotencyKey: "low-2"})
	if err != nil {
		t.Fatal(err)
	}
	// Let the run loop enter the 5s per-role throttle timer for the queued low job.
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	high, err := mgr.SubmitEgress(EgressRequest{Token: token, RoleID: "high", Text: "high urgent", IdempotencyKey: "high-1"})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, high.JobID, "sent")
	elapsed := time.Since(start)
	if elapsed >= 200*time.Millisecond {
		t.Fatalf("higher-priority egress waited %s behind role throttle, want <200ms", elapsed.Round(time.Millisecond))
	}
	if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
		t.Fatal(err)
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	waitEgressState(t, mgr, second.JobID, "canceled")
	if got := tf.contents(); len(got) != 2 || got[0] != "[Low] low first" || got[1] != "[High] high urgent" {
		t.Fatalf("unexpected outbound: %v", got)
	}
}

func TestFinalizedMeetingPersistsSentRoleSummaryWithoutTranscriptOrHub(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("role-summary-no-hub-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000021")
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", DisplayName: "Minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	const body = "authoritative role summary without transcript or hub"
	summaryJob, err := mgr.SubmitEgress(EgressRequest{
		Token: token, RoleID: "minutes", Kind: EgressKindSummary, Text: body, IdempotencyKey: "persist-summary-no-hub",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, summaryJob.JobID, "sent")
	if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
		t.Fatal(err)
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	final, ok := st.FindMeeting(bot.ID, rec.ID)
	if !ok || final.Status != "ended" || final.Summary != body {
		t.Fatalf("final meeting summary = %q status=%q ok=%v, want %q", final.Summary, final.Status, ok, body)
	}
	listed := st.ListMeetings(bot.ID)
	found := false
	for _, mr := range listed {
		if mr.ID == rec.ID {
			found = true
			if mr.Summary != body {
				t.Fatalf("ListMeetings summary = %q, want %q", mr.Summary, body)
			}
		}
	}
	if !found {
		t.Fatalf("ListMeetings missing finalized record %s", rec.ID)
	}
	if got := tf.contents(); len(got) != 1 || got[0] != "[Minutes] "+body {
		t.Fatalf("unexpected outbound: %v", got)
	}
}

func TestFinalizedMeetingPersistsSentRoleSummaryWithUnreadyHub(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, hub.New("", "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("role-summary-unready-hub-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000022")
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "unready_hub_line", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
		Text: "line with unready hub", Source: "push",
	})
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "minutes", DisplayName: "Minutes"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error { return nil })); err != nil {
		t.Fatal(err)
	}
	const body = "authoritative role summary with unready hub"
	summaryJob, err := mgr.SubmitEgress(EgressRequest{
		Token: token, RoleID: "minutes", Kind: EgressKindSummary, Text: body, IdempotencyKey: "persist-summary-unready-hub",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitEgressState(t, mgr, summaryJob.JobID, "sent")
	if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
		t.Fatal(err)
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	final, ok := st.FindMeeting(bot.ID, rec.ID)
	if !ok || final.Status != "ended" || final.Summary != body {
		t.Fatalf("final meeting summary = %q status=%q ok=%v, want %q", final.Summary, final.Status, ok, body)
	}
	if cur, ok := st.FindMeeting(bot.ID, rec.ID); !ok || cur.LinesCount == 0 {
		t.Fatalf("expected transcript lines to be captured: %+v ok=%v", cur, ok)
	}
}

func TestEmptyParticipantLifecyclePublishesToSubscribedRoles(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("participant-empty-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000018")
	participantCh := make(chan MeetingBusEvent, 8)
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "participant-watch", EventTypes: []string{"participant"}}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		participantCh <- ev
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	allCh := make(chan MeetingBusEvent, 16)
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "all-watch"}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		allCh <- ev
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	lifecycle := []string{"participant_left", "member_joined", "attendee_left"}
	for _, kind := range lifecycle {
		mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
			EventID: "empty_part_" + kind, MeetingID: rec.MeetingID, ActivityType: kind,
			SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "", Source: "push",
		})
		select {
		case ev := <-participantCh:
			if ev.Type != BusEventParticipant || ev.ActivityType != kind || ev.Text != "" {
				t.Fatalf("participant event = %+v, want type=participant kind=%q", ev, kind)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("participant subscription missed empty-text %s event", kind)
		}
	}
	// Empty non-participant activity and bot-authored participant events must
	// remain filtered out of the bus.
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "empty_content", MeetingID: rec.MeetingID, ActivityType: "transcript_received",
		SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "   ", Source: "push",
	})
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "bot_participant_echo", MeetingID: rec.MeetingID, ActivityType: "participant_left",
		SpeakerName: bot.Name, SpeakerOpenID: "ou_bot", IsBot: true, Text: "", Source: "push",
	})
	time.Sleep(50 * time.Millisecond)
	if len(participantCh) != 0 {
		t.Fatalf("filtered events reached participant role: %d", len(participantCh))
	}
	if len(allCh) != len(lifecycle) {
		t.Fatalf("wildcard role received %d events, want %d", len(allCh), len(lifecycle))
	}
	stats, err := mgr.MeetingBusStats(token)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Published != uint64(len(lifecycle)) {
		t.Fatalf("Published = %d, want %d", stats.Published, len(lifecycle))
	}
	if cur, ok := st.FindMeeting(bot.ID, rec.ID); !ok || cur.LinesCount != 0 {
		t.Fatalf("empty lifecycle events polluted transcript: %+v ok=%v", cur, ok)
	}
}

func TestEmptyParticipantLifecycleDeduplicatesEventID(t *testing.T) {
	tf := newBusTestFeishu(t, false, 0)
	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.egressGlobalInterval = 0
	bot := newHardeningBot("participant-dedup-bot")
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, token := joinBusMeeting(t, mgr, bot, tf, "321000020")
	participantCh := make(chan MeetingBusEvent, 8)
	if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "participant-watch", EventTypes: []string{"participant"}}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
		participantCh <- ev
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	// Push retries and poll fallback reusing the same event ID must fan out once.
	for _, source := range []string{"push", "push", "poll"} {
		mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
			EventID: "empty_part_dup_join", MeetingID: rec.MeetingID, ActivityType: "member_joined",
			SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "", Source: source,
		})
	}
	select {
	case ev := <-participantCh:
		if ev.Type != BusEventParticipant || ev.ActivityType != "member_joined" || ev.Text != "" {
			t.Fatalf("participant event = %+v, want member_joined", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("participant subscription missed empty-text member_joined event")
	}
	select {
	case ev := <-participantCh:
		t.Fatalf("duplicate event ID fanned out again: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
	// A distinct event ID with the same speaker and source still publishes.
	mgr.OnMeetingActivity(bot.ID, "ou_bot", bot.Name, feishu.MeetingActivityEvent{
		EventID: "empty_part_dup_left", MeetingID: rec.MeetingID, ActivityType: "participant_left",
		SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "", Source: "push",
	})
	select {
	case ev := <-participantCh:
		if ev.Type != BusEventParticipant || ev.ActivityType != "participant_left" || ev.Text != "" {
			t.Fatalf("participant event = %+v, want participant_left", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("participant subscription missed distinct event ID participant_left event")
	}
	stats, err := mgr.MeetingBusStats(token)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Published != 2 {
		t.Fatalf("Published = %d, want 2", stats.Published)
	}
	if cur, ok := st.FindMeeting(bot.ID, rec.ID); !ok || cur.LinesCount != 0 {
		t.Fatalf("empty lifecycle events polluted transcript: %+v ok=%v", cur, ok)
	}
}

func TestEmptyParticipantLifecycleDedupScopesActivityAndParticipant(t *testing.T) {
	type fixture struct {
		st    *store.Store
		mgr   *Manager
		bot   store.BotConfig
		rec   store.MeetingRecord
		token LeaseToken
		ch    chan MeetingBusEvent
	}
	newFixture := func(t *testing.T, no string) *fixture {
		t.Helper()
		tf := newBusTestFeishu(t, false, 0)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = time.Hour
		mgr.egressGlobalInterval = 0
		bot := newHardeningBot("participant-dedup-scope-" + no)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, token := joinBusMeeting(t, mgr, bot, tf, no)
		ch := make(chan MeetingBusEvent, 32)
		if err := mgr.RegisterRoleAgent(token, RoleSpec{ID: "participant-watch", EventTypes: []string{"participant"}}, RoleFunc(func(ctx context.Context, ev MeetingBusEvent) error {
			ch <- ev
			return nil
		})); err != nil {
			t.Fatal(err)
		}
		return &fixture{st: st, mgr: mgr, bot: bot, rec: rec, token: token, ch: ch}
	}
	send := func(f *fixture, eventID, kind, speaker, openID, source string) {
		f.mgr.OnMeetingActivity(f.bot.ID, "ou_bot", f.bot.Name, feishu.MeetingActivityEvent{
			EventID: eventID, MeetingID: f.rec.MeetingID, ActivityType: kind,
			SpeakerName: speaker, SpeakerOpenID: openID, Text: "", Source: source,
		})
	}
	expectPublished := func(t *testing.T, f *fixture, want int, kind string) {
		t.Helper()
		stats, err := f.mgr.MeetingBusStats(f.token)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Published != uint64(want) {
			t.Fatalf("Published = %d, want %d", stats.Published, want)
		}
		select {
		case ev := <-f.ch:
			if ev.Type != BusEventParticipant || ev.ActivityType != kind || ev.Text != "" {
				t.Fatalf("participant event = %+v, want type=participant kind=%q", ev, kind)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("participant subscription missed empty-text %s event", kind)
		}
	}
	expectNoPublish := func(t *testing.T, f *fixture, want int) {
		t.Helper()
		stats, err := f.mgr.MeetingBusStats(f.token)
		if err != nil {
			t.Fatal(err)
		}
		if stats.Published != uint64(want) {
			t.Fatalf("Published = %d, want %d", stats.Published, want)
		}
		select {
		case ev := <-f.ch:
			t.Fatalf("unexpected duplicate participant fanout: %+v", ev)
		default:
		}
	}
	expectNoTranscript := func(t *testing.T, f *fixture) {
		t.Helper()
		if cur, ok := f.st.FindMeeting(f.bot.ID, f.rec.ID); !ok || cur.LinesCount != 0 {
			t.Fatalf("empty lifecycle events polluted transcript: %+v ok=%v", cur, ok)
		}
	}

	t.Run("empty event id scopes activity type and participant", func(t *testing.T) {
		f := newFixture(t, "321000023")
		send(f, "", "member_joined", "Alice", "ou_alice", "push")
		expectPublished(t, f, 1, "member_joined")
		send(f, "", "participant_left", "Alice", "ou_alice", "push")
		expectPublished(t, f, 2, "participant_left")

		// Unnamed events rely on the activity type in the lifecycle fingerprint.
		send(f, "", "member_joined", "", "", "push")
		expectPublished(t, f, 3, "member_joined")
		send(f, "", "participant_left", "", "", "push")
		expectPublished(t, f, 4, "participant_left")

		// Attendees sharing a display name but carrying distinct open IDs stay separate.
		send(f, "", "member_joined", "Alice", "ou_alice_other", "push")
		expectPublished(t, f, 5, "member_joined")
		send(f, "", "member_joined", "Alice", "ou_alice_other", "push")
		expectNoPublish(t, f, 5)

		// Without open IDs, normalized speaker names keep distinct attendees separate.
		send(f, "", "member_joined", "Bob", "", "push")
		expectPublished(t, f, 6, "member_joined")
		send(f, "", "member_joined", "Cara", "", "push")
		expectPublished(t, f, 7, "member_joined")
		send(f, "", "member_joined", "  bob ", "", "push")
		expectNoPublish(t, f, 7)
		expectNoTranscript(t, f)
	})

	t.Run("cross source distinct event ids and actions are not dropped", func(t *testing.T) {
		f := newFixture(t, "321000024")
		send(f, "cross_push_join", "member_joined", "Carol", "ou_carol", "push")
		expectPublished(t, f, 1, "member_joined")
		send(f, "cross_poll_left", "participant_left", "Carol", "ou_carol", "poll")
		expectPublished(t, f, 2, "participant_left")

		// Same display name and action across push/poll with distinct open IDs must not collide.
		send(f, "cross_push_dana_1", "member_joined", "Dana", "ou_dana_1", "push")
		expectPublished(t, f, 3, "member_joined")
		send(f, "cross_poll_dana_2", "member_joined", "Dana", "ou_dana_2", "poll")
		expectPublished(t, f, 4, "member_joined")

		// Same action and attendee reported by push and poll deduplicates once.
		send(f, "cross_push_eve", "member_joined", "Eve", "ou_eve", "push")
		expectPublished(t, f, 5, "member_joined")
		send(f, "cross_poll_eve", "member_joined", "Eve", "ou_eve", "poll")
		expectNoPublish(t, f, 5)
		expectNoTranscript(t, f)
	})

	t.Run("same event id push retry and poll fallback dedupe once", func(t *testing.T) {
		f := newFixture(t, "321000025")
		send(f, "stable_event", "member_joined", "Frank", "ou_frank", "push")
		expectPublished(t, f, 1, "member_joined")
		send(f, "stable_event", "member_joined", "Frank", "ou_frank", "push")
		expectNoPublish(t, f, 1)
		send(f, "stable_event", "member_joined", "Frank", "ou_frank", "poll")
		expectNoPublish(t, f, 1)

		send(f, "stable_event_2", "member_joined", "Frank", "ou_frank", "push")
		expectPublished(t, f, 2, "member_joined")
		send(f, "stable_event_3", "participant_left", "Frank", "ou_frank", "poll")
		expectPublished(t, f, 3, "participant_left")
		expectNoTranscript(t, f)
	})
}
