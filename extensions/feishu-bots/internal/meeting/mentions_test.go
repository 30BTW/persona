package meeting

import (
	"context"
	"encoding/json"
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

func TestSummaryCardMentionsEndToEndAndStateReadability(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	rawSummary := strings.Join([]string{
		"## 行动项",
		"- @张三：推进网关超时修复",
		"- @李四、@王五 与 @刘森甲 评估灰度方案，@刘森 协助回归",
		"- @赵六（静默参会人）补充监控看板",
		"- @重名同学 确认排期",
		"- @未知同学 留作待认领",
		"- @黑客 校验非法 open_id",
		"- @BotSelf 不应渲染机器人自己",
		"行内代码 `@张三` 不应替换。",
		"```bash",
		"echo '@张三 @赵六'",
		"```",
	}, "\n")

	var (
		mu             sync.Mutex
		sentCardJSON   string
		sentMsgType    string
		sentReceiveID  string
		participantHit bool
	)

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_e2e", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_mentions_1"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case r.URL.Path == "/open-apis/vc/v1/meetings/vc_mentions_1":
			mu.Lock()
			participantHit = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"meeting": map[string]any{
						"id": "vc_mentions_1",
						"participants": []any{
							// Silent attendee who never spoke in captions.
							map[string]any{"id": "ou_zhaoliu", "user_name": "赵六", "user_type": 1},
							// Duplicate name with a different open_id than caption speaker -> ambiguous.
							map[string]any{"id": "ou_dup_2", "user_name": "重名同学", "user_type": 1},
							// Bot itself in participants list -> ignored.
							map[string]any{"id": "ou_bot_self", "user_name": "BotSelf", "sender_type": "bot"},
						},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			var body struct {
				ReceiveID string `json:"receive_id"`
				MsgType   string `json:"msg_type"`
				Content   string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sentReceiveID = body.ReceiveID
			sentMsgType = body.MsgType
			sentCardJSON = body.Content
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_card_1"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeFeishu.Close()

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-mentions-1"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"role": "assistant", "kind": "text", "text": rawSummary},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeHub.Close()

	hc := hub.New(fakeHub.URL, "hub-tok")
	mgr := NewManager(st, hc, nil)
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
		Meeting:     store.MeetingConfig{AcceptInvites: true},
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

	rec, err := mgr.JoinByInvite(context.Background(), bot, client, feishu.MeetingInvitedEvent{
		CallID:      "call_1",
		MeetingID:   "vc_mentions_1",
		MeetingNo:   "123456789",
		Topic:       "评审会",
		InviterName: "王五",
		Inviter: struct {
			OpenID string `json:"open_id"`
		}{OpenID: "ou_owner_1"},
	})
	if err != nil {
		t.Fatalf("JoinByInvite failed: %v", err)
	}

	// 1. Caption speakers (including prefix names, duplicate-name #1, invalid open_id).
	mgr.OnMeetingActivity("bot1", "ou_bot_self", "BotSelf", feishu.MeetingActivityEvent{
		EventID:       "ev_1",
		MeetingID:     "vc_mentions_1",
		SpeakerName:   "张三",
		SpeakerOpenID: "ou_zhangsan",
		Text:          "我来跟进网关超时问题",
	})
	mgr.OnMeetingActivity("bot1", "ou_bot_self", "BotSelf", feishu.MeetingActivityEvent{
		EventID:       "ev_2",
		MeetingID:     "vc_mentions_1",
		SpeakerName:   "刘森甲",
		SpeakerOpenID: "ou_liusenjia",
		Text:          "灰度方案我来评估",
	})
	mgr.OnMeetingActivity("bot1", "ou_bot_self", "BotSelf", feishu.MeetingActivityEvent{
		EventID:       "ev_3",
		MeetingID:     "vc_mentions_1",
		SpeakerName:   "刘森",
		SpeakerOpenID: "ou_liusen",
		Text:          "我可以协助回归",
	})
	mgr.OnMeetingActivity("bot1", "ou_bot_self", "BotSelf", feishu.MeetingActivityEvent{
		EventID:       "ev_4",
		MeetingID:     "vc_mentions_1",
		SpeakerName:   "重名同学",
		SpeakerOpenID: "ou_dup_1",
		Text:          "排期我再确认一下",
	})
	mgr.OnMeetingActivity("bot1", "ou_bot_self", "BotSelf", feishu.MeetingActivityEvent{
		EventID:       "ev_5",
		MeetingID:     "vc_mentions_1",
		SpeakerName:   "黑客",
		SpeakerOpenID: "ou_bad><script>",
		Text:          "尝试注入非法 open_id",
	})
	// 2. Chat message carrying mentions for a user who did not speak as caption speaker (李四) + bot mention.
	mgr.OnMeetingActivity("bot1", "ou_bot_self", "BotSelf", feishu.MeetingActivityEvent{
		EventID:       "ev_6",
		MeetingID:     "vc_mentions_1",
		SpeakerName:   "张三",
		SpeakerOpenID: "ou_zhangsan",
		IsChat:        true,
		Text:          "@_user_1 @_user_2 同步一下",
		Mentions: []feishu.MeetingMention{
			{Key: "@_user_1", Name: "李四", OpenID: "ou_lisi"},
			{Key: "@_user_2", Name: "BotSelf", OpenID: "ou_bot_self"},
		},
	})

	// End meeting and wait for summary generation + delivery.
	mgr.OnMeetingEnded("vc_mentions_1")

	deadline := time.Now().Add(3 * time.Second)
	var final store.MeetingRecord
	for time.Now().Before(deadline) {
		if m, ok := st.FindMeeting("bot1", rec.ID); ok && m.Status == "ended" && m.Summary != "" {
			final = m
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final.Status != "ended" || final.Summary == "" {
		t.Fatalf("expected meeting to finalize with summary, got %+v", final)
	}
	if final.Error != "" {
		t.Fatalf("unexpected final.Error: %q", final.Error)
	}

	// Verify persisted transcript stores valid speaker_open_id and drops invalid open_id.
	persisted, err := st.LoadAllMeetingTranscript(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted) != 6 {
		t.Fatalf("expected 6 persisted transcript entries, got %d", len(persisted))
	}
	if persisted[0].Speaker != "张三" || persisted[0].SpeakerOpenID != "ou_zhangsan" {
		t.Fatalf("expected persisted speaker_open_id ou_zhangsan, got %+v", persisted[0])
	}
	if persisted[4].Speaker != "黑客" || persisted[4].SpeakerOpenID != "" {
		t.Fatalf("expected invalid speaker_open_id to be filtered out, got %+v", persisted[4])
	}

	// Verify state.json preserves human-readable @Name summary without raw <at> tags.
	if final.Summary != rawSummary {
		t.Fatalf("state.json Summary must preserve readable @Name text:\ngot:  %q\nwant: %q", final.Summary, rawSummary)
	}
	if strings.Contains(final.Summary, "<at id=") {
		t.Fatalf("state.json Summary must not contain raw <at> tags: %s", final.Summary)
	}

	// Verify outbound Feishu Card 2.0 payload renders native <at id=ou_xxx></at> tags.
	mu.Lock()
	gotHit := participantHit
	gotReceiveID := sentReceiveID
	gotMsgType := sentMsgType
	gotCard := sentCardJSON
	mu.Unlock()

	if !gotHit {
		t.Fatal("expected best-effort GetMeetingParticipants to be called")
	}
	if gotReceiveID != "ou_owner_1" || gotMsgType != "interactive" {
		t.Fatalf("unexpected message delivery: receive_id=%q msg_type=%q", gotReceiveID, gotMsgType)
	}

	var parsedCard struct {
		Schema string `json:"schema"`
		Body   struct {
			Elements []struct {
				Tag     string `json:"tag"`
				Content string `json:"content"`
			} `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(gotCard), &parsedCard); err != nil {
		t.Fatalf("unmarshal sent card JSON: %v (raw=%s)", err, gotCard)
	}
	if parsedCard.Schema != "2.0" || len(parsedCard.Body.Elements) == 0 {
		t.Fatalf("unexpected card structure: %+v", parsedCard)
	}
	cardContent := parsedCard.Body.Elements[0].Content
	wantCardContent := strings.Join([]string{
		"## 行动项",
		"- <at id=ou_zhangsan></at>：推进网关超时修复",
		"- <at id=ou_lisi></at>、<at id=ou_owner_1></at> 与 <at id=ou_liusenjia></at> 评估灰度方案，<at id=ou_liusen></at> 协助回归",
		"- <at id=ou_zhaoliu></at>（静默参会人）补充监控看板",
		"- @重名同学 确认排期",
		"- @未知同学 留作待认领",
		"- @黑客 校验非法 open_id",
		"- @BotSelf 不应渲染机器人自己",
		"行内代码 `@张三` 不应替换。",
		"```bash",
		"echo '@张三 @赵六'",
		"```",
	}, "\n")
	if cardContent != wantCardContent {
		t.Fatalf("rendered card markdown mismatch:\ngot:\n%s\n\nwant:\n%s", cardContent, wantCardContent)
	}
	if !strings.Contains(gotCard, `<at id=ou_zhangsan></at>`) || !strings.Contains(gotCard, `<at id=ou_zhaoliu></at>`) {
		t.Fatalf("expected raw Card 2.0 JSON to contain unescaped <at id=ou_xxx></at>, got: %s", gotCard)
	}
}

func TestRecoverActiveMeetingsRebuildsSpeakerOpenIDMapAndDegradesOnParticipantLookupFailure(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	rec := store.MeetingRecord{
		ID:         "mt_rec_mentions",
		BotID:      "bot1",
		MeetingID:  "vc_rec_mentions",
		MeetingNo:  "987654321",
		Topic:      "重启恢复验证",
		Status:     "active",
		JoinedAt:   now.Add(-20 * time.Minute),
		LinesCount: 2,
	}
	if err := st.SaveMeeting(rec); err != nil {
		t.Fatal(err)
	}
	// Pre-persist transcript entries before simulated restart: one with valid open_id + chat mention, one with invalid open_id.
	if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
		Speaker:       "张三",
		SpeakerOpenID: "ou_zhangsan_before_restart",
		Mentions: []store.TranscriptMention{
			{Name: "李四", OpenID: "ou_lisi_mentioned_before_restart"},
		},
		IsChat:  true,
		Text:    "重启前我提到了李四",
		At:      now.Add(-10 * time.Minute),
		EventID: "ev_pre_1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendMeetingTranscript(rec.ID, store.TranscriptEntry{
		Speaker:       "异常人",
		SpeakerOpenID: "bad_id",
		Text:          "非法 open_id",
		At:            now.Add(-9 * time.Minute),
		EventID:       "ev_pre_2",
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate restart with fresh store.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu           sync.Mutex
		sentCardJSON string
	)
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_r", "expire": 7200})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			// Immediately report meeting ended.
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 131006, "msg": "meeting has ended"})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case r.URL.Path == "/open-apis/vc/v1/meetings/vc_rec_mentions":
			// Simulate permission error / ended meeting lookup failure -> must degrade silently.
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991672, "msg": "no permission"})
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sentCardJSON = body.Content
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_card_r"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeFeishu.Close()

	summaryText := "结论：请 @张三 和 @李四 跟进，@异常人 忽略。"
	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "sum-r-1"})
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
	defer fakeHub.Close()

	hc := hub.New(fakeHub.URL, "hub-tok")
	mgr := NewManager(st2, hc, nil)
	mgr.now = func() time.Time { return now }
	mgr.pollInterval = 20 * time.Millisecond
	mgr.summaryPollEvery = 10 * time.Millisecond

	bot := store.BotConfig{
		ID:          "bot1",
		Name:        "Bot1",
		Enabled:     true,
		AppID:       "cli_1",
		AppSecret:   "sec_1",
		OwnerOpenID: "ou_owner_r",
	}
	client := feishu.NewClient("cli_1", "sec_1", "feishu").WithBaseURL(fakeFeishu.URL)

	resumed := mgr.RecoverActiveMeetings(context.Background(), []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client {
		return client
	})
	if resumed != 1 {
		t.Fatalf("RecoverActiveMeetings resumed = %d, want 1", resumed)
	}

	deadline := time.Now().Add(3 * time.Second)
	var final store.MeetingRecord
	for time.Now().Before(deadline) {
		if m, ok := st2.FindMeeting("bot1", rec.ID); ok && m.Status == "ended" && m.Summary != "" {
			final = m
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final.Status != "ended" || final.Summary != summaryText {
		t.Fatalf("unexpected final record: %+v", final)
	}
	if final.Error != "" {
		t.Fatalf("participant lookup failure must degrade silently without setting rec.Error, got %q", final.Error)
	}

	mu.Lock()
	gotCard := sentCardJSON
	mu.Unlock()
	if !strings.Contains(gotCard, `<at id=ou_zhangsan_before_restart></at>`) || !strings.Contains(gotCard, `<at id=ou_lisi_mentioned_before_restart></at>`) {
		t.Fatalf("expected restarted session to rebuild speaker and mention open_id map from JSONL, got card: %s", gotCard)
	}
	if !strings.Contains(gotCard, `@异常人`) || strings.Contains(gotCard, `bad_id`) {
		t.Fatalf("expected invalid speaker_open_id to remain plain @Name, got card: %s", gotCard)
	}
}
