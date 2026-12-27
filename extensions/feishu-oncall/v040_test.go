package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestOutwardAndReadOnlySocket(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.Version == "" || string(m.Version) != program().Version {
		t.Fatalf("program and packaged manifest versions must match, got %q", m.Version)
	}
	if len(m.Contributes.McpTools) != 12 {
		t.Fatalf("expected 12 mcp_tools, got %d", len(m.Contributes.McpTools))
	}
	if len(m.Contributes.McpServers) != 1 {
		t.Fatalf("expected 1 mcp_servers contribution, got %d", len(m.Contributes.McpServers))
	}
	srv := m.Contributes.McpServers[0]
	if string(srv.ID) != "feishu-oncall" || srv.Command != "feishu-oncall-mcp" {
		t.Fatalf("unexpected mcp_servers entry: %+v", srv)
	}
	if len(srv.Requires) != 1 || srv.Requires[0] != "feishu-oncall-mcp" {
		t.Fatalf("unexpected mcp_servers requires: %+v", srv.Requires)
	}
	if len(srv.Allow) != 2 {
		t.Fatalf("expected 2 local read-only tools in mcp_servers, got %d: %v", len(srv.Allow), srv.Allow)
	}
	allowSet := map[string]bool{}
	for _, name := range srv.Allow {
		allowSet[name] = true
	}
	wantWrite := map[string]bool{
		"feishuoncall_dispatch":            true,
		"feishuoncall_invite_and_dispatch": true,
		"feishuoncall_bind_session":        true,
		"feishuoncall_complete":            true,
		"feishuoncall_set_status":          true,
		"feishuoncall_reply":               true,
		"feishuoncall_policy_update":       true,
	}
	seen := map[string]bool{}
	for _, tool := range m.Contributes.McpTools {
		id := string(tool.ID)
		seen[id] = true
		if allowSet[id] != localReadTool(id) {
			t.Fatalf("tool %s missing from mcp_servers.allow", id)
		}
		if wantWrite[id] {
			if tool.Access != wire.MCPToolAccessWrite {
				t.Fatalf("tool %s: want access=write, got %q", id, tool.Access)
			}
			switch id {
			case "feishuoncall_dispatch", "feishuoncall_invite_and_dispatch", "feishuoncall_complete", "feishuoncall_reply":
				if tool.Sensitivity != "outward" || tool.Audience != "human_external" || len(tool.VisibleTextFields) < 2 {
					t.Fatalf("missing owner gate for %s", id)
				}
			default:
				if tool.Sensitivity != "normal" {
					t.Fatalf("tool %s: want sensitivity=normal, got %q", id, tool.Sensitivity)
				}
			}
		}
	}
	for _, id := range mcpToolIDs {
		if !seen[id] {
			t.Fatalf("missing tool %s in manifest", id)
		}
	}
}

func TestStoreLegacyMigrationAndSoulPreservation(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "oncall.db")

	// Create a legacy oncall_cases table without persona_todo_id / persona_session_id
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE oncall_cases (
			id TEXT PRIMARY KEY,
			seq INTEGER NOT NULL,
			chat_id TEXT NOT NULL,
			chat_name TEXT NOT NULL DEFAULT '',
			thread_id TEXT NOT NULL DEFAULT '',
			root_message_id TEXT NOT NULL DEFAULT '',
			trigger_type TEXT NOT NULL DEFAULT 'mention',
			title TEXT NOT NULL DEFAULT '',
			severity TEXT NOT NULL DEFAULT 'P1',
			status TEXT NOT NULL DEFAULT 'open',
			business_ids_json TEXT NOT NULL DEFAULT '[]',
			log_ids_json TEXT NOT NULL DEFAULT '[]',
			service TEXT NOT NULL DEFAULT 'demo.cache.service',
			region TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			root_cause TEXT NOT NULL DEFAULT '',
			recommended_action TEXT NOT NULL DEFAULT '',
			needs_code_change INTEGER NOT NULL DEFAULT 0,
			agy_conversation_id TEXT NOT NULL DEFAULT '',
			last_card_message_id TEXT NOT NULL DEFAULT '',
			correction_notes TEXT NOT NULL DEFAULT '',
			feedback_up INTEGER NOT NULL DEFAULT 0,
			feedback_down INTEGER NOT NULL DEFAULT 0,
			turn_count INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			closed_at INTEGER
		);
		INSERT INTO oncall_cases (id, seq, chat_id, title, created_at, updated_at)
		VALUES ('rcase_legacy_44', 44, 'oc_legacy', '历史案例44', 1700000000000, 1700000000000);
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	// Pre-populate a custom SOUL.md that MUST NEVER be overwritten
	soulPath := filepath.Join(dir, "memory", "SOUL.md")
	_ = os.MkdirAll(filepath.Dir(soulPath), 0o755)
	const customSoul = "# CUSTOM HOST SOUL DO NOT OVERWRITE\n"
	_ = os.WriteFile(soulPath, []byte(customSoul), 0o644)

	store, err := openOncallStore(dbPath)
	if err != nil {
		t.Fatalf("openOncallStore: %v", err)
	}
	defer store.Close()
	ensurePublicMemoryFiles(dir, store)

	// Verify SOUL.md was not touched
	gotSoul, _ := os.ReadFile(soulPath)
	if string(gotSoul) != customSoul {
		t.Fatalf("SOUL.md was overwritten! got %q", string(gotSoul))
	}

	c, err := store.GetCaseByRef("#44")
	if err != nil || c == nil || c.ID != "rcase_legacy_44" || c.Service != "demo.cache.service" {
		t.Fatalf("unexpected migrated case: %+v err=%v", c, err)
	}
	todo := "todo_123"
	sess := "sess_456"
	upd, err := store.UpdateCase(c.ID, casePatch{PersonaTodoID: &todo, PersonaSessionID: &sess})
	if err != nil || upd.PersonaTodoID != "todo_123" || upd.PersonaSessionID != "sess_456" {
		t.Fatalf("failed updating migrated columns: %+v err=%v", upd, err)
	}

	// New cases default service to empty string
	created, err := store.CreateCase(createCaseInput{ChatID: "oc_new", Title: "新案例", TriggerType: "mention"})
	if err != nil || created.Seq != 45 || created.Service != "" {
		t.Fatalf("unexpected created case: %+v err=%v", created, err)
	}
}

func TestCardsCollapsibleAndNaming(t *testing.T) {
	c := oncallCase{
		ID: "rcase_48", Seq: 48, Title: "缓存更新逻辑核查", Severity: "P1", Status: "open",
		Service: "", Region: "zone-a", FeedbackUp: 1,
	}

	running := buildLiveInvestigationCard(liveInvestigationCardInput{
		CaseSeq: 12, CaseTitle: "Demo 管理后台保存报错", Severity: "P1", State: "running",
		ElapsedSec: 75, LastHeartbeatSec: 5, CurrentAction: "正在查验接口日志…",
	})
	rawRunning, _ := json.Marshal(running)
	if !strings.Contains(string(rawRunning), "🔍 诊断助手正在排查 · 已耗时 1m15s") || strings.Contains(string(rawRunning), "缓存") {
		t.Fatalf("unexpected running card: %s", string(rawRunning))
	}

	md := strings.Join([]string{
		"@测试同学 你好！基于 `example-service` 源码核查如下。",
		"",
		"### 核心结论",
		"1. 读取缓存不触发刷新，保存时异步刷新。",
		"2. 生效范围仅 zone-a / zone-b。",
		"",
		"---",
		"",
		"### 一、缓存更新完整逻辑",
		"| 环节 | 接口 | 是否刷新 |",
		"| :--- | :--- | :--- |",
		"| 读取 | `GetItem` | 否 |",
		"| 保存 | `SaveItem` | 是（异步） |",
	}, "\n")

	summary, details := splitDiagnosisSummaryAndDetails(md, c)
	if !strings.Contains(summary, "### 核心结论") || strings.Contains(summary, "### 一、缓存更新完整逻辑") {
		t.Fatalf("unexpected summary: %q", summary)
	}
	if !strings.HasPrefix(details, "### 一、缓存更新完整逻辑") {
		t.Fatalf("unexpected details: %q", details)
	}

	card := buildDiagnosisCard(c, md, 9000)
	rawCard, _ := json.Marshal(card)
	sCard := string(rawCard)
	if !strings.Contains(sCard, `"tag":"collapsible_panel"`) || !strings.Contains(sCard, `"expanded":false`) || !strings.Contains(sCard, "📋 展开查看详细排查证据与明细") {
		t.Fatalf("expected default-collapsed collapsible_panel, got: %s", sCard)
	}
	if strings.Contains(sCard, "demo.cache.service") || strings.Contains(sCard, "· ·") {
		t.Fatalf("empty service must not emit demo.cache.service or double separator: %s", sCard)
	}

	// 3. Short reply stays flat (no collapsible_panel)
	shortMD := "已查实：本次 500 由测试环境临时重启导致，持续约 8 秒，现已恢复正常。"
	_, shortDetails := splitDiagnosisSummaryAndDetails(shortMD, c)
	if shortDetails != "" {
		t.Fatalf("short reply must stay flat, got details=%q", shortDetails)
	}

	// 4. Plain long text with root_cause uses root_cause summary & full details
	longPlain := "经逐层核查请求链路与下游日志，发现" + strings.Repeat("相关服务在高峰时段出现连接池等待队列堆积并触发超时降级。", 20)
	cWithRC := c
	cWithRC.RootCause = "连接池上限偏低导致高峰期超时"
	cWithRC.RecommendedAction = "将 max_open_conns 调至 120"
	s2, d2 := splitDiagnosisSummaryAndDetails(longPlain, cWithRC)
	if !strings.Contains(s2, "**核心结论**：连接池上限偏低") || d2 != longPlain {
		t.Fatalf("unexpected long plain split: summary=%q", s2)
	}

	// 5. Overly long summary (>900) clamped to <=650 runes
	var bullets []string
	bullets = append(bullets, "### 核心结论")
	for i := 1; i <= 12; i++ {
		bullets = append(bullets, fmt.Sprintf("- 结论要点 %d：%s", i, strings.Repeat("该模块在特定并发场景下出现状态覆盖与重试风暴问题。", 3)))
	}
	bullets = append(bullets, "", "### 详细证据", strings.Repeat("详细日志采样记录与追踪编号。", 10))
	s3, d3 := splitDiagnosisSummaryAndDetails(strings.Join(bullets, "\n"), c)
	if len([]rune(s3)) > 650 || !strings.Contains(d3, "结论要点 12：") {
		t.Fatalf("expected clamped summary <= 650 runes with overflow in details, got len=%d", len([]rune(s3)))
	}

	// 6. Code fence delimiters don't trigger false split
	fenceMD := "示例配置：\n```yaml\n---\n## heading\n| --- | --- |\n```"
	_, fenceDetails := splitDiagnosisSummaryAndDetails(fenceMD, c)
	if fenceDetails != "" {
		t.Fatalf("fenced delimiters must not split, got %q", fenceDetails)
	}
}

func TestFeishuBotDirectEventsCallbacksAndRestartFallback(t *testing.T) {
	dir := t.TempDir()
	store, err := openOncallStore(filepath.Join(dir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	topics := map[string]string{}
	var (
		mu         sync.Mutex
		sentCards  []map[string]any
		patchCount int
		failPatch  bool
		cardSeq    int
	)
	cfg := defaultExtConfig()
	cfg.DataDir = dir
	cfg.AppID = "cli_demo"
	cfg.PeerBotsJSON = `{"ou_demoPeerBot1":"友军BotA","ou_demoPeerBot2":"友军BotB"}`
	evSender := &fakeEventSender{}
	bot := newFeishuBot(store, cfg, evSender)
	bot.disableConsumers = true
	bot.patchThrottle = 10 * time.Millisecond
	bot.heartbeatEvery = time.Hour
	bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
			id := filepath.Base(apiPath)
			if topics[id] != "" {
				id = topics[id]
			}
			return fixtureMessage(apiPath, "oc_"+strings.TrimPrefix(id, "om_"), "omt_"+id), nil
		}
		if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/chats/") {
			return map[string]any{"name": "On-call 排障群", "chat_mode": "group"}, nil
		}
		if method == "GET" && apiPath == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{}}, nil
		}
		if method == "POST" {
			cardSeq++
			topics[fmt.Sprintf("om_card_%d", cardSeq)] = filepath.Base(filepath.Dir(apiPath))
			var parsed map[string]any
			_ = json.Unmarshal([]byte(fmt.Sprint(data["content"])), &parsed)
			sentCards = append(sentCards, parsed)
			return map[string]any{"message_id": fmt.Sprintf("om_card_%d", cardSeq)}, nil
		}
		if method == "PATCH" {
			if failPatch {
				return nil, fmt.Errorf("patch rejected")
			}
			patchCount++
			return map[string]any{}, nil
		}
		return map[string]any{}, nil
	}
	defer bot.Stop()

	ctx := context.Background()

	// 1. Welcome card when bot added to empty group
	bot.cfg.JoinDebounceMS = 1
	_ = bot.HandleBotAddedEvent(ctx, map[string]any{"event": map[string]any{"chat_id": "oc_welcome", "name": "空群"}})
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	if len(sentCards) != 1 || !strings.Contains(fmt.Sprint(sentCards[0]), "诊断助手已就位") {
		t.Fatalf("expected welcome card, got %+v", sentCards)
	}
	mu.Unlock()

	// 2. Direct @mentions with explicit identity immediately deliver assistant.event in-memory (zero poller!)
	aliases := []struct {
		id, chat, mention, text string
	}{
		{"om_a1", "oc_a1", "诊断助手", "@_user_1 Demo 接口 500"},
		{"om_a2", "oc_a2", "队列助手", "@_user_1 网关告警"},
		{"om_a3", "oc_a3", "网关助手", "@_user_1 配置 配置异常"},
	}
	for _, tc := range aliases {
		_ = bot.HandleMessageEvent(ctx, map[string]any{
			"event": map[string]any{
				"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_u1"}},
				"message": map[string]any{
					"message_id":   tc.id,
					"chat_id":      tc.chat,
					"chat_type":    "group",
					"thread_id":    "omt_" + tc.id,
					"message_type": "text",
					"content":      fmt.Sprintf(`{"text":%q}`, tc.text),
					"mentions":     []any{map[string]any{"key": "@_user_1", "name": tc.mention, "id": "cli_demo"}},
				},
			},
		})
	}
	waitUntil(t, func() bool {
		evSender.mu.Lock()
		defer evSender.mu.Unlock()
		return len(evSender.events) == 3 && bot.Status().ActiveRuns == 0
	})

	evSender.mu.Lock()
	evCount := len(evSender.events)
	evSender.mu.Unlock()
	if evCount != 3 {
		t.Fatalf("expected 3 immediate in-memory assistant trigger events, got %d", evCount)
	}
	// Entry B must NOT preemptively create Cases; Main Agent dispatches them explicitly!
	if preCases, _ := store.ListCases(10, ""); len(preCases) != 0 {
		t.Fatalf("expected 0 preemptive cases before Main Agent dispatch, got %d", len(preCases))
	}
	skipEv := true
	for _, tc := range aliases {
		resp, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID:           tc.chat,
			ThreadID:         "omt_" + tc.id,
			MessageID:        tc.id,
			Text:             strings.TrimSpace(strings.TrimPrefix(tc.text, "@_user_1")),
			SkipPersonaEvent: &skipEv,
		})
		if err != nil || !resp.Accepted {
			t.Fatalf("dispatch %s failed: %+v err=%v", tc.id, resp, err)
		}
	}

	// Verify titles and empty default service
	cases, _ := store.ListCases(10, "")
	if len(cases) != 3 {
		t.Fatalf("expected 3 cases, got %d", len(cases))
	}
	for _, c := range cases {
		if c.Service != "" || strings.Contains(c.Title, "@") {
			t.Fatalf("unexpected case title/service: %+v", c)
		}
	}

	// 3. Card callbacks: feedback_up -> verified, feedback_down -> needs_correction + prompt card, close_case -> closed
	targetID := cases[0].ID
	targetRuns, err := store.ListRuns(targetID, 1)
	if err != nil || len(targetRuns) != 1 {
		t.Fatalf("missing target run: %v %+v", err, targetRuns)
	}
	targetCard, err := bot.CompletePersonaInvestigation(ctx, targetID, completeInvestigationInput{
		RunID: targetRuns[0].ID, ReplyMarkdown: "诊断结论已核实，详细证据见原始记录。", DurationMs: 6300,
	})
	if err != nil || targetCard.MessageID == "" {
		t.Fatalf("missing completed target card: %v %+v", err, targetCard)
	}
	_ = bot.HandleCardActionEvent(ctx, map[string]any{
		"event": map[string]any{
			"action":  map[string]any{"value": map[string]any{"action": "feedback_up", "case_id": targetID}},
			"context": map[string]any{"open_message_id": targetCard.MessageID, "open_chat_id": cases[0].ChatID},
		},
	})
	cAfterUp, _ := store.GetCase(targetID)
	if cAfterUp.Status != "verified" || cAfterUp.FeedbackUp != 1 {
		t.Fatalf("feedback_up failed: %+v", cAfterUp)
	}

	_ = bot.HandleCardActionEvent(ctx, map[string]any{
		"event": map[string]any{
			"action":  map[string]any{"value": map[string]any{"action": "feedback_down", "case_id": targetID}},
			"context": map[string]any{"open_message_id": targetCard.MessageID, "open_chat_id": cases[0].ChatID},
		},
	})
	cAfterDown, _ := store.GetCase(targetID)
	if cAfterDown.Status != "needs_correction" || cAfterDown.FeedbackDown != 1 {
		t.Fatalf("feedback_down failed: %+v", cAfterDown)
	}

	_ = bot.HandleCardActionEvent(ctx, map[string]any{
		"event": map[string]any{
			"action":  map[string]any{"value": map[string]any{"action": "close_case", "case_id": targetID}},
			"context": map[string]any{"open_message_id": targetCard.MessageID, "open_chat_id": cases[0].ChatID},
		},
	})
	cAfterClose, _ := store.GetCase(targetID)
	if cAfterClose.Status != "closed" || cAfterClose.ClosedAt == nil {
		t.Fatalf("close_case failed: %+v", cAfterClose)
	}

	// 4. A restart preserves the original target. A failed PATCH must never
	// fall back to a duplicate POST, even if the old process has gone away.
	turns, _ := store.ListRuns(cases[1].ID, 1)
	retryRunID := turns[len(turns)-1].ID
	for _, c := range cases[1:] {
		<-bot.getProgressCard(c.ID, "").createDone
	}
	job, err := store.GetPersonaJobByRun(retryRunID)
	if err != nil || job == nil || job.ProgressMessageID == "" {
		t.Fatalf("missing progress card before restart %v", err)
	}
	bot.Stop()
	restarted := newFeishuBot(store, cfg, evSender)
	restarted.disableConsumers = true
	restarted.customLarkAPI = bot.customLarkAPI
	defer restarted.Stop()

	mu.Lock()
	failPatch = true
	beforePost := cardSeq
	mu.Unlock()
	comp, err := restarted.CompletePersonaInvestigation(ctx, cases[1].ID, completeInvestigationInput{RunID: turns[len(turns)-1].ID,
		ReplyMarkdown: "你好，已定位根因，建议重试。\n<ONCALL_META>{\"title\":\"队列超时\",\"severity\":\"P1\",\"root_cause\":\"队列消费超时\",\"new_pitfall\":\"排查队列消费超时先查积压量\"}</ONCALL_META>",
		DurationMs:    8500,
	})
	if err != nil {
		t.Fatalf("restarted complete failed: %v", err)
	}
	if comp.Delivered || comp.MessageID != "" || comp.DeliveryStatus != "pending" || comp.Case.Title != "队列超时" {
		t.Fatalf("unexpected restarted complete result: %+v", comp)
	}
	mu.Lock()
	failPatch = false
	mu.Unlock()
	restarted.nowFn = func() time.Time { return time.Now().Add(time.Minute) }
	restarted.retryPendingDeliveries(ctx)
	comp, err = restarted.deliveryResult(cases[1], retryRunID)
	if err != nil || !comp.Delivered || comp.Attempts != 2 || comp.MessageID != job.ProgressMessageID || !strings.HasPrefix(comp.MessageID, "om_card_") {
		t.Fatalf("retry failed: %+v err=%v", comp, err)
	}
	mu.Lock()
	afterPost := cardSeq
	mu.Unlock()
	if afterPost != beforePost {
		t.Fatalf("PATCH retry posted a second card: %d -> %d", beforePost, afterPost)
	}
	pitfallsRaw, _ := os.ReadFile(filepath.Join(dir, "memory", "pitfalls.md"))
	if !strings.Contains(string(pitfallsRaw), "排查队列消费超时先查积压量") {
		t.Fatalf("expected new_pitfall persisted in pitfalls.md")
	}
}

func TestPeerBotA2ACircuitBreakerAndAntiPingPongGuardrail(t *testing.T) {
	// 1. Unit tests for isPeerBotNoiseOrClosing
	noiseSamples := []string{
		"",
		"@_user_1   ",
		"Working",
		"Completed",
		"Done",
		"本轮已处理完毕，无需回复（自动回执）",
		"结论已完全一致，已闭环，不再 @ 双方。",
		"已对齐，无需补跑。",
	}
	for _, s := range noiseSamples {
		if !isPeerBotNoiseOrClosing(s) {
			t.Errorf("expected noise/closing to be filtered: %q", s)
		}
	}
	keepSamples := []string{
		"@_user_1 结论已对齐，但还有另一个 logid 请帮确认一下？",
		"麻烦帮忙核查一下这个 export_id 的状态机",
		"交接单 strong_keys: export_id=example_1001 尚未定位根因",
	}
	for _, s := range keepSamples {
		if isPeerBotNoiseOrClosing(s) {
			t.Errorf("expected real request NOT to be filtered: %q", s)
		}
	}

	// 2. Full A2A 3-turn circuit breaker, human reset, final-turn mention strip, and [NO_REPLY] silent cancel
	dir := t.TempDir()
	store, err := openOncallStore(filepath.Join(dir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var (
		mu           sync.Mutex
		deletedMsgs  []string
		patchedCards []string
		cardSeq      int
	)
	cfg := defaultExtConfig()
	cfg.DataDir = dir
	cfg.PeerBotsJSON = `{"ou_demoPeerBot1":"友军BotA","ou_demoPeerBot2":"友军BotB"}`
	evSender := &fakeEventSender{}
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)

	bot := newFeishuBot(store, cfg, evSender)
	bot.disableConsumers = true
	bot.nowFn = func() time.Time { return now }
	bot.heartbeatEvery = time.Hour
	bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
			return fixtureMessage(apiPath, "oc_a2a_group", "omt_a2a_1"), nil
		}

		mu.Lock()
		defer mu.Unlock()
		if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/chats/") {
			return map[string]any{"name": "端云联合排查群", "chat_mode": "group"}, nil
		}
		if method == "GET" && apiPath == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{}}, nil
		}
		if method == "POST" {
			cardSeq++
			return map[string]any{"message_id": fmt.Sprintf("om_a2a_%d", cardSeq)}, nil
		}
		if method == "PATCH" {
			patchedCards = append(patchedCards, fmt.Sprint(data["content"]))
			return map[string]any{}, nil
		}
		if method == "DELETE" {
			deletedMsgs = append(deletedMsgs, apiPath)
			return map[string]any{}, nil
		}
		return map[string]any{}, nil
	}
	defer bot.Stop()
	ctx := context.Background()

	sendPeerMsg := func(msgID, senderOpenID, text string, withMention bool) {
		mentions := []any{}
		if withMention {
			mentions = append(mentions, map[string]any{"key": "@_user_1", "name": "诊断助手"})
		}
		_ = bot.HandleMessageEvent(ctx, map[string]any{
			"event": map[string]any{
				"sender": map[string]any{
					"sender_type": "app",
					"sender_id":   map[string]any{"open_id": senderOpenID},
				},
				"message": map[string]any{
					"message_id":   msgID,
					"chat_id":      "oc_a2a_group",
					"chat_type":    "group",
					"thread_id":    "omt_a2a_1",
					"message_type": "text",
					"content":      fmt.Sprintf(`{"text":%q}`, text),
					"mentions":     mentions,
				},
			},
		})
	}

	// Unknown bot MUST be ignored
	sendPeerMsg("om_unk_bot", "ou_demoUnknownBot", "@_user_1 请排查缓存失败", true)

	sendPeerMsg("om_noise", "ou_demoPeerBot1", "@_user_1 结论已完全一致，已闭环。", true)
	time.Sleep(50 * time.Millisecond)
	if len(evSender.events) != 0 {
		t.Fatalf("expected 0 events for unknown bot and closing noise, got %d", len(evSender.events))
	}

	sendPeerMsg("om_t1", "ou_demoPeerBot1", "@_user_1 交接单：请排查 request_id=demo_request_a", true)
	waitUntil(t, func() bool {
		evSender.mu.Lock()
		defer evSender.mu.Unlock()
		return len(evSender.events) == 1 && bot.Status().ActiveRuns == 0
	})
	sendPeerMsg("om_t2", "ou_demoPeerBot1", "@_user_1 请补充确认服务端状态码？", true)
	waitUntil(t, func() bool {
		evSender.mu.Lock()
		defer evSender.mu.Unlock()
		return len(evSender.events) == 2 && bot.Status().ActiveRuns == 0
	})
	sendPeerMsg("om_t3", "ou_demoPeerBot1", "@_user_1 请确认最终根因？", true)
	waitUntil(t, func() bool {
		evSender.mu.Lock()
		defer evSender.mu.Unlock()
		return len(evSender.events) == 3 && bot.Status().ActiveRuns == 0
	})
	// Turn 4 within 30m window -> MUST be circuit-broken!
	sendPeerMsg("om_t4_blocked", "ou_demoPeerBot1", "@_user_1 第4轮继续追问？", true)
	time.Sleep(80 * time.Millisecond)

	evSender.mu.Lock()
	if len(evSender.events) != 3 {
		t.Fatalf("expected exactly 3 peer-bot turns (4th circuit-broken), got %d", len(evSender.events))
	}
	ev1Body := evSender.events[0].Body
	ev3Body := evSender.events[2].Body
	evSender.mu.Unlock()

	if !strings.Contains(ev1Body, "第 1/3 轮") || !strings.Contains(ev1Body, `<at user_id="ou_demoPeerBot1">友军BotA</at>`) {
		t.Fatalf("turn 1 missing A2A collaborative guidance: %s", ev1Body)
	}
	if !strings.Contains(ev3Body, "已达与友军机器人「友军BotA」连续交互上限（3/3）") {
		t.Fatalf("turn 3 missing final A2A guardrail: %s", ev3Body)
	}

	skipEv := true
	d3, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_a2a_group",
		ThreadID:         "omt_a2a_1",
		MessageID:        "om_t3",
		Text:             "请确认最终根因？\n\n[系统 A2A 护栏：已达与友军机器人「友军BotA」连续交互上限（3/3）。请直接收口不要再 @ 对方]",
		SkipPersonaEvent: &skipEv,
	})
	if err != nil || !d3.Accepted {
		t.Fatalf("dispatch turn 3 failed: %+v err=%v", d3, err)
	}
	cases, _ := store.ListCases(5, "")
	if len(cases) != 1 {
		t.Fatalf("expected 1 unified thread case, got %d", len(cases))
	}
	_, err = bot.CompletePersonaInvestigation(ctx, cases[0].ID, completeInvestigationInput{
		RunID:         d3.RunID,
		ReplyMarkdown: `结论已确认 <at user_id="ou_demoPeerBot1">友军BotA</at> @友军BotA 服务端日志正常，可闭环。`,
	})
	if err != nil {
		t.Fatalf("complete turn 3 failed: %v", err)
	}
	mu.Lock()
	lastPatch := patchedCards[len(patchedCards)-1]
	mu.Unlock()
	if strings.Contains(lastPatch, "<at ") || strings.Contains(lastPatch, "@友军BotA") {
		t.Fatalf("final peer-bot turn must strip @ mentions, got card: %s", lastPatch)
	}

	// Human speaks in the same thread -> resets peer-bot turn counter back to 0!
	_ = bot.HandleMessageEvent(ctx, map[string]any{
		"event": map[string]any{
			"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_demoHuman1"}},
			"message": map[string]any{
				"message_id":   "om_human_reset",
				"chat_id":      "oc_a2a_group",
				"chat_type":    "group",
				"thread_id":    "omt_a2a_1",
				"message_type": "text",
				"content":      `{"text":"@_user_1 真人补充了一条新线索"}`,
				"mentions":     []any{map[string]any{"key": "@_user_1", "name": "诊断助手"}},
			},
		},
	})
	waitUntil(t, func() bool {
		evSender.mu.Lock()
		defer evSender.mu.Unlock()
		return len(evSender.events) == 4 && bot.Status().ActiveRuns == 0
	})

	sendPeerMsg("om_after_reset", "ou_demoPeerBot2", "@_user_1 请再核查下新线索？", true)
	waitUntil(t, func() bool {
		evSender.mu.Lock()
		defer evSender.mu.Unlock()
		return len(evSender.events) == 5 && bot.Status().ActiveRuns == 0
	})

	evSender.mu.Lock()
	totalEvs := len(evSender.events)
	afterResetBody := evSender.events[totalEvs-1].Body
	evSender.mu.Unlock()
	if totalEvs != 5 {
		t.Fatalf("expected 5 total events (3 peer + 1 human + 1 peer after reset), got %d", totalEvs)
	}
	if !strings.Contains(afterResetBody, "友军机器人「友军BotB」（第 1/3 轮）") {
		t.Fatalf("expected reset to turn 1/3 for 友军BotB, got: %s", afterResetBody)
	}

	// [NO_REPLY] completion silently deletes the placeholder card
	dAfter, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_a2a_group",
		ThreadID:         "omt_a2a_1",
		MessageID:        "om_after_reset",
		Text:             "请再核查下新线索？",
		SkipPersonaEvent: &skipEv,
	})
	if err != nil || !dAfter.Accepted {
		t.Fatalf("dispatch after reset failed: %+v err=%v", dAfter, err)
	}
	_, err = bot.CompletePersonaInvestigation(ctx, cases[0].ID, completeInvestigationInput{
		RunID:         dAfter.RunID,
		ReplyMarkdown: "[NO_REPLY]",
	})
	if err != nil {
		t.Fatalf("[NO_REPLY] complete failed: %v", err)
	}
	mu.Lock()
	delCount := len(deletedMsgs)
	mu.Unlock()
	if delCount != 1 {
		t.Fatalf("expected [NO_REPLY] to DELETE placeholder card, got deletes=%d", delCount)
	}
}

func TestArchiveReopen(t *testing.T) {
	compatPath := filepath.Join(t.TempDir(), "oncall.db")
	seed, err := openOncallStore(compatPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := seed.CreateCase(createCaseInput{ChatID: "oc_example_group", Title: fmt.Sprintf("Example %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := openOncallStore(compatPath)
	if err != nil {
		t.Fatalf("openOncallStore(%s): %v", compatPath, err)
	}
	defer store.Close()

	total, active, err := store.CountCases()
	if err != nil {
		t.Fatalf("CountCases: %v", err)
	}
	cases, err := store.ListCases(200, "")
	if err != nil {
		t.Fatalf("ListCases: %v", err)
	}
	if len(cases) != total || total < 49 {
		t.Fatalf("expected all >=49 historical cases parsed cleanly, got len=%d total=%d active=%d", len(cases), total, active)
	}
	for _, c := range cases {
		if c.ID == "" || c.Seq <= 0 || c.ChatID == "" {
			t.Fatalf("corrupted historical case row: %+v", c)
		}
	}
	// Verify read & write round-trip on the temporary copy without touching production DB
	created, err := store.CreateCase(createCaseInput{
		ChatID: "oc_compat_test", Title: "compat smoke test", TriggerType: "manual",
	})
	if err != nil || created.Seq != total+1 {
		t.Fatalf("compat CreateCase failed: %+v err=%v", created, err)
	}
	runs, err := store.ListRuns("", 100)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	activeInv, err := store.ListActiveInvestigatingCases()
	if err != nil {
		t.Fatalf("ListActiveInvestigatingCases: %v", err)
	}
	t.Logf("COMPAT OK: historical_cases=%d active=%d runs_sampled=%d investigating=%d new_seq=%d",
		total, active, len(runs), len(activeInv), created.Seq)
}

func TestUDSAndMCPStdioServer(t *testing.T) {
	dataDir := t.TempDir()
	s := seedTestStore(t, dataDir)
	_ = s.Close()

	var larkCalls []string
	a := newExtensionApp("诊断助手")
	a.disableConsumers = true
	a.customBotLarkAPI = makeMockBotLarkAPI(&larkCalls)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config: json.RawMessage(fmt.Sprintf(`{"mention_watcher_enabled":false,"data_dir":%q}`, dataDir)),
		},
	}
	if _, err := a.init(ctx, in, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	a.currentBot().setChannelReady("im.message.receive_v1", true)
	a.currentBot().setChannelReady("im.chat.member.bot.added_v1", true)
	a.currentBot().setChannelReady("card.action.trigger", true)

	sockPath := filepath.Join(dataDir, "feishu-oncall.sock")
	st, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("expected UDS socket at %s: %v", sockPath, err)
	}
	if mode := st.Mode().Perm(); mode != 0o600 {
		t.Fatalf("expected UDS permissions 0600, got %o", mode)
	}

	// Second UDS server targeting the same actively-listening socket must NOT clobber or unlink it!
	dupSrv := newUDSMCPServer(sockPath, a)
	if err := dupSrv.Start(ctx); err != nil {
		t.Fatalf("dupSrv.Start should gracefully skip active socket, got: %v", err)
	}
	if dupSrv.status() != "occupied" || a.socketStatus() != "ready" {
		t.Fatal("invalid socket ownership")
	}
	dupSrv.Stop()
	if _, err := os.Stat(sockPath); err != nil {
		t.Fatalf("dupSrv.Stop must not unlink the live socket: %v", err)
	}

	// Full JSON-RPC 2.0 MCP stdio protocol over private UDS
	run, err := a.currentStore().CreateRun(createRunInput{CaseID: "rcase_29"})
	if err != nil {
		t.Fatal(err)
	}
	reqs := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"feishuoncall_health","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"feishuoncall_cases","arguments":{"needs_code_change":true}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"feishuoncall_report","arguments":{"case_ref":"#29"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"feishuoncall_dispatch","arguments":{"chat_id":"oc_uds_1","text":"排查 UDS 链路","message_id":"om_uds_1"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"feishuoncall_bind_session","arguments":{"case_ref":"#29","run_id":"` + run.ID + `","persona_todo_id":"todo_uds","persona_session_id":"sess_uds"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"feishuoncall_complete","arguments":{"case_ref":"#29","run_id":"` + run.ID + `","reply_markdown":"已查实根因。\n<ONCALL_META>{\"title\":\"UDS复核\",\"severity\":\"P1\",\"root_cause\":\"ok\"}</ONCALL_META>","duration_ms":3000}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"feishuoncall_set_status","arguments":{"case_ref":"#29","status":"verified"}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"feishuoncall_reply","arguments":{"chat_id":"oc_uds_1","text":"轻量同步进展"}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"nonexistent_tool","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"unknown/method"}`,
		`{not-valid-json`,
	}, "\n") + "\n"

	var outBuf bytes.Buffer
	if err := runMCPStdio(sockPath, strings.NewReader(reqs), &outBuf); err != nil {
		t.Fatalf("runMCPStdio: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	// 15 input lines minus 1 notification (notifications/initialized) = 14 responses
	if len(lines) != 14 {
		t.Fatalf("expected 14 JSON-RPC responses (notification skipped), got %d:\n%s", len(lines), outBuf.String())
	}

	byID := map[int]map[string]any{}
	var parseErrResp map[string]any
	for _, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON response line %q: %v", line, err)
		}
		if idf, ok := m["id"].(float64); ok {
			byID[int(idf)] = m
		} else {
			parseErrResp = m
		}
	}

	// id=1 initialize
	initRes := byID[1]["result"].(map[string]any)
	srvInfo := initRes["serverInfo"].(map[string]any)
	if srvInfo["name"] != "feishu-oncall" || srvInfo["version"] != manifestVersionString() {
		t.Fatalf("unexpected initialize serverInfo: %+v", srvInfo)
	}

	// id=3 tools/list
	toolsRaw := byID[3]["result"].(map[string]any)["tools"].([]any)
	if len(toolsRaw) != 2 {
		t.Fatalf("expected 2 read tools from tools/list, got %d", len(toolsRaw))
	}

	extractText := func(id int) (string, bool) {
		res := byID[id]["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		content := res["content"].([]any)
		return content[0].(map[string]any)["text"].(string), isErr
	}

	// id=4 health
	if txt, isErr := extractText(4); isErr || !strings.Contains(txt, "message_receive=true") || !strings.Contains(txt, "bot_added=true") || !strings.Contains(txt, "card_callback=true") {
		t.Fatalf("unexpected health response: isErr=%v txt=%s", isErr, txt)
	}
	for id := 5; id <= 11; id++ {
		if txt, isErr := extractText(id); !isErr || !strings.Contains(txt, "Persona hub") {
			t.Fatalf("local call %d not denied: %s", id, txt)
		}
	}
	if a.socketStatus() != "ready" || dupSrv.status() != "not_started" {
		t.Fatal("incorrect socket ownership")
	}
	// id=12 unknown tool -> isError=true
	if _, isErr := extractText(12); !isErr {
		t.Fatalf("expected isError=true for nonexistent_tool")
	}
	// id=13 unknown method -> -32601
	if errObj := byID[13]["error"].(map[string]any); int(errObj["code"].(float64)) != -32601 {
		t.Fatalf("expected -32601 for unknown method, got %+v", errObj)
	}
	// malformed json -> -32700
	if parseErrResp == nil || int(parseErrResp["error"].(map[string]any)["code"].(float64)) != -32700 {
		t.Fatalf("expected -32700 for malformed JSON, got %+v", parseErrResp)
	}

	// Clean close removes feishu-oncall.sock automatically
	a.close()
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected feishu-oncall.sock cleaned up after close(), err=%v", err)
	}
}

func TestConfigNormalizationHomeExpansionAndGuards(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		t.Fatal("os.UserHomeDir unavailable")
	}

	def := defaultExtConfig()
	if def.AppID != "" || def.OwnerOpenID != "" || def.OwnerUnionID != "" || def.BotOwnerOpenID != "" || def.OwnerNumericID != "" || def.KnowledgeRepoDir != "" {
		t.Fatalf("default config must not embed personal IDs or host paths: %+v", def)
	}
	if def.EffectiveSenderName() != "主 Agent 派发" {
		t.Fatalf("unexpected default sender name: %q", def.EffectiveSenderName())
	}

	cfg := extConfig{
		ArchiveDBPath:     "~/.feishu-oncall/messages.db",
		MentionPolicyPath: "~/.feishu-oncall/mention-router-policy.json",
		KnowledgeRepoDir:  "~/repos/team-guides",
		DataDir:           "~/.local/share/demo-oncall",
		BlockedChatIDs:    "oc_demo_blk_1, oc_demo_blk_2;\noc_demo_blk_3",
		PeerBotsJSON:      `{"ou_demo_peer_bot":"友军Bot","cli_demo_peer":"友军Bot"}`,
		DefaultSenderName: "自定义派发",
		OwnerOpenID:       "  ou_demo_user_owner  ",
		OwnerUnionID:      "  on_demo_owner_union  ",
		BotOwnerOpenID:    "  ou_demo_bot_owner  ",
	}
	cfg.normalize()

	if cfg.OwnerOpenID != "ou_demo_user_owner" || cfg.OwnerUnionID != "on_demo_owner_union" || cfg.BotOwnerOpenID != "ou_demo_bot_owner" {
		t.Fatalf("owner IDs not trimmed during normalize: open=%q union=%q botOpen=%q", cfg.OwnerOpenID, cfg.OwnerUnionID, cfg.BotOwnerOpenID)
	}

	if cfg.ArchiveDBPath != filepath.Join(home, ".feishu-oncall", "messages.db") {
		t.Fatalf("tilde not expanded for archive_db_path: %q", cfg.ArchiveDBPath)
	}
	if cfg.MentionPolicyPath != filepath.Join(home, ".feishu-oncall", "mention-router-policy.json") {
		t.Fatalf("tilde not expanded for mention_policy_path: %q", cfg.MentionPolicyPath)
	}
	if cfg.KnowledgeRepoDir != filepath.Join(home, "repos", "team-guides") {
		t.Fatalf("tilde not expanded for knowledge_repo_dir: %q", cfg.KnowledgeRepoDir)
	}
	if cfg.DataDir != filepath.Join(home, ".local", "share", "demo-oncall") {
		t.Fatalf("tilde not expanded for data_dir: %q", cfg.DataDir)
	}
	if cfg.EffectiveSenderName() != "自定义派发" {
		t.Fatalf("unexpected custom sender name: %q", cfg.EffectiveSenderName())
	}

	blk := cfg.ParsedBlockedChatIDs()
	for _, id := range []string{"oc_demo_blk_1", "oc_demo_blk_2", "oc_demo_blk_3"} {
		if !blk[id] {
			t.Fatalf("expected %s in ParsedBlockedChatIDs, got %+v", id, blk)
		}
	}
	peers := cfg.ParsedPeerBots()
	if peers["ou_demo_peer_bot"] != "友军Bot" || peers["cli_demo_peer"] != "友军Bot" {
		t.Fatalf("unexpected ParsedPeerBots: %+v", peers)
	}

	// Verify bot respects blocked_chat_ids and blocks external bots by default when peer_bots_json is empty
	dir := t.TempDir()
	store, err := openOncallStore(filepath.Join(dir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	evSender := &fakeEventSender{}
	botCfg := defaultExtConfig()
	botCfg.DataDir = dir
	botCfg.BlockedChatIDs = "oc_demo_hard_blocked"
	bot := newFeishuBot(store, botCfg, evSender)
	bot.disableConsumers = true
	bot.customLarkAPI = makeMockBotLarkAPI(nil)
	defer bot.Stop()

	if _, err := bot.DispatchExternalTrigger(context.Background(), oncallDispatchReq{
		ChatID: "oc_demo_hard_blocked", Text: "should be blocked",
	}); err == nil || !strings.Contains(err.Error(), "blocked_chat_id") {
		t.Fatalf("expected configured blocked_chat_ids to reject dispatch, got err=%v", err)
	}

	// External bot is rejected when peer_bots_json is empty
	_ = bot.HandleMessageEvent(context.Background(), map[string]any{
		"event": map[string]any{
			"sender": map[string]any{"sender_type": "app", "sender_id": map[string]any{"open_id": "ou_demo_peer_bot"}},
			"message": map[string]any{
				"message_id": "om_ext_bot_1", "chat_id": "oc_demo_ok", "chat_type": "group",
				"message_type": "text", "content": `{"text":"@_user_1 请排查"}`,
				"mentions": []any{map[string]any{"key": "@_user_1", "name": "诊断助手"}},
			},
		},
	})
	time.Sleep(40 * time.Millisecond)
	if len(evSender.events) != 0 {
		t.Fatalf("expected external bot to be ignored when peer_bots_json is empty, got %d events", len(evSender.events))
	}
}

func TestManifestPromptsRouterAndPrivacy(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.Contributes == nil || len(m.Contributes.Prompts) == 0 {
		t.Fatalf("expected contributes.prompts to declare router instructions")
	}
	var found *wire.PromptItem
	for i := range m.Contributes.Prompts {
		p := &m.Contributes.Prompts[i]
		if p.ID == "feishu-oncall-router" {
			found = p
			break
		}
	}
	if found == nil {
		t.Fatalf("missing prompt id feishu-oncall-router in contributes.prompts: %+v", m.Contributes.Prompts)
	}
	if found.Kind != "instructions" {
		t.Fatalf("expected kind=instructions, got %q", found.Kind)
	}
	if found.File != "assets/prompts/oncall-router.md" {
		t.Fatalf("expected file=assets/prompts/oncall-router.md, got %q", found.File)
	}

	raw, err := os.ReadFile(found.File)
	if err != nil {
		t.Fatalf("read prompt file %s: %v", found.File, err)
	}
	content := strings.TrimSpace(string(raw))
	if content == "" {
		t.Fatalf("prompt file %s must not be empty", found.File)
	}
	if len(raw) > 6144 {
		t.Fatalf("prompt file %s exceeds 6 KB limit: %d bytes", found.File, len(raw))
	}
	for _, want := range []string{
		"[群聊@我]",
		"[诊断助手接单]",
		"[诊断助手待收口提醒]",
		"feishuoncall_invite_and_dispatch",
		"Main Agent",
		"feishuoncall_bind_session",
		"feishuoncall_complete",
		"clarification",
		"<ONCALL_META>",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("prompt file %s missing required clause %q", found.File, want)
		}
	}

	forbiddenPatterns := []*regexp.Regexp{
		regexp.MustCompile(`/home/[A-Za-z0-9._-]+`),
		regexp.MustCompile(`/Users/[A-Za-z0-9._-]+`),
		regexp.MustCompile(`/(?:srv|data[0-9]+)/`),
		regexp.MustCompile(`\bou_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\bcli_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\boc_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`),
		regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`),
	}
	for _, re := range forbiddenPatterns {
		if match := re.FindString(content); match != "" {
			t.Fatalf("prompt file %s contains forbidden sensitive pattern %q", found.File, match)
		}
	}
}

func TestResolveLarkCliBinEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	primaryBin := filepath.Join(dir, "lark-cli-primary")
	secondaryBin := filepath.Join(dir, "lark-cli-secondary")
	subDir := filepath.Join(dir, "not-a-file")
	if err := os.WriteFile(primaryBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondaryBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// FEISHU_ONCALL_LARK_CLI_BIN takes precedence over LARK_CLI_BIN
	t.Setenv("FEISHU_ONCALL_LARK_CLI_BIN", primaryBin)
	t.Setenv("LARK_CLI_BIN", secondaryBin)
	if got := resolveLarkCliBin(); got != primaryBin {
		t.Fatalf("expected FEISHU_ONCALL_LARK_CLI_BIN %q, got %q", primaryBin, got)
	}

	// Falls back to LARK_CLI_BIN when primary is empty, nonexistent, or a directory
	t.Setenv("FEISHU_ONCALL_LARK_CLI_BIN", subDir)
	if got := resolveLarkCliBin(); got != secondaryBin {
		t.Fatalf("expected LARK_CLI_BIN %q when primary is dir, got %q", secondaryBin, got)
	}

	t.Setenv("FEISHU_ONCALL_LARK_CLI_BIN", filepath.Join(dir, "missing"))
	if got := resolveLarkCliBin(); got != secondaryBin {
		t.Fatalf("expected LARK_CLI_BIN %q when primary is missing, got %q", secondaryBin, got)
	}

	// Supports ~/ expansion
	fakeHome := t.TempDir()
	tildeBin := filepath.Join(fakeHome, "bin", "lark-cli-tilde")
	if err := os.MkdirAll(filepath.Dir(tildeBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tildeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", fakeHome)
	t.Setenv("FEISHU_ONCALL_LARK_CLI_BIN", "~/bin/lark-cli-tilde")
	t.Setenv("LARK_CLI_BIN", "")
	if got := resolveLarkCliBin(); got != tildeBin {
		t.Fatalf("expected expanded tilde path %q, got %q", tildeBin, got)
	}

	// Falls back to candidate / PATH lookup when env vars point nowhere valid
	t.Setenv("FEISHU_ONCALL_LARK_CLI_BIN", filepath.Join(dir, "nope1"))
	t.Setenv("LARK_CLI_BIN", subDir)
	t.Setenv("PATH", "")
	if got := resolveLarkCliBin(); got != "lark-cli" {
		t.Fatalf("expected fallback %q with empty HOME candidates and PATH, got %q", "lark-cli", got)
	}
}
