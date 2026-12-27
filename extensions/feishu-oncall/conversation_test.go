package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type testMainAgentHub struct {
	mu      sync.Mutex
	events  []wire.AssistantEventParams
	errOnce error
}

func (h *testMainAgentHub) AssistantEvent(_ context.Context, p wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, p)
	err := h.errOnce
	h.errOnce = nil
	return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, err
}

func (h *testMainAgentHub) snapshot() []wire.AssistantEventParams {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]wire.AssistantEventParams, len(h.events))
	copy(out, h.events)
	return out
}

func (h *testMainAgentHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.events)
}

func TestMainAgentEventSenderClearsConversationIDAndSkipsLegacyTables(t *testing.T) {
	// 1. Manifest permissions.hub must only request assistant.events (assistant.ask removed).
	var m struct {
		Version     string `json:"version"`
		Permissions struct {
			Hub []string `json:"hub"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.Version == "" || string(m.Version) != program().Version {
		t.Fatalf("program and packaged manifest versions must match, got %q", m.Version)
	}
	if len(m.Permissions.Hub) != 1 || m.Permissions.Hub[0] != "assistant.events" {
		t.Fatalf("expected permissions.hub=[\"assistant.events\"], got %v", m.Permissions.Hub)
	}

	// 2. New stores omit inactive tables. Upgrades leave existing rows alone.
	path := filepath.Join(t.TempDir(), "oncall.db")
	store, err := openOncallStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tables := []string{"oncall_conversations", "oncall_run_conversations"}
	for _, tbl := range tables {
		var count int
		if err := store.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", tbl).Scan(&count); err != nil || count != 0 {
			t.Fatalf("unexpected table %s: count=%d err=%v", tbl, count, err)
		}
		if _, err := store.db.Exec("CREATE TABLE " + tbl + "(sample INTEGER); INSERT INTO " + tbl + " VALUES(42)"); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openOncallStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, tbl := range tables {
		var sample int
		if err := reopened.db.QueryRow("SELECT sample FROM " + tbl).Scan(&sample); err != nil || sample != 42 {
			t.Fatalf("lost existing data in %s: %v", tbl, err)
		}
	}

	// 3. mainAgentEventSender always clears ConversationID, defaults Replace to false when
	// unspecified, and respects an explicit caller-provided Replace value.
	hub := &testMainAgentHub{}
	sender := newMainAgentEventSender(hub)
	_, err = sender.sendEvent(context.Background(), conversationTarget{chatID: "oc_demo", threadID: "omt_a", runID: "rrun_1"}, wire.AssistantEventParams{
		Key:            "test-key-default",
		Title:          "测试默认 Replace",
		Body:           "body",
		ConversationID: wire.AssistantConversationID("should-be-cleared"),
	})
	if err != nil {
		t.Fatalf("sendEvent default replace: %v", err)
	}
	_, err = sender.sendEvent(context.Background(), conversationTarget{chatID: "oc_demo", threadID: "omt_a", runID: "rrun_2"}, wire.AssistantEventParams{
		Key:            "test-key-replace-true",
		Title:          "测试显式 ReplaceTrue",
		Body:           "body",
		ConversationID: wire.AssistantConversationID("should-also-be-cleared"),
		Replace:        wire.AssistantEventReplaceTrue,
	})
	if err != nil {
		t.Fatalf("sendEvent explicit replace true: %v", err)
	}
	evs := hub.snapshot()
	if len(evs) != 2 {
		t.Fatalf("expected 2 events, got %d", len(evs))
	}
	if evs[0].ConversationID != "" || evs[0].Replace != wire.AssistantEventReplaceFalse {
		t.Fatalf("expected empty ConversationID and default Replace=false, got %+v", evs[0])
	}
	if evs[1].ConversationID != "" || evs[1].Replace != wire.AssistantEventReplaceTrue {
		t.Fatalf("expected empty ConversationID and respected Replace=true, got %+v", evs[1])
	}

	// buildCompletionReminderEvent explicitly sets Replace=true for same-key deduplication.
	remDirect := buildCompletionReminderEvent(activeInvestigatingCase{
		CaseID:            "rcase_demo",
		CaseSeq:           7,
		ChatName:          "演示群",
		RunID:             "rrun_7",
		PersonaTodoID:     "todo_7",
		PersonaSessionID:  "sess_7",
		AgyConversationID: "conv_7",
	}, 180, 1, 2)
	if remDirect.Replace != wire.AssistantEventReplaceTrue {
		t.Fatalf("expected buildCompletionReminderEvent Replace=true, got %v", remDirect.Replace)
	}

	// Nil hub fails cleanly.
	if _, err := newMainAgentEventSender(nil).sendEvent(context.Background(), conversationTarget{}, wire.AssistantEventParams{}); err == nil {
		t.Fatal("expected error for nil hub")
	}
}

// route directly to Main Agent with ConversationID == "" (Replace == false for mentions/jobs

// existing_persona_todo_id / existing_persona_session_id.
func TestAllThreeEventTypesRouteDirectlyToMainAgent(t *testing.T) {
	hub := &testMainAgentHub{}
	sender := newMainAgentEventSender(hub)

	dbPath := setupTempArchiveDB(t, `
INSERT INTO chats VALUES ('oc_demo_main', '排查测试群', 2);
INSERT INTO messages (id, msg_id, chat_id, chat_name, chat_type, sender_id, sender_name, msg_type, msg_type_name, content, content_data, create_time)
VALUES (10, 'hist_1', 'oc_demo_main', '排查测试群', 2, '1000000000000000002', '李四', 4, 'TEXT', '旧消息', '{}', 1797820000);
`)
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	cfg.AppID = "cli_demo"
	cfg.GroupMessagesOnly = true
	cfg.ArchiveDBPath = dbPath
	cfg.MentionPolicyPath = filepath.Join(filepath.Dir(dbPath), "missing.json")
	cfg.OwnerNumericID = "1000000000000000001"
	cfg.OwnerOpenID = "ou_demo_owner"

	feishu := &fakeFeishuBridge{
		chatInfos: map[string]*feishuChatInfo{
			"oc_demo_main": {ChatID: "oc_demo_main", Name: "排查测试群", ZhName: "排查测试群", MemberCount: 8},
		},
		chatBots: map[string][]feishuChatBot{"oc_demo_main": {}},
		chatMessages: map[string][]feishuChatMessage{
			"oc_demo_main": {
				{
					ChatID: "oc_demo_main", MessageID: "om_mention_1", ThreadID: "omt_m1",
					Content: "@张三 麻烦排查接口超时", CreateTime: "2026-12-23 10:00",
					Sender: feishuSender{ID: "ou_demo_user_2", Name: "李四"}, Mentions: []feishuMention{{ID: cfg.OwnerOpenID, Name: "张三"}},
				},
			},
		},
	}

	watcher := newMentionWatcher(cfg, newMentionPolicyLoader(cfg.MentionPolicyPath), newSQLitePyReader(), feishu, sender)
	if err := watcher.pollOnce(context.Background()); err != nil {
		t.Fatalf("watcher watermark poll: %v", err)
	}
	time.Sleep(15 * time.Millisecond)
	appendTempArchiveSQL(t, dbPath, `
INSERT INTO messages (id, msg_id, chat_id, chat_name, chat_type, sender_id, sender_name, msg_type, msg_type_name, content, content_data, create_time)
VALUES (11, 'om_mention_1', 'oc_demo_main', '排查测试群', 2, '1000000000000000002', '李四', 4, 'TEXT', '@张三 麻烦排查接口超时', '{"_archive_mention_ids":["1000000000000000001"]}', 1797823600);
`)
	if err := watcher.pollOnce(context.Background()); err != nil {
		t.Fatalf("watcher live poll: %v", err)
	}
	if hub.count() != 1 {
		t.Fatalf("expected 1 mention event, got %d", hub.count())
	}
	mentionEv := hub.snapshot()[0]
	if !strings.HasPrefix(mentionEv.Title, "[群聊@我]") || mentionEv.ConversationID != "" || mentionEv.Replace != wire.AssistantEventReplaceFalse {
		t.Fatalf("unexpected mention event: %+v", mentionEv)
	}

	store, err := openOncallStore(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var cards atomic.Int32
	bot := newFeishuBot(store, cfg, sender)
	bot.disableConsumers = true
	bot.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_demo", "omt_topic_1"), nil
		}
		if method == "POST" {
			return map[string]any{"message_id": fmt.Sprintf("om_card_%d", cards.Add(1))}, nil
		}
		if strings.HasPrefix(path, "/open-apis/im/v1/chats/") && strings.HasSuffix(path, "/members") {
			return map[string]any{"has_more": false, "items": []any{map[string]any{"member_id": "ou_demo", "name": "王五"}}}, nil
		}
		return map[string]any{"name": "演示群", "chat_mode": "group"}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bot.Start(ctx)
	defer bot.Stop()

	msg1 := map[string]any{
		"chat_type": "group", "chat_id": "oc_demo", "message_id": "om_job_1", "thread_id": "omt_topic_1",
		"sender_type": "user", "sender_id": "ou_demo", "content": "@_user_1 缓存异常", "message_type": "text",
		"mentions": []any{map[string]any{"id": cfg.AppID, "key": "@_user_1", "name": "诊断助手"}},
	}
	if err := bot.HandleMessageEvent(ctx, msg1); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return hub.count() == 2 && bot.Status().ActiveRuns == 0 })

	trigEv1 := hub.snapshot()[1]
	if !strings.HasPrefix(trigEv1.Title, "[诊断助手触发]") || !strings.Contains(trigEv1.Title, "王五") || trigEv1.ConversationID != "" || trigEv1.Replace != wire.AssistantEventReplaceFalse {
		t.Fatalf("unexpected first trigger event: %+v", trigEv1)
	}
	if !strings.Contains(trigEv1.Body, "- matched_case: (无)") || !strings.Contains(trigEv1.Body, "- sender_name: 王五") {
		t.Fatalf("expected unmatched trigger event with sender_name, got:\n%s", trigEv1.Body)
	}
	if n, _, _ := store.CountCases(); n != 0 {
		t.Fatalf("Entry B must NOT preemptively create a Case, got %d", n)
	}

	// Main Agent dispatches the Case (with same message_id om_job_1 -> NOT deduped!) and binds persona todo/session.
	skipEv := true
	disp1, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		ChatName:         "演示群",
		ThreadID:         "omt_topic_1",
		MessageID:        "om_job_1",
		SenderName:       "王五",
		Text:             "缓存异常",
		SkipPersonaEvent: &skipEv,
	})
	if err != nil || !disp1.Accepted || disp1.Deduped {
		t.Fatalf("Main Agent dispatch failed: %+v err=%v", disp1, err)
	}
	if _, err := bot.BindPersonaSession(disp1.CaseID, bindSessionInput{
		RunID:             disp1.RunID,
		PersonaTodoID:     "todo_case_1",
		PersonaSessionID:  "sess_case_1",
		AgyConversationID: "conv_case_1",
	}); err != nil {
		t.Fatalf("BindPersonaSession: %v", err)
	}
	finishDispatched(t, bot)

	msg2 := map[string]any{
		"chat_type": "group", "chat_id": "oc_demo", "message_id": "om_job_2", "thread_id": "omt_topic_1",
		"sender_type": "user", "sender_id": "ou_demo", "content": "@_user_1 补充一个新 logid", "message_type": "text",
		"mentions": []any{map[string]any{"id": cfg.AppID, "key": "@_user_1", "name": "诊断助手"}},
	}
	if err := bot.HandleMessageEvent(ctx, msg2); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return hub.count() == 3 && bot.Status().ActiveRuns == 0 })

	trigEv2 := hub.snapshot()[2]
	if !strings.HasPrefix(trigEv2.Title, "[诊断助手触发]") || trigEv2.ConversationID != "" || trigEv2.Replace != wire.AssistantEventReplaceFalse {
		t.Fatalf("follow-up trigger event must route to Main Agent: %+v", trigEv2)
	}
	if !strings.Contains(trigEv2.Body, "- persona_todo_id: todo_case_1") || !strings.Contains(trigEv2.Body, "- persona_session_id: sess_case_1") {
		t.Fatalf("expected matched_case persona_* ids on follow-up trigger, got:\n%s", trigEv2.Body)
	}

	skipFalse := false
	disp2, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		ChatName:         "演示群",
		ThreadID:         "omt_topic_1",
		MessageID:        "om_job_2",
		SenderName:       "王五",
		Text:             "补充一个新 logid",
		SkipPersonaEvent: &skipFalse,
	})
	if err != nil || !disp2.Accepted || !disp2.IsFollowup {
		t.Fatalf("follow-up dispatch failed: %+v err=%v", disp2, err)
	}
	if hub.count() != 4 {
		t.Fatalf("expected 4 events after job dispatch, got %d", hub.count())
	}
	jobEv := hub.snapshot()[3]
	if !strings.HasPrefix(jobEv.Title, "[诊断助手接单]") || !strings.Contains(jobEv.Body, "- existing_persona_todo_id: todo_case_1") {
		t.Fatalf("unexpected job event: %+v", jobEv)
	}

	activeRuns2, err := store.ListActiveInvestigatingCases()
	if err != nil || len(activeRuns2) != 1 {
		t.Fatalf("expected 1 active run for reminder, got %+v err=%v", activeRuns2, err)
	}
	syncer := newProgressSyncer(cfg, store, bot, sender)
	syncer.maybeSendCompletionReminder(ctx, activeRuns2[0], time.Now().Add(-10*time.Minute))
	if hub.count() != 5 {
		t.Fatalf("expected 5 total events (mention + 2 triggers + job + reminder), got %d", hub.count())
	}
	remEv := hub.snapshot()[4]
	if !strings.HasPrefix(remEv.Title, "[诊断助手待收口提醒]") || remEv.ConversationID != "" || remEv.Replace != wire.AssistantEventReplaceTrue {
		t.Fatalf("unexpected reminder event: %+v", remEv)
	}

	// Double-check every single delivered event targeted Main Agent (empty ConversationID)
	// and carried the expected Replace semantics.
	wantReplace := []wire.AssistantEventReplace{
		wire.AssistantEventReplaceFalse,
		wire.AssistantEventReplaceFalse,
		wire.AssistantEventReplaceFalse,
		wire.AssistantEventReplaceFalse,
		wire.AssistantEventReplaceTrue,
	}
	for i, ev := range hub.snapshot() {
		if ev.ConversationID != "" {
			t.Fatalf("event %d routed to non-main conversation %q", i, ev.ConversationID)
		}
		if ev.Replace != wantReplace[i] {
			t.Fatalf("event %d had Replace=%v, want %v", i, ev.Replace, wantReplace[i])
		}
	}
}
