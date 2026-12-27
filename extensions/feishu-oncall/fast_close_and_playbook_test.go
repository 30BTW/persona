package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWorkerPlaybookPathResolutionAndPromptSlimBudget(t *testing.T) {
	// 1. Dynamic resolution from installed layout: <ext_root>/bin/feishu-oncall-<os>-<arch> -> <ext_root>/assets/prompts/worker-playbook.md
	fakeRoot := t.TempDir()
	fakeBin := filepath.Join(fakeRoot, "bin", "feishu-oncall-linux-amd64")
	fakePlaybook := filepath.Join(fakeRoot, "assets", "prompts", "worker-playbook.md")
	if err := os.MkdirAll(filepath.Dir(fakeBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(fakePlaybook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakePlaybook, []byte("# playbook\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := resolveWorkerPlaybookPathFrom(fakeBin, t.TempDir())
	if got != fakePlaybook {
		t.Fatalf("expected %q, got %q", fakePlaybook, got)
	}

	// Missing playbook returns empty string rather than guessing a nonexistent path.
	if empty := resolveWorkerPlaybookPathFrom(filepath.Join(t.TempDir(), "bin", "feishu-oncall"), t.TempDir()); empty != "" {
		t.Fatalf("expected empty path when playbook missing, got %q", empty)
	}

	// Real repo assets/prompts/worker-playbook.md resolves cleanly via resolveWorkerPlaybookPath() and exists.
	realPath := resolveWorkerPlaybookPath()
	if realPath == "" || !strings.HasSuffix(realPath, filepath.Join("assets", "prompts", "worker-playbook.md")) {
		t.Fatalf("expected real worker-playbook.md path, got %q", realPath)
	}
	pbRaw, err := os.ReadFile(realPath)
	if err != nil {
		t.Fatalf("read %s: %v", realPath, err)
	}
	pbText := string(pbRaw)
	for _, want := range []string{"Read-only", "attachments/", "kind=\"clarification\"", "4500", "<ONCALL_META>", "run_id", "repo_versions", "handoff_service"} {
		if !strings.Contains(pbText, want) {
			t.Fatalf("worker-playbook.md missing %q", want)
		}
	}
	for _, want := range []string{"Persona MCP", "unknown tool", "Stop immediately", `kind="blocked"`, "Never guess aliases or retry approval"} {
		if !strings.Contains(pbText, want) {
			t.Errorf("worker-playbook.md missing %q", want)
		}
	}

	// Privacy scan on worker-playbook.md
	forbiddenPatterns := []*regexp.Regexp{
		regexp.MustCompile(`/` + `home/[A-Za-z0-9._-]+`),
		regexp.MustCompile(`/` + `Users/[A-Za-z0-9._-]+`),
		regexp.MustCompile(`/(?:srv|data[0-9]+)/`),
		regexp.MustCompile(`\bou_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\bcli_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\boc_[0-9a-f]{16,}\b`),
		regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`),
		regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`),
	}
	for _, re := range forbiddenPatterns {
		if m := re.FindString(pbText); m != "" {
			t.Fatalf("worker-playbook.md matched forbidden privacy pattern %q", m)
		}
	}

	// 2. assets/prompts/oncall-router.md must stay <= 5500 bytes (strictly <= 6144) and include dynamic tiers, fast-close, and setup guidance.
	routerRaw, err := os.ReadFile("assets/prompts/oncall-router.md")
	if err != nil {
		t.Fatalf("read assets/prompts/oncall-router.md: %v", err)
	}
	if len(routerRaw) > 5500 || len(routerRaw) > 6144 {
		t.Fatalf("assets/prompts/oncall-router.md exceeds slim 5500B (hard 6144B) budget: %d bytes", len(routerRaw))
	}
	routerText := string(routerRaw)
	for _, want := range []string{
		"worker_playbook_path",
		"use_bound_output=true",
		"medium",
		"high",
		`machines_list(detail="launch")`,
		"Claude Code", "Codex", "OpenCode", "AGY",
		"Never escalate permissions automatically", "or dispatch twice", "Only AGY bound to this run",
		"agent_read",
		"feishuoncall_diagnose", "authorized read-only CLI", "this run’s sanitized summary", "Never assign an empty task",
		"unknown tool", "stop immediately", `kind="blocked"`, "never guess aliases or retry approval",
		"readonly=true", "readonly=false",
	} {
		if !strings.Contains(routerText, want) {
			t.Fatalf("assets/prompts/oncall-router.md missing %q", want)
		}
	}

	// 3. Events carry worker_playbook_path dynamically.
	cfg := defaultExtConfig()
	trigEv := buildOncallTriggerAssistantEvent(oncallTriggerEventInput{ChatID: "oc_demo", MessageID: "om_1"}, cfg)
	botAddEv := buildBotAddedAssistantEvent("oc_demo", "测试群", 1, nil, nil, nil, "", cfg)
	jobEv := buildOncallJobAssistantEvent(oncallPersonaJob{CaseID: "rcase_1", RunID: "rrun_1", ChatID: "oc_demo"}, cfg)
	mentionEv := buildMentionAssistantEvent(cfg, archiveMessage{ChatName: "测试群", Content: "hi"}, mentionDryRunResult{OpenChatID: "oc_demo", OpenMsgID: "om_1"})
	for _, pair := range []struct {
		name string
		body string
	}{
		{"trigger", trigEv.Body},
		{"bot_added", botAddEv.Body},
		{"job", jobEv.Body},
		{"mention", mentionEv.Body},
	} {
		if !strings.Contains(pair.body, "- worker_playbook_path: "+realPath) {
			t.Fatalf("%s event missing worker_playbook_path %q:\n%s", pair.name, realPath, pair.body)
		}
	}
}

func TestDispatchToolsReturnWorkerPlaybookPath(t *testing.T) {
	dir := t.TempDir()
	a := newExtensionApp("诊断助手")
	a.disableConsumers = true
	a.customBotLarkAPI = makeMockBotLarkAPI(nil)
	a.feishu = &fakeFeishuBridge{
		chatInfos: map[string]*feishuChatInfo{
			"oc_pb_1": {ChatID: "oc_pb_1", Name: "测试群", ZhName: "测试群", MemberCount: 10},
		},
		chatBots: map[string][]feishuChatBot{
			"oc_pb_1": {{AppID: "cli_demo", Name: "诊断助手"}},
		},
	}
	defer a.close()

	cfgJSON := fmt.Sprintf(`{"data_dir":%q,"app_id":"cli_demo","mention_watcher_enabled":false}`, dir)
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfgJSON)}}, nil); err != nil {
		t.Fatal(err)
	}
	realPath := resolveWorkerPlaybookPath()
	ctx := context.Background()

	// feishuoncall_dispatch returns worker_playbook_path
	dRes, err := a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_5967",
		Contribution: "feishuoncall_dispatch",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_pb_1","message_id":"om_pb_1","text":"查一下日志"}`),
	})
	if err != nil {
		t.Fatalf("feishuoncall_dispatch: %v", err)
	}
	var disp oncallDispatchResp
	if err := json.Unmarshal([]byte(dRes.Text), &disp); err != nil {
		t.Fatal(err)
	}
	if disp.WorkerPlaybookPath != realPath {
		t.Fatalf("dispatch worker_playbook_path=%q, want %q", disp.WorkerPlaybookPath, realPath)
	}

	// feishuoncall_invite_and_dispatch returns worker_playbook_path
	iRes, err := a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_6544",
		Contribution: "feishuoncall_invite_and_dispatch",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_pb_1","message_id":"om_pb_2","text":"继续排查"}`),
	})
	if err != nil {
		t.Fatalf("feishuoncall_invite_and_dispatch: %v", err)
	}
	var inv inviteAndDispatchResult
	if err := json.Unmarshal([]byte(iRes.Text), &inv); err != nil {
		t.Fatal(err)
	}
	if inv.WorkerPlaybookPath != realPath {
		t.Fatalf("invite_and_dispatch worker_playbook_path=%q, want %q", inv.WorkerPlaybookPath, realPath)
	}
}

func writeTestTranscript(t *testing.T, brainDir, convID, fileName string, lines ...string) string {
	t.Helper()
	logDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(logDir, fileName)
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadBoundTranscriptLatestReplyUnitBranches(t *testing.T) {
	brainDir := t.TempDir()
	const runID = "rrun_unit_1"
	const convID = "00000000-0000-4000-8000-000000000001"

	// 1. transcript_full.jsonl preferred over truncated transcript.jsonl; ignores trailing /compact + empty PLANNER_RESPONSE.
	fullReply := fmt.Sprintf(`### 核心结论\n定位为配置超时。\n<ONCALL_META>{"run_id":%q,"kind":"diagnosis","problem":"接口超时","title":"超时核查","severity":"P1","root_cause":"下游超时阈值偏小","recommended_action":"调大超时配置","needs_code_change":true,"tools":[{"name":"Bash","status":"ok"}]}</ONCALL_META>`, runID)
	writeTestTranscript(t, brainDir, convID, "transcript.jsonl",
		`{"type":"PLANNER_RESPONSE","content":"截断的旧输出...","truncated_fields":["content"]}`,
	)
	writeTestTranscript(t, brainDir, convID, "transcript_full.jsonl",
		`{"type":"USER_INPUT","content":"请排查接口超时"}`,
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`, fullReply),
		`{"type":"USER_INPUT","content":"/compact"}`,
		`{"type":"PLANNER_RESPONSE","content":""}`,
	)
	_, clean, meta, err := readBoundTranscriptLatestReply(brainDir, convID, runID)
	if err != nil {
		t.Fatalf("expected success reading transcript_full.jsonl, got err=%v", err)
	}
	if !strings.Contains(clean, "定位为配置超时") || strings.Contains(clean, "ONCALL_META") {
		t.Fatalf("unexpected clean reply: %q", clean)
	}
	if meta.RunID != runID || meta.RootCause != "下游超时阈值偏小" {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	// 2. Fallback to transcript.jsonl when transcript_full.jsonl does not exist.
	convFallback := "conv-fallback-01"
	writeTestTranscript(t, brainDir, convFallback, "transcript.jsonl",
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`, fullReply),
	)
	_, cleanFB, _, err := readBoundTranscriptLatestReply(brainDir, convFallback, runID)
	if err != nil || !strings.Contains(cleanFB, "定位为配置超时") {
		t.Fatalf("fallback to transcript.jsonl failed: clean=%q err=%v", cleanFB, err)
	}

	// 3. run_id mismatch rejected fail-closed.
	if _, _, _, err := readBoundTranscriptLatestReply(brainDir, convID, "rrun_other"); err == nil || !strings.Contains(err.Error(), "run_id_mismatch") {
		t.Fatalf("expected run_id_mismatch, got err=%v", err)
	}

	// 4. Missing <ONCALL_META> rejected fail-closed.
	convNoMeta := "conv-no-meta"
	writeTestTranscript(t, brainDir, convNoMeta, "transcript_full.jsonl",
		`{"type":"PLANNER_RESPONSE","content":"只有正文没有 meta 块"}`,
	)
	if _, _, _, err := readBoundTranscriptLatestReply(brainDir, convNoMeta, runID); err == nil || !strings.Contains(err.Error(), "missing_oncall_meta") {
		t.Fatalf("expected missing_oncall_meta, got err=%v", err)
	}

	// 5. Invalid JSON inside <ONCALL_META> rejected fail-closed.
	convBadJSON := "conv-bad-json"
	writeTestTranscript(t, brainDir, convBadJSON, "transcript_full.jsonl",
		`{"type":"PLANNER_RESPONSE","content":"正文 <ONCALL_META>{broken json</ONCALL_META>"}`,
	)
	if _, _, _, err := readBoundTranscriptLatestReply(brainDir, convBadJSON, runID); err == nil || !strings.Contains(err.Error(), "invalid_oncall_meta") {
		t.Fatalf("expected invalid_oncall_meta, got err=%v", err)
	}

	// 6. Non-/compact USER_INPUT stops backward scan -> missing_reply_for_run (never leaks prior turn).
	convFollowup := "conv-followup-stop"
	writeTestTranscript(t, brainDir, convFollowup, "transcript_full.jsonl",
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`, fullReply),
		`{"type":"USER_INPUT","content":"再帮查一下另一个 logid"}`,
		`{"type":"PLANNER_RESPONSE","content":""}`,
	)
	if _, _, _, err := readBoundTranscriptLatestReply(brainDir, convFollowup, runID); err == nil || !strings.Contains(err.Error(), "missing_reply_for_run") {
		t.Fatalf("expected missing_reply_for_run on non-/compact USER_INPUT, got err=%v", err)
	}

	// 7. Trailing PLANNER_RESPONSE with active tool_calls and empty content -> missing_reply_for_run.
	convMidTool := "conv-mid-tool"
	writeTestTranscript(t, brainDir, convMidTool, "transcript_full.jsonl",
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`, fullReply),
		`{"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"run_command","args":{}}]}`,
	)
	if _, _, _, err := readBoundTranscriptLatestReply(brainDir, convMidTool, runID); err == nil || !strings.Contains(err.Error(), "missing_reply_for_run") {
		t.Fatalf("expected missing_reply_for_run when agent still invoking tools, got err=%v", err)
	}

	// 8. Path traversal & symlink rejection.
	for _, badConv := range []string{"", "../etc", "../../etc/passwd", "a/b", `a\b`, ".hidden", "conv.dot"} {
		if _, _, _, err := readBoundTranscriptLatestReply(brainDir, badConv, runID); err == nil || !strings.Contains(err.Error(), "invalid_bound_conversation_id") {
			t.Fatalf("expected invalid_bound_conversation_id for %q, got err=%v", badConv, err)
		}
	}
	outsideFile := filepath.Join(t.TempDir(), "escape.jsonl")
	_ = os.WriteFile(outsideFile, []byte(fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`+"\n", fullReply)), 0o600)
	convSymlink := "conv-symlink-file"
	symLogDir := filepath.Join(brainDir, convSymlink, ".system_generated", "logs")
	_ = os.MkdirAll(symLogDir, 0o700)
	if err := os.Symlink(outsideFile, filepath.Join(symLogDir, "transcript_full.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readBoundTranscriptLatestReply(brainDir, convSymlink, runID); err == nil || !strings.Contains(err.Error(), "invalid_bound_transcript_path") {
		t.Fatalf("expected symlink transcript rejected, got err=%v", err)
	}
}

func TestDetectUnsafeLocalAbsPath(t *testing.T) {
	homeSample := "/" + "home" + "/alice/work/log.txt"
	dataSample := "/" + "data77" + "/" + "home" + "/bob/repos/app/main.go"
	macSample := "/" + "Users" + "/carol/Desktop/err.png"
	rootSample := "/" + "root" + "/.ssh/config"
	fileURISample := "file://" + "/" + "home" + "/alice/secret.md"

	for _, unsafe := range []string{
		"报错日志见 " + homeSample + " 第 12 行",
		"源码路径：" + dataSample,
		"截图 `" + macSample + "`",
		"配置在 " + rootSample,
		"参考 " + fileURISample,
	} {
		if hit := detectUnsafeLocalAbsPath(unsafe); hit == "" {
			t.Fatalf("expected unsafe local path detected in %q", unsafe)
		}
	}

	for _, safe := range []string{
		"详见文档 https://docs.example.com/" + "home/guide 与 https://example.com/" + "Users/help",
		"接口路径 /api/v1/" + "home/list 返回 200",
		"源码位于 services/export/handler.go:42",
		"GET /root 返回 404",
	} {
		if hit := detectUnsafeLocalAbsPath(safe); hit != "" {
			t.Fatalf("unexpected false positive %q for safe text %q", hit, safe)
		}
	}
}

func TestFeishuOncallCompleteUseBoundOutputEndToEnd(t *testing.T) {
	dir := t.TempDir()
	brainDir := t.TempDir()

	a := newExtensionApp("诊断助手")
	a.disableConsumers = true

	var (
		mu      sync.Mutex
		patches []string
		posts   []string
		cardSeq int
	)
	a.customBotLarkAPI = func(_ context.Context, method, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_fc_1", ""), nil
		}

		mu.Lock()
		defer mu.Unlock()
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/chats/") {
			return map[string]any{"name": "快收口测试群", "chat_mode": "group"}, nil
		}
		if method == "GET" && path == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{}}, nil
		}
		if method == "POST" {
			cardSeq++
			posts = append(posts, fmt.Sprint(data["content"]))
			return map[string]any{"message_id": fmt.Sprintf("om_fc_%d", cardSeq)}, nil
		}
		if method == "PATCH" {
			patches = append(patches, fmt.Sprint(data["content"]))
			return map[string]any{}, nil
		}
		return map[string]any{}, nil
	}
	defer a.close()

	cfgJSON := fmt.Sprintf(`{"data_dir":%q,"mention_watcher_enabled":false}`, dir)
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfgJSON)}}, nil); err != nil {
		t.Fatal(err)
	}
	bot := a.currentBot()
	bot.brainDir = brainDir
	ctx := context.Background()

	dispatchOne := func(msgID string) oncallDispatchResp {
		t.Helper()
		res, err := a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: wire.MCPToolRequestID(msgID),
			Contribution: "feishuoncall_dispatch",
			Args:         wire.MCPToolArguments(fmt.Sprintf(`{"chat_id":"oc_fc_1","message_id":%q,"text":"排查异常","force_new_case":true}`, msgID)),
		})
		if err != nil {
			t.Fatalf("dispatch %s: %v", msgID, err)
		}
		var out oncallDispatchResp
		if err := json.Unmarshal([]byte(res.Text), &out); err != nil {
			t.Fatal(err)
		}
		if h := bot.getProgressCard(out.CaseID, out.RunID); h != nil {
			<-h.createDone
		}
		return out
	}

	// 1. Happy path via agy_conversation_id + Card 2.0 guard (3 tables + @all + unclosed fence) + RequestID idempotency.
	d1 := dispatchOne("om_fc_ok")
	const conv1 = "11111111-2222-3333-4444-555555555555"
	if _, err := bot.BindPersonaSession(d1.CaseID, bindSessionInput{
		RunID:             d1.RunID,
		PersonaTodoID:     "todo_fc_1",
		PersonaSessionID:  "agy-" + conv1,
		AgyConversationID: conv1,
	}); err != nil {
		t.Fatal(err)
	}
	metaPathOnly := "/" + "home/demo_only_in_meta/ignored"
	reply1 := strings.Join([]string{
		"### 核心结论",
		"根因已实锤 <at user_id=\"all\">all</at>：限流阈值误配为 0。",
		"",
		"| A | B |", "| --- | --- |", "| 1 | 2 |",
		"",
		"| C | D |", "| --- | --- |", "| 3 | 4 |",
		"",
		"| E | F |", "| --- | --- |", "| 5 | 6 |",
		"",
		"```yaml\nlimit: 0",
		fmt.Sprintf(`<ONCALL_META>{"run_id":%q,"kind":"diagnosis","problem":"限流报错","title":"限流阈值误配","severity":"P1","root_cause":"配置 limit 配成 0","recommended_action":"恢复默认阈值","needs_code_change":true,"service":"demo.svc","region":"zone-a","new_pitfall":%q,"tools":[{"name":"Bash","status":"ok"}]}</ONCALL_META>`, d1.RunID, "排查限流先查 配置 阈值 "+metaPathOnly),
	}, "\n")
	writeTestTranscript(t, brainDir, conv1, "transcript_full.jsonl",
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`, reply1),
	)

	boundArgs := func(d oncallDispatchResp, reply string) wire.MCPToolArguments {
		t.Helper()
		body, meta := parseAndStripOncallMeta(reply)
		canonical, _ := json.Marshal(meta)
		inner := string(canonical)
		body = sanitizeReplyText(body, len(body)+1)
		reply = body + "\n<ONCALL_META>" + inner + "</ONCALL_META>"
		digest := computeReportSnapshotHash(sanitizeReplyText(body, len(body)+1), inner)
		raw, _ := json.Marshal(map[string]any{"case_ref": d.CaseID, "run_id": d.RunID, "use_bound_output": true, "reviewed_hash": digest, "reply_markdown": reply})
		return raw
	}
	if _, err := a.mcpDescribe(ctx, wire.MCPToolCallParams{Contribution: "feishuoncall_complete", Args: wire.MCPToolArguments(fmt.Sprintf(`{"case_ref":%q,"run_id":%q,"use_bound_output":true}`, d1.CaseID, d1.RunID))}); err == nil {
		t.Fatal("approved invisible bound content")
	}
	compArgs1 := boundArgs(d1, reply1)
	desc, err := a.mcpDescribe(ctx, wire.MCPToolCallParams{Contribution: "feishuoncall_complete", Args: compArgs1})
	if err != nil || !strings.Contains(desc.Summary, "oc_fc_1") || !strings.Contains(desc.Summary, "限流阈值误配") || !strings.Contains(desc.Summary, d1.RunID) {
		t.Fatalf("bad report preview: %+v %v", desc, err)
	}
	if _, err := a.mcpDo(ctx, wire.MCPToolDoParams{Contribution: "feishuoncall_complete", RequestID: "changed-draft", Args: boundArgs(d1, "changed "+reply1)}); err == nil {
		t.Fatal("accepted changed draft")
	}
	res1, err := a.mcpDo(ctx, wire.MCPToolDoParams{
		Contribution: "feishuoncall_complete",
		RequestID:    "req_bound_idem_1",
		Args:         compArgs1,
	})
	if err != nil {
		t.Fatalf("use_bound_output complete failed: %v", err)
	}
	var parsed1 map[string]any
	if err := json.Unmarshal([]byte(res1.Text), &parsed1); err != nil {
		t.Fatal(err)
	}
	if parsed1["ok"] != true || parsed1["source"] != "bound_output" || parsed1["needs_code_change"] != true || parsed1["root_cause"] != "配置 limit 配成 0" {
		t.Fatalf("unexpected bound complete JSON summary: %s", res1.Text)
	}

	// Replay with same RequestID -> idempotent, zero extra PATCHes.
	mu.Lock()
	patchCountAfterFirst := len(patches)
	lastCard := patches[len(patches)-1]
	mu.Unlock()
	res1Replay, err := a.mcpDo(ctx, wire.MCPToolDoParams{
		Contribution: "feishuoncall_complete",
		RequestID:    "req_bound_idem_1",
		Args:         compArgs1,
	})
	if err != nil || res1Replay.Text != res1.Text {
		t.Fatalf("RequestID replay mismatch: got=%+v err=%v", res1Replay, err)
	}
	mu.Lock()
	if len(patches) != patchCountAfterFirst {
		t.Fatalf("idempotent replay emitted duplicate PATCHes: %d vs %d", len(patches), patchCountAfterFirst)
	}
	mu.Unlock()
	if strings.Contains(lastCard, "ONCALL_META") || strings.Contains(lastCard, `user_id=\"all\"`) || !strings.Contains(lastCard, "E: 5 ｜ F: 6") {
		t.Fatalf("Card 2.0 guard not applied to bound output: %s", lastCard)
	}

	// Reusing a case must never implicitly bind a previous AGY transcript.
	for _, runtime := range []string{"claude", "codex", "opencode"} {
		t.Run("followup_"+runtime, func(t *testing.T) {
			skip := true
			next, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
				ChatID: "oc_fc_1", CaseRef: d1.CaseID, Text: "继续核查", MessageID: "om_next_" + runtime, SkipPersonaEvent: &skip,
			})
			if err != nil || next.CaseID != d1.CaseID || next.RunID == "" || next.RunID == d1.RunID {
				t.Fatalf("followup dispatch: %+v %v", next, err)
			}
			assertNoTranscript := func() {
				t.Helper()
				_, err := bot.CompletePersonaInvestigation(ctx, next.CaseID, completeInvestigationInput{RunID: next.RunID, UseBoundOutput: true})
				if err == nil || !strings.Contains(err.Error(), "missing_bound_conversation") {
					t.Fatalf("unexpected transcript lookup: %v", err)
				}
			}
			assertNoTranscript()
			session := runtime + "-demo"
			bound, err := bot.BindPersonaSession(next.CaseID, bindSessionInput{RunID: next.RunID, PersonaSessionID: session, PersonaTodoID: "todo_" + runtime})
			if err != nil || bound.AgyConversationID != "" || bound.PersonaSessionID != session {
				t.Fatalf("stale case binding: %+v, %v", bound, err)
			}
			assertNoTranscript()
			body := fmt.Sprintf(`核查完成。<ONCALL_META>{"run_id":%q,"kind":"diagnosis","problem":"复查","root_cause":"配置差异"}</ONCALL_META>`, next.RunID)
			if _, err := bot.CompletePersonaInvestigation(ctx, next.CaseID, completeInvestigationInput{RunID: next.RunID, ReplyMarkdown: body}); err != nil {
				t.Fatal(err)
			}
			job, err := bot.store.GetPersonaJobByRun(next.RunID)
			if err != nil || job == nil || job.PersonaSessionID != session || job.CaseID != d1.CaseID {
				t.Fatalf("lost session: %+v %v", job, err)
			}
			run, err := bot.store.GetRun(next.RunID)
			if err != nil || run == nil || run.Status != "completed" || !strings.Contains(run.OutputText, "核查完成") {
				t.Fatalf("failed explicit reply: %+v %v", run, err)
			}
		})
	}
	if id, err := bot.store.GetRunBoundAgyConversationID(d1.RunID); err != nil || id != conv1 {
		t.Fatalf("previous AGY evidence lost: %q %v", id, err)
	}

	t.Run("no_available_runtime", func(t *testing.T) {
		d := dispatchOne("om_no_runtime")
		if _, err := bot.CompletePersonaInvestigation(ctx, d.CaseID, completeInvestigationInput{RunID: d.RunID, Error: "没有可用执行器，未取得日志"}); err != nil {
			t.Fatal(err)
		}
		run, err := bot.store.GetRun(d.RunID)
		if err != nil || run == nil || run.Status != "failed" || run.Error == "" {
			t.Fatalf("blocked run marked successful: %+v %v", run, err)
		}
	})

	t.Run("mismatched_binding", func(t *testing.T) {
		d := dispatchOne("om_conflict")
		if _, err := bot.BindPersonaSession(d.CaseID, bindSessionInput{RunID: d.RunID, PersonaSessionID: "agy-session1", AgyConversationID: "session2"}); err == nil {
			t.Fatal("accepted mismatched AGY binding")
		}
	})

	t.Run("reject_cross_runtime_rebind_on_same_run", func(t *testing.T) {
		dAgy := dispatchOne("om_example_rebind_agy_to_codex")
		const convAgy = "44444444-5555-6666-7777-888888888888"
		if _, err := bot.BindPersonaSession(dAgy.CaseID, bindSessionInput{RunID: dAgy.RunID, PersonaSessionID: "agy-" + convAgy, PersonaTodoID: "todo_agy_orig"}); err != nil {
			t.Fatal(err)
		}
		// Repeating same binding stays idempotent.
		if _, err := bot.BindPersonaSession(dAgy.CaseID, bindSessionInput{RunID: dAgy.RunID, PersonaSessionID: "agy-" + convAgy, AgyConversationID: convAgy}); err != nil {
			t.Fatalf("idempotent rebind failed: %v", err)
		}
		// Replacing an AGY run with a non-AGY session must fail without corrupting state.
		if _, err := bot.BindPersonaSession(dAgy.CaseID, bindSessionInput{RunID: dAgy.RunID, PersonaSessionID: "codex-demo"}); err == nil {
			t.Fatal("accepted non-AGY session overwrite on AGY-bound run")
		}
		jobAgy, err := bot.store.GetPersonaJobByRun(dAgy.RunID)
		if err != nil || jobAgy == nil || jobAgy.PersonaSessionID != "agy-"+convAgy {
			t.Fatalf("AGY job session mutated on rejected rebind: %+v %v", jobAgy, err)
		}
		if id, err := bot.store.GetRunBoundAgyConversationID(dAgy.RunID); err != nil || id != convAgy {
			t.Fatalf("AGY conversation mutated on rejected rebind: %q %v", id, err)
		}

		dCodex := dispatchOne("om_example_rebind_codex_to_other")
		if _, err := bot.BindPersonaSession(dCodex.CaseID, bindSessionInput{RunID: dCodex.RunID, PersonaSessionID: "codex-alpha", PersonaTodoID: "todo_codex_alpha"}); err != nil {
			t.Fatal(err)
		}
		if _, err := bot.BindPersonaSession(dCodex.CaseID, bindSessionInput{RunID: dCodex.RunID, PersonaSessionID: "claude-beta"}); err == nil {
			t.Fatal("accepted cross-runtime overwrite between non-AGY sessions")
		}
		if _, err := bot.BindPersonaSession(dCodex.CaseID, bindSessionInput{RunID: dCodex.RunID, AgyConversationID: convAgy}); err == nil {
			t.Fatal("accepted AGY conversation bind onto non-AGY run")
		}
		jobCodex, err := bot.store.GetPersonaJobByRun(dCodex.RunID)
		if err != nil || jobCodex == nil || jobCodex.PersonaSessionID != "codex-alpha" {
			t.Fatalf("codex job session mutated on rejected rebind: %+v %v", jobCodex, err)
		}
	})

	t.Run("switch_back_from_non_agy_to_agy", func(t *testing.T) {
		skip := true
		dCodex, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_fc_1", Text: "首轮走 codex", MessageID: "om_example_switch_codex", SkipPersonaEvent: &skip,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bot.BindPersonaSession(dCodex.CaseID, bindSessionInput{RunID: dCodex.RunID, PersonaSessionID: "codex-first", PersonaTodoID: "todo_first"}); err != nil {
			t.Fatal(err)
		}
		codexReply := fmt.Sprintf(`首轮完成。<ONCALL_META>{"run_id":%q,"kind":"diagnosis","problem":"首轮","root_cause":"测试"}</ONCALL_META>`, dCodex.RunID)
		if _, err := bot.CompletePersonaInvestigation(ctx, dCodex.CaseID, completeInvestigationInput{RunID: dCodex.RunID, ReplyMarkdown: codexReply}); err != nil {
			t.Fatal(err)
		}

		dAgy, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_fc_1", CaseRef: dCodex.CaseID, Text: "复查切回 agy", MessageID: "om_switch_agy", SkipPersonaEvent: &skip,
		})
		if err != nil || dAgy.CaseID != dCodex.CaseID || dAgy.RunID == dCodex.RunID {
			t.Fatalf("switch-back dispatch failed: %+v %v", dAgy, err)
		}
		const convBack = "55555555-6666-7777-8888-999999999999"
		replyBack := fmt.Sprintf(`复查完成。<ONCALL_META>{"run_id":%q,"kind":"diagnosis","problem":"复查","root_cause":"已核实"}</ONCALL_META>`, dAgy.RunID)
		writeTestTranscript(t, brainDir, convBack, "transcript_full.jsonl",
			fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`, replyBack))
		bound, err := bot.BindPersonaSession(dAgy.CaseID, bindSessionInput{RunID: dAgy.RunID, PersonaSessionID: "agy-" + convBack, PersonaTodoID: "todo_second"})
		if err != nil || bound.AgyConversationID != convBack || bound.PersonaSessionID != "agy-"+convBack {
			t.Fatalf("switch-back bind failed: %+v %v", bound, err)
		}
		if _, err := bot.CompletePersonaInvestigation(ctx, dAgy.CaseID, completeInvestigationInput{RunID: dAgy.RunID, UseBoundOutput: true}); err != nil {
			t.Fatalf("switch-back use_bound_output failed: %v", err)
		}
		priorJob, err := bot.store.GetPersonaJobByRun(dCodex.RunID)
		if err != nil || priorJob == nil || priorJob.PersonaSessionID != "codex-first" {
			t.Fatalf("prior codex job mutated after switching back to AGY: %+v %v", priorJob, err)
		}
		if id, err := bot.store.GetRunBoundAgyConversationID(dCodex.RunID); err != nil || id != "" {
			t.Fatalf("prior codex run polluted with agy conversation: %q %v", id, err)
		}
	})

	// 2. Fallback via persona_session_id ("agy-<uuid>") when agy_conversation_id is empty.
	d2 := dispatchOne("om_example_fc_sess_prefix")
	const conv2 = "22222222-3333-4444-5555-666666666666"
	if _, err := bot.BindPersonaSession(d2.CaseID, bindSessionInput{
		RunID:            d2.RunID,
		PersonaTodoID:    "todo_fc_2",
		PersonaSessionID: "agy-" + conv2,
	}); err != nil {
		t.Fatal(err)
	}
	reply2 := fmt.Sprintf(`排查完成：配置正常。<ONCALL_META>{"run_id":%q,"kind":"diagnosis","problem":"核查配置","root_cause":"无需变更","tools":[{"name":"Read","status":"ok"}]}</ONCALL_META>`, d2.RunID)
	writeTestTranscript(t, brainDir, conv2, "transcript_full.jsonl",
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`, reply2),
	)
	res2, err := a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_27442",
		Contribution: "feishuoncall_complete",
		Args:         boundArgs(d2, reply2),
	})
	if err != nil || !strings.Contains(res2.Text, `"source":"bound_output"`) {
		t.Fatalf("agy- prefix fallback failed: res=%+v err=%v", res2, err)
	}

	// 3. Body containing host-local absolute path -> fail-closed unsafe_output_absolute_path,
	//    ZERO card PATCH sent, run stays 'running', and subsequent explicit sanitized reply_markdown succeeds!
	d3 := dispatchOne("om_example_fc_unsafe_path")
	const conv3 = "33333333-4444-5555-6666-777777777777"
	if _, err := bot.BindPersonaSession(d3.CaseID, bindSessionInput{
		RunID:             d3.RunID,
		AgyConversationID: conv3,
	}); err != nil {
		t.Fatal(err)
	}
	unsafeBody := fmt.Sprintf("排查详见 /"+"data77"+"/"+"home"+"/alice/work/dump.log。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"查日志\",\"root_cause\":\"超时\",\"tools\":[{\"name\":\"Read\",\"status\":\"ok\"}]}</ONCALL_META>", d3.RunID)
	writeTestTranscript(t, brainDir, conv3, "transcript_full.jsonl",
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","content":%q}`, unsafeBody),
	)
	mu.Lock()
	patchesBeforeUnsafe := len(patches)
	mu.Unlock()

	_, err = a.mcpDo(ctx, wire.MCPToolDoParams{
		Contribution: "feishuoncall_complete",
		RequestID:    "req_unsafe_1",
		Args:         wire.MCPToolArguments(fmt.Sprintf(`{"case_ref":%q,"run_id":%q,"use_bound_output":true}`, d3.CaseID, d3.RunID)),
	})
	if err == nil || !strings.Contains(err.Error(), "unsafe_output_absolute_path") {
		t.Fatalf("expected unsafe_output_absolute_path error, got err=%v", err)
	}
	mu.Lock()
	if len(patches) != patchesBeforeUnsafe {
		t.Fatalf("unsafe_output_absolute_path must NOT patch card! patches=%d vs %d", len(patches), patchesBeforeUnsafe)
	}
	mu.Unlock()
	run3, _ := a.currentStore().GetRun(d3.RunID)
	if run3 == nil || run3.Status != "running" {
		t.Fatalf("run must remain running after fail-closed rejection, got %+v", run3)
	}

	// Main Agent sanitizes and calls feishuoncall_complete with explicit reply_markdown after leaving bound mode
	explicitArgsRaw, _ := json.Marshal(map[string]any{
		"case_ref":         d3.CaseID,
		"run_id":           d3.RunID,
		"use_bound_output": false,
		"reply_markdown":   fmt.Sprintf("已脱敏结论：超时由下游限流导致。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"查日志\",\"root_cause\":\"下游限流\",\"tools\":[{\"name\":\"Read\",\"status\":\"ok\"}]}</ONCALL_META>", d3.RunID),
	})
	res3, err := a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_30012",
		Contribution: "feishuoncall_complete",
		Args:         wire.MCPToolArguments(explicitArgsRaw),
	})
	if err != nil {
		t.Fatalf("explicit reply_markdown override failed: %v", err)
	}
	if strings.Contains(res3.Text, `"source":"bound_output"`) || !strings.Contains(res3.Text, "下游限流") {
		t.Fatalf("expected explicit reviewed report: %s", res3.Text)
	}

	// 4. Missing bound conversation -> missing_bound_conversation
	d4 := dispatchOne("om_fc_unbound")
	_, err = a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_30542",
		Contribution: "feishuoncall_complete",
		Args:         wire.MCPToolArguments(fmt.Sprintf(`{"case_ref":%q,"run_id":%q,"use_bound_output":true}`, d4.CaseID, d4.RunID)),
	})
	if err == nil || !strings.Contains(err.Error(), "missing_bound_conversation") {
		t.Fatalf("expected missing_bound_conversation, got err=%v", err)
	}

	// 5. Missing reply_markdown + error + use_bound_output=false -> invalid
	_, err = a.mcpDo(ctx, wire.MCPToolDoParams{RequestID: "approved_30986",
		Contribution: "feishuoncall_complete",
		Args:         wire.MCPToolArguments(fmt.Sprintf(`{"case_ref":%q,"run_id":%q}`, d4.CaseID, d4.RunID)),
	})
	if err == nil || !strings.Contains(err.Error(), "use_bound_output") {
		t.Fatalf("expected invalid error when neither reply_markdown nor use_bound_output set, got err=%v", err)
	}
}
