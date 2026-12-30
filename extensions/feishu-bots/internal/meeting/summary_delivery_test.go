package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

type capturedSend struct {
	ReceiveIDType string
	ReceiveID     string
	MsgType       string
	Content       string
	UUID          string
}

func newSummaryTestServers(t *testing.T, summaryText string, failGroupSend bool, participants []map[string]any) (*httptest.Server, *httptest.Server, *[]capturedSend, *sync.Mutex) {
	t.Helper()
	var (
		mu    sync.Mutex
		sends []capturedSend
	)

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_sum", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_sum_group_1"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"meeting": map[string]any{
						"id":           "vc_sum_group_1",
						"participants": participants,
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			var body struct {
				ReceiveID string `json:"receive_id"`
				MsgType   string `json:"msg_type"`
				Content   string `json:"content"`
				UUID      string `json:"uuid"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			recvType := r.URL.Query().Get("receive_id_type")
			mu.Lock()
			sends = append(sends, capturedSend{
				ReceiveIDType: recvType,
				ReceiveID:     body.ReceiveID,
				MsgType:       body.MsgType,
				Content:       body.Content,
				UUID:          body.UUID,
			})
			mu.Unlock()
			if failGroupSend && recvType == "chat_id" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 230002,
					"msg":  "Bot/User can NOT be out of the chat. /Users/dev/secret/token=sk-12345678901234567890",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_sent"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakeFeishu.Close)

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-sess-1"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"role": "assistant", "kind": "text", "text": summaryText},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fakeHub.Close)

	return fakeFeishu, fakeHub, &sends, &mu
}

func TestSummaryDeliveryToTargetGroupWithNativeMentionsAndPrecedence(t *testing.T) {
	rawSummary := "结论：\n- @张三 跟进上线\n- @赵六 补充压测"
	fakeFeishu, fakeHub, sends, mu := newSummaryTestServers(t, rawSummary, false, []map[string]any{
		{"id": "ou_zhaoliu", "user_name": "赵六", "user_type": 1},
	})

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.pollInterval = time.Hour
	mgr.pollEndConfirmCount = 1
	mgr.pollEndConfirmDelay = 10 * time.Millisecond
	mgr.summaryPollEvery = 10 * time.Millisecond
	mgr.SetBotIdentity("bot1", "ou_bot_self", "BotSelf")

	bot := store.BotConfig{
		ID:          "bot1",
		Name:        "BotSelf",
		Enabled:     true,
		AppID:       "cli_1",
		AppSecret:   "sec_1",
		OwnerOpenID: "ou_owner_1",
		Meeting: store.MeetingConfig{
			AutoJoin:      true,
			SummaryChatID: "oc_bot_default_group",
		},
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

	// Per-meeting summary_chat_id takes precedence over bot.Meeting.SummaryChatID.
	res := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo:     "123456789",
		Topic:         "群发起评审会",
		EventKey:      "ev-group-send",
		SummaryChatID: "oc_meeting_origin_group",
	}, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client })
	if !res.Joined || res.Meeting == nil || res.Meeting.SummaryChatID != "oc_meeting_origin_group" {
		t.Fatalf("unexpected join result: %+v", res)
	}

	mgr.OnMeetingActivity("bot1", "ou_bot_self", "BotSelf", feishu.MeetingActivityEvent{
		EventID:       "ev_cap_1",
		MeetingID:     res.MeetingID,
		SpeakerName:   "张三",
		SpeakerOpenID: "ou_zhangsan",
		Text:          "我来负责上线",
	})
	mgr.OnMeetingEnded(res.MeetingID)

	deadline := time.Now().Add(3 * time.Second)
	var final store.MeetingRecord
	for time.Now().Before(deadline) {
		if m, ok := st.FindMeeting("bot1", res.Meeting.ID); ok && m.Status == "ended" && m.Summary != "" {
			final = m
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if final.Status != "ended" || final.Summary != rawSummary {
		t.Fatalf("expected finalized readable summary in state.json, got %+v", final)
	}
	if final.SummaryChatID != "oc_meeting_origin_group" {
		t.Fatalf("expected SummaryChatID preserved on finalized record, got %q", final.SummaryChatID)
	}

	mu.Lock()
	gotSends := append([]capturedSend(nil), (*sends)...)
	mu.Unlock()

	if len(gotSends) != 1 {
		t.Fatalf("expected exactly 1 group send, got %d: %+v", len(gotSends), gotSends)
	}
	s := gotSends[0]
	if s.ReceiveIDType != "chat_id" || s.ReceiveID != "oc_meeting_origin_group" || s.MsgType != "interactive" {
		t.Fatalf("unexpected send target: %+v", s)
	}
	if s.UUID != "mt-sum-"+res.Meeting.ID {
		t.Fatalf("unexpected uuid: %q", s.UUID)
	}
	if !strings.Contains(s.Content, "<at id=ou_zhangsan></at>") || !strings.Contains(s.Content, "<at id=ou_zhaoliu></at>") {
		t.Fatalf("expected native Card 2.0 <at> mentions in group card, got: %s", s.Content)
	}
}

func TestSummaryDeliveryGroupFailureFallsBackToOwnerDM(t *testing.T) {
	rawSummary := "结论：\n- @张三 确认回滚预案"
	fakeFeishu, fakeHub, sends, mu := newSummaryTestServers(t, rawSummary, true, nil)

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var (
		logMu sync.Mutex
		logs  []string
	)
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	})
	mgr.pollInterval = time.Hour
	mgr.pollEndConfirmCount = 1
	mgr.pollEndConfirmDelay = 10 * time.Millisecond
	mgr.summaryPollEvery = 10 * time.Millisecond

	bot := store.BotConfig{
		ID:          "bot1",
		Name:        "BotSelf",
		Enabled:     true,
		AppID:       "cli_1",
		AppSecret:   "sec_1",
		OwnerOpenID: "ou_owner_fb",
		Meeting:     store.MeetingConfig{AutoJoin: true},
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

	rec, err := mgr.JoinByNumberWithOptions(context.Background(), bot, client, "223344556", "", "回退测试会议", JoinOptions{
		SummaryChatID: "oc_bot_removed_group",
	})
	if err != nil {
		t.Fatalf("JoinByNumberWithOptions failed: %v", err)
	}
	mgr.OnMeetingActivity("bot1", "", "", feishu.MeetingActivityEvent{
		EventID:       "ev_fb_1",
		MeetingID:     rec.MeetingID,
		SpeakerName:   "张三",
		SpeakerOpenID: "ou_zhangsan",
		Text:          "回滚预案已就绪",
	})
	mgr.OnMeetingEnded(rec.MeetingID)

	deadline := time.Now().Add(3 * time.Second)
	var final store.MeetingRecord
	for time.Now().Before(deadline) {
		if m, ok := st.FindMeeting("bot1", rec.ID); ok && m.Status == "ended" && m.Summary != "" {
			final = m
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if final.Status != "ended" || final.Summary != rawSummary {
		t.Fatalf("expected summary saved even on group failure, got %+v", final)
	}

	mu.Lock()
	gotSends := append([]capturedSend(nil), (*sends)...)
	mu.Unlock()

	if len(gotSends) != 2 {
		t.Fatalf("expected 2 sends (group attempt + owner DM fallback), got %d: %+v", len(gotSends), gotSends)
	}
	if gotSends[0].ReceiveIDType != "chat_id" || gotSends[0].ReceiveID != "oc_bot_removed_group" || gotSends[0].UUID != "mt-sum-"+rec.ID {
		t.Fatalf("unexpected first (group) send: %+v", gotSends[0])
	}
	if gotSends[1].ReceiveIDType != "open_id" || gotSends[1].ReceiveID != "ou_owner_fb" || gotSends[1].UUID != "mt-sum-"+rec.ID+"-fb" {
		t.Fatalf("unexpected second (fallback DM) send: %+v", gotSends[1])
	}
	if !strings.Contains(gotSends[1].Content, "<at id=ou_zhangsan></at>") {
		t.Fatalf("expected native <at> mention preserved in fallback DM card, got: %s", gotSends[1].Content)
	}
	if !strings.Contains(gotSends[1].Content, "oc_bot_removed_group") || !strings.Contains(gotSends[1].Content, "降级") {
		t.Fatalf("expected fallback notice naming failed target group in fallback DM card, got: %s", gotSends[1].Content)
	}

	// Verify failure log was sanitized (no raw local path or secret token leaked).
	logMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joinedLogs, "falling back to owner DM") {
		t.Fatalf("expected fallback log entry, got: %s", joinedLogs)
	}
	if strings.Contains(joinedLogs, "sk-12345678901234567890") || strings.Contains(joinedLogs, "/Users/dev/secret") {
		t.Fatalf("fallback log must sanitize outbound sensitive substrings, got: %s", joinedLogs)
	}
}

func TestSummaryDeliveryWithoutOwnerOnlyGroupAndDefaultFallbackToOwner(t *testing.T) {
	t.Run("group only without owner_open_id still delivers", func(t *testing.T) {
		fakeFeishu, fakeHub, sends, mu := newSummaryTestServers(t, "纯群发纪要", false, nil)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.summaryPollEvery = 10 * time.Millisecond

		bot := store.BotConfig{
			ID:      "bot1",
			Name:    "Bot1",
			Meeting: store.MeetingConfig{SummaryChatID: "oc_default_only_group"},
		}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
		rec := store.MeetingRecord{ID: "mt_gonly", BotID: "bot1", MeetingID: "vc_sum_group_1", Topic: "群默认纪要"}
		sum, err := mgr.generateAndDeliverSummary(rec, bot, client, []string{"Alice: hello"}, newParticipantDirectory(), "")
		if err != nil || sum != "纯群发纪要" {
			t.Fatalf("generateAndDeliverSummary failed: sum=%q err=%v", sum, err)
		}
		mu.Lock()
		got := append([]capturedSend(nil), (*sends)...)
		mu.Unlock()
		if len(got) != 1 || got[0].ReceiveIDType != "chat_id" || got[0].ReceiveID != "oc_default_only_group" {
			t.Fatalf("expected single group send via bot default SummaryChatID, got %+v", got)
		}
	})

	t.Run("no summary_chat_id preserves owner DM behavior", func(t *testing.T) {
		fakeFeishu, fakeHub, sends, mu := newSummaryTestServers(t, "私聊纪要", false, nil)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
		mgr.summaryPollEvery = 10 * time.Millisecond

		bot := store.BotConfig{
			ID:          "bot1",
			Name:        "Bot1",
			OwnerOpenID: "ou_owner_only",
		}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
		rec := store.MeetingRecord{ID: "mt_dmonly", BotID: "bot1", MeetingID: "vc_sum_group_1", Topic: "个人会议"}
		sum, err := mgr.generateAndDeliverSummary(rec, bot, client, []string{"Alice: hello"}, newParticipantDirectory(), "")
		if err != nil || sum != "私聊纪要" {
			t.Fatalf("generateAndDeliverSummary failed: sum=%q err=%v", sum, err)
		}
		mu.Lock()
		got := append([]capturedSend(nil), (*sends)...)
		mu.Unlock()
		if len(got) != 1 || got[0].ReceiveIDType != "open_id" || got[0].ReceiveID != "ou_owner_only" {
			t.Fatalf("expected single owner DM send, got %+v", got)
		}
	})
}

func TestRecoverActiveMeetingsPreservesSummaryChatIDAcrossRestartAndStaleConvergence(t *testing.T) {
	t.Run("resumed active meeting preserves SummaryChatID", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		rec := store.MeetingRecord{
			ID:            "mt_rec_group_1",
			BotID:         "bot1",
			MeetingID:     "vc_rec_group_1",
			MeetingNo:     "555666777",
			Topic:         "重启恢复群发测试",
			Status:        "active",
			SummaryChatID: "oc_recovered_origin_group",
			JoinedAt:      now.Add(-15 * time.Minute),
			LinesCount:    1,
		}
		if err := st.SaveMeeting(rec); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
			Speaker:       "张三",
			SpeakerOpenID: "ou_zhangsan",
			Text:          "重启前的发言",
			At:            now.Add(-10 * time.Minute),
			EventID:       "ev_pre_1",
		}); err != nil {
			t.Fatal(err)
		}

		st2, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}

		var (
			mu    sync.Mutex
			sends []capturedSend
		)
		fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			case r.URL.Path == "/open-apis/vc/v1/bots/events":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 131006, "msg": "meeting has ended"})
			case r.URL.Path == "/open-apis/vc/v1/bots/leave":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
				var body struct {
					ReceiveID string `json:"receive_id"`
					MsgType   string `json:"msg_type"`
					Content   string `json:"content"`
					UUID      string `json:"uuid"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				sends = append(sends, capturedSend{
					ReceiveIDType: r.URL.Query().Get("receive_id_type"),
					ReceiveID:     body.ReceiveID,
					MsgType:       body.MsgType,
					Content:       body.Content,
					UUID:          body.UUID,
				})
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_1"}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
			}
		}))
		defer fakeFeishu.Close()

		fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-rec-1"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{"role": "assistant", "kind": "text", "text": "恢复后纪要：@张三 跟进"}},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer fakeHub.Close()

		mgr := NewManager(st2, hub.New(fakeHub.URL, "tok"), nil)
		mgr.now = func() time.Time { return now }
		mgr.pollInterval = 15 * time.Millisecond
		mgr.summaryPollEvery = 10 * time.Millisecond

		bot := store.BotConfig{
			ID:          "bot1",
			Name:        "Bot1",
			Enabled:     true,
			AppID:       "cli_1",
			AppSecret:   "sec_1",
			OwnerOpenID: "ou_owner_1",
		}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
		if resumed := mgr.RecoverActiveMeetings(context.Background(), []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
			t.Fatalf("expected 1 resumed meeting, got %d", resumed)
		}

		deadline := time.Now().Add(3 * time.Second)
		var final store.MeetingRecord
		for time.Now().Before(deadline) {
			if m, ok := st2.FindMeeting("bot1", rec.ID); ok && m.Status == "ended" && m.Summary != "" {
				final = m
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if final.Status != "ended" || final.SummaryChatID != "oc_recovered_origin_group" {
			t.Fatalf("expected recovered record to keep SummaryChatID, got %+v", final)
		}
		mu.Lock()
		got := append([]capturedSend(nil), sends...)
		mu.Unlock()
		if len(got) != 1 || got[0].ReceiveIDType != "chat_id" || got[0].ReceiveID != "oc_recovered_origin_group" || !strings.Contains(got[0].Content, "<at id=ou_zhangsan></at>") {
			t.Fatalf("expected recovered summary delivered to origin group with <at>, got %+v", got)
		}
	})

	t.Run("expired stale meeting convergence preserves SummaryChatID", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)
		rec := store.MeetingRecord{
			ID:            "mt_stale_group_1",
			BotID:         "bot1",
			MeetingID:     "vc_stale_group_1",
			MeetingNo:     "777888999",
			Topic:         "超时收敛群发测试",
			Status:        "active",
			SummaryChatID: "oc_stale_origin_group",
			JoinedAt:      now.Add(-25 * time.Hour),
			LinesCount:    1,
		}
		if err := st.SaveMeeting(rec); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
			Speaker:       "张三",
			SpeakerOpenID: "ou_zhangsan",
			Text:          "记录内容",
			At:            now.Add(-24 * time.Hour),
			EventID:       "ev_stale_1",
		}); err != nil {
			t.Fatal(err)
		}

		fakeFeishu, fakeHub, sends, mu := newSummaryTestServers(t, "超时收敛纪要：@张三 确认", false, nil)
		mgr := NewManager(st, hub.New(fakeHub.URL, "tok"), nil)
		mgr.now = func() time.Time { return now }
		mgr.summaryPollEvery = 10 * time.Millisecond

		bot := store.BotConfig{
			ID:          "bot1",
			Name:        "Bot1",
			Enabled:     true,
			AppID:       "cli_1",
			AppSecret:   "sec_1",
			OwnerOpenID: "ou_owner_1",
		}
		client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
		if resumed := mgr.RecoverActiveMeetings(context.Background(), []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 0 {
			t.Fatalf("expected 0 resumed meetings for expired record, got %d", resumed)
		}

		final, ok := st.FindMeeting("bot1", rec.ID)
		if !ok || final.Status != "ended" || final.SummaryChatID != "oc_stale_origin_group" {
			t.Fatalf("expected stale converged record to keep SummaryChatID, got ok=%v rec=%+v", ok, final)
		}
		mu.Lock()
		got := append([]capturedSend(nil), (*sends)...)
		mu.Unlock()
		if len(got) != 1 || got[0].ReceiveIDType != "chat_id" || got[0].ReceiveID != "oc_stale_origin_group" {
			t.Fatalf("expected stale convergence summary delivered to origin group, got %+v", got)
		}
	})
}

func TestSummaryDeliverySanitizesSecretsAndLocalPathsForGroup(t *testing.T) {
	rawSummary := "结论：\n- @张三 检查配置 api_key=supersecretvalue12345 和 sk-abcdefghijklmnopqrstuv\n- 日志位于 /Users/dev/work/app.log"
	fakeFeishu, fakeHub, sends, mu := newSummaryTestServers(t, rawSummary, false, nil)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
	mgr.summaryPollEvery = 10 * time.Millisecond

	bot := store.BotConfig{
		ID:          "bot1",
		Name:        "Bot1",
		OwnerOpenID: "ou_owner_1",
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)
	dir := newParticipantDirectory()
	dir.record("张三", "ou_zhangsan", "")

	rec := store.MeetingRecord{
		ID:            "mt_san_1",
		BotID:         "bot1",
		MeetingID:     "vc_sum_group_1",
		Topic:         "排查 /home/ops/config.yaml",
		SummaryChatID: "oc_shared_group_01",
	}
	sum, err := mgr.generateAndDeliverSummary(rec, bot, client, []string{"张三: 查一下配置"}, dir, "")
	if err != nil || sum != rawSummary {
		t.Fatalf("generateAndDeliverSummary failed: sum=%q err=%v", sum, err)
	}

	mu.Lock()
	got := append([]capturedSend(nil), (*sends)...)
	mu.Unlock()
	if len(got) != 1 || got[0].ReceiveIDType != "chat_id" || got[0].ReceiveID != "oc_shared_group_01" {
		t.Fatalf("expected 1 group send, got %+v", got)
	}
	content := got[0].Content
	for _, leaked := range []string{"supersecretvalue12345", "sk-abcdefghijklmnopqrstuv", "/Users/dev/work/app.log", "/home/ops/config.yaml"} {
		if strings.Contains(content, leaked) {
			t.Fatalf("group summary card leaked %q: %s", leaked, content)
		}
	}
	if !strings.Contains(content, "[REDACTED]") || !strings.Contains(content, "[local-path]") {
		t.Fatalf("expected redaction markers in group summary card, got: %s", content)
	}
	if !strings.Contains(content, "<at id=ou_zhangsan></at>") {
		t.Fatalf("expected native <at> mention preserved after sanitization, got: %s", content)
	}
}

func TestConcurrentInFlightJoinPreservesBackfilledSummaryChatID(t *testing.T) {
	joinStarted := make(chan struct{})
	releaseJoin := make(chan struct{})

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_conc", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			close(joinStarted)
			<-releaseJoin
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_conc_1"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeFeishu.Close()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, nil, nil)
	mgr.pollInterval = time.Hour

	bot1 := store.BotConfig{
		ID:        "bot1",
		Name:      "Bot1",
		Enabled:   true,
		AppID:     "cli_1",
		AppSecret: "sec_1",
		Meeting:   store.MeetingConfig{AutoJoin: true},
	}
	bot2 := store.BotConfig{
		ID:        "bot2",
		Name:      "Bot2",
		Enabled:   true,
		AppID:     "cli_2",
		AppSecret: "sec_2",
		Meeting:   store.MeetingConfig{AutoJoin: true},
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

	// Start first join without summary_chat_id; block inside BotJoinMeeting.
	firstDone := make(chan ExternalAutoJoinResult, 1)
	go func() {
		firstDone <- mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
			MeetingNo: "444555666",
			Topic:     "并发入会测试",
			EventKey:  "ev-conc-1",
		}, []store.BotConfig{bot1, bot2}, func(store.BotConfig) *feishu.Client { return client })
	}()

	<-joinStarted

	// While join #1 is still in flight (holding joiningByMeeting / joiningByBot),
	// a second request arrives for the same meeting carrying summary_chat_id.
	secondRes := mgr.AutoJoinExternal(context.Background(), ExternalAutoJoinRequest{
		MeetingNo:     "444555666",
		Topic:         "并发入会测试",
		EventKey:      "ev-conc-2",
		SummaryChatID: "oc_inflight_origin_group",
	}, []store.BotConfig{bot1, bot2}, func(store.BotConfig) *feishu.Client { return client })
	if secondRes.Joined || secondRes.Status != "already_joined" {
		t.Fatalf("expected second overlapping request to report already_joined, got %+v", secondRes)
	}

	// A third overlapping request with another summary_chat_id must not overwrite the first recorded value.
	_, _ = mgr.JoinByNumberWithOptions(context.Background(), bot1, client, "444555666", "", "并发入会测试", JoinOptions{
		SummaryChatID: "oc_later_other_group",
	})

	// Unblock join #1 and verify it completes with the backfilled SummaryChatID persisted.
	close(releaseJoin)
	firstRes := <-firstDone
	if !firstRes.Joined || firstRes.Meeting == nil || firstRes.Meeting.SummaryChatID != "oc_inflight_origin_group" {
		t.Fatalf("expected first join to inherit backfilled SummaryChatID, got %+v", firstRes)
	}

	reloadedStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	persisted, ok := reloadedStore.FindMeeting("bot1", firstRes.Meeting.ID)
	if !ok || persisted.SummaryChatID != "oc_inflight_origin_group" {
		t.Fatalf("expected backfilled SummaryChatID persisted on disk, got ok=%v rec=%+v", ok, persisted)
	}

	_ = mgr.Leave(context.Background(), "bot1", firstRes.Meeting.ID)
	time.Sleep(30 * time.Millisecond)
}
