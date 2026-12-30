package meeting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

const (
	testKeyA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testKeyB = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

// TestRecoverLockedBotMeetingNeverFinalizesThenResumesOnce: a key that opens
// only b1 must recover b1 while leaving b2's active records untouched even
// past the 24h budget; unlocking b2 later resumes its live meeting, and repeated
// recovery never starts the same meeting twice.
func TestRecoverLockedBotMeetingNeverFinalizesThenResumesOnce(t *testing.T) {
	dir, err := os.MkdirTemp("", "locked-meeting-*")
	if err != nil {
		t.Fatal(err)
	}
	krA, _ := store.NewKeyRing(testKeyA)
	krB, _ := store.NewKeyRing(testKeyB)
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	stA, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := stA.SetKeyRing(krA); err != nil {
		t.Fatal(err)
	}
	b2 := store.BotConfig{ID: "b2", Name: "B2", Enabled: true, AppID: "cli_b2", AppSecret: "secret-b2"}
	if _, err := stA.UpsertBot(b2); err != nil {
		t.Fatal(err)
	}
	// Recent meeting (resumable once unlocked) and an expired one that must not
	// be finalized while the bot stays locked.
	liveLocked := store.MeetingRecord{
		ID: "mt_locked", BotID: "b2", MeetingID: "vc_locked", MeetingNo: "222222222",
		Topic: "Locked Live", Status: "active", JoinedAt: now.Add(-30 * time.Minute),
	}
	expiredLocked := store.MeetingRecord{
		ID: "mt_expired", BotID: "b2", MeetingID: "vc_expired", MeetingNo: "333333333",
		Topic: "Locked Expired", Status: "active", JoinedAt: now.Add(-25 * time.Hour),
	}
	for _, rec := range []store.MeetingRecord{liveLocked, expiredLocked} {
		if err := stA.SaveMeeting(rec); err != nil {
			t.Fatal(err)
		}
	}

	// b1 re-entered under key B.
	stB, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = stB.SetKeyRing(krB) // b2 fails, keyring still attached.
	b1 := store.BotConfig{ID: "b1", Name: "B1", Enabled: true, AppID: "cli_b1", AppSecret: "secret-b1"}
	if _, err := stB.UpsertBot(b1); err != nil {
		t.Fatal(err)
	}
	usableMeeting := store.MeetingRecord{
		ID: "mt_open", BotID: "b1", MeetingID: "vc_open", MeetingNo: "111111111",
		Topic: "Open", Status: "active", JoinedAt: now.Add(-30 * time.Minute),
	}
	if err := stB.SaveMeeting(usableMeeting); err != nil {
		t.Fatal(err)
	}

	// Simulate restart: reopen from disk and attach key B (b1 opens, b2 fails).
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(krB); err == nil {
		t.Fatal("expected b2 decrypt failure under key B")
	}

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
	}))
	defer fakeFeishu.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := NewManager(st, hub.New("http://127.0.0.1:1", "tok"), nil)
	mgr.now = func() time.Time { return now }
	clientOf := func(b store.BotConfig) *feishu.Client {
		return feishu.NewClient(b.AppID, b.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	}

	if resumed := mgr.RecoverActiveMeetings(ctx, st.ListBots(), clientOf); resumed != 1 {
		t.Fatalf("first recovery resumed=%d, want 1 (b1)", resumed)
	}
	for _, id := range []string{"mt_locked", "mt_expired"} {
		got, ok := st.FindMeeting("b2", id)
		if !ok || got.Status != "active" || got.EndReason != "" {
			t.Fatalf("locked record %s must stay untouched active: ok=%v %+v", id, ok, got)
		}
	}

	// Correct key for b2: its live meeting resumes; the expired one follows the
	// normal stale convergence (not counted as resumed).
	if err := st.SetKeyRing(krA); err != nil {
		t.Fatalf("unexpected keyring error: %v", err)
	}
	if resumed := mgr.RecoverActiveMeetings(ctx, st.ListBots(), clientOf); resumed != 1 {
		t.Fatalf("second recovery resumed=%d, want 1 (b2 live)", resumed)
	}
	if resumed := mgr.RecoverActiveMeetings(ctx, st.ListBots(), clientOf); resumed != 0 {
		t.Fatalf("third recovery resumed=%d, want 0 (already running)", resumed)
	}

	mgr.mu.Lock()
	b2Sessions := mgr.activeByBot["b2"]
	b1Sessions := mgr.activeByBot["b1"]
	mgr.mu.Unlock()
	if len(b2Sessions) != 1 {
		t.Fatalf("want exactly one b2 session, got %d", len(b2Sessions))
	}
	if len(b1Sessions) != 1 {
		t.Fatalf("want the original b1 session untouched, got %d", len(b1Sessions))
	}
}

// TestRecoverSkipsMeetingThatEndedAfterSnapshot covers the re-join branch:
// the reload seam simulates the record ending while recovery processed its
// stale active snapshot.
func TestRecoverSkipsMeetingThatEndedAfterSnapshot(t *testing.T) {
	dir, _ := os.MkdirTemp("", "recovery-ended-*")
	st, _ := store.Open(dir)
	if kr, err := store.NewKeyRing(testKeyA); err == nil {
		_ = st.SetKeyRing(kr)
	}
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	bot := store.BotConfig{ID: "b1", Enabled: true, AppID: "cli_1", AppSecret: "sec"}
	_, _ = st.UpsertBot(bot)
	active := store.MeetingRecord{
		ID: "mt", BotID: "b1", MeetingID: "vc", Status: "active",
		JoinedAt: now.Add(-30 * time.Minute),
	}
	_ = st.SaveMeeting(active)

	ended := active
	ended.Status = "ended"
	ended.Summary = "owner summary"
	ended.EndReason = "normal_end"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
	}))
	defer srv.Close()
	clientOf := func(b store.BotConfig) *feishu.Client {
		return feishu.NewClient(b.AppID, b.AppSecret, "feishu").WithBaseURL(srv.URL)
	}

	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }
	mgr.reloadMeeting = func(_, _ string) (store.MeetingRecord, bool) { return ended, true }

	resumed := mgr.RecoverActiveMeetings(context.Background(), []store.BotConfig{bot}, clientOf)
	if resumed != 0 {
		t.Fatalf("ended-after-snapshot meeting must not be recovered, resumed=%d", resumed)
	}
	mgr.mu.Lock()
	sessions := len(mgr.activeByMeeting)
	mgr.mu.Unlock()
	if sessions != 0 {
		t.Fatalf("must not open a session for an ended meeting, sessions=%d", sessions)
	}
}

// TestConvergeStaleRecordDoesNotOverwriteEndedSnapshot covers the stale
// convergence branch: the re-read finds the record ended normally, so no leave
// request or overwrite of its summary/end reason happens.
func TestConvergeStaleRecordDoesNotOverwriteEndedSnapshot(t *testing.T) {
	dir, _ := os.MkdirTemp("", "converge-ended-*")
	st, _ := store.Open(dir)
	if kr, err := store.NewKeyRing(testKeyA); err == nil {
		_ = st.SetKeyRing(kr)
	}
	bot := store.BotConfig{ID: "b1", Enabled: true, AppID: "cli_1", AppSecret: "sec"}
	_, _ = st.UpsertBot(bot)
	ended := store.MeetingRecord{
		ID: "mt", BotID: "b1", MeetingID: "vc", Status: "ended",
		Summary: "kept summary", EndReason: "normal_end",
		JoinedAt: time.Now().Add(-2 * time.Hour),
	}
	_ = st.SaveMeeting(ended)

	var leaveHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/leave") {
			leaveHits++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
	}))
	defer srv.Close()
	client := feishu.NewClient("cli_1", "sec", "feishu").WithBaseURL(srv.URL)

	mgr := NewManager(st, nil, nil)
	stale := ended
	stale.Status = "active"
	stale.Summary = ""
	stale.EndReason = ""
	mgr.convergeStaleRecord(stale, bot, true, client, nil, true, "recover_stale:expired")

	got, ok := st.FindMeeting("b1", "mt")
	if !ok || got.Status != "ended" || got.Summary != "kept summary" || got.EndReason != "normal_end" {
		t.Fatalf("ended record overwritten: ok=%v %+v", ok, got)
	}
	if leaveHits != 0 {
		t.Fatalf("must not leave a meeting that already ended, leaveHits=%d", leaveHits)
	}
}
