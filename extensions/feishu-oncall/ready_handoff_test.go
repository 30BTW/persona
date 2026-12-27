package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func buildWrappedPermissionReceipt(relaySuffix, toolName, permID string, withMetadata bool) string {
	var b strings.Builder
	b.WriteString("<USER_REQUEST>\n")
	b.WriteString("<persona-context kind=\"message-source\" title=\"\">\n")
	fmt.Fprintf(&b, "{\"kind\":\"notice\",\"title\":\"Persona\",\"relay_id\":\"card-receipt-%s\"}\n", relaySuffix)
	b.WriteString("</persona-context>\n")
	fmt.Fprintf(&b, "[permission %s #%s] 派出你的对话（你的督办方）放行了这次工具调用；这不是用户本人的决定。\n", toolName, permID)
	b.WriteString("</USER_REQUEST>")
	if withMetadata {
		b.WriteString("\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-12-25T00:05:00+08:00.\n</ADDITIONAL_METADATA>")
	}
	return b.String()
}

func makeJSONLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type flakyEventSender struct {
	mu       sync.Mutex
	failLeft int
	failErr  error
	events   []wire.AssistantEventParams
}

func (f *flakyEventSender) sendEvent(_ context.Context, _ conversationTarget, p wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failLeft > 0 {
		f.failLeft--
		if f.failErr != nil {
			return wire.AssistantEventResult{}, f.failErr
		}
		return wire.AssistantEventResult{}, errors.New("assistant_offline")
	}
	f.events = append(f.events, p)
	return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, nil
}

func (f *flakyEventSender) snapshot() []wire.AssistantEventParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wire.AssistantEventParams(nil), f.events...)
}

func TestReadyHandoffPermissionReceipts35And218RuneAck(t *testing.T) {
	b := routingBot(t)
	b.brainDir = t.TempDir()
	ctx := context.Background()
	skip := true

	disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		ChatName:         "合成排障群",
		MessageID:        "om_rcpt_35",
		Text:             "接口超时排查",
		SkipPersonaEvent: &skip,
	})
	if err != nil || !disp.Accepted {
		t.Fatalf("dispatch failed: %+v err=%v", disp, err)
	}
	waitUntil(t, func() bool {
		j, _ := b.store.GetPersonaJobByRun(disp.RunID)
		return j != nil && j.ProgressMessageID != ""
	})

	const convID = "conv-receipt-35-demo"
	if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
		RunID:             disp.RunID,
		PersonaTodoID:     "todo_rcpt_35",
		PersonaSessionID:  "agy-" + convID,
		AgyConversationID: convID,
	}); err != nil {
		t.Fatal(err)
	}

	run, err := b.store.GetRun(disp.RunID)
	if err != nil || run == nil {
		t.Fatalf("get run: %v", err)
	}
	baseTime := time.UnixMilli(run.StartedAt).Add(15 * time.Second).UTC()
	const sampleLogID = "trace_example_timeout_attempt_1001"

	reportBody := strings.Join([]string{
		"### 核心结论",
		"经只读核查 LogID `" + sampleLogID + "`，原因为下游配额耗尽触发限流（与上一轮告警不同因）。",
		"",
		"---",
		"### 详细证据",
		strings.Repeat("合成证据链条校验明细。", 480) + "末段归档校验锚点。",
	}, "\n")
	metaJSON := fmt.Sprintf(`{"run_id":%q,"kind":"diagnosis","problem":"接口超时","title":"下游配额限流","severity":"P1","root_cause":"下游配额耗尽触发限流","recommended_action":"核对配额阈值","log_ids":[%q],"tools":[{"name":"Bash","status":"ok"}]}`,
		disp.RunID, sampleLogID)
	fullAssistant := reportBody + "\n<ONCALL_META>" + metaJSON + "</ONCALL_META>"

	longAck := "收到该工具调用放行回执。本轮针对合成排障群接口超时问题的只读排查报告与 `<ONCALL_META>` 已在上一轮完成输出（对应 LogID " + sampleLogID + "），核心结论保持不变：下游配额耗尽触发限流，建议值班同学核对配额阈值并按需扩容。该放行通知属于历史只读命令的延迟回执，当前无新增排查动作，亦无需重复调用只读查询或补发重复诊断卡片，等待主脑复核后直接完成本轮收口闭环即可，感谢协同确认。"
	if n := utf8.RuneCountInString(longAck); n < 218 || n > 235 {
		t.Fatalf("expected synthetic longAck >=218 runes, got %d", n)
	}

	lines := []string{
		makeJSONLine(t, map[string]any{
			"type":       "USER_INPUT",
			"created_at": time.UnixMilli(run.StartedAt).UTC().Format(time.RFC3339),
			"content":    "请只读排查接口超时",
		}),
		makeJSONLine(t, map[string]any{
			"type":       "PLANNER_RESPONSE",
			"status":     "DONE",
			"created_at": baseTime.Format(time.RFC3339),
			"content":    fullAssistant,
		}),
	}
	for i := 1; i <= 35; i++ {
		rcptTS := baseTime.Add(time.Duration(i*2) * time.Second).Format(time.RFC3339)
		ackTS := baseTime.Add(time.Duration(i*2+1) * time.Second).Format(time.RFC3339)
		lines = append(lines, makeJSONLine(t, map[string]any{
			"type":       "USER_INPUT",
			"created_at": rcptTS,
			"content":    buildWrappedPermissionReceipt(fmt.Sprintf("019demo-%02d", i), "Bash", fmt.Sprintf("perm-%02d", i), i%2 == 1),
		}))
		ackText := "收到该工具调用放行回执。只读排查报告与 `<ONCALL_META>` 已在上一轮完成输出，无新增动作。"
		if i == 17 || i == 35 {
			ackText = longAck
		}
		lines = append(lines, makeJSONLine(t, map[string]any{
			"type":       "PLANNER_RESPONSE",
			"status":     "DONE",
			"created_at": ackTS,
			"content":    ackText,
		}))
	}
	writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl", lines...)

	// 1. Direct inspection handles all 35 permission receipts + 218-rune ack replies cleanly.
	insp := inspectBoundTranscriptForRun(b.brainDir, convID, disp.RunID, run.StartedAt, 0)
	if insp.Status != boundTranscriptReady || insp.SkippedReceipts != 35 || insp.SkippedAcks != 35 {
		t.Fatalf("unexpected inspection: status=%s receipts=%d acks=%d err=%s:%s",
			insp.Status, insp.SkippedReceipts, insp.SkippedAcks, insp.ErrCode, insp.ErrDetail)
	}

	// 2. progressSyncer captures sanitized snapshot immediately and emits ONE ready notification.
	evSender := &flakyEventSender{}
	syncer := newProgressSyncer(b.cfg, b.store, b, evSender)
	syncer.brainDir = b.brainDir
	now := baseTime.Add(75 * time.Second)
	syncer.nowFn = func() time.Time { return now }

	if err := syncer.pollOnce(ctx); err != nil {
		t.Fatalf("pollOnce: %v", err)
	}
	evs := evSender.snapshot()
	if len(evs) != 1 {
		t.Fatalf("expected 1 ready event, got %d: %+v", len(evs), evs)
	}
	if !strings.HasPrefix(evs[0].Title, "[诊断助手结果就绪]") || evs[0].State != wire.AssistantEventState("result_ready") {
		t.Fatalf("unexpected ready event: %+v", evs[0])
	}
	if !strings.Contains(evs[0].Body, "reviewed_hash: "+insp.ReportSHA256) {
		t.Fatalf("ready event missing reviewed_hash %s:\n%s", insp.ReportSHA256, evs[0].Body)
	}

	ho, err := b.store.GetRunHandoff(disp.RunID)
	if err != nil || ho == nil || ho.State != handoffStateReady || ho.ReportSHA256 != insp.ReportSHA256 || ho.ReadyNotifiedAt == 0 {
		t.Fatalf("unexpected persisted handoff: %+v err=%v", ho, err)
	}
	if !strings.Contains(ho.CleanReply, "末段归档校验锚点。") {
		t.Fatalf("persisted snapshot truncated full report: len=%d", len([]rune(ho.CleanReply)))
	}

	// 3. Complete with use_bound_output=true + reviewed_hash preserves full report (>4500 runes).
	res, err := b.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
		RunID:          disp.RunID,
		UseBoundOutput: true,
		ReviewedHash:   ho.ReportSHA256,
	})
	if err != nil || res == nil || res.Source != "bound_output" {
		t.Fatalf("complete with reviewed_hash failed: res=%+v err=%v", res, err)
	}
	doneRun, _ := b.store.GetRun(disp.RunID)
	if doneRun == nil || !strings.Contains(doneRun.OutputText, "末段归档校验锚点。") {
		t.Fatalf("final stored run output truncated: %+v", doneRun)
	}
}

func TestReadyHandoffRejectsDisguisedInputsCorruptTailNonDoneAndSuspectReplies(t *testing.T) {
	const runID = "rrun_guard_01"
	const origLogID = "trace_example_first"
	const newLogID = "trace_example_second"
	baseTS := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	reportLine := makeJSONLine(t, map[string]any{
		"type":       "PLANNER_RESPONSE",
		"status":     "DONE",
		"created_at": baseTS.Format(time.RFC3339),
		"content": fmt.Sprintf(
			"### 核心结论\nLogID %s 命中限流。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"限流\",\"root_cause\":\"下游限流\"}</ONCALL_META>",
			origLogID, runID,
		),
	})
	validReceipt := buildWrappedPermissionReceipt("019guard-1", "Bash", "p1", true)

	t.Run("compactly_and_compact_with_prompt_not_skipped", func(t *testing.T) {
		for _, userText := range []string{
			"/compactly explain why this failed",
			"/compact 请顺便再查一下另一个 logid",
			"<USER_REQUEST>\n/compactly\n</USER_REQUEST>",
		} {
			tail := strings.Join([]string{
				reportLine,
				makeJSONLine(t, map[string]any{"type": "USER_INPUT", "content": userText}),
				makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": ""}),
			}, "\n")
			res := inspectBoundTranscriptTail([]byte(tail), baseTS, runID, 0)
			if res.Status != boundTranscriptIncomplete || res.ErrCode != "missing_reply_for_run" {
				t.Fatalf("expected %q not to be skipped, got %+v", userText, res)
			}
		}
		// Exact /compact (bare or wrapped) is still ignorable.
		for _, exactCompact := range []string{
			"/compact",
			"<USER_REQUEST>\n/compact\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nnow\n</ADDITIONAL_METADATA>",
		} {
			tail := strings.Join([]string{
				reportLine,
				makeJSONLine(t, map[string]any{"type": "USER_INPUT", "content": exactCompact}),
				makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": ""}),
			}, "\n")
			res := inspectBoundTranscriptTail([]byte(tail), baseTS, runID, 0)
			if res.Status != boundTranscriptReady {
				t.Fatalf("expected exact %q to be ignored, got %+v", exactCompact, res)
			}
		}
	})

	t.Run("permission_notice_concatenated_with_real_prompt_rejected", func(t *testing.T) {
		sameLinePrompt := "<USER_REQUEST>\n<persona-context kind=\"message-source\" title=\"\">\n{\"kind\":\"notice\",\"title\":\"Persona\",\"relay_id\":\"card-receipt-019x\"}\n</persona-context>\n[permission Bash #x1] 派出你的对话（你的督办方）放行了这次工具调用；这不是用户本人的决定。请顺便查一下另一个报错\n</USER_REQUEST>"
		nextLinePrompt := "<USER_REQUEST>\n<persona-context kind=\"message-source\" title=\"\">\n{\"kind\":\"notice\",\"title\":\"Persona\",\"relay_id\":\"card-receipt-019x\"}\n</persona-context>\n[permission Bash #x1] 派出你的对话（你的督办方）放行了这次工具调用；这不是用户本人的决定。\n另外再帮我看一下节点日志\n</USER_REQUEST>"
		questionInPerm := "<USER_REQUEST>\n<persona-context kind=\"message-source\" title=\"\">\n{\"kind\":\"notice\",\"title\":\"Persona\",\"relay_id\":\"card-receipt-019x\"}\n</persona-context>\n[permission Bash #x1] 为什么还是报错？\n</USER_REQUEST>"
		for _, badInput := range []string{sameLinePrompt, nextLinePrompt, questionInPerm} {
			if isPermissionReceiptUserInput(badInput) {
				t.Fatalf("disguised prompt accepted as permission receipt: %q", badInput)
			}
			tail := strings.Join([]string{
				reportLine,
				makeJSONLine(t, map[string]any{"type": "USER_INPUT", "content": badInput}),
				makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": "收到该工具调用放行回执，无新增动作。"}),
			}, "\n")
			res := inspectBoundTranscriptTail([]byte(tail), baseTS, runID, 0)
			if res.Status != boundTranscriptIncomplete || res.ErrCode != "missing_oncall_meta" {
				t.Fatalf("expected disguised permission receipt with ack reply to fail closed with missing_oncall_meta, got %+v", res)
			}
			tailEmpty := strings.Join([]string{
				reportLine,
				makeJSONLine(t, map[string]any{"type": "USER_INPUT", "content": badInput}),
				makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": ""}),
			}, "\n")
			resEmpty := inspectBoundTranscriptTail([]byte(tailEmpty), baseTS, runID, 0)
			if resEmpty.Status != boundTranscriptIncomplete || resEmpty.ErrCode != "missing_reply_for_run" {
				t.Fatalf("expected disguised permission receipt to stop scan at USER_INPUT, got %+v", resEmpty)
			}
		}
	})

	t.Run("corrupted_trailing_line_fail_closed", func(t *testing.T) {
		tail := reportLine + "\n" + `{"type":"PLANNER_RESPONSE","status":"RUNNING","content":"partial write without closing`
		res := inspectBoundTranscriptTail([]byte(tail), baseTS, runID, 0)
		if res.Status != boundTranscriptIncomplete || res.ErrCode != "corrupted_transcript_tail" {
			t.Fatalf("expected corrupted_transcript_tail, got %+v", res)
		}
	})

	t.Run("non_done_planner_response_not_skipped", func(t *testing.T) {
		for _, st := range []string{"RUNNING", "IN_PROGRESS", "STREAMING", "FAILED"} {
			tail := strings.Join([]string{
				reportLine,
				makeJSONLine(t, map[string]any{"type": "USER_INPUT", "content": validReceipt}),
				makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": st, "content": ""}),
			}, "\n")
			res := inspectBoundTranscriptTail([]byte(tail), baseTS, runID, 0)
			if res.Status != boundTranscriptIncomplete || res.ErrCode != "planner_response_not_done" {
				t.Fatalf("status=%s should return planner_response_not_done, got %+v", st, res)
			}
		}
		// Final report itself with non-DONE status must not be accepted.
		nonDoneReport := makeJSONLine(t, map[string]any{
			"type":    "PLANNER_RESPONSE",
			"status":  "IN_PROGRESS",
			"content": fmt.Sprintf("结论\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\"}</ONCALL_META>", runID),
		})
		res := inspectBoundTranscriptTail([]byte(nonDoneReport), baseTS, runID, 0)
		if res.Status != boundTranscriptIncomplete || res.ErrCode != "planner_response_not_done" {
			t.Fatalf("expected non-DONE final report rejected, got %+v", res)
		}
	})

	t.Run("report_with_tool_calls_not_completed", func(t *testing.T) {
		withTool := makeJSONLine(t, map[string]any{
			"type":       "PLANNER_RESPONSE",
			"status":     "DONE",
			"content":    fmt.Sprintf("结论\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\"}</ONCALL_META>", runID),
			"tool_calls": []map[string]any{{"name": "run_command"}},
		})
		res := inspectBoundTranscriptTail([]byte(withTool), baseTS, runID, 0)
		if res.Status != boundTranscriptIncomplete || res.ErrCode != "missing_reply_for_run" {
			t.Fatalf("expected report with tool_calls rejected, got %+v", res)
		}
	})

	t.Run("suspect_post_receipt_replies_flagged_for_main_review", func(t *testing.T) {
		cases := []struct {
			name       string
			ack        string
			wantReason string
		}{
			{
				name:       "correction_keyword",
				ack:        "收到该工具调用放行回执。刚才复核发现上一轮结论有误，修正为上游超时导致，无新增动作。",
				wantReason: "post_receipt_possible_correction",
			},
			{
				name:       "new_log_id_not_in_original",
				ack:        "收到该工具调用放行回执。只读排查报告与 `<ONCALL_META>` 已在上一轮完成输出，另外发现 " + newLogID + " 也超时。",
				wantReason: "post_receipt_new_log_id",
			},
			{
				name:       "structured_markdown_heading",
				ack:        "收到该工具调用放行回执。\n### 补充分析\n已在上一轮完成输出。",
				wantReason: "post_receipt_structured_markdown",
			},
			{
				name:       "long_reply_missing_opener",
				ack:        strings.Repeat("补充说明当前现象与上下文细节，", 10) + "已在上一轮完成输出。",
				wantReason: "post_receipt_missing_ack_opener",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tail := strings.Join([]string{
					reportLine,
					makeJSONLine(t, map[string]any{"type": "USER_INPUT", "content": validReceipt}),
					makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": tc.ack}),
				}, "\n")
				res := inspectBoundTranscriptTail([]byte(tail), baseTS, runID, 0)
				if res.Status != boundTranscriptSuspect || res.SuspectReason != tc.wantReason {
					t.Fatalf("got status=%s reason=%q, want suspect/%q", res.Status, res.SuspectReason, tc.wantReason)
				}
			})
		}
	})

	t.Run("unsafe_report_never_persisted_clean_in_db", func(t *testing.T) {
		b := routingBot(t)
		b.brainDir = t.TempDir()
		ctx := context.Background()
		skip := true
		disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_demo", MessageID: "om_unsafe_snap", Text: "排查异常", SkipPersonaEvent: &skip,
		})
		if err != nil {
			t.Fatal(err)
		}
		const convUnsafe = "conv-unsafe-snap"
		if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
			RunID: disp.RunID, PersonaSessionID: "agy-" + convUnsafe, AgyConversationID: convUnsafe,
		}); err != nil {
			t.Fatal(err)
		}
		run, _ := b.store.GetRun(disp.RunID)
		ts := time.UnixMilli(run.StartedAt).Add(5 * time.Second).UTC()
		secretLeak := "排查见 /" + "home/demo_user/secret.log 与 Bearer " + strings.Repeat("x", 18) + "\n<ONCALL_META>{\"run_id\":\"" + disp.RunID + "\",\"kind\":\"diagnosis\",\"problem\":\"异常\",\"root_cause\":\"测试\"}</ONCALL_META>"
		writeTestTranscript(t, b.brainDir, convUnsafe, "transcript_full.jsonl",
			makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "created_at": ts.Format(time.RFC3339), "content": secretLeak}),
		)

		evSender := &flakyEventSender{}
		syncer := newProgressSyncer(b.cfg, b.store, b, evSender)
		syncer.brainDir = b.brainDir
		syncer.nowFn = func() time.Time { return ts.Add(4 * time.Second) }
		if err := syncer.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		ho, err := b.store.GetRunHandoff(disp.RunID)
		if err != nil || ho == nil || ho.State != handoffStateSuspect {
			t.Fatalf("expected suspect handoff, got %+v err=%v", ho, err)
		}
		if ho.CleanReply != "" || ho.MetaInner != "" {
			t.Fatalf("unsafe report MUST NOT be stored in oncall_run_handoffs: clean=%q meta=%q", ho.CleanReply, ho.MetaInner)
		}
		evs := evSender.snapshot()
		if len(evs) != 1 || evs[0].State != wire.AssistantEventState("review_required") {
			t.Fatalf("expected review_required alert for unsafe report, got %+v", evs)
		}
	})
}

func TestReadyHandoffSnapshotAntiTamperAndRotatedTranscriptReviewedHash(t *testing.T) {
	t.Run("anti_tamper_detects_changed_report", func(t *testing.T) {
		b := routingBot(t)
		b.brainDir = t.TempDir()
		ctx := context.Background()
		skip := true
		disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_demo", MessageID: "om_tamper", Text: "排查报错", SkipPersonaEvent: &skip,
		})
		if err != nil {
			t.Fatal(err)
		}
		const convID = "conv-tamper-1"
		if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
			RunID: disp.RunID, PersonaSessionID: "agy-" + convID, AgyConversationID: convID,
		}); err != nil {
			t.Fatal(err)
		}
		run, _ := b.store.GetRun(disp.RunID)
		ts := time.UnixMilli(run.StartedAt).Add(10 * time.Second).UTC()
		orig := fmt.Sprintf("初版结论：限流阈值偏低。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"报错\",\"root_cause\":\"限流阈值偏低\"}</ONCALL_META>", disp.RunID)
		writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl",
			makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "created_at": ts.Format(time.RFC3339), "content": orig}),
		)

		evSender := &flakyEventSender{}
		syncer := newProgressSyncer(b.cfg, b.store, b, evSender)
		syncer.brainDir = b.brainDir
		syncer.nowFn = func() time.Time { return ts.Add(4 * time.Second) }
		if err := syncer.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		ho, _ := b.store.GetRunHandoff(disp.RunID)
		if ho == nil || ho.State != handoffStateReady {
			t.Fatalf("expected ready snapshot, got %+v", ho)
		}

		// Tamper / replace the report after Main Agent received ready notification.
		altered := fmt.Sprintf("换稿结论：改为下游超时。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"报错\",\"root_cause\":\"下游超时\"}</ONCALL_META>", disp.RunID)
		writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl",
			makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "created_at": ts.Add(6 * time.Second).Format(time.RFC3339), "content": altered}),
		)

		if _, err := b.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
			RunID:          disp.RunID,
			UseBoundOutput: true,
			ReviewedHash:   ho.ReportSHA256,
		}); err == nil || !strings.Contains(err.Error(), "bound_output_changed") {
			t.Fatalf("expected bound_output_changed on tampered transcript, got err=%v", err)
		}

		// Subsequent poll escalates and sends one review_required alert.
		syncer.nowFn = func() time.Time { return ts.Add(12 * time.Second) }
		if err := syncer.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		evs := evSender.snapshot()
		if len(evs) != 2 || evs[1].State != wire.AssistantEventState("review_required") {
			t.Fatalf("expected second event review_required after tamper, got %+v", evs)
		}
	})

	t.Run("rotated_transcript_requires_explicit_reviewed_hash", func(t *testing.T) {
		b := routingBot(t)
		b.brainDir = t.TempDir()
		ctx := context.Background()
		skip := true
		disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_demo", MessageID: "om_rotated", Text: "排查轮转", SkipPersonaEvent: &skip,
		})
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, func() bool {
			j, _ := b.store.GetPersonaJobByRun(disp.RunID)
			return j != nil && j.ProgressMessageID != ""
		})
		const convID = "conv-rotated-1"
		if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
			RunID: disp.RunID, PersonaSessionID: "agy-" + convID, AgyConversationID: convID,
		}); err != nil {
			t.Fatal(err)
		}
		run, _ := b.store.GetRun(disp.RunID)
		ts := time.UnixMilli(run.StartedAt).Add(8 * time.Second).UTC()
		body := fmt.Sprintf("安全快照结论：配置过期。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"轮转测试\",\"root_cause\":\"配置过期\"}</ONCALL_META>", disp.RunID)
		p := writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl",
			makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "created_at": ts.Format(time.RFC3339), "content": body}),
		)

		syncer := newProgressSyncer(b.cfg, b.store, b, &flakyEventSender{})
		syncer.brainDir = b.brainDir
		syncer.nowFn = func() time.Time { return ts.Add(4 * time.Second) }
		if err := syncer.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		ho, _ := b.store.GetRunHandoff(disp.RunID)
		if ho == nil || ho.State != handoffStateReady || ho.ReportSHA256 == "" {
			t.Fatalf("expected locked safe snapshot, got %+v", ho)
		}

		// Simulate transcript file deletion / rotation.
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}

		// Without explicit reviewed_hash -> MUST fail closed!
		if _, err := b.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
			RunID:          disp.RunID,
			UseBoundOutput: true,
		}); err == nil || !strings.Contains(err.Error(), "bound_transcript_not_found") {
			t.Fatalf("missing transcript without reviewed_hash MUST fail closed, got err=%v", err)
		}

		// With wrong reviewed_hash -> MUST fail closed!
		if _, err := b.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
			RunID:          disp.RunID,
			UseBoundOutput: true,
			ReviewedHash:   strings.Repeat("0", 64),
		}); err == nil {
			t.Fatalf("wrong reviewed_hash MUST fail closed")
		}

		// With exact reviewed_hash -> succeeds from verified same-run safe snapshot!
		res, err := b.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
			RunID:          disp.RunID,
			UseBoundOutput: true,
			ReviewedHash:   ho.ReportSHA256,
		})
		if err != nil || res == nil || res.Source != "bound_output" {
			t.Fatalf("expected completion with exact reviewed_hash, got res=%+v err=%v", res, err)
		}
	})
}

func TestReadyHandoffPersistentDedupeAndFailureRecovery(t *testing.T) {
	b := routingBot(t)
	b.brainDir = t.TempDir()
	ctx := context.Background()
	skip := true

	disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID: "oc_demo", MessageID: "om_ready_retry", Text: "通知恢复测试", SkipPersonaEvent: &skip,
	})
	if err != nil {
		t.Fatal(err)
	}
	const convID = "conv-retry-1"
	if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
		RunID: disp.RunID, PersonaSessionID: "agy-" + convID, AgyConversationID: convID,
	}); err != nil {
		t.Fatal(err)
	}
	run, _ := b.store.GetRun(disp.RunID)
	ts := time.UnixMilli(run.StartedAt).Add(6 * time.Second).UTC()
	writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl",
		makeJSONLine(t, map[string]any{
			"type":       "PLANNER_RESPONSE",
			"status":     "DONE",
			"created_at": ts.Format(time.RFC3339),
			"content":    fmt.Sprintf("结论完成。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"恢复测试\",\"root_cause\":\"已定位\"}</ONCALL_META>", disp.RunID),
		}),
	)

	flaky := &flakyEventSender{failLeft: 2, failErr: errors.New("assistant_offline")}
	syncer := newProgressSyncer(b.cfg, b.store, b, flaky)
	syncer.brainDir = b.brainDir
	now := ts.Add(4 * time.Second)
	syncer.nowFn = func() time.Time { return now }

	// Attempt 1 fails -> persisted error, ready_notified_at stays 0.
	if err := syncer.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	ho, _ := b.store.GetRunHandoff(disp.RunID)
	if ho == nil || ho.ReadyNotifiedAt != 0 || ho.ReadyNotifyAttempts != 1 || ho.ReadyNotifyError == "" {
		t.Fatalf("unexpected state after attempt 1 failure: %+v", ho)
	}

	// Within 4s backoff -> does NOT hammer sender.
	now = now.Add(2 * time.Second)
	_ = syncer.pollOnce(ctx)
	ho, _ = b.store.GetRunHandoff(disp.RunID)
	if ho.ReadyNotifyAttempts != 1 {
		t.Fatalf("expected backoff to suppress attempt within 4s, got attempts=%d", ho.ReadyNotifyAttempts)
	}

	// Attempt 2 at +5s fails again.
	now = now.Add(3 * time.Second)
	_ = syncer.pollOnce(ctx)
	ho, _ = b.store.GetRunHandoff(disp.RunID)
	if ho.ReadyNotifyAttempts != 2 || ho.ReadyNotifiedAt != 0 {
		t.Fatalf("expected attempt 2 recorded, got %+v", ho)
	}

	// Attempt 3 after 8s backoff succeeds!
	now = now.Add(9 * time.Second)
	_ = syncer.pollOnce(ctx)
	ho, _ = b.store.GetRunHandoff(disp.RunID)
	if ho.ReadyNotifiedAt == 0 || ho.ReadyNotifyError != "" || len(flaky.snapshot()) != 1 {
		t.Fatalf("expected attempt 3 recovery success, ho=%+v events=%d", ho, len(flaky.snapshot()))
	}

	// Restart: brand-new progressSyncer on same DB MUST NOT re-send ready notification!
	syncer2 := newProgressSyncer(b.cfg, b.store, b, flaky)
	syncer2.brainDir = b.brainDir
	now = now.Add(30 * time.Second)
	syncer2.nowFn = func() time.Time { return now }
	if err := syncer2.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(flaky.snapshot()) != 1 {
		t.Fatalf("restart must NOT re-send ready notification, got %d events", len(flaky.snapshot()))
	}

	// After remindAfter (>2m past ready_notified_at), fallback reminder fires once and persists.
	now = now.Add(3 * time.Minute)
	if err := syncer2.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	evs := flaky.snapshot()
	if len(evs) != 2 || !strings.HasPrefix(evs[1].Title, "[诊断助手待收口提醒]") {
		t.Fatalf("expected 1 fallback reminder after >2m, got %+v", evs)
	}
	ho, _ = b.store.GetRunHandoff(disp.RunID)
	if ho.RemindCount != 1 {
		t.Fatalf("expected persisted remind_count=1, got %+v", ho)
	}
}

func TestReadyHandoffRestartSurvivalAndSegmentedTiming(t *testing.T) {
	t.Run("restart_with_completed_agy_result_survives_and_completes", func(t *testing.T) {
		b := routingBot(t)
		b.brainDir = t.TempDir()
		ctx := context.Background()
		skip := true

		disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_demo", MessageID: "om_example_restart_survive", Text: "重启保留测试", SkipPersonaEvent: &skip,
		})
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, func() bool {
			j, _ := b.store.GetPersonaJobByRun(disp.RunID)
			return j != nil && j.ProgressMessageID != ""
		})
		const convID = "conv-restart-ok"
		if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
			RunID: disp.RunID, PersonaSessionID: "agy-" + convID, AgyConversationID: convID,
		}); err != nil {
			t.Fatal(err)
		}
		run, _ := b.store.GetRun(disp.RunID)
		ts := time.UnixMilli(run.StartedAt).Add(20 * time.Second).UTC()
		writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl",
			makeJSONLine(t, map[string]any{
				"type":       "PLANNER_RESPONSE",
				"status":     "DONE",
				"created_at": ts.Format(time.RFC3339),
				"content":    fmt.Sprintf("重启前已完成取证。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"重启测试\",\"root_cause\":\"配置缺失\"}</ONCALL_META>", disp.RunID),
			}),
		)

		// Simulate plugin restart AFTER run started and worker finished.
		if h := b.getProgressCard(disp.CaseID, disp.RunID); h != nil {
			h.stopHeartbeat()
		}
		restarted := newFeishuBot(b.store, b.cfg, b.sender)
		restarted.brainDir = b.brainDir
		restarted.customLarkAPI = b.customLarkAPI
		defer restarted.Stop()

		evSender := &flakyEventSender{}
		syncer := newProgressSyncer(restarted.cfg, b.store, restarted, evSender)
		syncer.brainDir = b.brainDir
		syncer.nowFn = func() time.Time { return ts.Add(10 * time.Second) }
		if err := syncer.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}

		// Run MUST stay running (pending review), NOT marked failed by restart!
		curRun, _ := b.store.GetRun(disp.RunID)
		if curRun == nil || curRun.Status != "running" {
			t.Fatalf("completed AGY run must survive restart for review, got %+v", curRun)
		}
		evs := evSender.snapshot()
		if len(evs) != 1 || evs[0].State != wire.AssistantEventState("result_ready") {
			t.Fatalf("expected result_ready after restart, got %+v", evs)
		}

		ho, _ := b.store.GetRunHandoff(disp.RunID)
		if _, err := restarted.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
			RunID: disp.RunID, UseBoundOutput: true, ReviewedHash: ho.ReportSHA256,
		}); err != nil {
			t.Fatalf("complete after restart failed: %v", err)
		}
	})

	t.Run("segmented_timing_worker_29m_then_review_timeout", func(t *testing.T) {
		b := routingBot(t)
		b.brainDir = t.TempDir()
		ctx := context.Background()
		skip := true

		disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_demo", MessageID: "om_seg_timer", Text: "分段计时测试", SkipPersonaEvent: &skip,
		})
		if err != nil {
			t.Fatal(err)
		}
		const convID = "conv-seg-timer"
		if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
			RunID: disp.RunID, PersonaSessionID: "agy-" + convID, AgyConversationID: convID,
		}); err != nil {
			t.Fatal(err)
		}
		run, _ := b.store.GetRun(disp.RunID)
		workerDoneAt := time.UnixMilli(run.StartedAt).Add(29 * time.Minute).UTC()
		writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl",
			makeJSONLine(t, map[string]any{
				"type":       "PLANNER_RESPONSE",
				"status":     "DONE",
				"created_at": workerDoneAt.Format(time.RFC3339Nano),
				"content":    fmt.Sprintf("29分钟取证完成。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"慢查\",\"root_cause\":\"慢查询\"}</ONCALL_META>", disp.RunID),
			}),
		)

		syncer := newProgressSyncer(b.cfg, b.store, b, &flakyEventSender{})
		syncer.brainDir = b.brainDir
		syncer.reviewTimeout = 15 * time.Minute

		// At T=30m30s (past 30m worker directRunTimeout, but only 1m30s into Phase-2 review): MUST NOT time out!
		syncer.nowFn = func() time.Time { return time.UnixMilli(run.StartedAt).Add(30*time.Minute + 30*time.Second) }
		if err := syncer.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		curRun, _ := b.store.GetRun(disp.RunID)
		if curRun == nil || curRun.Status != "running" {
			t.Fatalf("run finished at 29m must NOT be killed at 30m30s during review window, got %+v", curRun)
		}

		// At T=29m + 15m (Phase-2 reviewTimeout reached): closes with review timeout & segmented durations persisted.
		syncer.nowFn = func() time.Time { return workerDoneAt.Add(15 * time.Minute) }
		if err := syncer.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		curRun, _ = b.store.GetRun(disp.RunID)
		if curRun == nil || curRun.Status != "failed" || curRun.Error != reviewTimeoutErrorReason {
			t.Fatalf("expected Phase-2 review timeout failure, got %+v", curRun)
		}
		ho, _ := b.store.GetRunHandoff(disp.RunID)
		if ho == nil || ho.WorkerDurationMs != (29*time.Minute).Milliseconds() || ho.ReviewDurationMs != (15*time.Minute).Milliseconds() {
			t.Fatalf("unexpected segmented durations: %+v", ho)
		}
	})

	t.Run("non_agy_retains_native_explicit_submit", func(t *testing.T) {
		b := routingBot(t)
		ctx := context.Background()
		skip := true
		disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
			ChatID: "oc_demo", MessageID: "om_non_agy", Text: "非AGY测试", SkipPersonaEvent: &skip,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
			RunID: disp.RunID, PersonaTodoID: "todo_codex", PersonaSessionID: "codex-demo-1",
		}); err != nil {
			t.Fatal(err)
		}
		evSender := &flakyEventSender{}
		syncer := newProgressSyncer(b.cfg, b.store, b, evSender)
		if err := syncer.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if len(evSender.snapshot()) != 0 {
			t.Fatalf("non-AGY run must not emit AGY ready events, got %+v", evSender.snapshot())
		}
		if _, err := b.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
			RunID: disp.RunID, UseBoundOutput: true,
		}); err == nil || !strings.Contains(err.Error(), "missing_bound_conversation") {
			t.Fatalf("non-AGY use_bound_output must fail closed, got err=%v", err)
		}
		explicit := fmt.Sprintf("Codex 显式复核结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"非AGY\",\"root_cause\":\"已定位\"}</ONCALL_META>", disp.RunID)
		if _, err := b.CompletePersonaInvestigation(ctx, disp.CaseID, completeInvestigationInput{
			RunID: disp.RunID, ReplyMarkdown: explicit,
		}); err != nil {
			t.Fatalf("non-AGY explicit complete failed: %v", err)
		}
	})
}

func TestReadyHandoffSyntheticLatencyMeasurement(t *testing.T) {
	b := routingBot(t)
	b.brainDir = t.TempDir()
	ctx := context.Background()
	skip := true

	disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID: "oc_demo", MessageID: "om_perf", Text: "性能基准合成样本", SkipPersonaEvent: &skip,
	})
	if err != nil {
		t.Fatal(err)
	}
	const convID = "conv-perf-1"
	if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
		RunID: disp.RunID, PersonaSessionID: "agy-" + convID, AgyConversationID: convID,
	}); err != nil {
		t.Fatal(err)
	}
	run, _ := b.store.GetRun(disp.RunID)
	doneAt := time.UnixMilli(run.StartedAt).Add(10 * time.Second).UTC()
	report := strings.Repeat("合成排障证据段落。", 600) +
		fmt.Sprintf("\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"性能回归\",\"root_cause\":\"合成样本\"}</ONCALL_META>", disp.RunID)
	lines := []string{
		makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "created_at": doneAt.Format(time.RFC3339), "content": report}),
	}
	for i := 1; i <= 35; i++ {
		lines = append(lines,
			makeJSONLine(t, map[string]any{"type": "USER_INPUT", "content": buildWrappedPermissionReceipt(fmt.Sprintf("perf-%02d", i), "Bash", fmt.Sprintf("p%d", i), true)}),
			makeJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": "收到该工具调用放行回执。只读排查报告与 `<ONCALL_META>` 已在上一轮完成输出，核心结论保持不变，无新增动作，等待主脑复核即可。"}),
		)
	}
	writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl", lines...)

	evSender := &flakyEventSender{}
	syncer := newProgressSyncer(b.cfg, b.store, b, evSender)
	syncer.brainDir = b.brainDir
	syncer.nowFn = func() time.Time { return doneAt.Add(defaultProgressPollInterval) }

	t0 := time.Now()
	if err := syncer.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(t0)
	if len(evSender.snapshot()) != 1 {
		t.Fatalf("expected 1 ready event on first 4s poll tick, got %d", len(evSender.snapshot()))
	}
	t.Logf("35 条合成回执，单轮扫描、快照和通知耗时 %v，轮询间隔 %v，原提醒等待 %v",
		elapsed, defaultProgressPollInterval, defaultCompletionRemindAfter)
}
