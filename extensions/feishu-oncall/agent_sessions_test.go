package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAgentSessionsOneCasePerSessionTitlesAndLimit(t *testing.T) {
	b := routingBot(t)
	s := b.store
	_, err := s.db.Exec(`
 WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<65)
 INSERT INTO oncall_cases(id,seq,chat_id,thread_id,chat_name,title,severity,status,needs_code_change,root_cause,created_at,updated_at)
 SELECT 'rcase_'||i, i, 'oc_demo', '', '值班群', '问题'||i,
   CASE WHEN i=65 THEN 'P1' WHEN i=64 THEN 'P0' WHEN i=63 THEN 'P2' ELSE 'P2' END,
   CASE WHEN i=65 THEN 'open' WHEN i=64 THEN 'investigating' WHEN i=63 THEN 'closed' ELSE 'open' END,
   CASE WHEN i IN (65, 63) THEN 1 ELSE 0 END,
   '根因'||i, 100*i, 100*i+50 FROM n;
 `)
	if err != nil {
		t.Fatal(err)
	}

	a := newExtensionApp("诊断助手")
	a.store = s
	a.bot = b
	a.bot.setChannelReady("im.message.receive_v1", true)
	ag := a.agentSourceHandler()

	call := func(method, params string) map[string]any {
		t.Helper()
		raw, err := ag(context.Background(), method, json.RawMessage(params))
		if err != nil {
			t.Fatalf("%s failed: %v", method, err)
		}
		return raw.(map[string]any)
	}

	statusRes := call("status", "{}")
	accts := statusRes["accounts"].([]map[string]any)
	if len(accts) != 1 || accts[0]["sessionCount"] != agentSessionsLimit {
		t.Fatalf("expected sessionCount=%d, got %+v", agentSessionsLimit, accts)
	}

	sessions := func() []map[string]any { return call("sessions", "{}")["sessions"].([]map[string]any) }
	rows := sessions()
	if len(rows) != agentSessionsLimit {
		t.Fatalf("expected %d sessions (capped), got %d", agentSessionsLimit, len(rows))
	}

	if rows[0]["sessionKey"] != "rcase_65" || rows[0]["title"] != "#65 [P1·需改码] 问题65" || rows[0]["onTopRankTimeMs"] != int64(6550) || rows[0]["unreadCount"] != 1 {
		t.Fatalf("unexpected row 0: %+v", rows[0])
	}

	if rows[1]["sessionKey"] != "rcase_64" || rows[1]["title"] != "#64 [P0·排查中] 问题64" {
		t.Fatalf("unexpected row 1: %+v", rows[1])
	}

	if rows[2]["sessionKey"] != "rcase_63" || rows[2]["title"] != "#63 [P2·已闭环] 问题63" {
		t.Fatalf("unexpected row 2: %+v", rows[2])
	}
	if _, hasTop := rows[2]["onTopRankTimeMs"]; hasTop {
		t.Fatalf("closed case must not set onTopRankTimeMs: %+v", rows[2])
	}

	if rows[3]["sessionKey"] != "rcase_62" || rows[3]["title"] != "#62 [P2] 问题62" {
		t.Fatalf("unexpected row 3: %+v", rows[3])
	}

	// mark_read clears unreadCount for that case_id
	call("mark_read", `{"session_key":"rcase_65"}`)
	if sessions()[0]["unreadCount"] != 0 {
		t.Fatal("unreadCount did not clear after mark_read")
	}
}

func TestAgentMessagesSummaryPaginationSearchAndSendToMainAgent(t *testing.T) {
	hub := &testMainAgentHub{}
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	cfg.AppID = "cli_demo"
	cfg.OwnerOpenID = "ou_demo_owner"
	cfg.GroupMessagesOnly = true

	s, err := openOncallStore(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	b := newFeishuBot(s, cfg, newMainAgentEventSender(hub))
	b.disableConsumers = true
	b.customLarkAPI = makeMockBotLarkAPI(nil)
	defer b.Stop()

	_, err = s.db.Exec(`
 INSERT INTO oncall_cases(
   id, seq, chat_id, chat_name, thread_id, root_message_id, title, severity, status,
   business_ids_json, log_ids_json, service, region, root_cause, recommended_action,
   needs_code_change, persona_todo_id, persona_session_id, created_at, updated_at
 ) VALUES (
   'rcase_101', 101, 'oc_demo_101', '核心测试群', 'omt_101', 'om_root_101',
   '索引超时排查', 'P1', 'open',
   '["request_id=m_demo"]', '["log_example_101"]', 'demo.search.svc', 'zone-a',
   '下游回调队列积压', '提升消费者并发度', 1, 'todo_101', 'sess_101', 1000, 2000
 );
 INSERT INTO oncall_runs(id, case_id, trigger_message_id, sender_name, model, status, output_text, started_at, finished_at) VALUES
   ('rrun_101_1', 'rcase_101', 'om_1', '同事A', 'persona-managed', 'completed', '第一轮结论：确认队列积压', 1100, 1200),
   ('rrun_101_2', 'rcase_101', 'om_2', '同事B', 'persona-managed', 'completed', '第二轮结论：补充监控指标', 1300, 1400);
 INSERT INTO persona_jobs(id, case_id, case_seq, run_id, chat_id, thread_id, trigger_text, created_at, updated_at) VALUES
   ('pjob_1', 'rcase_101', 101, 'rrun_101_1', 'oc_demo_101', 'omt_101', '为什么索引超时？', 1100, 1200),
   ('pjob_2', 'rcase_101', 101, 'rrun_101_2', 'oc_demo_101', 'omt_101', '请补充监控曲线', 1300, 1400);
 `)
	if err != nil {
		t.Fatal(err)
	}

	a := newExtensionApp("诊断助手")
	a.cfg = cfg
	a.store = s
	a.bot = b
	ag := a.agentSourceHandler()

	// 1. Legacy chat_id:thread_id sessionKey returns clear not_found error (does not crash)
	for _, legacyKey := range []string{"oc_demo_101:", "oc_demo_101:omt_101", "rcase_missing"} {
		for _, method := range []string{"messages", "send"} {
			_, err := ag(context.Background(), method, json.RawMessage(fmt.Sprintf(`{"session_key":%q,"text":"追问"}`, legacyKey)))
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != "not_found" {
				t.Fatalf("method=%s key=%q: expected ext.Error(not_found), got %v", method, legacyKey, err)
			}
		}
	}

	// 2. Messages paginated cleanly: 1 overview + 2*(trigger+reply) = 5 messages
	var collected []map[string]any
	cursor := ""
	for {
		raw, err := ag(context.Background(), "messages", json.RawMessage(fmt.Sprintf(`{"session_key":"rcase_101","limit":2,"cursor":%q}`, cursor)))
		if err != nil {
			t.Fatalf("messages page cursor=%q: %v", cursor, err)
		}
		page := raw.(map[string]any)
		msgs := page["messages"].([]map[string]any)
		if len(msgs) == 0 || len(msgs) > 2 {
			t.Fatalf("invalid page size: %d", len(msgs))
		}
		collected = append(msgs, collected...)
		if page["hasMore"] != true {
			break
		}
		cursor = page["nextCursor"].(string)
	}
	if len(collected) != 5 {
		t.Fatalf("expected 5 total messages, got %d", len(collected))
	}
	overviewText := collected[0]["blocks"].([]map[string]any)[0]["text"].(string)
	for _, want := range []string{"#101", "索引超时排查", "open", "P1", "true", "核心测试群", "demo.search.svc", "zone-a", "request_id=m_demo", "log_example_101", "下游回调队列积压", "提升消费者并发度"} {
		if !strings.Contains(overviewText, want) {
			t.Fatalf("overview missing %q:\n%s", want, overviewText)
		}
	}
	if !strings.Contains(collected[1]["blocks"].([]map[string]any)[0]["text"].(string), "为什么索引超时") {
		t.Fatalf("expected trigger text in run 1 user msg: %+v", collected[1])
	}
	if collected[2]["blocks"].([]map[string]any)[0]["text"].(string) != "第一轮结论：确认队列积压" {
		t.Fatalf("unexpected run 1 reply: %+v", collected[2])
	}

	// 3. Search returns sessionKey=case_id and #seq title
	searchRaw, err := ag(context.Background(), "search", json.RawMessage(`{"q":"队列积压"}`))
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	hits := searchRaw.(map[string]any)["hits"].([]map[string]any)
	if len(hits) == 0 || hits[0]["sessionKey"] != "rcase_101" || !strings.HasPrefix(hits[0]["title"].(string), "#101 [P1·需改码]") {
		t.Fatalf("unexpected search hits: %+v", hits)
	}

	// 4. Send follow-up from Agents panel routes directly to Main Agent with owner identity and existing_persona_* ids
	sendParams := json.RawMessage(`{"session_key":"rcase_101","client_id":"cid-101","text":"请进一步核查消费延迟"}`)
	sendRaw, err := ag(context.Background(), "send", sendParams)
	if err != nil {
		t.Fatalf("agentsrc.send: %v", err)
	}
	sendOut := sendRaw.(map[string]any)
	if sendOut["case_id"] != "rcase_101" || sendOut["seq"] != 101 {
		t.Fatalf("unexpected send output: %+v", sendOut)
	}
	// Idempotent retry
	if _, err := ag(context.Background(), "send", sendParams); err != nil {
		t.Fatalf("agentsrc.send duplicate: %v", err)
	}

	evs := hub.snapshot()
	if len(evs) != 1 {
		t.Fatalf("expected exactly 1 Main Agent event, got %d", len(evs))
	}
	if evs[0].ConversationID != "" || evs[0].Replace != wire.AssistantEventReplaceFalse {
		t.Fatalf("expected Main Agent direct event, got %+v", evs[0])
	}
	if !strings.Contains(evs[0].Body, "- existing_persona_todo_id: todo_101") || !strings.Contains(evs[0].Body, "- existing_persona_session_id: sess_101") {
		t.Fatalf("expected existing_persona_* ids in follow-up event body:\n%s", evs[0].Body)
	}
	runs, err := s.ListRuns("rcase_101", 10)
	if err != nil || len(runs) != 3 {
		t.Fatalf("expected 3 runs after follow-up, got %d err=%v", len(runs), err)
	}
	if runs[2].TriggerSenderID != cfg.OwnerOpenID {
		t.Fatalf("expected TriggerSenderID=%q persisted on new run, got %q", cfg.OwnerOpenID, runs[2].TriggerSenderID)
	}
}
