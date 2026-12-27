package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCaseFiltersBeforeLimit(t *testing.T) {
	b := routingBot(t)
	a := newExtensionApp("On-call")
	a.bot, a.store, a.cfg = b, b.store, b.cfg
	_, err := b.store.db.Exec(`
		INSERT INTO oncall_cases(id,seq,chat_id,title,status,needs_code_change,business_ids_json,log_ids_json,created_at,updated_at)
		VALUES ('case_old',42,'oc_old','Résumé 50%_off','needs_correction',1,'["foo","bar"]','["log42"]',1,1);
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<205)
		INSERT INTO oncall_cases(id,seq,chat_id,title,status,created_at,updated_at)
		SELECT 'new_'||i,i+100,'oc_new','recent','closed',i+1,i+1 FROM n;`)
	if err != nil {
		t.Fatal(err)
	}
	for _, chat := range []string{"oc_old", "oc_new"} {
		if err := b.store.RecordChatType(chat, "group"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(args string, want bool) {
		t.Helper()
		res, err := a.mcpCall(context.Background(), wire.MCPToolCallParams{
			ConversationID: "owner", Contribution: "feishuoncall_cases", Args: wire.MCPToolArguments(args),
		})
		if err != nil || strings.Contains(res.Text, "case_old") != want {
			t.Errorf("%s: want old case %t, got %q, %v", args, want, res.Text, err)
		}
	}
	for _, args := range []string{
		`{"seq":42}`, `{"query":"RÉSUMÉ"}`, `{"query":"foo bar"}`, `{"query":"log42"}`,
		`{"chat_id":"oc_old"}`, `{"status":"active"}`, `{"status":"NEEDS_CORRECTION"}`,
		`{"needs_code_change":true}`, `{"query":"#42","seq":42,"chat_id":"oc_old","limit":1}`,
	} {
		check(args, true)
	}
	check(`{"seq":42,"status":"closed"}`, false)
	check(`{"query":"50%_of_"}`, false)
	b.blockedChatIDs["oc_new"] = true
	check(`{"limit":1}`, true)
	b.blockedChatIDs["oc_old"] = true
	check(`{"seq":42}`, false)
	delete(b.blockedChatIDs, "oc_old")
	delete(b.blockedChatIDs, "oc_new")

	for _, state := range []uiState{{Tab: "all", Q: "log42"}, {Tab: "action"}, {Tab: "active"}} {
		v, err := a.renderHome(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 3, State: ext.EncodeState(state)}})
		raw, _ := json.Marshal(v)
		if err != nil || !strings.Contains(string(raw), "open:case_old") {
			t.Errorf("missing old case for %+v: %v", state, err)
		}
	}
	inbox, err := a.connectorHandler()(context.Background(), "inbox.collect", json.RawMessage(`{"contribution":"feishuoncall"}`))
	if err != nil {
		t.Fatal(err)
	}
	if things := inbox.(wire.ConnectorCollectResult).Things; len(things) != 1 || things[0].Thread != "case_old" {
		t.Errorf("unexpected inbox: %v", things)
	}
	card, err := a.renderOverviewCard(context.Background(), &ext.UIRequest{})
	raw, _ := json.Marshal(card)
	if err != nil || !strings.Contains(string(raw), "#42 ") {
		t.Errorf("missing old case in overview: %v", err)
	}
	a.pollOnce(context.Background())
	if a.lastBadge != "1" {
		t.Errorf("expected one actionable case, got badge %q", a.lastBadge)
	}
	syncPublicMemoryIndex(b.cfg.DataDir, b.store)
	_, _, _, _, _, activePath, _ := memoryPaths(b.cfg.DataDir)
	if data, err := os.ReadFile(activePath); err != nil || !strings.Contains(string(data), "case_old") {
		t.Errorf("missing active case in index: %v", err)
	}
}

func TestRecentRunsAndMessageCursorBeyondLimit(t *testing.T) {
	b := routingBot(t)
	_, err := b.store.db.Exec(`
		INSERT INTO oncall_cases(id,seq,chat_id,created_at,updated_at) VALUES ('rcase_old',42,'oc_old',1,1);
		WITH RECURSIVE n(i) AS (SELECT 205 UNION ALL SELECT i-1 FROM n WHERE i>1)
		INSERT INTO oncall_runs(id,case_id,started_at)
		SELECT printf('run_%03d',i),'rcase_old',i/3 FROM n;`)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := b.store.ListRuns("rcase_old", 200)
	if err != nil || len(runs) != 200 || runs[0].ID != "run_006" || runs[199].ID != "run_205" {
		t.Fatalf("wrong 200-run window: %d rows, %v", len(runs), err)
	}
	d, err := b.GetCaseDetail("rcase_old")
	if err != nil || len(d.Runs) != 50 {
		t.Fatalf("expected 50 recent runs, got %v, %v", d, err)
	}
	for i, run := range d.Runs {
		if run.ID != fmt.Sprintf("run_%03d", i+156) {
			t.Errorf("detail row %d: got %s, want run %d", i, run.ID, i+156)
			break
		}
	}
	cursor := ""
	for end := 411; end > 0; {
		page, err := b.store.agentMessages("rcase_old", cursor, 57, "")
		if err != nil {
			t.Fatal(err)
		}
		msgs := page["messages"].([]map[string]any)
		if len(msgs) != min(57, end) {
			t.Fatalf("unexpected page length %d at %d", len(msgs), end)
		}
		for i, msg := range msgs {
			pos := end - len(msgs) + i + 1
			want := "rcase_old:overview"
			if pos > 1 {
				want = fmt.Sprintf("run_%03d:%s", pos/2, []string{"trigger", "reply"}[pos%2])
			}
			if msg["position"] != pos || msg["externalId"] != want {
				t.Fatalf("position %d: want %s, got %v at %v", pos, want, msg["externalId"], msg["position"])
			}
		}
		if cursor == "" {
			// An append must not move the boundary of an in-flight page.
			if _, err := b.store.db.Exec("INSERT INTO oncall_runs(id,case_id,started_at) VALUES ('latest','rcase_old',100)"); err != nil {
				t.Fatal(err)
			}
		}
		end -= len(msgs)
		cursor, _ = page["nextCursor"].(string)
		if page["hasMore"] != (end > 0) || (cursor != "") != (end > 0) {
			t.Fatalf("incorrect cursor %q at %d", cursor, end)
		}
	}
	page, err := b.store.agentMessages("rcase_old", "", 1, "")
	if err != nil || page["messages"].([]map[string]any)[0]["externalId"] != "latest:reply" {
		t.Fatalf("refresh missed latest run: %v, %v", page, err)
	}
}
