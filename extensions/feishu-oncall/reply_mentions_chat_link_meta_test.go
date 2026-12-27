package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReplyMentionsCardAndTextAndSafety(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "policy.json")

	type sentCall struct {
		path string
		body map[string]any
	}
	var mu sync.Mutex
	var sent []sentCall
	var failMembers bool

	mockAPI := func(_ context.Context, method, path string, _ map[string]string, body map[string]any) (map[string]any, error) {
		switch {
		case method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/chats/") && strings.HasSuffix(path, "/members"):
			if failMembers {
				return nil, fmt.Errorf("http 403 forbidden")
			}
			return map[string]any{
				"has_more": false,
				"items": []any{
					map[string]any{"member_id": "ou_demo_alpha", "name": "甲乙", "is_agent": false},
					map[string]any{"member_id": "ou_demo_beta", "name": " 丙丁 ", "is_agent": false},
					map[string]any{"member_id": "ou_demo_dup1", "name": "重名甲", "is_agent": false},
					map[string]any{"member_id": "ou_demo_dup2", "name": "重名甲", "is_agent": false},
					map[string]any{"member_id": "ou_demo_bot", "name": "诊断助手", "is_agent": true},
				},
			}, nil
		case method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/chats/"):
			return map[string]any{"name": "示例排障群", "chat_mode": "group"}, nil
		case method == "POST" && (strings.HasSuffix(path, "/messages") || strings.HasSuffix(path, "/reply")):
			mu.Lock()
			sent = append(sent, sentCall{path: path, body: body})
			idx := len(sent)
			mu.Unlock()
			return map[string]any{"message_id": fmt.Sprintf("om_reply_%d", idx)}, nil
		default:
			return map[string]any{}, nil
		}
	}

	app := newExtensionApp("诊断助手")
	app.disableConsumers = true
	app.customBotLarkAPI = mockAPI
	defer app.close()

	cfgJSON := fmt.Sprintf(`{"data_dir":%q,"mention_policy_path":%q,"app_id":"cli_demo_app"}`, dir, policyPath)
	if _, err := app.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfgJSON)}}, nil); err != nil {
		t.Fatalf("init: %v", err)
	}

	// Verify manifest schema advertises mention_names & mention_open_ids on feishuoncall_reply.
	var mf struct {
		Contributes struct {
			MCPTools []struct {
				ID          string         `json:"id"`
				InputSchema map[string]any `json:"input_schema"`
			} `json:"mcp_tools"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &mf); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	foundReplySchema := false
	for _, tool := range mf.Contributes.MCPTools {
		if tool.ID == "feishuoncall_reply" {
			props, _ := tool.InputSchema["properties"].(map[string]any)
			if _, ok := props["mention_names"]; !ok {
				t.Fatalf("feishuoncall_reply schema missing mention_names")
			}
			if _, ok := props["mention_open_ids"]; !ok {
				t.Fatalf("feishuoncall_reply schema missing mention_open_ids")
			}
			foundReplySchema = true
		}
	}
	if !foundReplySchema {
		t.Fatalf("feishuoncall_reply not found in manifest")
	}

	//    direct mention_open_ids, missing member warning, homonym warning, and @all stripping.
	rawArgs1, _ := json.Marshal(oncallReplyReq{
		ChatID:         "oc_demo_chat_1",
		Format:         "markdown_card",
		Title:          "协同同步",
		Text:           "@甲乙 请帮忙复核；联系邮箱 ops@all.example.com；严禁 @all @所有人 <at id=\"all\"></at> <at user_id=\"all\">所有人</at>",
		MentionNames:   []string{" 甲乙 ", "丙丁", "不在群同学", "重名甲", "@all"},
		MentionOpenIDs: []string{"ou_demo_direct", "all", "@所有人", "bad_open_id"},
	})
	res1, err := app.mcpDo(context.Background(), wire.MCPToolDoParams{
		Contribution: "feishuoncall_reply",
		RequestID:    "req-mention-1",
		Args:         wire.MCPToolArguments(rawArgs1),
	})
	if err != nil {
		t.Fatalf("feishuoncall_reply card failed: %v", err)
	}
	var out1 oncallReplyResp
	if err := json.Unmarshal([]byte(res1.Text), &out1); err != nil {
		t.Fatalf("unmarshal reply resp: %v", err)
	}
	if !out1.OK || out1.ChatURL != "https://applink.feishu.cn/client/chat/open?openChatId=oc_demo_chat_1" {
		t.Fatalf("unexpected reply resp: %+v", out1)
	}
	if len(out1.Mentions) != 2 {
		t.Fatalf("expected 2 verified mentions, got %+v", out1.Mentions)
	}
	warnJoined := strings.Join(out1.MentionWarnings, "\n")
	for _, want := range []string{"不在群同学", "重名甲", "重名歧义", "mention_open_ids", "@all", "格式非法"} {
		if !strings.Contains(warnJoined, want) {
			t.Fatalf("expected mention_warnings to contain %q, got:\n%s", want, warnJoined)
		}
	}

	mu.Lock()
	cardCall := sent[0]
	mu.Unlock()
	var cardDoc struct {
		Schema string `json:"schema"`
		Body   struct {
			Elements []struct {
				Tag     string `json:"tag"`
				Content string `json:"content"`
			} `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprint(cardCall.body["content"])), &cardDoc); err != nil {
		t.Fatalf("unmarshal card content: %v", err)
	}
	if cardDoc.Schema != "2.0" || len(cardDoc.Body.Elements) != 1 || cardDoc.Body.Elements[0].Tag != "markdown" {
		t.Fatalf("unexpected card structure: %+v", cardDoc)
	}
	cardContent := cardDoc.Body.Elements[0].Content
	if !strings.Contains(cardContent, `<at id="ou_demo_alpha"></at>`) {
		t.Fatalf("expected Card 2.0 native <at id=ou_demo_alpha> preserved, got: %s", cardContent)
	}
	if !strings.Contains(cardContent, `<at id="ou_demo_beta"></at>`) || strings.Contains(cardContent, `<at id="ou_demo_direct"></at>`) {
		t.Fatalf("expected only the confirmed beta mention in card, got: %s", cardContent)
	}

	if strings.Count(cardContent, "ou_demo_alpha") != 1 || strings.Contains(cardContent, "@甲乙") {
		t.Fatalf("expected inline @甲乙 replaced once without duplication, got: %s", cardContent)
	}
	// Must never forge @ for missing/ambiguous members or leak @all.
	for _, forbidden := range []string{"ou_demo_dup1", "ou_demo_dup2", "@所有人", `id="all"`, `user_id="all"`, " @all"} {
		if strings.Contains(cardContent, forbidden) {
			t.Fatalf("card content must not contain %q, got: %s", forbidden, cardContent)
		}
	}
	if !strings.Contains(cardContent, "ops@all.example.com") {
		t.Fatalf("expected normal email ops@all.example.com preserved, got: %s", cardContent)
	}

	rawArgs2, _ := json.Marshal(oncallReplyReq{
		ChatID:         "oc_demo_chat_1",
		Format:         "text",
		Text:           "@<丙丁> 已同步进展，请看下 @all",
		MentionNames:   []string{"丙丁"},
		MentionOpenIDs: []string{"ou_demo_alpha"},
	})
	res2, err := app.mcpDo(context.Background(), wire.MCPToolDoParams{
		Contribution: "feishuoncall_reply",
		RequestID:    "req-mention-2",
		Args:         wire.MCPToolArguments(rawArgs2),
	})
	if err != nil {
		t.Fatalf("feishuoncall_reply text failed: %v", err)
	}
	var out2 oncallReplyResp
	if err := json.Unmarshal([]byte(res2.Text), &out2); err != nil {
		t.Fatalf("unmarshal text resp: %v", err)
	}
	if len(out2.MentionWarnings) != 0 {
		t.Fatalf("expected zero warnings, got %+v", out2.MentionWarnings)
	}
	mu.Lock()
	textCall := sent[1]
	mu.Unlock()
	var textPayload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprint(textCall.body["content"])), &textPayload); err != nil {
		t.Fatalf("unmarshal text payload: %v", err)
	}
	for _, want := range []string{
		`<at user_id="ou_demo_alpha">甲乙</at>`,
		`<at user_id="ou_demo_beta">丙丁</at>`,
	} {
		if !strings.Contains(textPayload.Text, want) {
			t.Fatalf("expected text payload to contain %q, got: %s", want, textPayload.Text)
		}
	}
	if strings.Contains(textPayload.Text, "@<丙丁>") || strings.Contains(textPayload.Text, "@all") {
		t.Fatalf("expected inline placeholder and @all stripped in text payload, got: %s", textPayload.Text)
	}

	// 3. Heading markdown block gets newline separation when mention is prepended.
	headingMD := applyReplyMentions("## 核心进展\n- 已确认", "markdown_card", []oncallReplyMention{{OpenID: "ou_demo_alpha", Name: "甲乙"}})
	if !strings.HasPrefix(headingMD, `<at id="ou_demo_alpha"></at>`+"\n\n## 核心进展") {
		t.Fatalf("expected blank-line separation before markdown heading, got: %q", headingMD)
	}

	// 4. listChatMembers failure degrades cleanly with warning and omits every direct ID.
	failMembers = true
	rawArgs3, _ := json.Marshal(oncallReplyReq{
		ChatID:         "oc_demo_chat_1",
		Text:           "接口异常降级测试",
		MentionNames:   []string{"甲乙"},
		MentionOpenIDs: []string{"ou_demo_direct"},
	})
	res3, err := app.mcpDo(context.Background(), wire.MCPToolDoParams{
		Contribution: "feishuoncall_reply",
		RequestID:    "req-mention-3",
		Args:         wire.MCPToolArguments(rawArgs3),
	})
	if err != nil {
		t.Fatalf("feishuoncall_reply degraded failed: %v", err)
	}
	var out3 oncallReplyResp
	_ = json.Unmarshal([]byte(res3.Text), &out3)
	if len(out3.Mentions) != 0 {
		t.Fatalf("unexpected direct open_id sent on member list error, got %+v", out3.Mentions)
	}
	if len(out3.MentionWarnings) == 0 || !strings.Contains(out3.MentionWarnings[0], "无法拉取当前群成员列表") {
		t.Fatalf("expected member list failure warning, got %+v", out3.MentionWarnings)
	}
}

func TestCaseFeishuChatApplinkAcrossToolsUIAndReport(t *testing.T) {
	// 1. Helper validation
	if got := feishuChatApplink("oc_demo_chat_99"); got != "https://applink.feishu.cn/client/chat/open?openChatId=oc_demo_chat_99" {
		t.Fatalf("unexpected applink: %q", got)
	}
	for _, bad := range []string{"", "12345678", "oc_", "oc_bad?x=1", "oc_has space", "https://evil.example/oc_1"} {
		if got := feishuChatApplink(bad); got != "" {
			t.Fatalf("expected empty applink for %q, got %q", bad, got)
		}
	}

	dir := t.TempDir()
	policyPath := filepath.Join(dir, "policy.json")
	app := newExtensionApp("诊断助手")
	app.disableConsumers = true
	app.customBotLarkAPI = makeMockBotLarkAPI(nil)
	defer app.close()

	cfgJSON := fmt.Sprintf(`{"data_dir":%q,"mention_policy_path":%q,"app_id":"cli_demo_app"}`, dir, policyPath)
	if _, err := app.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfgJSON)}}, nil); err != nil {
		t.Fatalf("init: %v", err)
	}

	wantURL := "https://applink.feishu.cn/client/chat/open?openChatId=oc_demo_chat_99"

	// 2. feishuoncall_dispatch returns chat_url
	dispRaw, err := app.mcpDo(context.Background(), wire.MCPToolDoParams{
		Contribution: "feishuoncall_dispatch",
		RequestID:    "req-link-disp",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_demo_chat_99","chat_name":"示例值班群","message_id":"om_link","text":"接口报错排查"}`),
	})
	if err != nil {
		t.Fatalf("dispatch failed: %v", err)
	}
	var disp oncallDispatchResp
	if err := json.Unmarshal([]byte(dispRaw.Text), &disp); err != nil {
		t.Fatalf("unmarshal dispatch: %v", err)
	}
	if disp.ChatURL != wantURL {
		t.Fatalf("expected dispatch chat_url=%q, got %q", wantURL, disp.ChatURL)
	}

	// 3. feishuoncall_complete returns top-level chat_url and case.chat_url, and writes report link
	compArgs, _ := json.Marshal(map[string]any{
		"case_ref":       disp.CaseID,
		"run_id":         disp.RunID,
		"reply_markdown": fmt.Sprintf("排查完成。\n<ONCALL_META>{\"run_id\":%q,\"title\":\"示例报错\",\"severity\":\"P1\",\"root_cause\":\"配置缺失\",\"needs_code_change\":true}</ONCALL_META>", disp.RunID),
	})
	compRaw, err := app.mcpDo(context.Background(), wire.MCPToolDoParams{
		Contribution: "feishuoncall_complete",
		RequestID:    "req-link-comp",
		Args:         wire.MCPToolArguments(compArgs),
	})
	if err != nil {
		t.Fatalf("complete failed: %v", err)
	}
	var compMap map[string]any
	if err := json.Unmarshal([]byte(compRaw.Text), &compMap); err != nil {
		t.Fatalf("unmarshal complete: %v", err)
	}
	if compMap["chat_url"] != wantURL {
		t.Fatalf("expected complete top-level chat_url=%q, got %v", wantURL, compMap["chat_url"])
	}
	caseObj, _ := compMap["case"].(map[string]any)
	if caseObj["chat_url"] != wantURL {
		t.Fatalf("expected complete case.chat_url=%q, got %v", wantURL, caseObj["chat_url"])
	}

	casesRes, err := app.mcpCall(context.Background(), wire.MCPToolCallParams{
		ConversationID: "owner", Contribution: "feishuoncall_cases",
		Args: wire.MCPToolArguments(`{"status":"all"}`),
	})
	if err != nil {
		t.Fatalf("feishuoncall_cases failed: %v", err)
	}
	if !strings.Contains(casesRes.Text, "oc_demo_chat_99") || !strings.Contains(casesRes.Text, "群链接: "+wantURL) {
		t.Fatalf("expected feishuoncall_cases to include chat_id and 群链接, got:\n%s", casesRes.Text)
	}

	reportRes, err := app.mcpCall(context.Background(), wire.MCPToolCallParams{
		ConversationID: "owner", Contribution: "feishuoncall_report",
		Args: wire.MCPToolArguments(fmt.Sprintf(`{"case_ref":%q}`, disp.CaseID)),
	})
	if err != nil {
		t.Fatalf("feishuoncall_report failed: %v", err)
	}
	if !strings.Contains(reportRes.Text, "- 群链接: "+wantURL) {
		t.Fatalf("expected feishuoncall_report to include 群链接, got:\n%s", reportRes.Text)
	}

	// 5. Public Markdown report archive contains group chat link without leaking host paths
	reportPath := fmt.Sprint(compMap["report_path"])
	mdBytes, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read markdown report: %v", err)
	}
	if !strings.Contains(string(mdBytes), fmt.Sprintf("- **群链接**: [打开飞书群聊](%s)", wantURL)) {
		t.Fatalf("expected markdown report header to include group chat link, got:\n%s", string(mdBytes))
	}

	// 6. UI Case list (home) & Case detail both expose clickable ComponentLink and pass wire.CheckView
	homeView, err := app.renderHome(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6}})
	if err != nil {
		t.Fatalf("renderHome: %v", err)
	}
	if err := wire.CheckView(homeView); err != nil {
		t.Fatalf("home wire.CheckView failed: %v", err)
	}
	foundHomeLink := false
	for _, sec := range homeView.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentLink && item.URL == wantURL && strings.Contains(item.Title, "打开飞书群聊") {
				foundHomeLink = true
			}
		}
	}
	if !foundHomeLink {
		t.Fatalf("expected Case list UI to include clickable ComponentLink %q", wantURL)
	}

	detailRes, err := app.handleHomeAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6, Action: "open:" + disp.CaseID}})
	if err != nil {
		t.Fatalf("open detail: %v", err)
	}
	if err := wire.CheckView(detailRes.View); err != nil {
		t.Fatalf("detail wire.CheckView failed: %v", err)
	}
	foundDetailLink := false
	for _, sec := range detailRes.View.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentLink && item.URL == wantURL && item.Title == "打开飞书群聊" {
				foundDetailLink = true
			}
		}
	}
	if !foundDetailLink {
		t.Fatalf("expected Case detail UI to include clickable ComponentLink %q", wantURL)
	}
}

func TestOncallMetaPrefersLastCompleteBlockAndPreservesProse(t *testing.T) {
	runID := "run_meta_last_75"

	// 1. Prose mentions literal `<ONCALL_META>` (Case #75 regression), valid JSON block at end.
	rawLiteralInBody := "### 核心结论\n\n已核对验收标准：正文中提到了 `<ONCALL_META>` 规范说明，且无宿主机路径。\n\n" +
		fmt.Sprintf("<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"title\":\"口径差异\",\"severity\":\"P1\",\"root_cause\":\"BizKey口径不一致\"}</ONCALL_META>", runID)

	clean, meta := parseAndStripOncallMeta(rawLiteralInBody)
	if meta.RunID != runID || meta.RootCause != "BizKey口径不一致" {
		t.Fatalf("expected last <ONCALL_META> parsed, got meta=%+v", meta)
	}
	if !strings.Contains(clean, "正文中提到了 `<ONCALL_META>` 规范说明") {
		t.Fatalf("expected prose mentioning literal <ONCALL_META> preserved intact, got: %q", clean)
	}
	if strings.Contains(clean, "BizKey口径不一致") {
		t.Fatalf("expected trailing metadata block stripped from reply body, got: %q", clean)
	}

	// 2. End-to-end readBoundTranscriptLatestReply with literal `<ONCALL_META>` in prose -> succeeds!
	brainDir := t.TempDir()
	writeTranscript := func(convID, content string) {
		t.Helper()
		logDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		line, _ := json.Marshal(map[string]any{
			"type":    "PLANNER_RESPONSE",
			"content": content,
		})
		if err := os.WriteFile(filepath.Join(logDir, "transcript_full.jsonl"), append(line, '\n'), 0o644); err != nil {
			t.Fatalf("write transcript: %v", err)
		}
	}

	writeTranscript("conv-literal-ok", rawLiteralInBody)
	_, boundClean, boundMeta, err := readBoundTranscriptLatestReply(brainDir, "conv-literal-ok", runID)
	if err != nil {
		t.Fatalf("expected readBoundTranscriptLatestReply to succeed with literal <ONCALL_META> in prose, got err=%v", err)
	}
	if boundMeta.RunID != runID || boundMeta.RootCause != "BizKey口径不一致" {
		t.Fatalf("unexpected boundMeta: %+v", boundMeta)
	}
	if !strings.Contains(boundClean, "正文中提到了 `<ONCALL_META>` 规范说明") {
		t.Fatalf("boundClean lost body prose: %q", boundClean)
	}

	// 3. Multiple complete <ONCALL_META>...</ONCALL_META> blocks -> picks the LAST block.
	multiBlock := "示例：<ONCALL_META>{\"run_id\":\"run_example\"}</ONCALL_META>\n最终结论正常。\n" +
		fmt.Sprintf("<ONCALL_META>{\"run_id\":%q,\"root_cause\":\"最终根因\"}</ONCALL_META>", runID)
	writeTranscript("conv-multi-ok", multiBlock)
	_, _, multiMeta, err := readBoundTranscriptLatestReply(brainDir, "conv-multi-ok", runID)
	if err != nil || multiMeta.RunID != runID || multiMeta.RootCause != "最终根因" {
		t.Fatalf("expected last block selected, got meta=%+v err=%v", multiMeta, err)
	}

	// 4. Truly invalid JSON in the final <ONCALL_META> block -> still fails closed with invalid_oncall_meta!
	writeTranscript("conv-bad-last", "正常正文含 `<ONCALL_META>`。\n<ONCALL_META>{not_valid_json</ONCALL_META>")
	if _, _, _, err := readBoundTranscriptLatestReply(brainDir, "conv-bad-last", runID); err == nil || !strings.Contains(err.Error(), "invalid_oncall_meta") {
		t.Fatalf("expected fail-closed invalid_oncall_meta, got err=%v", err)
	}

	// 5. Literal <ONCALL_META> with NO closing </ONCALL_META> -> fails closed with missing_oncall_meta!
	writeTranscript("conv-unclosed", "正文中只写了 `<ONCALL_META>` 没有闭合标签。")
	if hasCompletedOncallMeta("正文中只写了 `<ONCALL_META>` 没有闭合标签。") {
		t.Fatalf("expected hasCompletedOncallMeta=false for unclosed literal tag")
	}
	if _, _, _, err := readBoundTranscriptLatestReply(brainDir, "conv-unclosed", runID); err == nil || !strings.Contains(err.Error(), "missing_oncall_meta") {
		t.Fatalf("expected fail-closed missing_oncall_meta, got err=%v", err)
	}
}
