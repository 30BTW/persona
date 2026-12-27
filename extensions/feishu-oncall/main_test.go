package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func seedTestStore(t *testing.T, dataDir string) *oncallStore {
	t.Helper()
	store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
	if err != nil {
		t.Fatalf("openOncallStore: %v", err)
	}
	now := time.Now().UnixMilli()
	_, err = store.db.Exec(`
		INSERT INTO oncall_cases (
			id, seq, chat_id, chat_name, thread_id, root_message_id, trigger_type,
			title, severity, status, business_ids_json, log_ids_json, service, region,
			summary, root_cause, recommended_action, needs_code_change, turn_count,
			created_at, updated_at
		) VALUES
		('rcase_29', 29, 'oc_group_29', 'Demo 示例测试群', 'omt_29', 'om_29', 'mention',
		 '请求参数校验与panic核查', 'P1', 'open', '["req_1001"]', '["log_example_29"]',
		 'demo.api.service', 'zone-a', 'example.go 缺少判空导致 panic',
		 'example.go:42 未校验 nil 直接解引用', '服务端补齐判空并返回 HTTP 400', 1, 2, ?, ?),
		('rcase_34', 34, 'oc_group_34', 'Demo 缺陷群', '', '', 'mention',
		 '清空示例缓存核查', 'P2', 'open', '[]', '[]',
		 'demo.api.service', 'zone-a', '', '前端主动发起 DELETE，后端行为符合预期',
		 '无需服务端改动', 0, 1, ?, ?)
	`, now-3600_000, now-60_000, now-1800_000, now-30_000)
	if err != nil {
		t.Fatalf("seed oncall_cases: %v", err)
	}
	_, err = store.db.Exec(`
		INSERT INTO oncall_runs (id, case_id, trigger_message_id, sender_name, model, status, output_text, duration_ms, started_at)
		VALUES ('rrun_29_1', 'rcase_29', 'om_29', '张三', 'persona-managed', 'completed', '根因实锤：`+"`example.go:42`"+` 判空缺失。', 12400, ?)
	`, now-3500_000)
	if err != nil {
		t.Fatalf("seed oncall_runs: %v", err)
	}
	for _, chat := range []string{"oc_group_29", "oc_group_34"} {
		if err := store.RecordChatType(chat, "group"); err != nil {
			t.Fatal(err)
		}
	}
	ensurePublicMemoryFiles(dataDir, store)
	_ = writeCaseReportMarkdown(dataDir, oncallCase{
		ID: "rcase_29", Seq: 29, ChatID: "oc_group_29", ChatName: "Demo 示例测试群",
		Title: "请求参数校验与panic核查", Severity: "P1", Status: "open",
		Service: "demo.api.service", Region: "zone-a", RootCause: "example.go:42 未校验 nil 直接解引用",
		NeedsCodeChange: true, TurnCount: 1, UpdatedAt: now,
	}, "张三", "排查 panic", "根因实锤：`example.go:42` 判空缺失。")
	return store
}

func fixtureMessage(path, chat, thread string) map[string]any {
	return map[string]any{"items": []any{map[string]any{"message_id": filepath.Base(path), "chat_id": chat, "thread_id": thread}}}
}

func makeMockBotLarkAPI(calls *[]string) larkAPIFn {
	var mu sync.Mutex
	seq := 100
	messages := map[string][2]string{
		"om_incident": {"oc_example_temp", ""},
		"om_29":       {"oc_group_29", "omt_29"}, "om_root_101": {"oc_demo_101", "omt_101"},
		"om_alarm": {"oc_demo", ""}, "om_pb_1": {"oc_pb_1", ""}, "om_pb_2": {"oc_pb_1", ""},
		"om_1": {"oc_demo_ok_new", "omt_demo_shared"}, "om_2": {"oc_demo_ok_new", "omt_demo_shared"},
		"om_retry": {"oc_demo", "omt_retry"}, "om_one": {"oc_demo", "omt_scope"},
		"om_atomic": {"oc_demo", "omt_a"}, "om_atomic_retry": {"oc_demo", "omt_a"},
		"om_example_card_escalated": {"oc_demo", "omt_escalated"},
		"om_cross_chat":             {"oc_other", ""}, "om_forced_new": {"oc_demo", "omt_linked_1"},
		"om_c": {"oc_demo", "omt_linked_1"}, "om_b_reply": {"oc_demo", "omt_b_esc"},
		"om_link": {"oc_demo_chat_99", ""},
	}
	return func(_ context.Context, method, apiPath string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
			id := filepath.Base(apiPath)
			if id == "om_example_card_escalated" {
				messages["om_card_101"] = [2]string{"oc_demo", "omt_escalated"}
				messages["om_first"] = messages[id]
			}
			if id == "om_b_reply" {
				messages["om_b"] = messages[id]
			}
			if id == "om_c" {
				messages["om_a"] = messages[id]
			}
			dst, ok := messages[id]
			if !ok {
				dst = [2]string{"oc_demo", ""}
			}
			return fixtureMessage(apiPath, dst[0], dst[1]), nil
		}
		if calls != nil {
			*calls = append(*calls, method+" "+apiPath)
		}
		if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/chats/") {
			return map[string]any{"name": "测试排障群", "chat_mode": "group"}, nil
		}
		if method == "GET" && apiPath == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{}}, nil
		}
		if method == "POST" {
			seq++
			if dest, ok := messages[filepath.Base(filepath.Dir(apiPath))]; ok {
				messages[fmt.Sprintf("om_card_%d", seq)] = dest
			}
			return map[string]any{"message_id": fmt.Sprintf("om_card_%d", seq)}, nil
		}
		return map[string]any{}, nil
	}
}

func newTestProgram(t *testing.T, dataDir string) (ext.Program, *extensionApp) {
	t.Helper()
	a := newExtensionApp("诊断助手")
	a.disableConsumers = true
	a.customBotLarkAPI = makeMockBotLarkAPI(nil)
	t.Cleanup(a.close)
	return programWithApp(a, extID, manifestVersionString()), a
}

func TestExtensionFullConformance(t *testing.T) {
	dataDir := t.TempDir()
	s := seedTestStore(t, dataDir)
	_ = s.Close()

	cfg := json.RawMessage(fmt.Sprintf(`{"mention_watcher_enabled":false,"data_dir":%q}`, dataDir))
	prog1, _ := newTestProgram(t, dataDir)
	exttest.Check(t, manifest, exttest.Serve(t, prog1), cfg)
	prog2, _ := newTestProgram(t, dataDir)
	exttest.CheckConnectors(t, manifest, exttest.Serve(t, prog2), cfg)
	prog3, _ := newTestProgram(t, dataDir)
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, prog3), cfg)
}

func TestAgentSourceMemoryMCPAndUI(t *testing.T) {
	dataDir := t.TempDir()
	s := seedTestStore(t, dataDir)
	_ = s.Close()

	var larkCalls []string
	a := newExtensionApp("诊断助手")
	a.disableConsumers = true
	a.customBotLarkAPI = makeMockBotLarkAPI(&larkCalls)
	t.Cleanup(a.close)

	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config: json.RawMessage(fmt.Sprintf(`{"mention_watcher_enabled":false,"data_dir":%q}`, dataDir)),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	// Mark WS ready in-memory for status checks
	a.currentBot().setChannelReady("im.message.receive_v1", true)
	a.currentBot().setChannelReady("im.chat.member.bot.added_v1", true)
	a.currentBot().setChannelReady("card.action.trigger", true)

	// 1. Connector inbox collects only actionable (needs_code_change / P0 / needs_correction) when inbox_all_open=false.
	conn := a.connectorHandler()
	rawCollect, err := conn(context.Background(), "inbox.collect", json.RawMessage(`{"contribution":"feishuoncall"}`))
	if err != nil {
		t.Fatalf("inbox.collect: %v", err)
	}
	collectRes := rawCollect.(wire.ConnectorCollectResult)
	if len(collectRes.Things) != 1 || collectRes.Things[0].Thread != "rcase_29" {
		t.Fatalf("expected only rcase_29 in inbox, got %+v", collectRes.Things)
	}

	// 2. AgentSource lists conversations, reads messages, and sends idempotently.
	ag := a.agentSourceHandler()
	stRaw, err := ag(context.Background(), "status", json.RawMessage(`{"contribution":"feishu-oncall"}`))
	if err != nil {
		t.Fatalf("agentsrc.status: %v", err)
	}
	provs := stRaw.(map[string]any)["providers"].([]map[string]any)
	if len(provs) != 1 || provs[0]["provider"] != agentProvider || provs[0]["available"] != true {
		t.Fatalf("unexpected agentsrc providers: %+v", provs)
	}
	sessRaw, err := ag(context.Background(), "sessions", json.RawMessage(`{"contribution":"feishu-oncall"}`))
	if err != nil {
		t.Fatalf("agentsrc.sessions: %v", err)
	}
	sessMap := sessRaw.(map[string]any)["sessions"].([]map[string]any)
	if len(sessMap) != 2 {
		t.Fatalf("expected 2 agent sessions, got %d", len(sessMap))
	}
	if sessMap[0]["sessionKey"] != "rcase_34" || !strings.HasPrefix(sessMap[0]["title"].(string), "#34 [P2]") {
		t.Fatalf("unexpected first session: %+v", sessMap[0])
	}
	if sessMap[1]["sessionKey"] != "rcase_29" || !strings.HasPrefix(sessMap[1]["title"].(string), "#29 [P1·需改码]") {
		t.Fatalf("unexpected second session: %+v", sessMap[1])
	}
	msgRaw, err := ag(context.Background(), "messages", json.RawMessage(`{"contribution":"feishu-oncall","session_key":"rcase_29"}`))
	if err != nil {
		t.Fatalf("agentsrc.messages: %v", err)
	}
	if len(msgRaw.(map[string]any)["messages"].([]map[string]any)) < 2 {
		t.Fatalf("expected overview + run messages, got %+v", msgRaw)
	}
	sendParams := json.RawMessage(`{"contribution":"feishu-oncall","session_key":"rcase_29","client_id":"cid-1","text":"请再核查一遍 stacktrace"}`)
	if _, err := ag(context.Background(), "send", sendParams); err != nil {
		t.Fatalf("agentsrc.send 1: %v", err)
	}
	if _, err := ag(context.Background(), "send", sendParams); err != nil {
		t.Fatalf("agentsrc.send duplicate: %v", err)
	}
	runsAfterSend, _ := a.currentStore().ListRuns("rcase_29", 20)
	if len(runsAfterSend) != 2 {
		t.Fatalf("expected client_id dedupe (1 initial + 1 sent = 2 runs), got %d", len(runsAfterSend))
	}

	// Persona withholds tool and prompt contributions on extensions declaring memory sources.
	var pkg struct {
		Contributes map[string]json.RawMessage `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &pkg); err != nil || pkg.Contributes["memory_sources"] != nil || pkg.Contributes["prompts"] == nil {
		t.Fatal("router requires prompt and tool access")
	}

	// 4. Exercise the native MCP tools through the Hub.
	mcp := a.mcpToolsHandler()
	healthResRaw, err := mcp(context.Background(), "call", json.RawMessage(`{"contribution":"feishuoncall_health","args":{}}`))
	if err != nil {
		t.Fatalf("mcp_tools.call health: %v", err)
	}
	healthText := healthResRaw.(wire.MCPToolCallResult).Text
	if !strings.Contains(healthText, "message_receive=true") || !strings.Contains(healthText, "profile=feishu-oncall") || !strings.Contains(healthText, "纯 Go 单插件") {
		t.Fatalf("unexpected health output: %s", healthText)
	}

	casesRaw, err := mcp(context.Background(), "call", json.RawMessage(`{"conversation_id":"owner","contribution":"feishuoncall_cases","args":{"needs_code_change":true,"include_report":true}}`))
	if err != nil {
		t.Fatalf("mcp_tools.call cases: %v", err)
	}
	if !strings.Contains(casesRaw.(wire.MCPToolCallResult).Text, "#29") {
		t.Fatalf("expected #29 in cases output: %s", casesRaw.(wire.MCPToolCallResult).Text)
	}

	reportRaw, err := mcp(context.Background(), "call", json.RawMessage(`{"conversation_id":"owner","contribution":"feishuoncall_report","args":{"case_ref":"#29"}}`))
	if err != nil {
		t.Fatalf("mcp_tools.call report: %v", err)
	}
	if !strings.Contains(reportRaw.(wire.MCPToolCallResult).Text, "example.go:42") {
		t.Fatalf("expected root cause in report output: %s", reportRaw.(wire.MCPToolCallResult).Text)
	}

	// feishuoncall_bind_session
	bindRaw, err := mcp(context.Background(), "do", json.RawMessage(`{"contribution":"feishuoncall_bind_session","request_id":"req-bind-1","args":{"case_ref":"#29","run_id":"`+runsAfterSend[1].ID+`","persona_todo_id":"todo_29","persona_session_id":"sess_29","agy_conversation_id":"conv_29"}}`))
	if err != nil {
		t.Fatalf("mcp_tools.do bind_session: %v", err)
	}
	if !strings.Contains(bindRaw.(wire.MCPToolCallResult).Text, "todo_29") {
		t.Fatalf("unexpected bind output: %s", bindRaw.(wire.MCPToolCallResult).Text)
	}

	// feishuoncall_complete
	compRaw, err := mcp(context.Background(), "do", json.RawMessage(`{"contribution":"feishuoncall_complete","request_id":"req-comp-1","args":{"case_ref":"#29","run_id":"`+runsAfterSend[1].ID+`","reply_markdown":"你好，已定位完成。\n<ONCALL_META>{\"title\":\"请求参数校验修复\",\"severity\":\"P1\",\"root_cause\":\"缺少nil检查\",\"recommended_action\":\"补充判空\",\"needs_code_change\":true,\"service\":\"demo.api.service\",\"region\":\"zone-a\"}</ONCALL_META>","duration_ms":5200}}`))
	if err != nil {
		t.Fatalf("mcp_tools.do complete: %v", err)
	}
	if !strings.Contains(compRaw.(wire.MCPToolCallResult).Text, "请求参数校验修复") {
		t.Fatalf("unexpected complete output: %s", compRaw.(wire.MCPToolCallResult).Text)
	}

	// feishuoncall_set_status
	doParams := json.RawMessage(`{"contribution":"feishuoncall_set_status","request_id":"req-1","args":{"case_ref":"#29","status":"verified","correction_notes":"已复核"}}`)
	if _, err := mcp(context.Background(), "do", doParams); err != nil {
		t.Fatalf("mcp_tools.do set_status: %v", err)
	}
	c29, _ := a.currentStore().GetCase("rcase_29")
	if c29 == nil || c29.Status != "verified" {
		t.Fatalf("expected verified status, got %+v", c29)
	}

	// 5. UI renders home, detail, and overview card cleanly through wire.CheckView.
	for _, view := range []struct {
		name string
		fn   func() (*wire.View, error)
	}{
		{"home", func() (*wire.View, error) {
			return a.renderHome(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}})
		}},
		{"detail", func() (*wire.View, error) {
			res, err := a.handleHomeAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6, Action: "open:rcase_29"}})
			if err != nil {
				return nil, err
			}
			return res.View, nil
		}},
		{"overview", func() (*wire.View, error) {
			return a.renderOverviewCard(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}})
		}},
	} {
		v, err := view.fn()
		if err != nil {
			t.Fatalf("%s render error: %v", view.name, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s wire.CheckView failed: %v", view.name, err)
		}
	}
}

type fakeFeishuBridge struct {
	mu           sync.Mutex
	chatInfos    map[string]*feishuChatInfo
	chatBots     map[string][]feishuChatBot
	chatMessages map[string][]feishuChatMessage
	inviteCalls  int
	failInvite   bool
	downloadFn   func(messageID, fileKey, destDir string) (string, error)
}

func (f *fakeFeishuBridge) GetChatInfo(_ context.Context, chatID string) (*feishuChatInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if info, ok := f.chatInfos[chatID]; ok {
		return info, nil
	}
	return nil, fmt.Errorf("chat %s not found", chatID)
}

func (f *fakeFeishuBridge) ListChatBots(_ context.Context, chatID string) ([]feishuChatBot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chatBots[chatID], nil
}

func (f *fakeFeishuBridge) ListChatMessages(_ context.Context, chatID string, _ int) ([]feishuChatMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chatMessages[chatID], nil
}

func (f *fakeFeishuBridge) InviteBotToChat(_ context.Context, _, botAppID string) (bool, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inviteCalls++
	if f.failInvite {
		return false, []string{botAppID}, nil
	}
	return true, nil, nil
}

func (f *fakeFeishuBridge) DownloadMessageImage(_ context.Context, messageID, fileKey, destDir string) (string, error) {
	f.mu.Lock()
	fn := f.downloadFn
	f.mu.Unlock()
	if fn != nil {
		return fn(messageID, fileKey, destDir)
	}
	return "", fmt.Errorf("download not configured")
}

type fakeEventSender struct {
	mu     sync.Mutex
	events []wire.AssistantEventParams
}

func (s *fakeEventSender) sendEvent(_ context.Context, _ conversationTarget, p wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, p)
	return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, nil
}

func TestMentionPolicyBlacklistAndHotReload(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "policy.json")
	pInit := defaultMentionPolicy()
	pInit.BlockedChatIDs = []string{"9000000000000000001", "oc_demo_blocked_1", "oc_demo_blocked_2"}
	raw, _ := json.Marshal(pInit)
	if err := os.WriteFile(policyPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	loader := newMentionPolicyLoader(policyPath)
	loader.SetExtraBlockedIDs(map[string]bool{"oc_demo_cfg_blocked": true})
	p := loader.Load()

	blockedCases := []struct {
		name      string
		numID     string
		openID    string
		chatNames []string
	}{
		{"Policy numeric ID", "9000000000000000001", "", []string{"Demo Chat"}},
		{"Policy oc ID", "", "oc_demo_blocked_1", []string{"Random"}},
		{"Config extra blocked_chat_ids", "", "oc_demo_cfg_blocked", []string{"Random"}},
		{"Team align keyword", "111", "", []string{"Demo Team Align"}},
		{"Weekly meeting keyword", "222", "", []string{"产品反馈周会"}},
		{"Regular meeting keyword", "223", "", []string{"研发例会"}},
		{"Confidential keyword", "224", "", []string{"【保密】专项群"}},
		{"All hands keyword", "333", "", []string{"项目全员群"}},
		{"Routine meeting keyword", "444", "", []string{"服务例会"}},
	}
	for _, tc := range blockedCases {
		blocked, reason := p.CheckChatBlocked(tc.numID, tc.openID, tc.chatNames...)
		if !blocked || reason == "" {
			t.Errorf("%s: expected blocked with reason, got blocked=%v reason=%q", tc.name, blocked, reason)
		}
	}

	if blocked, reason := p.CheckChatBlocked("9000000000000000099", "oc_demo_normal_chat", "张三, 李四"); blocked {
		t.Fatalf("expected normal group to pass, got blocked: %s", reason)
	}
	if ignored, _ := p.CheckSenderIgnored("999", "诊断助手"); !ignored {
		t.Fatal("expected bot sender to be ignored")
	}
	if ignored, _ := p.CheckTextIgnored("@张三 不用查了，已解决"); !ignored {
		t.Fatal("expected ignore text marker to be filtered")
	}

	updated := pInit
	updated.BlockedChatIDs = append(updated.BlockedChatIDs, "oc_demo_newly_blocked")
	raw2, _ := json.Marshal(updated)
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(policyPath, raw2, 0o600); err != nil {
		t.Fatal(err)
	}
	p2 := loader.Load()
	if blocked, _ := p2.CheckChatBlocked("", "oc_demo_newly_blocked", "测试群"); !blocked {
		t.Fatal("expected hot-reloaded policy to block oc_demo_newly_blocked")
	}
	if blocked, _ := p2.CheckChatBlocked("", "oc_demo_cfg_blocked", "测试群"); !blocked {
		t.Fatal("expected config extra blocked_chat_ids to remain active after hot reload")
	}
}

func setupTempArchiveDB(t *testing.T, sqlStmts string) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "messages.db")
	py := `
import sqlite3, sys
conn = sqlite3.connect(sys.argv[1])
conn.executescript("""
CREATE TABLE chats (
	chat_id VARCHAR(32) PRIMARY KEY,
	name VARCHAR(256),
	chat_type INTEGER
);
CREATE TABLE messages (
	id INTEGER PRIMARY KEY,
	msg_id VARCHAR(32) NOT NULL,
	chat_id VARCHAR(32) NOT NULL,
	chat_name VARCHAR(256),
	chat_type INTEGER,
	sender_id VARCHAR(32),
	sender_name VARCHAR(256),
	msg_type INTEGER,
	msg_type_name VARCHAR(32),
	content TEXT,
	content_data TEXT,
	create_time BIGINT,
	recalled_at DATETIME,
	root_id VARCHAR(32),
	parent_id VARCHAR(32),
	anchor VARCHAR(32)
);
""" + sys.argv[2])
conn.commit()
conn.close()
`
	cmd := exec.Command("/usr/bin/python3", "-c", py, dbPath, sqlStmts)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create temp sqlite db: %v (%s)", err, string(out))
	}
	return dbPath
}

func appendTempArchiveSQL(t *testing.T, dbPath, sqlStmts string) {
	t.Helper()
	py := `
import sqlite3, sys
conn = sqlite3.connect(sys.argv[1])
conn.executescript(sys.argv[2])
conn.commit()
conn.close()
`
	cmd := exec.Command("/usr/bin/python3", "-c", py, dbPath, sqlStmts)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("append temp sqlite db: %v (%s)", err, string(out))
	}
}

func TestMentionWatcherWatermarkAndAssistantEventDelivery(t *testing.T) {
	dbPath := setupTempArchiveDB(t, `
INSERT INTO chats VALUES ('oc_demo_chat_1', '张三, 李四', 2);
INSERT INTO chats VALUES ('9000000000000000020', 'Demo Team Align', 2);
INSERT INTO messages (id, msg_id, chat_id, chat_name, chat_type, sender_id, sender_name, msg_type, msg_type_name, content, content_data, create_time)
VALUES (10, 'hist_1', 'oc_demo_chat_1', '张三, 李四', 2, '1000000000000000002', '李四', 4, 'TEXT', '@张三 历史消息不应回放', '{"_archive_mention_ids":["1000000000000000001"]}', 1797820000);
`)
	cfg := defaultExtConfig()
	cfg.ArchiveDBPath = dbPath
	cfg.MentionPolicyPath = filepath.Join(filepath.Dir(dbPath), "missing-use-default.json")
	cfg.OwnerNumericID = "1000000000000000001"
	cfg.OwnerOpenID = "ou_demo_owner"
	cfg.AppID = "cli_demo_app"

	feishu := &fakeFeishuBridge{
		chatInfos: map[string]*feishuChatInfo{
			"oc_demo_chat_1": {
				ChatID: "oc_demo_chat_1", Name: "San Zhang, Si Li", ZhName: "张三, 李四",
				External: false, MemberCount: 2,
			},
		},
		chatBots: map[string][]feishuChatBot{"oc_demo_chat_1": {}},
		chatMessages: map[string][]feishuChatMessage{
			"oc_demo_chat_1": {
				{
					ChatID: "oc_demo_chat_1", MessageID: "om_new_live_1", ThreadID: "omt_live_1",
					Content: "@张三 检查下上午的限流问题", CreateTime: "2026-12-21 10:58",
					Sender: feishuSender{ID: "ou_demo_user_2", Name: "李四"}, Mentions: []feishuMention{{ID: cfg.OwnerOpenID, Name: "张三"}},
				},
			},
		},
	}

	evSender := &fakeEventSender{}
	w := newMentionWatcher(cfg, newMentionPolicyLoader(cfg.MentionPolicyPath), newSQLitePyReader(), feishu, evSender)

	if err := w.pollOnce(context.Background()); err != nil {
		t.Fatalf("first pollOnce: %v", err)
	}
	if len(evSender.events) != 0 {
		t.Fatalf("expected 0 historical events on first poll, got %d", len(evSender.events))
	}

	time.Sleep(15 * time.Millisecond)
	appendTempArchiveSQL(t, dbPath, `
INSERT INTO messages (id, msg_id, chat_id, chat_name, chat_type, sender_id, sender_name, msg_type, msg_type_name, content, content_data, create_time)
VALUES
(11, 'blk_1', '9000000000000000020', 'Demo Team Align', 2, '1000000000000000002', '李四', 4, 'TEXT', '@张三 周会同步一下', '{"_archive_mention_ids":["1000000000000000001"]}', 1797821910),
(12, 'om_new_live_1', 'oc_demo_chat_1', '张三, 李四', 2, '1000000000000000002', '李四', 4, 'TEXT', '@张三 检查下上午的限流问题', '{"_archive_mention_ids":["1000000000000000001"]}', 1797821917);
`)

	if err := w.pollOnce(context.Background()); err != nil {
		t.Fatalf("second pollOnce: %v", err)
	}
	if len(evSender.events) != 1 {
		t.Fatalf("expected exactly 1 delivered event (blacklisted filtered), got %d", len(evSender.events))
	}
	ev := evSender.events[0]
	if ev.Key != "feishu-mention:oc_demo_chat_1:om_new_live_1" {
		t.Fatalf("unexpected event key: %s", ev.Key)
	}
	if !strings.Contains(ev.ActionHint, "feishuoncall_invite_and_dispatch") || !strings.Contains(ev.ActionHint, "feishuoncall_complete") {
		t.Fatalf("expected action_hint to guide native feishuoncall_* tools, got %q", ev.ActionHint)
	}
}

func TestAssistantEventPermissionWithExttestHub(t *testing.T) {
	dataDir := t.TempDir()
	prog, a := newTestProgram(t, dataDir)
	cfg := json.RawMessage(fmt.Sprintf(`{"mention_watcher_enabled":false,"data_dir":%q}`, dataDir))
	h := exttest.Start(t, manifest, exttest.Serve(t, prog), cfg)
	var got wire.AssistantEventParams
	h.Answer("assistant.event", func(raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &got); err != nil {
			return nil, err
		}
		return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryQueued}, nil
	})

	a.mu.Lock()
	hub := a.hub
	a.mu.Unlock()
	ev := buildMentionAssistantEvent(defaultExtConfig(),
		archiveMessage{ChatName: "测试群", SenderName: "李四", Content: "@张三 看看缓存限流"},
		mentionDryRunResult{OpenChatID: "oc_demo_test", DisplayChatName: "测试群", OpenMsgID: "om_test", ThreadID: "omt_test"},
	)
	res, err := hub.AssistantEvent(context.Background(), ev)
	if err != nil || res.Delivery != wire.AssistantEventDeliveryQueued {
		t.Fatalf("hub.AssistantEvent failed: res=%+v err=%v", res, err)
	}
	if got.Key != "feishu-mention:oc_demo_test:om_test" || got.Replace != wire.AssistantEventReplaceFalse {
		t.Fatalf("hub received unexpected event: %+v", got)
	}
}

func TestInviteAndDispatchTool(t *testing.T) {
	dataDir := t.TempDir()
	feishu := &fakeFeishuBridge{
		chatInfos: map[string]*feishuChatInfo{
			"oc_demo_ok_new": {ChatID: "oc_demo_ok_new", Name: "队列测试群", ZhName: "队列测试群", External: false, MemberCount: 12},
			"oc_demo_ext":    {ChatID: "oc_demo_ext", Name: "客户群", External: true, MemberCount: 5},
			"oc_demo_huge":   {ChatID: "oc_demo_huge", Name: "超大内部群", External: false, MemberCount: 500},
			"oc_demo_weekly": {ChatID: "oc_demo_weekly", Name: "项目周会群", External: false, MemberCount: 20},
		},
		chatBots: map[string][]feishuChatBot{"oc_demo_ok_new": {}, "oc_demo_ext": {}, "oc_demo_weekly": {}, "oc_demo_huge": {}},
		chatMessages: map[string][]feishuChatMessage{
			"oc_demo_ok_new": {
				{MessageID: "om_1", Content: "@张三 缓存索引失败", CreateTime: "2026-12-21 11:00", Sender: feishuSender{Name: "李四"}},
			},
		},
	}

	var larkCalls []string
	a := newExtensionApp("诊断助手")
	a.disableConsumers = true
	a.customBotLarkAPI = makeMockBotLarkAPI(&larkCalls)
	a.feishu = feishu
	a.inviteSettleDelay = time.Millisecond
	t.Cleanup(a.close)

	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config: json.RawMessage(fmt.Sprintf(`{"mention_watcher_enabled":false,"data_dir":%q,"app_id":"cli_demo_app","blocked_chat_ids":"oc_demo_blocked","max_group_members":300}`, dataDir)),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	mcp := a.mcpToolsHandler()

	// 1. Blacklisted chat_id rejected
	_, err := mcp(context.Background(), "do", json.RawMessage(`{"contribution":"feishuoncall_invite_and_dispatch","request_id":"r_blk","args":{"chat_id":"oc_demo_blocked","chat_name":"普通群名","text":"test"}}`))
	if err == nil || !strings.Contains(err.Error(), "blocklist") {
		t.Fatalf("expected blacklist error, got %v", err)
	}
	// 2. Hidden weekly chat name rejected
	_, err = mcp(context.Background(), "do", json.RawMessage(`{"contribution":"feishuoncall_invite_and_dispatch","request_id":"r_wk","args":{"chat_id":"oc_demo_weekly","text":"test"}}`))
	if err == nil || !strings.Contains(err.Error(), "blocklist") {
		t.Fatalf("expected hidden weekly blacklist error, got %v", err)
	}
	// 3. External group rejected
	_, err = mcp(context.Background(), "do", json.RawMessage(`{"contribution":"feishuoncall_invite_and_dispatch","request_id":"r_ext","args":{"chat_id":"oc_demo_ext","text":"test"}}`))
	if err == nil || !strings.Contains(err.Error(), "external group") {
		t.Fatalf("expected external group error, got %v", err)
	}
	// 4. Oversized group rejected
	_, err = mcp(context.Background(), "do", json.RawMessage(`{"contribution":"feishuoncall_invite_and_dispatch","request_id":"r_big","args":{"chat_id":"oc_demo_huge","text":"test"}}`))
	if err == nil || !strings.Contains(err.Error(), "exceeds the limit") {
		t.Fatalf("expected member cap error, got %v", err)
	}

	// 5. Normal group without bot: suppress-bot-added in-memory + invite + auto-context + dispatch
	evSender := &fakeEventSender{}
	a.currentBot().sender = evSender
	rawRes, err := mcp(context.Background(), "do", json.RawMessage(`{"contribution":"feishuoncall_invite_and_dispatch","request_id":"r_ok_1","args":{"chat_id":"oc_demo_ok_new","chat_name":"队列测试群","message_id":"om_1","thread_id":"omt_demo_shared","sender_name":"李四","text":"@张三 缓存索引失败"}}`))
	if err != nil {
		t.Fatalf("invite_and_dispatch failed: %v", err)
	}
	var out inviteAndDispatchResult
	if err := json.Unmarshal([]byte(rawRes.(wire.MCPToolCallResult).Text), &out); err != nil {
		t.Fatalf("unmarshal tool result: %v (%s)", err, rawRes.(wire.MCPToolCallResult).Text)
	}
	if !out.OK || !out.InvitedNow || out.CaseID == "" || out.CaseSeq != 1 || out.Deduped {
		t.Fatalf("unexpected invite_and_dispatch result: %+v", out)
	}
	if feishu.inviteCalls != 1 {
		t.Fatalf("expected invite=1, got %d", feishu.inviteCalls)
	}
	// Default skip_persona_event=true prevents duplicate assistant.event ping-pong
	if len(evSender.events) != 0 {
		t.Fatalf("expected 0 assistant events when skip_persona_event defaults to true, got %d", len(evSender.events))
	}
	// Verify suppress-bot-added was registered in memory
	a.currentBot().mu.Lock()
	supUntil := a.currentBot().suppressBotAddedUntil["oc_demo_ok_new"]
	a.currentBot().mu.Unlock()
	if !time.Now().Before(supUntil) {
		t.Fatalf("expected suppressBotAddedUntil to be active for oc_demo_ok_new")
	}

	// 6. Bot already in chat -> skips invite
	feishu.chatBots["oc_demo_ok_new"] = []feishuChatBot{{AppID: "cli_demo_app", Name: "诊断助手"}}
	rawRes2, err := mcp(context.Background(), "do", json.RawMessage(`{"contribution":"feishuoncall_invite_and_dispatch","request_id":"r_ok_2","args":{"chat_id":"oc_demo_ok_new","message_id":"om_2","thread_id":"omt_demo_shared","text":"继续追查"}}`))
	if err != nil {
		t.Fatalf("second invite_and_dispatch failed: %v", err)
	}
	var out2 inviteAndDispatchResult
	_ = json.Unmarshal([]byte(rawRes2.(wire.MCPToolCallResult).Text), &out2)
	if !out2.OK || out2.InvitedNow || !out2.IsFollowup || out2.CaseID != out.CaseID {
		t.Fatalf("expected invited_now=false followup=true when bot already in chat, got %+v", out2)
	}
	if feishu.inviteCalls != 1 {
		t.Fatalf("expected inviteCalls to remain 1, got %d", feishu.inviteCalls)
	}
}

func TestSameMinuteMessageOrderingRegression(t *testing.T) {
	const (
		ownerOpenID = "ou_demo_owner"
		botAppID    = "cli_demo_bot"
	)
	target := archiveMessage{ChatID: "oc_example", MsgID: "om_26",
		SenderName: "王五",
		Content:    "@张三 麻烦看下这个问题",
		CreateTime: time.Date(2026, 12, 21, 15, 23, 30, 0, time.Local).Unix(),
	}

	descMsgsUnreplied := []feishuChatMessage{
		{
			ChatID: "oc_example", MessageID: "om_26", MessagePosition: 26, Content: "@张三 麻烦看下这个问题", CreateTime: "2026-12-21 15:23",
			Sender: feishuSender{ID: "ou_demo_user_3", Name: "王五"}, Mentions: []feishuMention{{ID: ownerOpenID, Name: "张三"}},
		},
		{
			ChatID: "oc_example", MessageID: "om_25", MessagePosition: 25, Content: "11", CreateTime: "2026-12-21 15:23",
			Sender: feishuSender{ID: ownerOpenID, Name: "张三"},
		},
	}
	matched, replied, repliedBy := matchFeishuMessageAndReplies(descMsgsUnreplied, target, ownerOpenID, botAppID)
	if matched == nil || matched.MessageID != "om_26" || replied {
		t.Fatalf("expected unreplied om_26, got matched=%+v replied=%v by=%q", matched, replied, repliedBy)
	}

	descMsgsReplied := []feishuChatMessage{
		{
			ChatID: "oc_example", MessageID: "om_27", MessagePosition: 27, Content: "收到", CreateTime: "2026-12-21 15:23",
			Sender: feishuSender{ID: ownerOpenID, Name: "张三"},
		},
		{
			ChatID: "oc_example", MessageID: "om_26", MessagePosition: 26, Content: "@张三 麻烦看下这个问题", CreateTime: "2026-12-21 15:23",
			Sender: feishuSender{ID: "ou_demo_user_3", Name: "王五"}, Mentions: []feishuMention{{ID: ownerOpenID, Name: "张三"}},
		},
	}
	matched2, replied2, repliedBy2 := matchFeishuMessageAndReplies(descMsgsReplied, target, ownerOpenID, botAppID)
	if matched2 == nil || matched2.MessageID != "om_26" || !replied2 || !strings.HasPrefix(repliedBy2, "owner:") {
		t.Fatalf("expected replied by owner, got matched=%+v replied=%v by=%q", matched2, replied2, repliedBy2)
	}
}
