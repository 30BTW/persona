package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func newHardeningStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func newHardeningBot(id string) store.BotConfig {
	return store.BotConfig{ID: id, Name: "Bot " + id, Enabled: true, AppID: "cli_" + id, AppSecret: "sec_" + id}
}

func sessionForTest(mgr *Manager, meetingID string) *activeSession {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	return mgr.activeByMeeting[meetingID]
}

func waitEndingState(t *testing.T, mgr *Manager, meetingID string, wantConfirming bool, wantSignals int) *activeSession {
	t.Helper()
	var sess *activeSession
	waitUntil(t, 2*time.Second, func() bool {
		sess = sessionForTest(mgr, meetingID)
		if sess == nil {
			return false
		}
		confirming, signals, _, _ := sess.endingState()
		return confirming == wantConfirming && signals == wantSignals
	})
	return sess
}

func waitRecordStatus(t *testing.T, st *store.Store, botID, recID, status string) store.MeetingRecord {
	t.Helper()
	var got store.MeetingRecord
	var ok bool
	waitUntil(t, 3*time.Second, func() bool {
		got, ok = st.FindMeeting(botID, recID)
		return ok && got.Status == status
	})
	if !ok {
		t.Fatalf("meeting record %s not found", recID)
	}
	return got
}

func TestSubActivityPushImmunityAndPendingClear(t *testing.T) {
	var (
		leaveCalls atomic.Int32
		summary    atomic.Int32
		pollCalls  atomic.Int32
		firstPoll  = make(chan struct{})
		release    = make(chan struct{})
		firstOnce  sync.Once
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_sub", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_sub_push"}})
		case "/open-apis/vc/v1/bots/events":
			n := pollCalls.Add(1)
			if n == 1 {
				firstOnce.Do(func() { close(firstPoll) })
				<-release
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations" {
			summary.Add(1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "s1"})
	}))
	t.Cleanup(fakeHub.Close)

	st := newHardeningStore(t)
	mgr := NewManager(st, hub.New(fakeHub.URL, "tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.pollEndConfirmDelay = 5 * time.Millisecond
	mgr.summaryPollEvery = 5 * time.Millisecond
	bot := newHardeningBot("sub-bot")
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(bot.ID) })

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456701", "", "Subactivity Immunity")
	if err != nil {
		t.Fatal(err)
	}
	token, ok := mgr.LeaseToken(bot.ID, rec.MeetingID)
	if !ok {
		t.Fatal("expected active lease token")
	}

	subKinds := []string{
		"share_started", "share_ended", "presenter_changed", "magic_share_started",
		"magic_share_ended", "recording_started", "recording_ended", "transcript_ended",
		"subtitle_ended", "caption_ended", "breakout_room_ended", "whiteboard_updated",
	}
	for i, kind := range subKinds {
		ev := feishu.MeetingActivityEvent{
			EventID:       fmt.Sprintf("ev_sub_%d", i),
			MeetingID:     rec.MeetingID,
			ActivityType:  kind,
			IsSubActivity: true,
			IsEnded:       i%3 == 0, // defense in depth: subactivity wins even if IsEnded was mis-set
			Source:        "push",
			Text:          "share title " + kind,
		}
		if !mgr.OnMeetingActivityLease(token, ev) {
			t.Fatalf("subactivity %q rejected by valid lease", kind)
		}
	}
	if got := sessionForTest(mgr, rec.MeetingID); got == nil {
		t.Fatal("subactivity events ended or removed the active session")
	} else {
		confirming, _, _, _ := got.endingState()
		if confirming {
			t.Fatal("subactivity events entered EndingConfirming")
		}
		got.mu.Lock()
		lines := len(got.transcript)
		got.mu.Unlock()
		if lines != 0 {
			t.Fatalf("subactivity events polluted transcript with %d lines", lines)
		}
	}
	if leaveCalls.Load() != 0 || summary.Load() != 0 {
		t.Fatalf("subactivity caused leave=%d summary=%d", leaveCalls.Load(), summary.Load())
	}

	// Push meeting_ended enters EndingConfirming but must not leave immediately.
	if !mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
		t.Fatal("expected OnMeetingEndedForBot to enter EndingConfirming")
	}
	sess := waitEndingState(t, mgr, rec.MeetingID, true, 0)
	select {
	case <-firstPoll:
	case <-time.After(2 * time.Second):
		t.Fatal("authority recheck poll did not start")
	}
	if leaveCalls.Load() != 0 || summary.Load() != 0 {
		t.Fatalf("push end finalized before authority confirmation: leave=%d summary=%d", leaveCalls.Load(), summary.Load())
	}
	// A live subactivity clears the pending end confirmation.
	mgr.OnMeetingActivity(bot.ID, "", "", feishu.MeetingActivityEvent{
		EventID:       "ev_presenter_clear",
		MeetingID:     rec.MeetingID,
		ActivityType:  "presenter_changed",
		IsSubActivity: true,
		Source:        "push",
	})
	confirming, _, _, _ := sess.endingState()
	if confirming {
		t.Fatal("subactivity did not clear EndingConfirming")
	}
	close(release)
	waitUntil(t, 2*time.Second, func() bool { return pollCalls.Load() >= 1 })
	time.Sleep(30 * time.Millisecond)
	cur, _ := st.FindMeeting(bot.ID, rec.ID)
	if cur.Status != "active" || leaveCalls.Load() != 0 || summary.Load() != 0 {
		t.Fatalf("meeting ended after cleared pending state: status=%q leave=%d summary=%d", cur.Status, leaveCalls.Load(), summary.Load())
	}
}

func TestPollSubActivitiesNeverEndMeeting(t *testing.T) {
	var (
		leaveCalls atomic.Int32
		pollCalls  atomic.Int32
	)
	subItems := []any{
		map[string]any{"event_id": "ev_share_s", "event_type": "share_started", "speaker_name": "Alice"},
		map[string]any{"event_id": "ev_share_e", "event_type": "share_ended", "speaker_name": "Alice"},
		map[string]any{"event_id": "ev_presenter", "event_type": "presenter_changed", "speaker_name": "Bob"},
		map[string]any{"event_id": "ev_magic_s", "event_type": "magic_share_started", "speaker_name": "Alice"},
		map[string]any{"event_id": "ev_magic_e", "event_type": "magic_share_ended", "speaker_name": "Alice"},
		map[string]any{"event_id": "ev_rec_e", "event_type": "recording_ended"},
		map[string]any{"event_id": "ev_tr_e", "event_type": "transcript_ended"},
		map[string]any{"event_id": "ev_sub_e", "event_type": "subtitle_ended"},
		map[string]any{"event_id": "ev_cap_e", "event_type": "caption_ended"},
		map[string]any{"event_id": "ev_bare", "event_type": "ended", "ended": true},
		map[string]any{"event_id": "ev_live", "event_type": "transcript", "speaker_name": "Carol", "content": "live human line"},
	}
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_poll_sub", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_poll_sub"}})
		case "/open-apis/vc/v1/bots/events":
			pollCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"meeting": map[string]any{"status": "ongoing"},
				"items":   subItems,
			}})
		case "/open-apis/vc/v1/bots/leave":
			leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)

	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = 10 * time.Millisecond
	mgr.pollEndConfirmDelay = 10 * time.Millisecond
	bot := newHardeningBot("poll-sub-bot")
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(bot.ID) })

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456702", "", "Poll Subactivity Immunity")
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		cur, ok := st.FindMeeting(bot.ID, rec.ID)
		return ok && cur.LinesCount >= 1 && pollCalls.Load() >= 5
	})
	time.Sleep(40 * time.Millisecond)
	cur, _ := st.FindMeeting(bot.ID, rec.ID)
	if cur.Status != "active" || leaveCalls.Load() != 0 {
		t.Fatalf("poll subactivities ended meeting: status=%q leave=%d", cur.Status, leaveCalls.Load())
	}
	if cur.LinesCount != 1 {
		t.Fatalf("expected exactly 1 live transcript line, got %d", cur.LinesCount)
	}
}

func TestOnMeetingEndedEndingConfirmingBufferAndAuthority(t *testing.T) {
	var (
		leaveCalls  atomic.Int32
		summary     atomic.Int32
		pollCalls   atomic.Int32
		pollMu      sync.Mutex
		pollQueue   = make(chan map[string]any, 16)
		summaryText = "Authority summary."
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_end", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_end_buffer"}})
		case "/open-apis/vc/v1/bots/events":
			pollCalls.Add(1)
			var resp map[string]any
			select {
			case resp = <-pollQueue:
			case <-time.After(3 * time.Second):
				resp = map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/open-apis/vc/v1/bots/leave":
			leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			summary.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-end"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"role": "assistant", "kind": "text", "text": summaryText}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeHub.Close)

	st := newHardeningStore(t)
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.pollEndConfirmCount = 2
	mgr.pollEndConfirmDelay = 15 * time.Millisecond
	mgr.summaryPollEvery = 5 * time.Millisecond
	bot := newHardeningBot("end-bot")
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(bot.ID) })

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456703", "", "Ending Confirming")
	if err != nil {
		t.Fatal(err)
	}
	mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot end-bot", feishu.MeetingActivityEvent{
		EventID:       "ev_human_1",
		MeetingID:     rec.MeetingID,
		SpeakerName:   "Alice",
		SpeakerOpenID: "ou_alice",
		Text:          "Still discussing",
		Source:        "push",
	})

	// Push end followed by a clean live authority poll clears the pending state.
	if !mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
		t.Fatal("expected push end accepted")
	}
	waitEndingState(t, mgr, rec.MeetingID, true, 0)
	pollMu.Lock()
	pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
	pollMu.Unlock()
	waitUntil(t, 2*time.Second, func() bool {
		sess := sessionForTest(mgr, rec.MeetingID)
		if sess == nil {
			return false
		}
		confirming, _, _, _ := sess.endingState()
		return !confirming
	})
	if got := sessionForTest(mgr, rec.MeetingID); got == nil {
		t.Fatal("live authority poll removed session")
	}

	// Push end followed by a live push activity clears pending without any poll result.
	if !mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
		t.Fatal("expected second push end accepted")
	}
	waitEndingState(t, mgr, rec.MeetingID, true, 0)
	mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot end-bot", feishu.MeetingActivityEvent{
		EventID:       "ev_human_2",
		MeetingID:     rec.MeetingID,
		SpeakerName:   "Bob",
		SpeakerOpenID: "ou_bob",
		Text:          "Live push clears pending",
		Source:        "push",
	})
	waitUntil(t, 2*time.Second, func() bool {
		sess := sessionForTest(mgr, rec.MeetingID)
		if sess == nil {
			return false
		}
		confirming, _, _, _ := sess.endingState()
		return !confirming
	})
	pollMu.Lock()
	pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "page_token": "tok_live_2", "items": []any{}}}
	pollMu.Unlock()
	waitUntil(t, 2*time.Second, func() bool {
		cur, ok := st.FindMeeting(bot.ID, rec.ID)
		return ok && cur.PollPageToken == "tok_live_2" && pollCalls.Load() >= 2
	})

	// Push end with authoritative ended status requires 2 confirmations and finalizes once.
	if !mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
		t.Fatal("expected third push end accepted")
	}
	pollMu.Lock()
	pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
	pollMu.Unlock()
	waitEndingState(t, mgr, rec.MeetingID, true, 1)
	if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status == "ended" {
		t.Fatal("finalized after a single authoritative confirmation")
	}
	if leaveCalls.Load() != 0 || summary.Load() != 0 {
		t.Fatalf("premature leave/summary before confirmation threshold: leave=%d summary=%d", leaveCalls.Load(), summary.Load())
	}
	pollMu.Lock()
	pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
	pollMu.Unlock()
	final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
	if final.EndReason != "event:vc.bot.meeting_ended_v1" {
		t.Fatalf("EndReason = %q, want event:vc.bot.meeting_ended_v1", final.EndReason)
	}
	if final.Summary != summaryText {
		t.Fatalf("Summary = %q, want %q", final.Summary, summaryText)
	}
	waitBotSessionIdle(t, mgr, bot.ID)
	if leaveCalls.Load() != 1 || summary.Load() != 1 {
		t.Fatalf("expected exactly one leave and summary, got leave=%d summary=%d", leaveCalls.Load(), summary.Load())
	}
	// Duplicate signals after finalization must not leave or summarize again.
	if mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
		t.Fatal("duplicate push end accepted after finalization")
	}
	if err := mgr.Leave(context.Background(), bot.ID, rec.MeetingID); err != nil {
		t.Fatalf("idempotent Leave after finalization failed: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if leaveCalls.Load() != 1 || summary.Load() != 1 {
		t.Fatalf("duplicate finalization triggered leave=%d summary=%d", leaveCalls.Load(), summary.Load())
	}
}

func TestPushActivityEndedIsBufferedNotImmediate(t *testing.T) {
	var (
		leaveCalls atomic.Int32
		pollQueue  = make(chan map[string]any, 8)
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_act_end", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_act_end"}})
		case "/open-apis/vc/v1/bots/events":
			var resp map[string]any
			select {
			case resp = <-pollQueue:
			case <-time.After(3 * time.Second):
				resp = map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/open-apis/vc/v1/bots/leave":
			leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)

	st := newHardeningStore(t)
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour
	mgr.pollEndConfirmCount = 2
	mgr.pollEndConfirmDelay = 10 * time.Millisecond
	bot := newHardeningBot("act-end-bot")
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(bot.ID) })

	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456704", "", "Push Activity End")
	if err != nil {
		t.Fatal(err)
	}
	ev := feishu.MeetingActivityEvent{
		EventID:      "ev_push_activity_end",
		MeetingID:    rec.MeetingID,
		ActivityType: "meeting_ended",
		IsEnded:      true,
		Source:       "push",
	}
	mgr.OnMeetingActivity(bot.ID, "", "", ev)
	sess := waitEndingState(t, mgr, rec.MeetingID, true, 0)
	if leaveCalls.Load() != 0 {
		t.Fatal("push activity ended canceled the session immediately")
	}
	if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status != "active" {
		t.Fatalf("push activity ended changed status to %q before authority confirmation", cur.Status)
	}
	pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
	waitUntil(t, 2*time.Second, func() bool {
		confirming, _, _, _ := sess.endingState()
		return !confirming
	})
	pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
	pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
	mgr.OnMeetingActivity(bot.ID, "", "", ev)
	final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
	if final.EndReason != "event:vc.bot.meeting_activity_v1:ended" {
		t.Fatalf("EndReason = %q, want event:vc.bot.meeting_activity_v1:ended", final.EndReason)
	}
	if leaveCalls.Load() != 1 {
		t.Fatalf("expected exactly one leave, got %d", leaveCalls.Load())
	}
}

func TestSingleAuthoritativeFinalizationConcurrentAndRecovery(t *testing.T) {
	t.Run("concurrent push poll leave finalizes once", func(t *testing.T) {
		var (
			leaveCalls atomic.Int32
			summary    atomic.Int32
			pollCalls  atomic.Int32
		)
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_conc", "expire": 7200})
			case "/open-apis/vc/v1/bots/join":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_conc_final"}})
			case "/open-apis/vc/v1/bots/events":
				pollCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}})
			case "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(fakeFeishu.Close)
		fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
				summary.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-conc"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"role": "assistant", "kind": "text", "text": "Conc summary"}}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(fakeHub.Close)

		st := newHardeningStore(t)
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.pollInterval = 5 * time.Millisecond
		mgr.pollEndConfirmCount = 2
		mgr.pollEndConfirmDelay = 5 * time.Millisecond
		mgr.summaryPollEvery = 5 * time.Millisecond
		bot := newHardeningBot("conc-bot")
		client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456705", "", "Concurrent Finalization")
		if err != nil {
			t.Fatal(err)
		}
		mgr.OnMeetingActivity(bot.ID, "", "", feishu.MeetingActivityEvent{
			EventID: "ev_conc_line", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "line for summary",
		})
		token, _ := mgr.LeaseToken(bot.ID, rec.MeetingID)
		var wg sync.WaitGroup
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				switch i % 4 {
				case 0:
					mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID)
				case 1:
					mgr.OnMeetingEndedLease(token)
				case 2:
					_ = mgr.Leave(context.Background(), bot.ID, rec.MeetingID)
				case 3:
					mgr.OnMeetingActivity(bot.ID, "", "", feishu.MeetingActivityEvent{
						EventID: fmt.Sprintf("ev_race_%d", i), MeetingID: rec.MeetingID, SpeakerName: "Bob", SpeakerOpenID: "ou_bob", Text: "race line",
					})
				}
			}(i)
		}
		wg.Wait()
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		waitBotSessionIdle(t, mgr, bot.ID)
		time.Sleep(80 * time.Millisecond)
		if leaveCalls.Load() != 1 || summary.Load() != 1 {
			t.Fatalf("concurrent finalization produced leave=%d summary=%d, want 1/1", leaveCalls.Load(), summary.Load())
		}
		if final.EndReason != "manual_leave" && final.EndReason != "event:vc.bot.meeting_ended_v1" && !strings.HasPrefix(final.EndReason, "poll:") {
			t.Fatalf("unexpected EndReason %q", final.EndReason)
		}
	})

	t.Run("restart recovery replays live then finalizes once", func(t *testing.T) {
		var (
			leaveCalls atomic.Int32
			summary    atomic.Int32
			pollCalls  atomic.Int32
			pollQueue  = make(chan map[string]any, 16)
		)
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_rec", "expire": 7200})
			case "/open-apis/vc/v1/bots/events":
				pollCalls.Add(1)
				var resp map[string]any
				select {
				case resp = <-pollQueue:
				case <-time.After(3 * time.Second):
					resp = map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
				}
				_ = json.NewEncoder(w).Encode(resp)
			case "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(fakeFeishu.Close)
		fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
				summary.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-rec"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"role": "assistant", "kind": "text", "text": "Recovered summary"}}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(fakeHub.Close)

		st := newHardeningStore(t)
		now := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
		rec := store.MeetingRecord{
			ID: "mt_recover_final", BotID: "rec-bot", MeetingID: "vc_recover_final",
			MeetingNo: "123456706", Topic: "Recovered Finalize", Status: "active",
			JoinedAt: now.Add(-20 * time.Minute), LinesCount: 1,
		}
		if err := st.SaveMeeting(rec); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
			Speaker: "Alice", Text: "persisted conclusion", At: now.Add(-5 * time.Minute), EventID: "ev_persisted",
		}); err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.now = func() time.Time { return now }
		mgr.pollInterval = time.Hour
		mgr.pollEndConfirmCount = 2
		mgr.pollEndConfirmDelay = 10 * time.Millisecond
		mgr.summaryPollEvery = 5 * time.Millisecond
		shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
		defer shutdownCancel()
		mgr.SetShutdownContext(shutdownCtx)
		bot := store.BotConfig{ID: "rec-bot", Name: "Rec Bot", Enabled: true, AppID: "cli_rec", AppSecret: "sec_rec"}
		client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
		if resumed := mgr.RecoverActiveMeetings(shutdownCtx, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
			t.Fatalf("resumed = %d, want 1", resumed)
		}
		waitUntil(t, 2*time.Second, func() bool { return pollCalls.Load() >= 1 })
		// Replayed push end must not finalize while authority still reports live.
		if !mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID) {
			t.Fatal("expected recovered push end accepted")
		}
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}}
		waitUntil(t, 2*time.Second, func() bool { return pollCalls.Load() >= 2 })
		time.Sleep(30 * time.Millisecond)
		if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status != "active" || leaveCalls.Load() != 0 || summary.Load() != 0 {
			t.Fatalf("replayed push finalized against live authority: status=%q leave=%d summary=%d", cur.Status, leaveCalls.Load(), summary.Load())
		}
		// Authoritative ended polls converge within the bounded confirmation window.
		mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID)
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
		pollQueue <- map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}}
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		waitBotSessionIdle(t, mgr, bot.ID)
		time.Sleep(50 * time.Millisecond)
		if leaveCalls.Load() != 1 || summary.Load() != 1 {
			t.Fatalf("recovered finalization leave=%d summary=%d, want 1/1", leaveCalls.Load(), summary.Load())
		}
		if final.LinesCount != 1 || final.Summary != "Recovered summary" {
			t.Fatalf("unexpected recovered final record: %+v", final)
		}
		if pollCalls.Load() > 6 {
			t.Fatalf("bounded liveness violated: took %d polls to converge", pollCalls.Load())
		}
	})
}

func TestLeaseGenerationFenceAcrossBotsRejoinAndHandover(t *testing.T) {
	var (
		leaveCalls atomic.Int32
		joinCalls  atomic.Int32
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_lease", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			joinCalls.Add(1)
			var body struct {
				JoinIdentify struct {
					MeetingNo string `json:"meeting_no"`
				} `json:"join_identify"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.JoinIdentify.MeetingNo == "999999999" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 121007, "msg": "meeting already has a bot"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_" + body.JoinIdentify.MeetingNo}})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)

	st := newHardeningStore(t)
	shutdownCtx1, shutdownCancel1 := context.WithCancel(context.Background())
	defer shutdownCancel1()
	mgr := NewManager(st, nil, nil)
	mgr.SetShutdownContext(shutdownCtx1)
	mgr.pollInterval = time.Hour
	botA := newHardeningBot("lease-a")
	botB := newHardeningBot("lease-b")
	clientA := feishu.NewClient(botA.AppID, botA.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	clientB := feishu.NewClient(botB.AppID, botB.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(botA.ID); mgr.StopBot(botB.ID) })

	recA, err := mgr.JoinByNumber(context.Background(), botA, clientA, "111222333", "", "Lease Meeting")
	if err != nil {
		t.Fatal(err)
	}
	tokenA, ok := mgr.LeaseToken(botA.ID, recA.MeetingID)
	if !ok || tokenA.Generation == 0 {
		t.Fatalf("expected valid lease token for botA, got %+v ok=%v", tokenA, ok)
	}
	// Second bot cannot acquire the same meeting lease (single-bot arbitration).
	if _, err := mgr.JoinByNumber(context.Background(), botB, clientB, "111222333", "", "Lease Meeting"); err == nil {
		t.Fatal("second bot acquired same-meeting lease")
	}
	if _, ok := mgr.LeaseToken(botB.ID, recA.MeetingID); ok {
		t.Fatal("second bot received lease token for held meeting")
	}
	if mgr.OnMeetingEndedForBot(botB.ID, recA.MeetingID) {
		t.Fatal("second bot ended first bot's meeting")
	}
	if sess := sessionForTest(mgr, recA.MeetingID); sess == nil {
		t.Fatal("first bot session disappeared after cross-bot command")
	} else if confirming, _, _, _ := sess.endingState(); confirming {
		t.Fatal("cross-bot push end entered EndingConfirming")
	}
	// Feishu 121007 conflict on join never creates an active lease.
	if _, err := mgr.JoinByNumber(context.Background(), botB, clientB, "999999999", "", "Conflict Meeting"); err == nil {
		t.Fatal("expected 121007 join failure")
	}
	if _, ok := mgr.LeaseToken(botB.ID, "vc_999999999"); ok {
		t.Fatal("121007 failed join created a lease")
	}
	if active := mgr.ActiveMeetings(botB.ID); len(active) != 0 {
		t.Fatalf("121007 failed join left active sessions: %+v", active)
	}

	// Leave releases generation 1; rejoin creates generation 2; old generation commands are fenced.
	if err := mgr.Leave(context.Background(), botA.ID, recA.MeetingID); err != nil {
		t.Fatalf("Leave failed: %v", err)
	}
	waitBotSessionIdle(t, mgr, botA.ID)
	recA2, err := mgr.JoinByNumber(context.Background(), botA, clientA, "111222333", "", "Lease Meeting")
	if err != nil {
		t.Fatalf("rejoin failed: %v", err)
	}
	tokenA2, ok := mgr.LeaseToken(botA.ID, recA2.MeetingID)
	if !ok || tokenA2.Generation <= tokenA.Generation {
		t.Fatalf("rejoin generation did not advance: old=%d new=%+v ok=%v", tokenA.Generation, tokenA2, ok)
	}
	if mgr.OnMeetingEndedLease(tokenA) {
		t.Fatal("stale generation push end was accepted")
	}
	if err := mgr.LeaveLease(context.Background(), tokenA); !errors.Is(err, errStaleMeetingLease) {
		t.Fatalf("stale generation LeaveLease error = %v, want errStaleMeetingLease", err)
	}
	if mgr.OnMeetingActivityLease(tokenA, feishu.MeetingActivityEvent{
		EventID: "ev_stale_activity", MeetingID: recA2.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "stale event must be rejected",
	}) {
		t.Fatal("stale generation activity was accepted")
	}
	sess2 := sessionForTest(mgr, recA2.MeetingID)
	if sess2 == nil {
		t.Fatal("stale generation command removed active session")
	}
	sess2.mu.Lock()
	lines := len(sess2.transcript)
	ending := sess2.endingConfirming
	sess2.mu.Unlock()
	if lines != 0 || ending {
		t.Fatalf("stale generation command mutated session: lines=%d ending=%v", lines, ending)
	}
	if err := mgr.LeaveLease(context.Background(), tokenA2); err != nil {
		t.Fatalf("current generation LeaveLease failed: %v", err)
	}
	waitBotSessionIdle(t, mgr, botA.ID)

	// Hot-standby handover: detach old session, recover on a fresh Manager, old token rejected.
	recH, err := mgr.JoinByNumber(context.Background(), botA, clientA, "444555666", "", "Handover Meeting")
	if err != nil {
		t.Fatal(err)
	}
	oldToken, ok := mgr.LeaseToken(botA.ID, recH.MeetingID)
	if !ok {
		t.Fatal("missing pre-handover lease token")
	}
	shutdownCancel1()
	waitUntil(t, 2*time.Second, func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return len(mgr.activeByBot) == 0
	})
	if cur, _ := st.FindMeeting(botA.ID, recH.ID); cur.Status != "active" {
		t.Fatalf("detach changed persisted status to %q", cur.Status)
	}
	shutdownCtx2, shutdownCancel2 := context.WithCancel(context.Background())
	defer shutdownCancel2()
	mgr2 := NewManager(st, nil, nil)
	mgr2.SetShutdownContext(shutdownCtx2)
	mgr2.pollInterval = time.Hour
	t.Cleanup(func() { mgr2.StopBot(botA.ID) })
	if resumed := mgr2.RecoverActiveMeetings(shutdownCtx2, []store.BotConfig{botA}, func(store.BotConfig) *feishu.Client { return clientA }); resumed != 1 {
		t.Fatalf("handover recovery resumed = %d, want 1", resumed)
	}
	newToken, ok := mgr2.LeaseToken(botA.ID, recH.MeetingID)
	if !ok || newToken.Generation <= oldToken.Generation {
		t.Fatalf("handover generation did not advance: old=%d new=%+v ok=%v", oldToken.Generation, newToken, ok)
	}
	if mgr2.OnMeetingEndedLease(oldToken) {
		t.Fatal("pre-handover stale push end accepted by new manager")
	}
	if err := mgr2.LeaveLease(context.Background(), oldToken); !errors.Is(err, errStaleMeetingLease) {
		t.Fatalf("pre-handover stale LeaveLease error = %v, want errStaleMeetingLease", err)
	}
	if mgr2.OnMeetingActivityLease(oldToken, feishu.MeetingActivityEvent{
		EventID: "ev_handover_stale", MeetingID: recH.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "stale handover event",
	}) {
		t.Fatal("pre-handover stale activity accepted by new manager")
	}
	if sess := sessionForTest(mgr2, recH.MeetingID); sess == nil {
		t.Fatal("handover session disappeared after stale commands")
	} else if confirming, _, _, _ := sess.endingState(); confirming {
		t.Fatal("stale handover push entered EndingConfirming")
	}
	if err := mgr2.LeaveLease(context.Background(), newToken); err != nil {
		t.Fatalf("new generation LeaveLease failed: %v", err)
	}
	waitBotSessionIdle(t, mgr2, botA.ID)
}

func TestBoundedEmptyRoomGrace(t *testing.T) {
	t.Run("only bot remains finalizes within bounded grace", func(t *testing.T) {
		var leaveCalls atomic.Int32
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_empty", "expire": 7200})
			case r.URL.Path == "/open-apis/vc/v1/bots/join":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_empty_1"}})
			case r.URL.Path == "/open-apis/vc/v1/bots/events":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
			case r.URL.Path == "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"participants": []any{
					map[string]any{"id": "ou_bot_self", "user_name": "Bot", "sender_type": "bot"},
				}}}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(fakeFeishu.Close)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = 10 * time.Millisecond
		mgr.emptyRoomGrace = 40 * time.Millisecond
		mgr.emptyRoomProbeEvery = 5 * time.Millisecond
		bot := newHardeningBot("empty-bot")
		client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456710", "", "Empty Room")
		if err != nil {
			t.Fatal(err)
		}
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		if final.EndReason != "empty_room_grace" {
			t.Fatalf("EndReason = %q, want empty_room_grace", final.EndReason)
		}
		if leaveCalls.Load() != 1 {
			t.Fatalf("leaveCalls = %d, want 1", leaveCalls.Load())
		}
	})

	t.Run("human present prevents grace and later departure converges", func(t *testing.T) {
		var onlyBot atomic.Bool
		var leaveCalls atomic.Int32
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_human", "expire": 7200})
			case r.URL.Path == "/open-apis/vc/v1/bots/join":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_human_1"}})
			case r.URL.Path == "/open-apis/vc/v1/bots/events":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
			case r.URL.Path == "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
				participants := []any{
					map[string]any{"id": "ou_bot_self", "user_name": "Bot", "sender_type": "bot"},
					map[string]any{"id": "ou_alice", "user_name": "Alice", "user_type": 1},
				}
				if onlyBot.Load() {
					participants = participants[:1]
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"participants": participants}}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(fakeFeishu.Close)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = 10 * time.Millisecond
		mgr.emptyRoomGrace = 40 * time.Millisecond
		mgr.emptyRoomProbeEvery = 5 * time.Millisecond
		bot := newHardeningBot("human-bot")
		client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456711", "", "Human Room")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		cur, _ := st.FindMeeting(bot.ID, rec.ID)
		if cur.Status != "active" || leaveCalls.Load() != 0 {
			t.Fatalf("empty-room grace fired with human present: status=%q leave=%d", cur.Status, leaveCalls.Load())
		}
		onlyBot.Store(true)
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		if final.EndReason != "empty_room_grace" {
			t.Fatalf("EndReason = %q, want empty_room_grace", final.EndReason)
		}
	})

	t.Run("unknown roster never arms grace", func(t *testing.T) {
		var leaveCalls atomic.Int32
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_unknown", "expire": 7200})
			case r.URL.Path == "/open-apis/vc/v1/bots/join":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_unknown_1"}})
			case r.URL.Path == "/open-apis/vc/v1/bots/events":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
			case r.URL.Path == "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": "vc_unknown_1"}}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(fakeFeishu.Close)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = 10 * time.Millisecond
		mgr.emptyRoomGrace = 20 * time.Millisecond
		mgr.emptyRoomProbeEvery = 5 * time.Millisecond
		bot := newHardeningBot("unknown-bot")
		client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456712", "", "Unknown Room")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		cur, _ := st.FindMeeting(bot.ID, rec.ID)
		if cur.Status != "active" || leaveCalls.Load() != 0 {
			t.Fatalf("unknown roster armed grace: status=%q leave=%d", cur.Status, leaveCalls.Load())
		}
	})

	t.Run("live human activity resets empty grace", func(t *testing.T) {
		var leaveCalls atomic.Int32
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_reset", "expire": 7200})
			case r.URL.Path == "/open-apis/vc/v1/bots/join":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_reset_1"}})
			case r.URL.Path == "/open-apis/vc/v1/bots/events":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
			case r.URL.Path == "/open-apis/vc/v1/bots/leave":
				leaveCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"participants": []any{
					map[string]any{"id": "ou_bot_self", "user_name": "Bot", "sender_type": "bot"},
				}}}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		t.Cleanup(fakeFeishu.Close)
		st := newHardeningStore(t)
		mgr := NewManager(st, nil, nil)
		mgr.pollInterval = 10 * time.Millisecond
		mgr.emptyRoomGrace = 70 * time.Millisecond
		mgr.emptyRoomProbeEvery = 5 * time.Millisecond
		bot := newHardeningBot("reset-bot")
		client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
		t.Cleanup(func() { mgr.StopBot(bot.ID) })
		rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456713", "", "Reset Room")
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 8; i++ {
			mgr.OnMeetingActivity(bot.ID, "", "", feishu.MeetingActivityEvent{
				EventID: fmt.Sprintf("ev_reset_%d", i), MeetingID: rec.MeetingID,
				SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: fmt.Sprintf("still here %d", i), Source: "push",
			})
			time.Sleep(15 * time.Millisecond)
		}
		cur, _ := st.FindMeeting(bot.ID, rec.ID)
		if cur.Status != "active" || leaveCalls.Load() != 0 {
			t.Fatalf("live activity did not reset empty grace: status=%q leave=%d", cur.Status, leaveCalls.Load())
		}
		final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
		if final.EndReason != "empty_room_grace" {
			t.Fatalf("EndReason = %q, want empty_room_grace", final.EndReason)
		}
	})
}

func TestNoEchoLoopCardReceiptsAndTruncatedReplies(t *testing.T) {
	var (
		mu          sync.Mutex
		hubStarts   int
		meetingMsgs []string
		leaveCalls  atomic.Int32
	)
	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			mu.Lock()
			hubStarts++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "qa-echo-session"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"role": "assistant", "kind": "text", "text": "Read-only meeting answer with detail."}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeHub.Close)

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_echo", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_echo_1"}})
		case "/open-apis/vc/v1/bots/message":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			meetingMsgs = append(meetingMsgs, body["content"])
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			leaveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(fakeFeishu.Close)

	st := newHardeningStore(t)
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.qaPollInterval = 5 * time.Millisecond
	bot := store.BotConfig{
		ID: "echo-bot", Name: "EchoBot", Enabled: true, AppID: "cli_echo", AppSecret: "sec_echo",
		Meeting: store.MeetingConfig{Greeting: "小助已入会，静默待命。", QAEnabled: true, WakeKeywords: []string{"小助"}},
	}
	client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	t.Cleanup(func() { mgr.StopBot(bot.ID) })
	rec, err := mgr.JoinByNumber(context.Background(), bot, client, "123456720", "", "Echo Loop Guard")
	if err != nil {
		t.Fatal(err)
	}
	mgr.SetBotIdentity(bot.ID, "ou_bot_self", "EchoBot")

	readCounts := func() (int, int, int) {
		mu.Lock()
		starts := hubStarts
		msgs := len(meetingMsgs)
		mu.Unlock()
		sess := sessionForTest(mgr, rec.MeetingID)
		lines := -1
		if sess != nil {
			sess.mu.Lock()
			lines = len(sess.transcript)
			sess.mu.Unlock()
		}
		return starts, msgs, lines
	}
	assertUnchanged := func(label string, beforeStarts, beforeMsgs, beforeLines int) {
		t.Helper()
		starts, msgs, lines := readCounts()
		if starts != beforeStarts || msgs != beforeMsgs || lines != beforeLines {
			t.Fatalf("%s: echo changed state starts %d->%d msgs %d->%d lines %d->%d",
				label, beforeStarts, starts, beforeMsgs, msgs, beforeLines, lines)
		}
	}

	// Greeting echo in several shapes must be ignored before any QA.
	beforeStarts, beforeMsgs, beforeLines := readCounts()
	for i, ev := range []feishu.MeetingActivityEvent{
		{EventID: "echo_greet_bot", MeetingID: rec.MeetingID, SpeakerName: "EchoBot", IsBot: true, IsChat: true, Text: "小助已入会，静默待命。"},
		{EventID: "echo_greet_sender", MeetingID: rec.MeetingID, SpeakerName: "Someone", SenderType: "app", IsChat: true, Text: "小助已入会，静默待命。"},
		{EventID: "echo_greet_oid", MeetingID: rec.MeetingID, SpeakerName: "Unknown", SpeakerOpenID: "ou_bot_self", IsChat: true, Text: "小助，随便说说"},
	} {
		ev.Source = "push"
		mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "EchoBot", ev)
		_ = i
	}
	assertUnchanged("greeting echo", beforeStarts, beforeMsgs, beforeLines)

	// One human wake question triggers exactly one QA reply.
	mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "EchoBot", feishu.MeetingActivityEvent{
		EventID: "human_q1", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
		IsChat: true, Text: "小助，请回答当前进度", Source: "push",
	})
	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(meetingMsgs) >= 2 && hubStarts == 1
	})
	time.Sleep(30 * time.Millisecond)
	starts1, msgs1, lines1 := readCounts()
	if starts1 != 1 || msgs1 != 2 || lines1 != 1 {
		t.Fatalf("after human question: starts=%d msgs=%d lines=%d, want 1/2/1", starts1, msgs1, lines1)
	}
	mu.Lock()
	reply := meetingMsgs[len(meetingMsgs)-1]
	mu.Unlock()
	if len([]rune(reply)) < 13 {
		t.Fatalf("reply too short for prefix echo test: %q", reply)
	}
	truncated := string([]rune(reply)[:12])
	echoEvents := []feishu.MeetingActivityEvent{
		{EventID: "echo_reply_bot", MeetingID: rec.MeetingID, SpeakerName: "EchoBot", IsBot: true, IsChat: true, Text: reply},
		{EventID: "echo_reply_sender", MeetingID: rec.MeetingID, SpeakerName: "EchoBot", SenderType: "assistant", IsChat: true, Text: reply},
		{EventID: "echo_reply_oid", MeetingID: rec.MeetingID, SpeakerName: "Other", SpeakerOpenID: "ou_bot_self", IsChat: true, Text: reply},
		{EventID: "echo_reply_name", MeetingID: rec.MeetingID, SpeakerName: "EchoBot", IsChat: true, Text: reply},
		{EventID: "echo_reply_prefix", MeetingID: rec.MeetingID, SpeakerName: "Unknown", IsChat: true, Text: truncated},
		{EventID: "echo_reply_text", MeetingID: rec.MeetingID, SpeakerName: "Unknown", IsChat: true, Text: reply},
		{EventID: "echo_card", MeetingID: rec.MeetingID, SpeakerName: "EchoBot", SenderType: "app", IsBot: true, IsChat: true, Text: "{\"header\":{\"title\":{\"content\":\"会议纪要\"}}}"},
		{EventID: "echo_wake_text", MeetingID: rec.MeetingID, SpeakerName: "EchoBot", IsBot: true, IsChat: true, Text: "小助 小助 小助"},
	}
	for round := 0; round < 3; round++ {
		for _, ev := range echoEvents {
			ev.Source = "push"
			mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "EchoBot", ev)
			assertUnchanged("reply/card echo "+ev.EventID, starts1, msgs1, lines1)
		}
	}
	// Polled echo items must also be suppressed by the same guard.
	for i := 0; i < 5; i++ {
		mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "EchoBot", feishu.MeetingActivityEvent{
			EventID: fmt.Sprintf("echo_poll_%d", i), MeetingID: rec.MeetingID, SpeakerName: "EchoBot",
			SenderType: "bot", IsBot: true, IsChat: true, Text: "小助 poll echo", Source: "poll",
		})
		assertUnchanged("poll echo", starts1, msgs1, lines1)
	}
	if leaveCalls.Load() != 0 {
		t.Fatalf("echo handling triggered leave=%d", leaveCalls.Load())
	}
}
