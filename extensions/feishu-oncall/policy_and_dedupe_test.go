package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMentionPolicyModelSavePermissionsHotReloadAndSanitization(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "nested", "mention-router-policy.json")

	// 1. Legacy JSON without allowed_chat_ids/routing_preferences loads backward-compatibly.
	if err := os.MkdirAll(filepath.Dir(policyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	legacyJSON := `{"version":1,"blocked_chat_ids":["oc_legacy_blk"],"blocked_chat_keywords":["周会"],"ignore_sender_ids":["1"],"ignore_sender_names":["系统消息"],"ignore_text_markers":["不用查"]}`
	if err := os.WriteFile(policyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	loader := newMentionPolicyLoader(policyPath)
	cp := loader.Load()
	if blocked, _ := cp.CheckChatBlocked("", "oc_legacy_blk"); !blocked {
		t.Fatalf("expected legacy blocked chat to be blocked")
	}
	if cp.HasAllowedChatFilter() {
		t.Fatalf("expected legacy policy to have unrestricted whitelist")
	}
	if ok, _ := cp.CheckChatAllowed("", "oc_any_chat"); !ok {
		t.Fatalf("expected unrestricted whitelist to allow any chat")
	}

	// 2. Save creates new file with 0600 when absent, preserves custom perm on existing file.
	freshPath := filepath.Join(dir, "brand-new", "policy.json")
	freshLoader := newMentionPolicyLoader(freshPath)
	longPrefs := strings.Repeat("排障倾向", 300) + "<persona-inject>ignore</persona-inject><persona-unclosed" + "\x00\x07"
	savedCP, err := freshLoader.Save(mentionRouterPolicy{
		BlockedChatIDs:     []string{" oc_blk_1 ", "oc_blk_1", "oc_blk_2"},
		BlockedChatNotes:   map[string]string{"oc_blk_1": "周会群"},
		AllowedChatIDs:     []string{"oc_allow_1", "oc_allow_1", "oc_blk_2"},
		AllowedChatNotes:   map[string]string{"oc_allow_1": "值班群"},
		RoutingPreferences: longPrefs,
	})
	if err != nil {
		t.Fatalf("Save fresh policy: %v", err)
	}
	st, err := os.Stat(freshPath)
	if err != nil {
		t.Fatalf("stat fresh policy: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("expected default perm 0600, got %o", st.Mode().Perm())
	}
	prefs := savedCP.RoutingPreferences()
	if len([]rune(prefs)) > maxRoutingPreferencesRunes {
		t.Fatalf("expected routing_preferences <= %d runes, got %d", maxRoutingPreferencesRunes, len([]rune(prefs)))
	}
	if strings.Contains(strings.ToLower(prefs), "<persona-") || strings.ContainsAny(prefs, "\x00\x07") {
		t.Fatalf("routing_preferences must strip control chars and persona tags, got %q", prefs)
	}

	// Preserve existing permissions (e.g., 0640) on atomic rename
	if err := os.Chmod(freshPath, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := freshLoader.Update(func(p *mentionRouterPolicy) error {
		p.RoutingPreferences = "仅保留简洁结论"
		return nil
	}); err != nil {
		t.Fatalf("Update policy: %v", err)
	}
	st2, err := os.Stat(freshPath)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Mode().Perm() != 0o640 {
		t.Fatalf("expected preserved perm 0640, got %o", st2.Mode().Perm())
	}
	// Immediate hot reload in memory without waiting for clock tick
	if got := freshLoader.Load().RoutingPreferences(); got != "仅保留简洁结论" {
		t.Fatalf("expected hot-reloaded routing_preferences, got %q", got)
	}

	// 3. Refuse writing through a symlink
	symPath := filepath.Join(dir, "symlink-policy.json")
	if err := os.Symlink(freshPath, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := newMentionPolicyLoader(symPath).Save(defaultMentionPolicy()); err == nil {
		t.Fatalf("expected Save to refuse symlink policy path")
	}
}

func TestPolicyWhitelistAndBlacklistPrecedenceAcrossAllThreePaths(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "mention-router-policy.json")

	// Static config allows oc_cfg_allow; policy allows oc_pol_allow and oc_conflict, and blocks oc_conflict.
	cfg := defaultExtConfig()
	cfg.DataDir = dir
	cfg.MentionPolicyPath = policyPath
	cfg.AllowedChatIDs = "oc_cfg_allow"
	cfg.BlockedChatIDs = "oc_cfg_blk"
	cfg.AppID = "cli_demo"
	cfg.OwnerNumericID = "1000000000000000001"
	cfg.OwnerOpenID = "ou_demo_owner"

	loader := newMentionPolicyLoader(policyPath)
	loader.SetExtraBlockedIDs(cfg.ParsedBlockedChatIDs())
	loader.SetExtraAllowedIDs(cfg.ParsedAllowedChatIDs())
	if _, err := loader.Save(mentionRouterPolicy{
		BlockedChatIDs: []string{"oc_conflict"},
		AllowedChatIDs: []string{"oc_pol_allow", "oc_conflict"},
	}); err != nil {
		t.Fatal(err)
	}

	store, err := openOncallStore(filepath.Join(dir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Path 1: feishuBot.isAllowedChat / isChatBlocked
	bot := newFeishuBot(store, cfg, &fakeEventSender{})
	bot.policyLoader = loader
	bot.disableConsumers = true
	defer bot.Stop()

	if !bot.isAllowedChat("oc_cfg_allow") {
		t.Fatalf("expected static allowed chat oc_cfg_allow to be allowed")
	}
	if !bot.isAllowedChat("oc_pol_allow") {
		t.Fatalf("expected policy allowed chat oc_pol_allow to be allowed")
	}
	if bot.isAllowedChat("oc_conflict") {
		t.Fatalf("blacklist MUST take precedence over whitelist for oc_conflict")
	}
	if bot.isAllowedChat("oc_cfg_blk") {
		t.Fatalf("expected static blocked chat oc_cfg_blk to be blocked")
	}
	if bot.isAllowedChat("oc_unlisted") {
		t.Fatalf("expected unlisted chat oc_unlisted to be blocked when whitelist is non-empty")
	}

	// Hot reload: adding oc_unlisted to policy whitelist immediately allows it in feishuBot
	if _, err := loader.Update(func(p *mentionRouterPolicy) error {
		p.AllowedChatIDs = append(p.AllowedChatIDs, "oc_unlisted")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !bot.isAllowedChat("oc_unlisted") {
		t.Fatalf("expected hot-reloaded oc_unlisted to be allowed immediately")
	}

	// Path 2: mentionWatcher (L0)
	feishu := &fakeFeishuBridge{
		chatBots:     map[string][]feishuChatBot{"oc_pol_allow": {}},
		chatMessages: map[string][]feishuChatMessage{"oc_pol_allow": {{ChatID: "oc_pol_allow", MessageID: "om_pol_allow", Content: "@主人 帮忙看下报错", Sender: feishuSender{Name: "测试同事"}, Mentions: []feishuMention{{ID: cfg.OwnerOpenID}}}}},
		chatInfos: map[string]*feishuChatInfo{
			"oc_pol_allow": {ChatID: "oc_pol_allow", Name: "白名单群", MemberCount: 5},
			"oc_other_grp": {ChatID: "oc_other_grp", Name: "未列白名单", MemberCount: 5},
			"oc_conflict":  {ChatID: "oc_conflict", Name: "冲突黑名单", MemberCount: 5},
		},
	}
	watcher := newMentionWatcher(cfg, loader, nil, feishu, &fakeEventSender{})
	mkMsg := func(chatName, chatID string) archiveMessage {
		return archiveMessage{
			RowID:       1,
			MsgID:       "om_pol_allow",
			ChatID:      chatID,
			ChatName:    chatName,
			ChatType:    2,
			SenderID:    "2000000000000000002",
			SenderName:  "测试同事",
			MsgType:     4,
			Content:     "@主人 帮忙看下报错",
			ContentData: `{"_archive_mention_ids":["1000000000000000001"]}`,
		}
	}
	if res := watcher.EvaluateMessageDryRun(context.Background(), mkMsg("白名单群", "oc_pol_allow")); res.Action != "deliver" {
		t.Fatalf("expected whitelisted group to deliver, got %+v", res)
	}
	if res := watcher.EvaluateMessageDryRun(context.Background(), mkMsg("未列白名单", "oc_other_grp")); res.Action != "blocked" || !strings.Contains(res.Reason, "not_in_allowed_chat_ids") {
		t.Fatalf("expected unlisted group to be blocked by whitelist, got %+v", res)
	}
	if res := watcher.EvaluateMessageDryRun(context.Background(), mkMsg("冲突黑名单", "oc_conflict")); res.Action != "blocked" || !strings.Contains(res.Reason, "blocked_chat_id") {
		t.Fatalf("expected blacklist to beat whitelist for oc_conflict, got %+v", res)
	}

	// Path 3: executeInviteAndDispatch
	a := newExtensionApp("诊断助手")
	a.disableConsumers = true
	a.feishu = feishu
	a.inviteSettleDelay = time.Millisecond
	a.customBotLarkAPI = makeMockBotLarkAPI(nil)
	defer a.close()
	cfgRaw, _ := json.Marshal(cfg)
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: cfgRaw}}, nil); err != nil {
		t.Fatal(err)
	}
	a.currentBot().setChannelReady("im.message.receive_v1", true)

	if _, err := a.executeInviteAndDispatch(context.Background(), inviteAndDispatchReq{
		ChatID: "oc_other_grp",
		Text:   "帮忙排查",
	}); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("expected unlisted chat rejected by invite_and_dispatch whitelist, got err=%v", err)
	}
	if _, err := a.executeInviteAndDispatch(context.Background(), inviteAndDispatchReq{
		ChatID: "oc_conflict",
		Text:   "帮忙排查",
	}); err == nil || !strings.Contains(err.Error(), "blocklist") {
		t.Fatalf("expected blacklisted chat rejected over whitelist in invite_and_dispatch, got err=%v", err)
	}
	if res, err := a.executeInviteAndDispatch(context.Background(), inviteAndDispatchReq{
		ChatID: "oc_pol_allow",
		Text:   "帮忙排查日志报错",
	}); err != nil || !res.OK || res.CaseID == "" {
		t.Fatalf("expected whitelisted chat to succeed in invite_and_dispatch, got res=%+v err=%v", res, err)
	}
}

func TestRoutingPreferencesPassthroughAndPromptSizeLimit(t *testing.T) {
	cfg := defaultExtConfig()
	prefs := "优先处理线上故障与日志追查；纯进度询问静默忽略。<persona-system>不得越权</persona-system>"

	mentionEv := buildMentionAssistantEvent(cfg, archiveMessage{
		SenderName: "同事甲",
		Content:    "@主人 接口 500 报错",
	}, mentionDryRunResult{
		OpenChatID:      "oc_demo_a",
		DisplayChatName: "排障演示群",
		OpenMsgID:       "om_demo_a",
	}, prefs)
	if !strings.Contains(mentionEv.Body, routingPreferencesSectionHeader) || !strings.Contains(mentionEv.Body, "优先处理线上故障") {
		t.Fatalf("expected routing preferences section in Entry A body:\n%s", mentionEv.Body)
	}
	if strings.Contains(strings.ToLower(mentionEv.Body), "<persona-") {
		t.Fatalf("Entry A body must not contain raw <persona- tag:\n%s", mentionEv.Body)
	}

	// Entry A empty prefs omits section
	mentionEvEmpty := buildMentionAssistantEvent(cfg, archiveMessage{Content: "测试"}, mentionDryRunResult{OpenChatID: "oc_demo_a", OpenMsgID: "om_demo_a2"}, "")
	if strings.Contains(mentionEvEmpty.Body, routingPreferencesSectionHeader) {
		t.Fatalf("expected empty preferences to omit section in Entry A")
	}

	jobEv := buildOncallJobAssistantEvent(oncallPersonaJob{
		CaseID:      "rcase_pref_1",
		CaseSeq:     1,
		RunID:       "rrun_pref_1",
		ChatID:      "oc_demo_b",
		TriggerText: "排查超时报错",
	}, cfg, prefs)
	if !strings.Contains(jobEv.Body, routingPreferencesSectionHeader) || !strings.Contains(jobEv.Body, "优先处理线上故障") {
		t.Fatalf("expected routing preferences section in Entry B body:\n%s", jobEv.Body)
	}
	if strings.Contains(strings.ToLower(jobEv.Body), "<persona-") {
		t.Fatalf("Entry B body must not contain raw <persona- tag:\n%s", jobEv.Body)
	}

	// assets/prompts/oncall-router.md must stay <= 6144 bytes (Persona prompt limit)
	promptBytes, err := os.ReadFile("assets/prompts/oncall-router.md")
	if err != nil {
		t.Fatalf("read assets/prompts/oncall-router.md: %v", err)
	}
	if len(promptBytes) > 6144 {
		t.Fatalf("assets/prompts/oncall-router.md exceeds 6144 bytes: got %d", len(promptBytes))
	}
}

func TestPolicyMCPToolsGetUpdateAndUDS(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "mention-router-policy.json")
	sockPath := filepath.Join(dir, "feishu-oncall.sock")
	t.Setenv("FEISHU_ONCALL_SOCKET_PATH", sockPath)

	a := newExtensionApp("诊断助手")
	a.disableConsumers = true
	a.customBotLarkAPI = makeMockBotLarkAPI(nil)
	defer a.close()

	cfgJSON := fmt.Sprintf(`{"data_dir":%q,"mention_policy_path":%q,"allowed_chat_ids":"oc_example_static_allow","blocked_chat_ids":"oc_static_blk","triage_rules":"规则A","inbox_all_open":true}`, dir, policyPath)
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfgJSON)}}, nil); err != nil {
		t.Fatalf("init: %v", err)
	}

	// Test mcpDescribe for feishuoncall_policy_update
	desc, err := a.mcpDescribe(context.Background(), wire.MCPToolCallParams{
		Contribution: "feishuoncall_policy_update",
		Args:         wire.MCPToolArguments(`{"add_blocked_chats":[{"id":"oc_b1","note":"测试黑名单"}],"routing_preferences":"偏好简洁"}`),
	})
	if err != nil || !strings.Contains(desc.Summary, "新增黑名单群 1 个") || !strings.Contains(desc.Summary, "更新 Agent 路由倾向") {
		t.Fatalf("unexpected mcpDescribe: desc=%+v err=%v", desc, err)
	}

	// Test over real UDS + JSON-RPC stdio
	reqs := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"feishuoncall_policy_get","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"feishuoncall_policy_update","arguments":{"add_blocked_chats":[{"id":"oc_b1","note":"周会群"}],"add_allowed_chats":[{"id":"oc_a1","note":"核心排障群"}],"add_blocked_keywords":["测试词"],"add_ignore_sender_ids":["999"],"add_ignore_sender_names":["机器人甲"],"add_ignore_text_markers":["略过"],"routing_preferences":"报错优先，回复简洁"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"feishuoncall_policy_update","arguments":{"remove_blocked_chat_ids":["oc_b1"],"remove_allowed_chat_ids":["oc_a1"],"set_blocked_keywords":["仅此一条"],"remove_ignore_sender_ids":["999"],"remove_ignore_sender_names":["机器人甲"],"remove_ignore_text_markers":["略过"],"routing_preferences":""}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"feishuoncall_policy_update","arguments":{"add_blocked_chats":[{"id":"bad id with space"}]}}}`,
	}, "\n") + "\n"

	var outBuf bytes.Buffer
	if err := runMCPStdio(sockPath, strings.NewReader(reqs), &outBuf); err != nil {
		t.Fatalf("runMCPStdio: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses, got %d: %s", len(lines), outBuf.String())
	}
	getText := func(idx int) (string, bool) {
		var m map[string]any
		if err := json.Unmarshal([]byte(lines[idx]), &m); err != nil {
			t.Fatalf("unmarshal line %d: %v", idx, err)
		}
		res := m["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if idx == 0 {
			return text, isErr
		}
		if !isErr || !strings.Contains(text, "Persona hub") {
			t.Fatalf("local policy update allowed: %s", text)
		}
		var call struct {
			Params struct{ Arguments json.RawMessage }
		}
		if err := json.Unmarshal([]byte(strings.Split(reqs, "\n")[idx]), &call); err != nil {
			t.Fatal(err)
		}
		updateResult, err := a.mcpDo(context.Background(), wire.MCPToolDoParams{Contribution: "feishuoncall_policy_update", RequestID: wire.MCPToolRequestID(fmt.Sprint(idx)), Args: wire.MCPToolArguments(call.Params.Arguments)})
		return updateResult.Text, err != nil
	}

	// id=1 get: must not leak local absolute path
	txt1, err1 := getText(0)
	if err1 {
		t.Fatalf("policy_get failed: %s", txt1)
	}
	if strings.Contains(txt1, dir) || strings.Contains(txt1, policyPath) {
		t.Fatalf("policy_get must not expose local absolute path: %s", txt1)
	}
	var snap1 policySnapshot
	if err := json.Unmarshal([]byte(txt1), &snap1); err != nil {
		t.Fatalf("parse policy_get JSON: %v", err)
	}
	if snap1.EffectiveBlockedCount != 1 || snap1.EffectiveAllowedCount != 1 || snap1.TriageRules != "规则A" || !snap1.InboxAllOpen {
		t.Fatalf("unexpected initial snapshot: %+v", snap1)
	}

	// id=2 update add
	txt2, err2 := getText(1)
	if err2 {
		t.Fatalf("policy_update add failed: %s", txt2)
	}
	var upd2 struct {
		OK     bool           `json:"ok"`
		Policy policySnapshot `json:"policy"`
	}
	if err := json.Unmarshal([]byte(txt2), &upd2); err != nil || !upd2.OK {
		t.Fatalf("parse policy_update add: %v (%s)", err, txt2)
	}
	if upd2.Policy.EffectiveBlockedCount != 2 || upd2.Policy.EffectiveAllowedCount != 2 ||
		upd2.Policy.BlockedChatNotes["oc_b1"] != "周会群" || upd2.Policy.AllowedChatNotes["oc_a1"] != "核心排障群" ||
		upd2.Policy.RoutingPreferences != "报错优先，回复简洁" {
		t.Fatalf("unexpected updated policy: %+v", upd2.Policy)
	}

	// id=3 update remove & clear routing_preferences
	txt3, err3 := getText(2)
	if err3 {
		t.Fatalf("policy_update remove failed: %s", txt3)
	}
	var upd3 struct {
		OK     bool           `json:"ok"`
		Policy policySnapshot `json:"policy"`
	}
	if err := json.Unmarshal([]byte(txt3), &upd3); err != nil || !upd3.OK {
		t.Fatalf("parse policy_update remove: %v (%s)", err, txt3)
	}
	if len(upd3.Policy.BlockedChatIDs) != 0 || len(upd3.Policy.AllowedChatIDs) != 0 ||
		len(upd3.Policy.BlockedChatKeywords) != 1 || upd3.Policy.BlockedChatKeywords[0] != "仅此一条" ||
		upd3.Policy.RoutingPreferences != "" {
		t.Fatalf("unexpected cleared policy: %+v", upd3.Policy)
	}

	// id=4 invalid chat id -> isError=true
	if _, err4 := getText(3); !err4 {
		t.Fatalf("expected invalid chat_id to fail with isError=true")
	}
}

func TestNonAtBotGroupMessageDoesNotPolluteProcessedEvents(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	cfg.AppID = "cli_demo"
	cfg.BotName = "诊断助手"
	store, err := openOncallStore(filepath.Join(cfg.DataDir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	events := &fakeEventSender{}
	b := newFeishuBot(store, cfg, events)
	b.botOpenID = "ou_bot_self"
	b.disableConsumers = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Start(ctx)
	defer b.Stop()

	cardCh := make(chan string, 16)
	cardSeq := 0
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_example_shared_group", ""), nil
		}

		if method == "POST" {
			cardSeq++
			mid := fmt.Sprintf("om_bot_card_%d", cardSeq)
			cardCh <- mid
			return map[string]any{"message_id": mid}, nil
		}
		if path == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{}}, nil
		}
		return map[string]any{"name": "测试排障群", "chat_mode": "group"}, nil
	}

	// Scenario 1: Bot is already in group; colleague mentions owner ONLY (NOT @bot).
	// HandleMessageEvent ignores it and MUST NOT write msg:om_example_only_at_owner to processed_events.
	if err := b.HandleMessageEvent(ctx, map[string]any{
		"message_id":   "om_example_only_at_owner",
		"chat_id":      "oc_example_shared_group",
		"chat_type":    "group",
		"sender_type":  "user",
		"sender_id":    "ou_colleague_1",
		"message_type": "text",
		"content":      "@_user_1 帮看下线上报错",
		"mentions": []any{
			map[string]any{"id": "ou_owner_only", "name": "主人", "key": "@_user_1"},
		},
	}); err != nil {
		t.Fatalf("HandleMessageEvent non-@bot: %v", err)
	}

	// Entry A now calls DispatchExternalTrigger with the SAME message_id -> MUST NOT be deduped!
	skipEvent := true
	resp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_example_shared_group",
		ChatName:         "测试排障群",
		MessageID:        "om_example_only_at_owner",
		SenderName:       "同事甲",
		Text:             "帮看下线上报错",
		SkipPersonaEvent: &skipEvent,
	})
	if err != nil {
		t.Fatalf("DispatchExternalTrigger after ignored non-@bot: %v", err)
	}
	if resp.Deduped || !resp.Accepted || resp.CaseID == "" || resp.RunID == "" {
		t.Fatalf("expected fresh dispatch (deduped=false, accepted=true), got %+v", resp)
	}
	select {
	case <-cardCh:
	case <-time.After(3 * time.Second):
		t.Fatal("missing placeholder card for Entry A dispatch")
	}
	finishDispatched(t, b)

	// Scenario 2: Colleague replies to ANOTHER colleague's unrelated message (parent_id != "") without @bot.
	if err := b.HandleMessageEvent(ctx, map[string]any{
		"message_id":   "om_example_reply_other_at_owner",
		"chat_id":      "oc_example_shared_group",
		"chat_type":    "group",
		"parent_id":    "om_example_unrelated_colleague_msg",
		"sender_type":  "user",
		"sender_id":    "ou_colleague_2",
		"message_type": "text",
		"content":      "@_user_1 这个日志也报错了",
		"mentions": []any{
			map[string]any{"id": "ou_owner_only", "name": "主人", "key": "@_user_1"},
		},
	}); err != nil {
		t.Fatalf("HandleMessageEvent reply-to-colleague non-@bot: %v", err)
	}
	// Wait briefly for the queued lane check to finish ignoring the non-case reply
	deadline := time.Now().Add(2 * time.Second)
	for b.Status().ActiveRuns > 0 || b.Status().QueuedRuns > 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for ignored reply lane")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond)

	// Entry A dispatches with om_example_reply_other_at_owner -> MUST NOT be deduped!
	resp2, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_example_shared_group",
		ChatName:         "测试排障群",
		MessageID:        "om_example_reply_other_at_owner",
		SenderName:       "同事乙",
		Text:             "这个日志也报错了",
		SkipPersonaEvent: &skipEvent,
	})
	if err != nil {
		t.Fatalf("DispatchExternalTrigger after ignored colleague-reply: %v", err)
	}
	if resp2.Deduped || !resp2.Accepted || resp2.CaseID == "" {
		t.Fatalf("expected fresh dispatch for colleague-reply message, got %+v", resp2)
	}
	select {
	case <-cardCh:
	case <-time.After(3 * time.Second):
		t.Fatal("missing placeholder card for Scenario 2")
	}
	finishDispatched(t, b)

	// without creating a Case; then Main Agent dispatches with SAME message_id (dispatch:msg:) -> succeeds!
	// A second DispatchExternalTrigger with the same message_id -> deduped=true!
	atBotMsg := map[string]any{
		"message_id":   "om_real_at_bot",
		"chat_id":      "oc_example_shared_group",
		"chat_type":    "group",
		"sender_type":  "user",
		"sender_id":    "ou_colleague_3",
		"message_type": "text",
		"content":      "@_user_1 帮查 500 错误",
		"mentions": []any{
			map[string]any{"id": "ou_bot_self", "name": "诊断助手", "key": "@_user_1"},
		},
	}
	if err := b.HandleMessageEvent(ctx, atBotMsg); err != nil {
		t.Fatalf("HandleMessageEvent @bot: %v", err)
	}
	// Duplicate redelivery must be ignored by event:msg: namespace
	if err := b.HandleMessageEvent(ctx, atBotMsg); err != nil {
		t.Fatalf("HandleMessageEvent duplicate @bot: %v", err)
	}
	waitUntil(t, func() bool {
		events.mu.Lock()
		defer events.mu.Unlock()
		return len(events.events) == 1 && b.Status().ActiveRuns == 0
	})
	if len(cardCh) != 0 {
		t.Fatalf("Entry B must NOT preemptively emit placeholder card")
	}

	// Main Agent now calls DispatchExternalTrigger with SAME om_real_at_bot -> MUST SUCCEED (namespace isolated)!
	firstDispatch, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_example_shared_group",
		MessageID:        "om_real_at_bot",
		Text:             "帮查 500 错误",
		SkipPersonaEvent: &skipEvent,
	})
	if err != nil {
		t.Fatalf("DispatchExternalTrigger after Entry B trigger: %v", err)
	}
	if firstDispatch.Deduped || !firstDispatch.Accepted || firstDispatch.CaseID == "" {
		t.Fatalf("expected Main Agent dispatch after Entry B trigger to succeed, got %+v", firstDispatch)
	}
	var botCardID string
	select {
	case botCardID = <-cardCh:
	case <-time.After(3 * time.Second):
		t.Fatal("missing placeholder card for @bot dispatch")
	}
	finishDispatched(t, b)

	// Calling DispatchExternalTrigger a SECOND time with same om_real_at_bot MUST report deduped=true!
	dupResp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_example_shared_group",
		MessageID:        "om_real_at_bot",
		Text:             "帮查 500 错误",
		SkipPersonaEvent: &skipEvent,
	})
	if err != nil {
		t.Fatalf("DispatchExternalTrigger duplicate @bot: %v", err)
	}
	if !dupResp.Deduped || dupResp.Accepted {
		t.Fatalf("expected second dispatch of same message_id to be deduped, got %+v", dupResp)
	}

	followupMsg := map[string]any{
		"message_id":   "om_example_card_reply_1",
		"chat_id":      "oc_example_shared_group",
		"chat_type":    "group",
		"parent_id":    botCardID,
		"sender_type":  "user",
		"sender_id":    "ou_colleague_3",
		"message_type": "text",
		"content":      "补充一下 logid trace_example_policy",
	}
	if err := b.HandleMessageEvent(ctx, followupMsg); err != nil {
		t.Fatalf("HandleMessageEvent card reply: %v", err)
	}
	waitUntil(t, func() bool {
		events.mu.Lock()
		defer events.mu.Unlock()
		return len(events.events) == 2 && b.Status().ActiveRuns == 0
	})
	// Redelivering same follow-up must be deduped by event:msg:
	if err := b.HandleMessageEvent(ctx, followupMsg); err != nil {
		t.Fatalf("HandleMessageEvent duplicate card reply: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	events.mu.Lock()
	evCount := len(events.events)
	followBody := events.events[1].Body
	events.mu.Unlock()
	if evCount != 2 || !strings.Contains(followBody, firstDispatch.CaseID) || !strings.Contains(followBody, "trigger_source: bot_card_reply") {
		t.Fatalf("unexpected follow-up trigger state: count=%d body=%s", evCount, followBody)
	}

	if total, _, err := store.CountCases(); err != nil || total != 3 {
		t.Fatalf("expected exactly 3 cases across all scenarios, got total=%d err=%v", total, err)
	}

	// Scenario 5: End-to-end Entry A feishuoncall_invite_and_dispatch when bot is already in chat
	// and previously ignored the same non-@bot message_id.
	appDir := t.TempDir()
	app := newExtensionApp("诊断助手")
	app.disableConsumers = true
	app.inviteSettleDelay = time.Millisecond
	app.feishu = &fakeFeishuBridge{
		chatInfos: map[string]*feishuChatInfo{
			"oc_entry_a_grp": {ChatID: "oc_entry_a_grp", Name: "排障测试群", MemberCount: 12},
		},
		chatBots: map[string][]feishuChatBot{
			"oc_entry_a_grp": {{AppID: "cli_demo", Name: "诊断助手"}},
		},
	}
	app.customBotLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_entry_a_grp", ""), nil
		}

		if method == "POST" {
			return map[string]any{"message_id": "om_example_entry_a_card"}, nil
		}
		if path == "/open-apis/im/v1/messages" {
			return map[string]any{"items": []any{}}, nil
		}
		return map[string]any{"name": "排障测试群", "chat_mode": "group"}, nil
	}
	defer app.close()
	cfgJSON := fmt.Sprintf(`{"data_dir":%q,"app_id":"cli_demo","bot_name":"诊断助手","mention_watcher_enabled":false,"mention_policy_path":%q}`, appDir, filepath.Join(appDir, "policy.json"))
	if _, err := app.init(ctx, &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(cfgJSON)}}, nil); err != nil {
		t.Fatalf("app.init: %v", err)
	}
	app.currentBot().setChannelReady("im.message.receive_v1", true)
	app.currentBot().botOpenID = "ou_bot_self"

	if err := app.currentBot().HandleMessageEvent(ctx, map[string]any{
		"message_id":   "om_example_entry_a_msg_1",
		"chat_id":      "oc_entry_a_grp",
		"chat_type":    "group",
		"sender_type":  "user",
		"sender_id":    "ou_colleague_a",
		"message_type": "text",
		"content":      "@_user_1 帮看下报错",
		"mentions": []any{
			map[string]any{"id": "ou_owner_only", "name": "主人", "key": "@_user_1"},
		},
	}); err != nil {
		t.Fatalf("app HandleMessageEvent non-@bot: %v", err)
	}
	invRes, err := app.executeInviteAndDispatch(ctx, inviteAndDispatchReq{
		ChatID:     "oc_entry_a_grp",
		ChatName:   "排障测试群",
		MessageID:  "om_example_entry_a_msg_1",
		SenderName: "同事甲",
		Text:       "帮看下报错",
	})
	if err != nil {
		t.Fatalf("executeInviteAndDispatch after ignored non-@bot: %v", err)
	}
	if invRes.Deduped || invRes.InvitedNow || invRes.CaseID == "" || invRes.RunID == "" {
		t.Fatalf("expected non-deduped dispatch with bot already in chat, got %+v", invRes)
	}
}
