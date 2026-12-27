package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeProgressPoster struct {
	mu    sync.Mutex
	posts []struct {
		CaseID     string
		ActionText string
		RunID      string
	}
}

func (f *fakeProgressPoster) PostProgress(_ context.Context, caseRef, actionText, runID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, struct {
		CaseID     string
		ActionText string
		RunID      string
	}{caseRef, actionText, runID})
	return true, nil
}

func TestExtractFeishuImageRefsAndDownloadLimits(t *testing.T) {
	msgs := []feishuChatMessage{
		{MessageID: "om_1", MsgType: "text", Content: "旧截图 [Image: img_old_1]"},
		{MessageID: "om_2", MsgType: "text", Content: "截图 ![Image](img_md_2)"},
		{MessageID: "om_3", MsgType: "image", Content: `{"image_key":"img_json_3"}`},
		{MessageID: "om_4", MsgType: "post", Content: `{"zh_cn":{"content":[[{"tag":"img","image_key":"img_post_4"},{"tag":"img","image_key":"img_post_4"}]]}}`},
		{MessageID: "om_5", MsgType: "text", Content: "重复触发图 [Image: img_trig_0]"},
		{MessageID: "om_bad", MsgType: "text", Content: "[Image: ../secret]"},
	}
	trig := &feishuChatMessage{
		MessageID: "om_trig",
		MsgType:   "text",
		Content:   "@张三 帮看下报错 [Image: img_trig_0]",
	}

	refs := extractFeishuImageRefs(msgs, trig, maxImagesPerTrigger)
	if len(refs) != 4 {
		t.Fatalf("expected 4 deduped refs, got %d: %+v", len(refs), refs)
	}
	want := []feishuImageRef{
		{MessageID: "om_trig", FileKey: "img_trig_0"},
		{MessageID: "om_4", FileKey: "img_post_4"},
		{MessageID: "om_3", FileKey: "img_json_3"},
		{MessageID: "om_2", FileKey: "img_md_2"},
	}
	for i, w := range want {
		if refs[i] != w {
			t.Fatalf("ref[%d]: got %+v, want %+v", i, refs[i], w)
		}
	}

	root := t.TempDir()
	staleDir := filepath.Join(root, "stale_case")
	if err := os.MkdirAll(staleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleFile := filepath.Join(staleDir, "img_stale.png")
	_ = os.WriteFile(staleFile, []byte("old"), 0o600)
	eightDaysAgo := time.Now().Add(-8 * 24 * time.Hour)
	_ = os.Chtimes(staleFile, eightDaysAgo, eightDaysAgo)
	_ = os.Chtimes(staleDir, eightDaysAgo, eightDaysAgo)

	bridge := &fakeFeishuBridge{
		downloadFn: func(_, fileKey, destDir string) (string, error) {
			if fileKey == "img_err" {
				return "", fmt.Errorf("api timeout")
			}
			out := filepath.Join(destDir, fileKey+".png")
			switch fileKey {
			case "img_huge":
				return out, os.WriteFile(out, make([]byte, maxImageBytes+1), 0o600)
			case "img_empty":
				return out, os.WriteFile(out, nil, 0o600)
			default:
				return out, os.WriteFile(out, []byte("png"), 0o600)
			}
		},
	}

	saved, dlErrs := downloadFeishuImages(context.Background(), bridge, root, "oc_test_om_1", []feishuImageRef{
		{MessageID: "om_1", FileKey: "img_ok_1"},
		{MessageID: "om_2", FileKey: "img_huge"},
		{MessageID: "om_3", FileKey: "img_empty"},
		{MessageID: "om_4", FileKey: "img_err"},
		{MessageID: "om_5", FileKey: "img_ok_2"},
		{MessageID: "om_6", FileKey: "img_ok_3"},
		{MessageID: "om_7", FileKey: "img_ok_4"},
		{MessageID: "om_8", FileKey: "img_ok_5"},
	})
	if len(saved) != 4 || len(dlErrs) != 3 {
		t.Fatalf("expected 4 saved & 3 errs, got saved=%d errs=%d", len(saved), len(dlErrs))
	}
	if _, err := os.Stat(filepath.Join(root, "oc_test_om_1", "img_huge.png")); !os.IsNotExist(err) {
		t.Fatalf("oversized image must be deleted immediately")
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("stale >7d attachment must be pruned")
	}
	if got := resolveSavedImagePath(root, "img_x", `{"data":{"saved_path":"../../etc/passwd"}}`); got != "" {
		t.Fatalf("resolveSavedImagePath must reject traversal, got %q", got)
	}
}

func TestMentionWatcherAttachesScreenshotsWithoutBlockingOnFailure(t *testing.T) {
	dbPath := setupTempArchiveDB(t, `
INSERT INTO chats VALUES ('oc_demo_img_chat', '张三, 李四', 2);
INSERT INTO messages (id, msg_id, chat_id, chat_name, chat_type, sender_id, sender_name, msg_type, msg_type_name, content, content_data, create_time)
VALUES (10, 'hist_1', 'oc_demo_img_chat', '张三, 李四', 2, '1000000000000000002', '李四', 4, 'TEXT', '旧消息', '{}', 1797820000);
`)
	cfg := defaultExtConfig()
	cfg.ArchiveDBPath = dbPath
	cfg.MentionPolicyPath = filepath.Join(filepath.Dir(dbPath), "missing.json")
	cfg.OwnerNumericID = "1000000000000000001"
	cfg.OwnerOpenID = "ou_demo_owner"
	attachRoot := t.TempDir()

	feishu := &fakeFeishuBridge{
		chatInfos: map[string]*feishuChatInfo{
			"oc_demo_img_chat": {ChatID: "oc_demo_img_chat", Name: "张三, 李四", ZhName: "张三, 李四", MemberCount: 2},
		},
		chatBots: map[string][]feishuChatBot{"oc_demo_img_chat": {}},
		chatMessages: map[string][]feishuChatMessage{
			"oc_demo_img_chat": {
				{
					ChatID: "oc_demo_img_chat", MessageID: "om_img_live", ThreadID: "omt_img_1",
					MsgType: "text", Content: "@张三 报错如图 [Image: img_good_1] ![Image](img_bad_2)",
					CreateTime: "2026-12-21 15:40", Sender: feishuSender{ID: "ou_demo_user_2", Name: "李四"},
					Mentions: []feishuMention{{ID: cfg.OwnerOpenID, Name: "张三"}},
				},
			},
		},
		downloadFn: func(_, fileKey, destDir string) (string, error) {
			if fileKey == "img_bad_2" {
				return "", fmt.Errorf("permission denied")
			}
			out := filepath.Join(destDir, fileKey+".png")
			return out, os.WriteFile(out, []byte("ok"), 0o600)
		},
	}

	evSender := &fakeEventSender{}
	w := newMentionWatcher(cfg, newMentionPolicyLoader(cfg.MentionPolicyPath), newSQLitePyReader(), feishu, evSender)
	w.attachmentsRoot = attachRoot
	_ = w.pollOnce(context.Background())

	time.Sleep(15 * time.Millisecond)
	appendTempArchiveSQL(t, dbPath, `
INSERT INTO messages (id, msg_id, chat_id, chat_name, chat_type, sender_id, sender_name, msg_type, msg_type_name, content, content_data, create_time)
VALUES (11, 'om_img_live', 'oc_demo_img_chat', '张三, 李四', 2, '1000000000000000002', '李四', 4, 'TEXT', '@张三 报错如图 [Image: img_good_1] ![Image](img_bad_2)', '{"_archive_mention_ids":["1000000000000000001"]}', 1797822000);
`)
	if err := w.pollOnce(context.Background()); err != nil {
		t.Fatalf("pollOnce: %v", err)
	}
	if len(evSender.events) != 1 {
		t.Fatalf("event must still be delivered even when one image fails, got %d", len(evSender.events))
	}
	body := evSender.events[0].Body
	if !strings.Contains(body, attachmentsSectionHeader) || !strings.Contains(body, "img_good_1.png") {
		t.Fatalf("expected attachment section with img_good_1.png, got:\n%s", body)
	}
}

func TestDirectJobEventPreservesAttachmentSectionWhenLongBody(t *testing.T) {
	longText := strings.Repeat("排查背景文字", 400) + "\n\n" + attachmentsSectionHeader + "\n- /tmp/attachments/rcase_1/img_1.png"
	cfg := defaultExtConfig()
	if err := json.Unmarshal([]byte(`{"worker_machine":"legacy-machine","worker_model":"legacy-model"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.KnowledgeRepoDir = "/tmp/demo-repos/team-guides"
	ev := buildOncallJobAssistantEvent(oncallPersonaJob{
		CaseID:           "rcase_1",
		CaseSeq:          1,
		RunID:            "rrun_1",
		ChatID:           "oc_demo_1",
		PersonaTodoID:    "todo_existing_1",
		PersonaSessionID: "sess_existing_1",
		TriggerText:      longText,
	}, cfg)
	if !strings.Contains(ev.Body, attachmentsSectionHeader) || !strings.Contains(ev.Body, "img_1.png") {
		t.Fatalf("expected attachment section preserved despite long trigger body, got:\n%s", ev.Body)
	}
	if !strings.Contains(ev.Body, "- existing_persona_todo_id: todo_existing_1") || !strings.Contains(ev.Body, "- existing_persona_session_id: sess_existing_1") {
		t.Fatalf("expected existing_persona_* fields in job event body, got:\n%s", ev.Body)
	}
	for _, want := range []string{"Main Agent", "feishuoncall_bind_session", "feishuoncall_complete", "/tmp/demo-repos/team-guides"} {
		if !strings.Contains(ev.ActionHint, want) {
			t.Fatalf("expected action_hint to contain %q, got: %s", want, ev.ActionHint)
		}
	}

	// When worker_machine and knowledge_repo_dir are empty, action_hint must not hardcode machine or cwd
	emptyCfg := defaultExtConfig()
	evEmpty := buildOncallJobAssistantEvent(oncallPersonaJob{
		CaseID: "rcase_2", CaseSeq: 2, RunID: "rrun_2", ChatID: "oc_demo_2", TriggerText: "排查",
	}, emptyCfg)
	if !strings.Contains(evEmpty.Body, "- existing_persona_todo_id: (无)") || !strings.Contains(evEmpty.Body, "- existing_persona_session_id: (无)") {
		t.Fatalf("expected empty existing_persona_* fallback to (无), got:\n%s", evEmpty.Body)
	}
	if strings.Contains(evEmpty.ActionHint, `machine=`) || strings.Contains(evEmpty.ActionHint, `cwd=`) {
		t.Fatalf("expected empty config not to hardcode machine/cwd, got: %s", evEmpty.ActionHint)
	}
	if !strings.Contains(evEmpty.ActionHint, "workspace or knowledge directory") {
		t.Fatalf("expected fallback knowledge repo guidance, got: %s", evEmpty.ActionHint)
	}
}

func TestTranscriptProgressParsingAndDesensitization(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "read screenshot",
			line: `{"tool_calls":[{"name":"read_file","args":{"Path":"\"/tmp/example/.local/share/feishu-oncall-agent/attachments/rcase_1/img_abc.png\""}}]}`,
			want: "正在分析群聊截图",
		},
		{
			name: "read idl",
			line: `{"tool_calls":[{"name":"read_file","args":{"Path":"\"/srv/repos/service/idl/queue.thrift\""}}]}`,
			want: "正在核对 IDL 与接口定义",
		},
		{
			name: "logs log search with secrets",
			line: `{"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"example-reader logs log --token=example_secret_value --logid log_example_1001\"","toolSummary":"\"Query logs log Bearer example_placeholder_value.abcdef\""}}]}`,
			want: "正在检索 监控 日志与服务指标",
		},
		{
			name: "config change check",
			line: `{"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"example-reader config get --key /example/config\""}}]}`,
			want: "正在核对近期发布与 配置 变更",
		},
		{
			name: "example diag script",
			line: `{"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"/tmp/demo-scripts/example-reader qps\""}}]}`,
			want: "正在核查 APM 监控指标与异常趋势",
		},
		{
			name: "skip update_steps and use prior call",
			line: `{"tool_calls":[{"name":"grep_search","args":{"Query":"\"CreateQueue\""}},{"name":"update_steps","args":{"steps":"\"[]\""}}]}`,
			want: "正在检索服务源码与关键逻辑",
		},
		{
			name: "unsafe free summary stripped",
			line: `{"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"python3 /tmp/example/secret.py\"","toolSummary":"\"读取 /tmp/example/secret token=example_unsafe_value\""}}]}`,
			want: "正在采集日志与线上诊断证据",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractLatestProgressFromTranscript([]byte(tc.line))
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if len([]rune(got)) > maxProgressPhraseRunes {
				t.Fatalf("phrase exceeds %d runes: %q", maxProgressPhraseRunes, got)
			}
			for _, bad := range []string{"/home/", "/srv/", "secret", "Bearer", "token=", "eyJ", "ou_", "oc_"} {
				if strings.Contains(got, bad) {
					t.Fatalf("leaked sensitive fragment %q in %q", bad, got)
				}
			}
		})
	}

	tmpFile := filepath.Join(t.TempDir(), "transcript.jsonl")
	var buf bytes.Buffer
	buf.WriteString(strings.Repeat("{\"pad\":\""+strings.Repeat("x", 100)+"\"}\n", 900))
	buf.WriteString(`{"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"example-reader apm metrics\""}}]}` + "\n")
	if err := os.WriteFile(tmpFile, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	tail, err := readFileTail(tmpFile, maxTranscriptTailBytes)
	if err != nil {
		t.Fatalf("readFileTail: %v", err)
	}
	if len(tail) > maxTranscriptTailBytes {
		t.Fatalf("expected tail <= %d, got %d", maxTranscriptTailBytes, len(tail))
	}
	if got := extractLatestProgressFromTranscript(tail); got != "正在核查 APM 监控指标与异常趋势" {
		t.Fatalf("expected APM phrase from tail, got %q", got)
	}
}

func TestProgressSyncerThrottleCleanupAndCrossTurnRaceFix(t *testing.T) {
	store, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	baseTime := time.Date(2026, 12, 21, 9, 20, 0, 0, time.UTC)
	newRunStart := baseTime.Add(5 * time.Minute) // 09:25:00Z

	// Create 3 cases:
	// 1) rcase_100: active investigating, live tool progress
	// 2) rcase_48: completed meta AFTER run.started_at (09:20:00 >= 09:19:00) -> triggers reminder after 2m
	// 3) rcase_race: reused old case whose transcript still ends with earlier turn's <ONCALL_META> at 09:20:00,
	//    while the NEW run started at 09:25:00 -> MUST NOT falsely detect completion!
	_, err = store.db.Exec(`
		INSERT INTO oncall_cases (id, seq, chat_id, chat_name, status, agy_conversation_id, persona_todo_id, persona_session_id, created_at, updated_at) VALUES
		('rcase_100', 100, 'oc_100', '群100', 'investigating', 'conv-100', 'todo_100', 'sess_100', 1000, 1000),
		('rcase_48', 48, 'oc_48', '缓存刷新沟通', 'investigating', 'conv-48', 'todo_48', 'agy-conv-48', ?, ?),
		('rcase_race', 51, 'oc_race', '复用Case竞态群', 'investigating', 'conv-race', 'todo_race', 'agy-conv-race', ?, ?);
		INSERT INTO oncall_runs (id, case_id, status, started_at) VALUES
		('rrun_100', 'rcase_100', 'running', ?),
		('rrun_48_1', 'rcase_48', 'running', ?),
		('rrun_race_1', 'rcase_race', 'completed', ?),
		('rrun_race_2', 'rcase_race', 'running', ?);
 INSERT INTO oncall_evidence(run_id,issue_id,evidence_json) VALUES
 ('rrun_100','rcase_100','{"agy_conversation_id":"conv-100"}'),
 ('rrun_48_1','rcase_48','{"agy_conversation_id":"conv-48"}'),
 ('rrun_race_2','rcase_race','{"agy_conversation_id":"conv-race"}');
	`,
		baseTime.Add(-2*time.Minute).UnixMilli(), baseTime.UnixMilli(),
		baseTime.Add(-2*time.Minute).UnixMilli(), newRunStart.UnixMilli(),
		baseTime.Add(-1*time.Minute).UnixMilli(),
		baseTime.Add(-1*time.Minute).UnixMilli(),
		baseTime.Add(-1*time.Minute).UnixMilli(),
		newRunStart.UnixMilli(),
	)
	if err != nil {
		t.Fatal(err)
	}

	brainDir := t.TempDir()

	// conv-100: live tool call
	logDir100 := filepath.Join(brainDir, "conv-100", ".system_generated", "logs")
	_ = os.MkdirAll(logDir100, 0o700)
	tp100 := filepath.Join(logDir100, "transcript.jsonl")
	_ = os.WriteFile(tp100, []byte(`{"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"example-reader logs search\""}}]}`+"\n"), 0o600)

	// conv-48: genuine current-turn <ONCALL_META> at baseTime (09:20:00 >= 09:19:00)
	logDir48 := filepath.Join(brainDir, "conv-48", ".system_generated", "logs")
	_ = os.MkdirAll(logDir48, 0o700)
	fullLine48 := fmt.Sprintf(
		`{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","content":"诊断结论完成\n<ONCALL_META>{\"run_id\":\"rrun_48_1\",\"title\":\"轮播审核\",\"severity\":\"P1\"}</ONCALL_META>"}`+"\n",
		baseTime.Format(time.RFC3339),
	)
	_ = os.WriteFile(filepath.Join(logDir48, "transcript_full.jsonl"), []byte(fullLine48), 0o600)

	// conv-race: STALE previous-turn <ONCALL_META> at baseTime (09:20:00 < newRunStart 09:25:00)
	logDirRace := filepath.Join(brainDir, "conv-race", ".system_generated", "logs")
	_ = os.MkdirAll(logDirRace, 0o700)
	staleLineRace := fmt.Sprintf(
		`{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","content":"第一轮诊断结论\n<ONCALL_META>{\"title\":\"旧轮次\",\"severity\":\"P2\"}</ONCALL_META>"}`+"\n",
		baseTime.Format(time.RFC3339),
	)
	_ = os.WriteFile(filepath.Join(logDirRace, "transcript_full.jsonl"), []byte(staleLineRace), 0o600)
	_ = os.WriteFile(filepath.Join(logDirRace, "transcript.jsonl"), []byte(`{"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"example-reader config get\""}}]}`+"\n"), 0o600)

	poster := &fakeProgressPoster{}
	evSender := &fakeEventSender{}
	syncer := newProgressSyncer(defaultExtConfig(), store, poster, evSender)
	syncer.brainDir = brainDir

	// Poll at 09:28:00Z:
	// - rcase_48 meta is 8m old (> 2m) and >= run.started_at -> MUST trigger reminder + completionPendingActionText

	now := baseTime.Add(8 * time.Minute)
	syncer.nowFn = func() time.Time { return now }

	if err := syncer.pollOnce(context.Background()); err != nil {
		t.Fatalf("pollOnce 1: %v", err)
	}

	if len(evSender.events) != 1 {
		t.Fatalf("expected exactly 1 reminder (only rcase_48, NOT stale rcase_race), got %d: %+v", len(evSender.events), evSender.events)
	}
	ev1 := evSender.events[0]
	if !strings.Contains(ev1.Body, "case_id: rcase_48") || !strings.Contains(ev1.Body, "feishuoncall_complete") {
		t.Fatalf("unexpected reminder event: %+v", ev1)
	}

	poster.mu.Lock()
	var raceText, c100Text, c48Text string
	for _, p := range poster.posts {
		switch p.CaseID {
		case "rcase_race":
			raceText = p.ActionText
		case "rcase_100":
			c100Text = p.ActionText
		case "rcase_48":
			c48Text = p.ActionText
		}
	}
	poster.mu.Unlock()

	if raceText != "正在核对近期发布与 配置 变更" {
		t.Fatalf("expected stale rcase_race to fall through to live tool progress, got %q", raceText)
	}
	if c100Text != "正在检索 监控 日志与服务指标" {
		t.Fatalf("expected rcase_100 监控 progress, got %q", c100Text)
	}
	if c48Text != completionPendingActionText {
		t.Fatalf("expected rcase_48 pending completion text, got %q", c48Text)
	}

	// Second poll unchanged -> 0 new posts, 0 new reminders (within 10m cooldown)
	prevPosts := len(poster.posts)
	if err := syncer.pollOnce(context.Background()); err != nil {
		t.Fatalf("pollOnce 2: %v", err)
	}
	if len(poster.posts) != prevPosts || len(evSender.events) != 1 {
		t.Fatalf("expected throttling & cooldown, posts=%d/%d events=%d", len(poster.posts), prevPosts, len(evSender.events))
	}

	// Now rcase_race produces a NEW <ONCALL_META> at 09:29:00Z (>= newRunStart 09:25:00Z)
	newTurnMeta := fmt.Sprintf(
		`{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"%s","content":"第二轮新结论\n<ONCALL_META>{\"run_id\":\"rrun_race_2\",\"title\":\"新轮次\",\"severity\":\"P1\"}</ONCALL_META>"}`+"\n",
		baseTime.Add(9*time.Minute).Format(time.RFC3339),
	)
	f, _ := os.OpenFile(filepath.Join(logDirRace, "transcript_full.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(newTurnMeta)
	_ = f.Close()

	// At 09:32:00Z (3m after 09:29:00Z, >2m), rcase_race SHOULD now trigger its reminder!
	now = baseTime.Add(12 * time.Minute)
	if err := syncer.pollOnce(context.Background()); err != nil {
		t.Fatalf("pollOnce 3: %v", err)
	}
	foundRaceRemind := false
	for _, ev := range evSender.events {
		if strings.Contains(ev.Body, "case_id: rcase_race") && strings.Contains(ev.Body, "run_id: rrun_race_2") {
			foundRaceRemind = true
		}
	}
	if !foundRaceRemind {
		t.Fatalf("expected rcase_race reminder after new-turn meta >= run.started_at, got events=%+v", evSender.events)
	}

	// Close all cases -> caches clean up to 0
	_, _ = store.db.Exec(`UPDATE oncall_cases SET status = 'closed'`)
	if err := syncer.pollOnce(context.Background()); err != nil {
		t.Fatalf("pollOnce cleanup: %v", err)
	}
	if syncer.cachedCount() != 0 || syncer.remindedCount() != 0 {
		t.Fatalf("expected caches cleaned to 0, got cached=%d reminded=%d", syncer.cachedCount(), syncer.remindedCount())
	}
}

func TestDetectCompletedMetaInTranscriptEdgeCases(t *testing.T) {
	fallback := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	completed, ts := detectCompletedMetaInTranscript(
		[]byte(`{"type":"PLANNER_RESPONSE","content":"done <ONCALL_META>{\"run_id\":\"rrun_a\"}</ONCALL_META>"}`+"\n"),
		fallback, "rrun_a",
	)
	if !completed || !ts.Equal(fallback) {
		t.Fatalf("expected completed=true with fallback modTime, got completed=%v ts=%v", completed, ts)
	}

	withCompact := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-21T09:20:00Z","content":"report <ONCALL_META>{\"run_id\":\"rrun_a\",\"title\":\"x\"}</ONCALL_META>"}`,
		`{"type":"USER_INPUT","created_at":"2026-12-21T09:32:00Z","content":"/compact"}`,
	}, "\n")
	if ok, _ := detectCompletedMetaInTranscript([]byte(withCompact), fallback, "rrun_b"); ok {
		t.Fatal("another run's report triggered this turn's reminder")
	}
	completed, ts = detectCompletedMetaInTranscript([]byte(withCompact), fallback, "rrun_a")
	if !completed || ts.Format(time.RFC3339) != "2026-12-21T09:20:00Z" {
		t.Fatalf("expected /compact not to mask completion, got completed=%v ts=%v", completed, ts)
	}

	withFollowup := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-21T09:20:00Z","content":"report <ONCALL_META>{\"run_id\":\"rrun_a\",\"title\":\"x\"}</ONCALL_META>"}`,
		`{"type":"USER_INPUT","created_at":"2026-12-21T09:25:00Z","content":"再帮忙查一下另一个 logid"}`,
	}, "\n")
	completed, _ = detectCompletedMetaInTranscript([]byte(withFollowup), fallback, "rrun_a")
	if completed {
		t.Fatalf("expected genuine follow-up USER_INPUT to reset completion to false")
	}

	completed, _ = detectCompletedMetaInTranscript(
		[]byte(`{"type":"PLANNER_RESPONSE","content":"partial <ONCALL_META>{\"run_id\":\"rrun_a\",\"title\":\"x\"}"}`),
		fallback, "rrun_a",
	)
	if completed {
		t.Fatalf("expected unclosed <ONCALL_META> to return false")
	}

	// Delayed permission card receipts + short ack replies must NOT mask completion or readBoundTranscriptLatestReply.
	receiptNotice := `<persona-context kind="message-source" title="">` + "\n" + `{"kind":"notice","title":"Persona","relay_id":"card-receipt-agy-123"}` + "\n" + `</persona-context>` + "\n" + `[permission Bash #agy-123] 派出你的对话（你的督办方）放行了这次工具调用；这不是用户本人的决定。`
	receiptJSON, _ := json.Marshal(receiptNotice)
	withReceipts := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-24T11:08:27Z","content":"### 核心结论\n不同因。\n<ONCALL_META>{\"run_id\":\"rrun_rcpt\",\"title\":\"租户点数耗尽\",\"severity\":\"P2\"}</ONCALL_META>"}`,
		fmt.Sprintf(`{"type":"USER_INPUT","created_at":"2026-12-24T11:08:47Z","content":%s}`, receiptJSON),
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-24T11:08:48Z","content":"收到该工具调用放行回执。排查报告已在上一轮完成输出。"}`,
		fmt.Sprintf(`{"type":"USER_INPUT","created_at":"2026-12-24T11:09:00Z","content":%s}`, receiptJSON),
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-24T11:09:01Z","content":"收到该放行回执，无新增动作。"}`,
	}, "\n")
	completed, ts = detectCompletedMetaInTranscript([]byte(withReceipts), fallback, "rrun_rcpt")
	if !completed || ts.Format(time.RFC3339) != "2026-12-24T11:08:27Z" {
		t.Fatalf("expected permission receipts not to mask completion, got completed=%v ts=%v", completed, ts)
	}

	tmpBrain := t.TempDir()
	logDir := filepath.Join(tmpBrain, "conv_rcpt", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "transcript_full.jsonl"), []byte(withReceipts+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	_, clean, meta, err := readBoundTranscriptLatestReply(tmpBrain, "conv_rcpt", "rrun_rcpt")
	if err != nil {
		t.Fatalf("readBoundTranscriptLatestReply with receipts failed: %v", err)
	}
	if meta.RunID != "rrun_rcpt" || !strings.Contains(clean, "不同因") {
		t.Fatalf("unexpected bound reply: clean=%q meta=%+v", clean, meta)
	}

	// Tool call or non-ack reply after a receipt notice MUST still return false / fail closed.
	withReceiptAndWork := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-24T11:08:27Z","content":"old\n<ONCALL_META>{\"run_id\":\"rrun_rcpt\",\"title\":\"old\"}</ONCALL_META>"}`,
		fmt.Sprintf(`{"type":"USER_INPUT","created_at":"2026-12-24T11:08:47Z","content":%s}`, receiptJSON),
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-24T11:08:48Z","content":"继续查下一个日志","tool_calls":[{"id":"1"}]}`,
	}, "\n")
	if ok, _ := detectCompletedMetaInTranscript([]byte(withReceiptAndWork), fallback, "rrun_rcpt"); ok {
		t.Fatalf("expected active tool call after receipt notice to return false")
	}
	withReceiptAndLongReply := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-24T11:08:27Z","content":"old\n<ONCALL_META>{\"run_id\":\"rrun_rcpt\",\"title\":\"old\"}</ONCALL_META>"}`,
		fmt.Sprintf(`{"type":"USER_INPUT","created_at":"2026-12-24T11:08:47Z","content":%s}`, receiptJSON),
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-24T11:08:48Z","content":"重新检查后发现结论有误，补充说明新的异常原因。"}`,
	}, "\n")
	if ok, _ := detectCompletedMetaInTranscript([]byte(withReceiptAndLongReply), fallback, "rrun_rcpt"); ok {
		t.Fatalf("expected substantive non-ack reply after receipt notice to return false")
	}
}
