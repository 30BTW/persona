package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestGroupRoutesValidation(t *testing.T) {
	for _, pair := range [][2]string{
		{`{"oc_demo":["cli_demo"]}`, ""},
		{`{"oc_demo":["cli_example_monitor"]}`, `{"oc_demo":""}`},
		{`{"oc_demo":[]}`, ""},
		{`{"oc_demo":"*"}`, ""},
		{"", `{"oc_example_temp":"oc_missing/id"}`},
		{"", `{"oc_demo":null}`},
	} {
		cfg := extConfig{AppID: "cli_demo", AlertGroupsJSON: pair[0], IncidentGroupsJSON: pair[1]}
		if _, _, err := cfg.groupRoutes(); err == nil {
			t.Errorf("accepted bad routes %v", pair)
		}
	}
}

func monitoringBot(t *testing.T) *feishuBot {
	t.Helper()
	b := routingBot(t)
	b.cfg.AlertGroupsJSON = `{"oc_demo":["cli_example_monitor","ou_monitor"]}`
	var err error
	b.alertGroups, _, err = b.cfg.groupRoutes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func historyCard(id, raw string) map[string]any {
	return map[string]any{"message_id": id, "chat_id": "oc_demo", "msg_type": "interactive", "sender": map[string]any{"id": "cli_example_monitor", "sender_type": "app"}, "body": map[string]any{"content": raw}}
}

func TestGroupRoutesCriticalHistoryAndRecovery(t *testing.T) {
	b := monitoringBot(t)
	ctx := context.Background()
	critical := `{"incident_id":"evt-a","severity":"P1","title":"请求异常"}`
	send := func(id, sender, chat, kind, raw string) {
		t.Helper()
		if err := b.HandleMessageEvent(ctx, map[string]any{"event": map[string]any{
			"sender":  map[string]any{"sender_type": "app", "sender_id": map[string]any{"open_id": sender}},
			"message": map[string]any{"chat_id": chat, "chat_type": kind, "message_id": id, "message_type": "interactive", "content": raw},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	send("om_bad", "ou_other", "oc_demo", "group", critical)
	send("om_wrong", "ou_monitor", "oc_other", "group", critical)
	send("om_dm", "ou_monitor", "oc_demo", "p2p", critical)
	b.blockedChatIDs["oc_demo"] = true
	send("om_denied", "ou_monitor", "oc_demo", "group", critical)
	delete(b.blockedChatIDs, "oc_demo")
	if list, err := b.store.ListAlerts("", 20); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	send("om_a", "ou_monitor", "oc_demo", "group", critical)
	send("om_a", "ou_monitor", "oc_demo", "group", critical)
	send("om_b", "ou_monitor", "oc_demo", "group", `{"incident_id":"evt-b","severity":"P2","title":"请求异常"}`)
	b.customLarkAPI = func(_ context.Context, method, path string, p map[string]string, _ map[string]any) (map[string]any, error) {
		if method != "GET" || path != "/open-apis/im/v1/messages" || p["container_id"] != "oc_demo" {
			t.Fatal(method, path, p)
		}
		if p["page_token"] == "" {
			return map[string]any{"has_more": true, "page_token": "example_page", "items": []any{historyCard("om_a", critical), historyCard("om_again", critical)}}, nil
		}
		return map[string]any{"items": []any{historyCard("om_end", `{"incident_id":"evt-a","status":"recovered"}`)}}, nil
	}
	if err := b.pollAlerts(ctx, "oc_demo", 1, 2); err != nil {
		t.Fatal(err)
	}
	ev := b.sender.(*fakeEventSender)
	if len(ev.events) != 1 || !strings.Contains(ev.events[0].Body, "alert_critical") || ev.events[0].ConversationID != "" {
		t.Fatal(ev.events)
	}
	if n, _, err := b.store.CountCases(); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	app := newExtensionApp("test")
	app.bot = b
	app.store = b.store
	res, err := app.mcpCall(ctx, wire.MCPToolCallParams{ConversationID: "owner", Contribution: "feishuoncall_cases", Args: wire.MCPToolArguments(`{"alerts":true,"chat_id":"oc_demo"}`)})
	var records []alertTopic
	if err != nil || json.Unmarshal([]byte(res.Text), &records) != nil || len(records) != 2 {
		t.Fatal(res.Text, err)
	}
	a, err := b.store.AlertByMessage("oc_demo", "om_a")
	if err != nil || a == nil || a.Count != 3 || a.Status != "recovered" {
		t.Fatal(a, err)
	}
}

func TestGroupRoutesMentionBeforePollAndReusedCase(t *testing.T) {
	b := monitoringBot(t)
	ctx := context.Background()
	raw := `{"incident_id":"evt-a","severity":"P1","title":"请求异常"}`
	mock := b.customLarkAPI
	b.customLarkAPI = func(ctx context.Context, method, path string, p map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && path == "/open-apis/im/v1/messages/om_original" {
			return map[string]any{"items": []any{historyCard("om_original", raw)}}, nil
		}
		return mock(ctx, method, path, p, data)
	}
	events := b.sender.(*fakeEventSender)
	skip := true
	var caseID string
	for i, ref := range []string{"om_original", "om_repeat"} {
		id := fmt.Sprintf("om_human_%d", i)
		err := b.HandleMessageEvent(ctx, map[string]any{"message_id": id, "chat_id": "oc_demo", "chat_type": "group", "parent_id": ref, "content": "看下", "mentions": []any{map[string]any{"id": b.cfg.AppID}}})
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, func() bool {
			events.mu.Lock()
			defer events.mu.Unlock()
			return len(events.events) == i+1 && b.Status().ActiveRuns == 0
		})
		events.mu.Lock()
		body := events.events[i].Body
		events.mu.Unlock()
		if !strings.Contains(body, "alert_mention") || !strings.Contains(body, "evt-a") || !strings.Contains(body, caseID) {
			t.Fatal(body)
		}
		r, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_demo", MessageID: id, Text: "看下", SkipPersonaEvent: &skip})
		if err != nil || !r.Accepted || (i == 1 && (!r.IsFollowup || caseID != r.CaseID)) {
			t.Fatal(r, err)
		}
		caseID = r.CaseID
		finishDispatched(t, b)
		if err := b.ingestAlert(ctx, "oc_demo", "om_repeat", "", raw); err != nil {
			t.Fatal(err)
		}
	}
	topic, err := b.store.AlertByMessage("oc_demo", "om_repeat")
	if err != nil || topic.CaseID != caseID || topic.Count != 2 {
		t.Fatal(topic, err)
	}
	if n, _, _ := b.store.CountCases(); n != 1 {
		t.Fatal(n)
	}
}

func TestMonitorGroupHistory(t *testing.T) {
	b := monitoringBot(t)
	const instance = "0123456789abcdef01234567"
	const link = "https://monitor.example.com/alerts/" + instance
	const card = `{"title":"%s","elements":[[{"tag":"a","href":"%s?rule_id=123&view_key=%s","text":"详情"}]]}`
	for _, href := range []string{"https://monitor.example.com/rules/123", link + "/extra", "https://example.invalid/?next=" + link} {
		if parseAlertCard(fmt.Sprintf(card, "[warning]", href, "one")) != nil {
			t.Fatal("accepted non-instance URL", href)
		}
	}
	start := historyCard("om_start", fmt.Sprintf(card, "[critical] 请求超时", link, "one"))
	repeat := historyCard("om_repeat", fmt.Sprintf(card, "[critical] 请求超时", link, "two"))
	end := historyCard("om_end", fmt.Sprintf(card, "[已恢复][critical] 请求超时", link, "three"))
	end["thread_id"] = "omt_topic"
	reply := historyCard("om_reply", fmt.Sprintf(card, "[P1]", link, "reply"))
	reply["thread_id"], reply["root_id"] = "omt_topic", "om_end"
	b.customLarkAPI = func(_ context.Context, _, _ string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		return map[string]any{"items": []any{start, repeat, reply, end}}, nil
	}
	if err := b.pollAlerts(context.Background(), "oc_demo", 1, 2); err != nil {
		t.Fatal(err)
	}
	topics, err := b.store.ListAlerts("oc_demo", 10)
	if err != nil || len(topics) != 1 || topics[0].Count != 3 || topics[0].ID != instance || topics[0].Status != "recovered" || topics[0].CaseID != "" {
		t.Fatal(topics, err)
	}
}
