package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type intakeSender struct {
	fakeEventSender
	fail     atomic.Bool
	attempts atomic.Int32
}

func (s *intakeSender) sendEvent(ctx context.Context, target conversationTarget, ev wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	s.attempts.Add(1)
	if s.fail.Load() {
		return wire.AssistantEventResult{}, errors.New("offline")
	}
	return s.fakeEventSender.sendEvent(ctx, target, ev)
}

func (s *intakeSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

func restartIntake(t *testing.T, b *feishuBot) *feishuBot {
	t.Helper()
	b.disableConsumers = true
	b.Start(context.Background())
	b.Stop()
	if err := b.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := openOncallStore(b.store.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	next := newFeishuBot(store, b.cfg, b.sender)
	next.customLarkAPI = b.customLarkAPI
	next.customDownload = b.customDownload
	next.disableConsumers = true
	next.Start(context.Background())
	t.Cleanup(func() { next.Stop(); store.Close() })
	return next
}

func TestIntakeInboundRetriesAfterRestart(t *testing.T) {
	b := routingBot(t)
	sender := &intakeSender{}
	b.sender = sender
	sender.fail.Store(true)
	ctx := context.Background()
	msg := map[string]any{"chat_type": "group", "chat_id": "oc_demo", "thread_id": "omt_scope", "message_id": "om_in", "content": "请求排查", "mentions": []any{map[string]any{"id": b.cfg.AppID}}}
	if err := b.HandleMessageEvent(ctx, msg); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return b.Status().ActiveRuns == 0 && sender.attempts.Load() == 1 })
	if done, rec, err := b.store.intakeStatus("event:msg:om_in"); err != nil || done || rec.Raw == nil {
		t.Fatal("unconfirmed trigger lost", err)
	}
	next := restartIntake(t, b)
	sender.fail.Store(false)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			next.retryPendingIntake(ctx)
			if err := next.HandleMessageEvent(ctx, msg); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	waitUntil(t, func() bool { return next.Status().ActiveRuns == 0 && sender.count() == 1 })
	if sender.attempts.Load() != 2 {
		t.Fatal("unexpected retries", sender.attempts.Load())
	}
	if done, rec, err := next.store.intakeStatus("event:msg:om_in"); err != nil || !done || rec.Raw != nil {
		t.Fatal("missing receipt", err)
	}
	if n, _, _ := next.store.CountCases(); n != 0 {
		t.Fatal("trigger preempted decision")
	}
}

func TestIntakeJobRetriesOriginalRunAfterRestart(t *testing.T) {
	b := routingBot(t)
	sender := &intakeSender{}
	b.sender = sender
	sender.fail.Store(true)
	var posts atomic.Int32
	api := b.customLarkAPI
	b.customLarkAPI = func(ctx context.Context, method, path string, q map[string]string, data map[string]any) (map[string]any, error) {
		if method == "POST" {
			posts.Add(1)
		}
		return api(ctx, method, path, q, data)
	}
	ctx := context.Background()
	req := oncallDispatchReq{ChatID: "oc_demo", MessageID: "om_retry", ThreadID: "omt_retry", Text: "排查示例"}
	if _, err := b.DispatchExternalTrigger(ctx, req); err == nil {
		t.Fatal("missing delivery error")
	}
	done, rec, err := b.store.intakeStatus("dispatch:msg:om_retry")
	if err != nil || done || rec.RunID == "" {
		t.Fatal("expected pending dispatch", err)
	}
	waitUntil(t, func() bool {
		j, _ := b.store.GetPersonaJobByRun(rec.RunID)
		return j != nil && j.Status == "pending" && j.ProgressMessageID != ""
	})
	next := restartIntake(t, b)
	sender.fail.Store(false)
	next.retryPendingIntake(ctx)
	if sender.count() != 1 || !strings.Contains(sender.events[0].Body, rec.RunID) {
		t.Fatal("did not deliver original run")
	}
	job, err := next.store.GetPersonaJobByRun(rec.RunID)
	if err != nil || job == nil || job.Status != "dispatched" {
		t.Fatal("expected confirmed job", err)
	}
	dup, err := next.DispatchExternalTrigger(ctx, req)
	if err != nil || !dup.Deduped || dup.CaseID != job.CaseID || posts.Load() != 1 {
		t.Fatal("duplicate case or card", dup, err)
	}
	if runs, _ := next.store.ListRuns(job.CaseID, 10); len(runs) != 1 || runs[0].Status != "running" {
		t.Fatal(runs)
	}
	finishDispatched(t, next)
}

func TestIntakeReceiptRetryDoesNotResend(t *testing.T) {
	b := routingBot(t)
	sender := &intakeSender{}
	b.sender = sender
	if _, err := b.store.db.Exec(`CREATE TRIGGER reject_receipt BEFORE INSERT ON processed_events BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
		t.Fatal(err)
	}
	sendMention(t, b, "om_acked", "异常排查")
	waitUntil(t, func() bool { return sender.count() == 1 && b.Status().ActiveRuns == 0 })
	if _, rec, err := b.store.intakeStatus("event:msg:om_acked"); err != nil || !rec.Confirmed {
		t.Fatal("receipt lost", err)
	}
	if _, err := b.store.db.Exec("DROP TRIGGER reject_receipt"); err != nil {
		t.Fatal(err)
	}
	next := restartIntake(t, b)
	next.retryPendingIntake(context.Background())
	if done, _, err := next.store.intakeStatus("event:msg:om_acked"); err != nil || !done || sender.attempts.Load() != 1 {
		t.Fatal("confirmed event resent", err)
	}
}

func TestIntakeUIRetryKeepsCaseAndClient(t *testing.T) {
	b := routingBot(t)
	sender := &intakeSender{}
	b.sender = sender
	sender.fail.Store(true)
	ctx := context.Background()
	c, err := b.store.CreateCase(createCaseInput{ChatID: "oc_demo", RootMessageID: "om_ui", Title: "面板重试"})
	if err != nil {
		t.Fatal(err)
	}
	req := oncallDispatchReq{ChatID: c.ChatID, caseID: c.ID, clientID: "ui_case_retry", Text: "面板补充"}
	if _, err = b.DispatchExternalTrigger(ctx, req); err == nil {
		t.Fatal("missing delivery error")
	}
	sender.fail.Store(false)
	r, err := b.DispatchExternalTrigger(ctx, req)
	if err != nil || !r.Accepted || r.CaseID != c.ID {
		t.Fatal("could not resume UI dispatch", err)
	}
	finishDispatched(t, b)
	next := restartIntake(t, b)
	dup, err := next.DispatchExternalTrigger(ctx, req)
	if err != nil || !dup.Deduped || dup.CaseID != c.ID || sender.count() != 1 {
		t.Fatal("unscoped UI replay", err)
	}
	if runs, _ := next.store.ListRuns(c.ID, 10); len(runs) != 1 || runs[0].ID != r.RunID {
		t.Fatal("duplicate UI run")
	}
}

func TestIntakeBotAddedRecoveryPreservesEventKey(t *testing.T) {
	b := routingBot(t)
	b.cfg.JoinDebounceMS = 1
	b.cfg.IncidentGroupsJSON = `{"oc_added":""}`
	ctx := context.Background()
	sender := &intakeSender{}
	sender.fail.Store(true)
	b.sender = sender
	b.customLarkAPI = func(ctx context.Context, method, path string, q map[string]string, data map[string]any) (map[string]any, error) {
		if method != "GET" {
			t.Error("unexpected card before main decision")
		}
		return map[string]any{"items": []any{map[string]any{"message_id": "om_error", "body": map[string]any{"content": "请求排查缓存异常"}}}}, nil
	}
	minute := time.Now().Unix()/60 - 1
	if err := b.handleBotAddedEvent(ctx, map[string]any{"chat_id": "oc_added", "name": "故障群"}, minute); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return sender.attempts.Load() == 1 && b.Status().ActiveRuns == 0 })
	sender.fail.Store(false)
	b.retryPendingIntake(ctx)
	waitUntil(t, func() bool { return sender.count() == 1 && b.Status().ActiveRuns == 0 })
	if done, rec, err := b.store.intakeStatus(fmt.Sprintf("bot_added:oc_added:%d", minute)); err != nil || !done || rec.Raw != nil {
		t.Fatal("lost bot-added receipt", err)
	}
}

func TestIntakeDispatchAtomicityAndScope(t *testing.T) {
	b := routingBot(t)
	ctx := context.Background()
	skip := true
	req := oncallDispatchReq{ChatID: "oc_demo", ThreadID: "omt_a", MessageID: "om_atomic", Text: "示例", SkipPersonaEvent: &skip}
	if _, err := b.store.db.Exec(`CREATE TRIGGER reject_job BEFORE INSERT ON persona_jobs BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.DispatchExternalTrigger(ctx, req); err == nil {
		t.Fatal("job failure hidden")
	}
	for _, table := range []string{"oncall_cases", "oncall_runs", "persona_jobs", "processed_events", "intake_pending"} {
		var n int
		if err := b.store.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal("partial commit", table, n, err)
		}
	}
	if _, err := b.store.db.Exec("DROP TRIGGER reject_job"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := b.DispatchExternalTrigger(ctx, req)
			if err != nil {
				t.Error(err)
				return
			}
			if r.Accepted {
				accepted.Add(1)
			} else if !r.Deduped || r.CaseID == "" {
				t.Error("incomplete duplicate reply")
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatal("duplicate dispatch", accepted.Load())
	}
	finishDispatched(t, b)
	req.CaseRef = "#1"
	req.MessageID = "om_atomic_retry"
	req.ThreadID = "omt_b"
	if _, err := b.DispatchExternalTrigger(ctx, req); err == nil {
		t.Fatal("allowed cross-topic case")
	}
	req.ThreadID = "omt_a"
	if r, err := b.DispatchExternalTrigger(ctx, req); err != nil || !r.Accepted || !r.IsFollowup {
		t.Fatal("rejected valid retry", r, err)
	}
	finishDispatched(t, b)
}

func TestIntakeScopedSnapshotAndRecovery(t *testing.T) {
	for _, mode := range []string{"reuse", "supplement", "history_failed", "image_failed", "symlink", "expired"} {
		t.Run(mode, func(t *testing.T) {
			b := routingBot(t)
			var history, images atomic.Int32
			clock := time.Now()
			b.nowFn = func() time.Time { return clock }
			api := b.customLarkAPI
			b.customLarkAPI = func(ctx context.Context, method, path string, q map[string]string, data map[string]any) (map[string]any, error) {
				if method == "GET" && path == "/open-apis/im/v1/messages" {
					n := history.Add(1)
					if mode == "history_failed" && n == 1 {
						return nil, errors.New("offline")
					}
					return map[string]any{"items": []any{map[string]any{"message_id": fmt.Sprintf("om_context_%d", n), "body": map[string]any{"content": fmt.Sprintf("线索%d", n)}}}}, nil
				}
				return api(ctx, method, path, q, data)
			}
			b.customDownload = func(ctx context.Context, msg, key, dir, profile string) (string, error) {
				n := images.Add(1)
				if mode == "image_failed" && n == 1 {
					return "", errors.New("offline")
				}
				path := filepath.Join(dir, key+".png")
				return path, os.WriteFile(path, []byte("mock image"), 0600)
			}
			ctx := context.Background()
			scope := triggerScope{"oc_demo", "omt_scope", "om_one"}
			msg := map[string]any{"chat_type": "group", "chat_id": scope.chat, "thread_id": scope.thread, "message_id": scope.message, "content": `{"image_key":"img_demo"}`, "message_type": "image", "mentions": []any{map[string]any{"id": b.cfg.AppID}}}
			if err := b.HandleMessageEvent(ctx, msg); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, func() bool { return b.Status().ActiveRuns == 0 })
			b.mu.Lock()
			snapshot := b.snapshots[scope]
			b.mu.Unlock()
			if mode == "supplement" {
				if err := b.HandleMessageEvent(ctx, map[string]any{"chat_type": "group", "chat_id": scope.chat, "thread_id": scope.thread, "message_id": "om_more", "content": "新发现"}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "expired" {
				clock = clock.Add(6 * time.Minute)
			}
			if mode == "symlink" {
				dir := filepath.Dir(snapshot.paths[0])
				if err := os.Rename(dir, dir+".moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dir+".moved", dir); err != nil {
					t.Fatal(err)
				}
			}
			skip := true
			paths := snapshot.paths
			for _, other := range []triggerScope{{"oc_other", scope.thread, scope.message}, {scope.chat, "omt_other", scope.message}, {scope.chat, scope.thread, "om_other"}} {
				if got := b.scopedAttachmentPaths(other, oncallDispatchReq{AttachmentPaths: paths}); len(got) > 0 {
					t.Fatal("attachment scope leak")
				}
			}
			r, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: scope.chat, ThreadID: scope.thread, MessageID: scope.message, Text: "检查", AttachmentPaths: paths, RecentChatLines: []string{"额外补充"}, SkipPersonaEvent: &skip})
			if err != nil {
				t.Fatal(err)
			}
			want := int32(1)
			if mode == "supplement" || mode == "history_failed" || mode == "expired" {
				want = 2
			}
			if history.Load() != want {
				t.Fatal("history requests", history.Load())
			}
			expectedDownloads := int32(1)
			if mode == "image_failed" || mode == "symlink" {
				expectedDownloads = 2
			}
			if images.Load() != expectedDownloads || len(r.AttachmentPaths) != 1 {
				t.Fatal("image requests", images.Load(), len(r.AttachmentPaths))
			}
			if mode == "symlink" && r.AttachmentPaths[0] == paths[0] {
				t.Fatal("accepted symlink")
			}
			lines := strings.Join(r.RecentChatLines, " ")
			if !strings.Contains(lines, "额外补充") || !strings.Contains(lines, fmt.Sprintf("线索%d", want)) || mode == "supplement" && !strings.Contains(lines, "线索1") {
				t.Fatal("lost evidence", lines)
			}
			j, err := b.store.GetPersonaJobByRun(r.RunID)
			if err != nil || j.TriggerText != "检查" {
				t.Fatal("trace contains local attachment", err)
			}
			finishDispatched(t, b)
		})
	}
}
