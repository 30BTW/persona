package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// injectMeetingsRaw appends meeting records directly into state.json. Using the
// on-disk JSON (instead of the current struct fields) lets these tests compile and
// run against the pre-fix code too: older versions silently ignore unknown keys,
// which is exactly the "records left by an old version" compatibility scenario.
func injectMeetingsRaw(t *testing.T, dir string, records []map[string]any) {
	t.Helper()
	path := filepath.Join(dir, "state.json")
	data := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &data)
	}
	existing, _ := data["meetings"].([]any)
	for _, rec := range records {
		existing = append(existing, rec)
	}
	data["meetings"] = existing
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func openDedupStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	kr, err := store.NewKeyRing("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	return st
}

func dedupTestBot() store.BotConfig {
	return store.BotConfig{
		ID:        "bot1",
		Name:      "Bot 1",
		Enabled:   true,
		AppID:     "cli_1",
		AppSecret: "sec_1",
		Domain:    "feishu",
		Meeting: store.MeetingConfig{
			AutoJoin:          true,
			TitleKeywords:     []string{"周会"},
			CalendarUserToken: "user_tok",
		},
	}
}

// dedupFixture serves one calendar instance and counts join calls.
func dedupFixture(t *testing.T, now, startAt time.Time, eventID, meetingNo string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var joins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/calendar/v4/calendars/primary":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"calendars": []map[string]any{{"calendar": map[string]any{"calendar_id": "cal_1"}}},
			}})
		case strings.Contains(r.URL.Path, "/events/instance_view"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": []map[string]any{{
					"event_id": eventID,
					"summary":  "架构周会",
					"status":   "confirmed",
					"start_time": map[string]string{
						"timestamp": fmt.Sprintf("%d", startAt.Unix()),
					},
					"end_time": map[string]string{
						"timestamp": fmt.Sprintf("%d", startAt.Add(time.Hour).Unix()),
					},
					"vchat": map[string]string{
						"vc_type":     "vc",
						"meeting_url": "https://vc.feishu.cn/j/" + meetingNo,
					},
				}},
			}})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			joins.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{
				"meeting_id": "mt_live_1",
			}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &joins
}

func scanOnce(t *testing.T, dir string, now time.Time, srv *httptest.Server) int {
	t.Helper()
	st := openDedupStore(t, dir)
	bot, ok := st.GetBot("bot1")
	if !ok {
		t.Fatal("bot1 missing")
	}
	mgr := NewManager(st, nil, nil)
	mgr.now = func() time.Time { return now }
	client := feishu.NewClient(bot.AppID, bot.AppSecret, bot.Domain).WithBaseURL(srv.URL)
	sum := mgr.ScanAutoJoinWithSummary(context.Background(), []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client {
		return client
	})
	return sum.Joined
}

func meetingRecordMap(id, meetingNo, eventID, status, endReason string, joinedAt time.Time) map[string]any {
	rec := map[string]any{
		"id":         id,
		"bot_id":     "bot1",
		"meeting_no": meetingNo,
		"meeting_id": "mt_live_1",
		"status":     status,
		"joined_at":  joinedAt.Format(time.RFC3339Nano),
	}
	if eventID != "" {
		rec["calendar_event_id"] = eventID
	}
	if endReason != "" {
		rec["end_reason"] = endReason
	}
	return rec
}

// 1) A meeting still active at restart must not be auto-joined again.
func TestCalendarDedupActiveRecordSurvivesRestart(t *testing.T) {
	now := time.Date(2026, 12, 28, 7, 30, 0, 0, time.UTC)
	startAt := now.Add(-25 * time.Minute)
	dir := t.TempDir()
	st := openDedupStore(t, dir)
	if _, err := st.UpsertBot(dedupTestBot()); err != nil {
		t.Fatal(err)
	}
	// First process joined at the meeting start and the session is still active on disk.
	if err := st.SaveMeeting(store.MeetingRecord{
		ID: "mt_active", BotID: "bot1", MeetingID: "mt_live_1", MeetingNo: "123456789",
		CalendarEventID: "ev_weekly_1", Status: "active", JoinedAt: now.Add(-25 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	srv, joins := dedupFixture(t, now, startAt, "ev_weekly_1", "123456789")
	if got := scanOnce(t, dir, now, srv); got != 0 {
		t.Fatalf("active meeting re-joined after restart: joined=%d", got)
	}
	if joins.Load() != 0 {
		t.Fatalf("expected no join API call, got %d", joins.Load())
	}
}

// 2a) An ended record with a definitive reason (manual leave / host event) must
// not cause another automatic join after restart.
func TestCalendarDedupDefinitiveEndedRecordSurvivesRestart(t *testing.T) {
	now := time.Date(2026, 12, 28, 7, 40, 0, 0, time.UTC)
	startAt := now.Add(-35 * time.Minute)
	dir := t.TempDir()
	st := openDedupStore(t, dir)
	if _, err := st.UpsertBot(dedupTestBot()); err != nil {
		t.Fatal(err)
	}
	injectMeetingsRaw(t, dir, []map[string]any{
		meetingRecordMap("mt_ended", "123456789", "ev_weekly_1", "ended", "manual_leave", startAt),
	})

	srv, joins := dedupFixture(t, now, startAt, "ev_weekly_1", "123456789")
	if got := scanOnce(t, dir, now, srv); got != 0 {
		t.Fatalf("definitively ended meeting re-joined after restart: joined=%d", got)
	}
	if joins.Load() != 0 {
		t.Fatalf("expected no join API call, got %d", joins.Load())
	}
}

// 2b) The 0.1.10 incident: an ended record with no end_reason (false end while
// the meeting was still live) allows exactly one bounded recovery re-join, and a
// second restart does not loop forever.
func TestCalendarDedupAmbiguousEndAllowsOneRecoveryThenStops(t *testing.T) {
	now := time.Date(2026, 12, 28, 7, 40, 0, 0, time.UTC)
	startAt := now.Add(-35 * time.Minute)
	dir := t.TempDir()
	st := openDedupStore(t, dir)
	if _, err := st.UpsertBot(dedupTestBot()); err != nil {
		t.Fatal(err)
	}
	// Old 0.1.10 record: ended, 5 lines, no end_reason and no event_id.
	injectMeetingsRaw(t, dir, []map[string]any{
		meetingRecordMap("mt_old", "123456789", "", "ended", "", startAt),
	})

	srv, joins := dedupFixture(t, now, startAt, "ev_weekly_1", "123456789")
	if got := scanOnce(t, dir, now, srv); got != 1 {
		t.Fatalf("expected one bounded recovery join, got joined=%d", got)
	}
	if joins.Load() != 1 {
		t.Fatalf("expected exactly one join API call, got %d", joins.Load())
	}

	// The re-join record is persisted by the new process with its event id and an
	// ambiguous/poll end reason on finalization. Simulate a second restart by
	// reopening the store and scanning again.
	st2 := openDedupStore(t, dir)
	if err := st2.SaveMeeting(store.MeetingRecord{
		ID: "mt_recovery", BotID: "bot1", MeetingID: "mt_live_1", MeetingNo: "123456789",
		CalendarEventID: "ev_weekly_1", Status: "ended", EndReason: "poll:api_error:122001",
		JoinedAt: now, EndedAt: now.Add(6 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	mgr2 := NewManager(st2, nil, nil)
	mgr2.now = func() time.Time { return now }
	sum := mgr2.ScanAutoJoinWithSummary(context.Background(), []store.BotConfig{dedupTestBot()}, func(store.BotConfig) *feishu.Client {
		return client
	})
	if sum.Joined != 0 {
		t.Fatalf("second restart must not re-join again, got joined=%d", sum.Joined)
	}
	if joins.Load() != 1 {
		t.Fatalf("expected no additional join API call, got %d", joins.Load())
	}
}

// 3) A failed join (meeting not started, 121014) must keep retrying on later scans.
func TestCalendarDedupFailedJoinStillRetries(t *testing.T) {
	now := time.Date(2026, 12, 28, 6, 59, 0, 0, time.UTC)
	dir := t.TempDir()
	st := openDedupStore(t, dir)
	if _, err := st.UpsertBot(dedupTestBot()); err != nil {
		t.Fatal(err)
	}
	injectMeetingsRaw(t, dir, []map[string]any{
		meetingRecordMap("mt_failed", "123456789", "ev_weekly_1", "failed", "", now),
	})

	var joins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/calendar/v4/calendars/primary":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"calendars": []map[string]any{{"calendar": map[string]any{"calendar_id": "cal_1"}}},
			}})
		case strings.Contains(r.URL.Path, "/events/instance_view"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []map[string]any{{
				"event_id": "ev_weekly_1", "summary": "架构周会", "status": "confirmed",
				"start_time": map[string]string{"timestamp": fmt.Sprintf("%d", now.Unix())},
				"end_time":   map[string]string{"timestamp": fmt.Sprintf("%d", now.Add(time.Hour).Unix())},
				"vchat":      map[string]string{"vc_type": "vc", "meeting_url": "https://vc.feishu.cn/j/123456789"},
			}}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			joins.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 121014, "msg": "meeting not started"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if got := scanOnce(t, dir, now, srv); got != 0 {
		t.Fatalf("failed join must not count as joined, got %d", got)
	}
	if joins.Load() != 1 {
		t.Fatalf("expected one join attempt despite failed record, got %d", joins.Load())
	}
	// A later scan must retry because failed records are never attendance.
	if got := scanOnce(t, dir, now.Add(time.Minute), srv); got != 0 {
		t.Fatalf("expected retry scan to attempt again, got joined=%d", got)
	}
	if joins.Load() != 2 {
		t.Fatalf("expected retry join call, total=%d", joins.Load())
	}
}

// 4) A recurring meeting's next instance (same meeting number, next week) must
// still be joinable despite the previous instance's ended record.
func TestCalendarDedupRecurringNextInstanceJoins(t *testing.T) {
	thisWeek := time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
	nextWeek := time.Date(2026, 12, 28, 7, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	st := openDedupStore(t, dir)
	if _, err := st.UpsertBot(dedupTestBot()); err != nil {
		t.Fatal(err)
	}
	injectMeetingsRaw(t, dir, []map[string]any{
		meetingRecordMap("mt_prev_week", "123456789", "ev_weekly_1_20261221", "ended", "manual_leave", thisWeek),
	})

	// Feishu gives each recurring instance a distinct event_id suffix.
	srv, joins := dedupFixture(t, nextWeek, nextWeek, "ev_weekly_1_20261228", "123456789")
	if got := scanOnce(t, dir, nextWeek, srv); got != 1 {
		t.Fatalf("next recurring instance must be joinable, got joined=%d", got)
	}
	if joins.Load() != 1 {
		t.Fatalf("expected one join for next instance, got %d", joins.Load())
	}
}

// 5) A record written by 0.1.10 (no calendar_event_id, no end_reason) within the
// current instance window is recognized by meeting number + join time. Because
// the old code could false-end a live meeting, exactly one bounded recovery
// re-join is allowed; the second restart is stopped by the attempt cap.
func TestCalendarDedupLegacyRecordWithoutEventIDAllowsOneRecovery(t *testing.T) {
	now := time.Date(2026, 12, 28, 7, 30, 0, 0, time.UTC)
	startAt := now.Add(-25 * time.Minute)
	dir := t.TempDir()
	st := openDedupStore(t, dir)
	if _, err := st.UpsertBot(dedupTestBot()); err != nil {
		t.Fatal(err)
	}
	injectMeetingsRaw(t, dir, []map[string]any{
		meetingRecordMap("mt_legacy", "123456789", "", "ended", "", startAt),
	})

	srv, joins := dedupFixture(t, now, startAt, "ev_weekly_1", "123456789")
	if got := scanOnce(t, dir, now, srv); got != 1 {
		t.Fatalf("legacy ambiguous record allows one recovery join, got joined=%d", got)
	}
	if joins.Load() != 1 {
		t.Fatalf("expected exactly one join API call, got %d", joins.Load())
	}
}

// Manual join must remain allowed even when auto-join dedup has an ended record.
func TestCalendarDedupManualJoinStillAllowed(t *testing.T) {
	now := time.Date(2026, 12, 28, 7, 40, 0, 0, time.UTC)
	dir := t.TempDir()
	st := openDedupStore(t, dir)
	if _, err := st.UpsertBot(dedupTestBot()); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMeeting(store.MeetingRecord{
		ID: "mt_ended", BotID: "bot1", MeetingID: "mt_live_1", MeetingNo: "123456789",
		CalendarEventID: "ev_weekly_1", Status: "ended", EndReason: "manual_leave",
		JoinedAt: now.Add(-30 * time.Minute), EndedAt: now.Add(-29 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	var joins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			return
		}
		if r.URL.Path == "/open-apis/vc/v1/bots/join" {
			joins.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_manual_2"}})
			return
		}
		if r.URL.Path == "/open-apis/vc/v1/bots/events" {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
			return
		}
		if r.URL.Path == "/open-apis/vc/v1/bots/leave" {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	mgr := NewManager(st, nil, nil)
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(srv.URL)
	bot := dedupTestBot()
	if _, err := mgr.JoinByNumber(context.Background(), bot, client, "123456789", "", "Manual"); err != nil {
		t.Fatalf("manual re-join must be allowed: %v", err)
	}
	if joins.Load() != 1 {
		t.Fatalf("expected manual join call, got %d", joins.Load())
	}
	if err := mgr.Leave(context.Background(), bot.ID, "mt_manual_2"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.activeByBot[bot.ID] == nil
	})
}
