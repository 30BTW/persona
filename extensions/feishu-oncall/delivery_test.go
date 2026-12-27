package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func deliveryFixture(t *testing.T, target string) (*feishuBot, *oncallCase, *oncallRun) {
	t.Helper()
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	s, err := openOncallStore(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	b := newFeishuBot(s, cfg, nil)
	b.customLarkAPI = func(context.Context, string, string, map[string]string, map[string]any) (map[string]any, error) {
		t.Error("unexpected API call")
		return nil, errors.New("unexpected API call")
	}
	c, err := s.CreateCase(createCaseInput{ChatID: "oc_demo", ThreadID: "omt_demo", Title: "排查回调异常", RootMessageID: "om_demo_root"})
	if err != nil {
		t.Fatal(err)
	}
	return b, c, deliveryRun(t, s, c, target)
}

func deliveryRun(t *testing.T, s *oncallStore, c *oncallCase, target string) *oncallRun {
	t.Helper()
	r, err := s.CreateRun(createRunInput{CaseID: c.ID, TriggerMessageID: c.RootMessageID, TriggerSenderID: "ou_demo_requester"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.CreatePersonaJob(createPersonaJobInput{CaseID: c.ID, ChatID: c.ChatID, ThreadID: c.ThreadID, RunID: r.ID, ProgressMessageID: target})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDeliveryRollbackAndRestart(t *testing.T) {
	ctx := context.Background()
	b, c, r := deliveryFixture(t, "om_demo_target")
	s := b.store
	if _, err := s.db.Exec(`CREATE TRIGGER refuse_delivery BEFORE INSERT ON oncall_deliveries
 BEGIN SELECT RAISE(ABORT,'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}
	in := completeInvestigationInput{RunID: r.ID, ReplyMarkdown: "证据已复核。"}
	if _, err := b.CompletePersonaInvestigation(ctx, c.ID, in); err == nil {
		t.Fatal("expected failed transaction")
	}
	var status, jobStatus string
	var turns, evidence int
	err := s.db.QueryRow(`SELECT r.status,j.status,c.turn_count,(SELECT COUNT(*) FROM oncall_evidence)
 FROM oncall_runs r JOIN persona_jobs j ON j.run_id=r.id JOIN oncall_cases c ON c.id=r.case_id WHERE r.id=?`, r.ID).Scan(&status, &jobStatus, &turns, &evidence)
	if err != nil || status != "running" || jobStatus != "dispatched" || turns != 0 || evidence != 0 {
		t.Fatalf("partial write: %v %s %s %d %d", err, status, jobStatus, turns, evidence)
	}
	if _, err = s.db.Exec("DROP TRIGGER refuse_delivery"); err != nil {
		t.Fatal(err)
	}
	// Simulate exit after committing the outbox and acquiring a PATCH lease.
	r.Status, r.OutputText = "completed", in.ReplyMarkdown
	if _, _, err = s.finishRun(*c, *r, parsedOncallMeta{}, casePatch{}); err != nil {
		t.Fatal(err)
	}
	first, err := s.claimDelivery(c.ID, r.ID, time.Now().UnixMilli())
	if err != nil || first == nil || !first.valid || first.target != "om_demo_target" {
		t.Fatal(first, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openOncallStore(b.cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	next := newFeishuBot(reopened, b.cfg, nil)
	next.nowFn = func() time.Time { return time.Now().Add(3 * time.Minute) }
	var sends atomic.Int32
	next.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_demo", "omt_demo"), nil
		}

		sends.Add(1)
		if m != "PATCH" || !strings.HasSuffix(path, "/om_demo_target") || !strings.Contains(strField(data, "content"), in.ReplyMarkdown) {
			t.Errorf("unexpected recovery: %s %s %v", m, path, data)
		}
		return map[string]any{}, nil
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() { defer wg.Done(); next.retryPendingDeliveries(ctx) }()
	}
	wg.Wait()
	if err := reopened.finishDelivery(first, "pending", "late", "", "", nil, time.Now().UnixMilli()); err == nil {
		t.Fatal("stale worker rewrote receipt")
	}
	replay, err := next.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{RunID: r.ID, Error: "late failure"})
	if err != nil || !replay.Delivered || replay.RunStatus != "completed" || replay.DeliveryStatus != "sent" || replay.Attempts != 2 || replay.Case.TurnCount != 1 || replay.Case.LastCardMessageID != "om_demo_target" || sends.Load() != 1 {
		t.Fatalf("recovery: %+v err=%v count=%d", replay, err, sends.Load())
	}
}

func TestDeliveryTimeoutMCPAndRetryLimit(t *testing.T) {
	b, c, r := deliveryFixture(t, "om_demo_target")
	app := newExtensionApp("诊断助手")
	app.store, app.bot = b.store, b
	defer app.close()
	ctx := context.Background()
	var calls atomic.Int32
	b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_demo", "omt_demo"), nil
		}

		if m != "PATCH" || !strings.HasSuffix(path, "/om_demo_target") {
			t.Errorf("unexpected %s %s", m, path)
		}
		calls.Add(1)
		return nil, fmt.Errorf("private-error-detail: %w", context.DeadlineExceeded)
	}
	args, _ := json.Marshal(map[string]string{"case_ref": c.ID, "run_id": r.ID, "reply_markdown": "重试仅更新原卡"})
	check := func(status string, count int) {
		t.Helper()
		res, err := app.mcpDo(ctx, wire.MCPToolDoParams{RequestID: wire.MCPToolRequestID(newStoreID("approved")), Contribution: "feishuoncall_complete", Args: args})
		var body map[string]any
		if err != nil || json.Unmarshal([]byte(res.Text), &body) != nil || body["ok"] != false || body["delivered"] != false ||
			body["run_status"] != "completed" || body["delivery_status"] != status || body["delivery_error"] != "timeout" ||
			body["message_id"] != "" || int(calls.Load()) != count || strings.Contains(res.Text, "private-error-detail") {
			t.Fatalf("response=%s count=%d err=%v", res.Text, calls.Load(), err)
		}
	}
	check("pending", 1)
	b.retryPendingDeliveries(ctx)
	check("pending", 1)
	now := time.Now()
	b.nowFn = func() time.Time { return now }
	for range 6 {
		now = now.Add(time.Hour)
		b.retryPendingDeliveries(ctx)
	}
	check("failed", 4)
}

func TestDeliveryLateReceiptsCannotMoveNewerCard(t *testing.T) {
	b, c, r := deliveryFixture(t, "om_demo_old")
	ctx := context.Background()
	job, _ := b.store.GetPersonaJobByRun(r.ID)
	started, release := make(chan struct{}), make(chan struct{})
	b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_demo", "omt_demo"), nil
		}

		if m != "PATCH" {
			t.Errorf("unexpected %s", m)
		}
		if strings.HasSuffix(path, "/om_demo_old") {
			close(started)
			<-release
		}
		return map[string]any{}, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := b.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{RunID: r.ID, ReplyMarkdown: "旧轮结论"})
		done <- err
	}()
	<-started
	latest := deliveryRun(t, b.store, c, "om_demo_new")
	next, err := b.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{RunID: latest.ID, ReplyMarkdown: `新轮调查结果<ONCALL_META>{"title":"新轮结论","root_cause":"已复核新证据"}</ONCALL_META>`})
	close(release)
	if err != nil || !next.Delivered {
		t.Fatal(next, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err = b.store.recordProgressCard(job.ID, c.ID, r.ID, c.ChatID, "om_demo_old"); err != nil {
		t.Fatal(err)
	}
	after, err := b.store.GetCase(c.ID)
	if err != nil || after.LastCardMessageID != "om_demo_new" || after.TurnCount != 2 || after.Title != "新轮结论" || after.RootCause != "已复核新证据" {
		t.Fatalf("newer case overwritten: %+v err=%v", after, err)
	}
}

func TestDeliveryUnknownPOSTAndSilentCleanup(t *testing.T) {
	for _, tc := range []struct{ target, method, reply, status string }{
		{"", "POST", "发送一次", "uncertain"},
		{"om_demo_silent", "DELETE", "[NO_REPLY]", "skipped"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			b, c, r := deliveryFixture(t, tc.target)
			ctx := context.Background()
			var calls atomic.Int32
			b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
				if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
					return fixtureMessage(path, "oc_demo", "omt_demo"), nil
				}

				calls.Add(1)
				if m != tc.method || !strings.Contains(path, tc.target) {
					t.Errorf("unexpected %s %s", m, path)
				}
				if m == "POST" {
					return nil, context.DeadlineExceeded
				}
				return map[string]any{}, nil
			}
			for range 3 {
				res, err := b.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{RunID: r.ID, ReplyMarkdown: tc.reply})
				if err != nil || res.DeliveryStatus != tc.status || res.Delivered || res.MessageID != "" || res.Attempts != 1 || res.Case.TurnCount != 1 {
					t.Fatal(res, err)
				}
				b.nowFn = func() time.Time { return time.Now().Add(24 * time.Hour) }
				b.retryPendingDeliveries(ctx)
			}
			if calls.Load() != 1 {
				t.Fatalf("duplicate requests: %d", calls.Load())
			}
		})
	}
}

func TestDeliveryWaitsForInflightProgress(t *testing.T) {
	for _, stage := range []string{"create", "heartbeat"} {
		t.Run(stage, func(t *testing.T) {
			b, c, r := deliveryFixture(t, "")
			b.heartbeatEvery = time.Hour
			job, _ := b.store.GetPersonaJobByRun(r.ID)
			started, release := make(chan struct{}), make(chan struct{})
			var creating, progress, final atomic.Int32
			b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
				if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
					return fixtureMessage(path, "oc_demo", "omt_demo"), nil
				}

				switch {
				case m == "POST":
					creating.Add(1)
					if stage == "create" {
						close(started)
						<-release
					}
					return map[string]any{"message_id": "om_demo_created"}, nil
				case m == "PATCH" && strings.HasSuffix(path, "/om_demo_created"):
					if strings.Contains(strField(data, "content"), "最终判断") {
						final.Add(1)
					} else {
						progress.Add(1)
						close(started)
						<-release
						if final.Load() != 0 {
							t.Error("a heartbeat finished after the final PATCH")
						}
					}
					return map[string]any{}, nil
				}
				t.Errorf("unexpected call %s %s", m, path)
				return nil, errors.New("unexpected call")
			}
			h := b.startLiveProgressCard(c.ChatID, c.RootMessageID, true, *c, r.ID, "核对中", false, func(id string) {
				if err := b.store.recordProgressCard(job.ID, c.ID, r.ID, c.ChatID, id); err != nil {
					t.Error(err)
				}
			})
			b.registerProgressCard(c.ID, r.ID, h)
			if stage == "heartbeat" {
				<-h.createDone
				h.pushUpdate(true)
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("progress never started")
			}
			ctx := context.Background()
			done := make(chan error, 2)
			go func() {
				_, err := b.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{RunID: r.ID, ReplyMarkdown: "最终判断"})
				done <- err
			}()
			waitUntil(t, func() bool {
				current, err := b.store.GetRun(r.ID)
				return err == nil && current.Status == "completed"
			})
			go func() { b.retryPendingDeliveries(ctx); done <- nil }()
			close(release)
			for range 2 {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			h.pushUpdate(true)
			got, err := b.deliveryResult(*c, r.ID)
			if err != nil || !got.Delivered || got.MessageID != "om_demo_created" || got.Attempts != 1 ||
				final.Load() != 1 || creating.Load() != 1 || (stage == "heartbeat" && progress.Load() != 1) {
				t.Fatalf("race result: %+v %v final %d create %d progress %d", got, err, final.Load(), creating.Load(), progress.Load())
			}
		})
	}
}

func TestDeliveryUnknownProgressPOSTAfterRestart(t *testing.T) {
	b, c, r := deliveryFixture(t, "")
	if !b.store.reserveProgressPost(r.ID) {
		t.Fatal("failed to reserve placeholder")
	}
	if err := b.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openOncallStore(b.cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	b2 := newFeishuBot(reopened, b.cfg, nil)
	b2.customLarkAPI = b.customLarkAPI
	res, err := b2.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{RunID: r.ID, ReplyMarkdown: "已完成排查"})
	if err != nil || res.Delivered || res.DeliveryStatus != "uncertain" || res.DeliveryError != "missing_progress_message" || res.Attempts != 0 {
		t.Fatal(res, err)
	}
	b2.retryPendingDeliveries(context.Background())
}

func TestDeliveryRecoveryHandoffAfterReceipt(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")
	for _, success := range []bool{true, false} {
		t.Run(fmt.Sprint(success), func(t *testing.T) {
			b, c, r := deliveryFixture(t, "om_demo_known")
			writeTestDomainOwners(t, b.cfg.DataDir)
			b.botOpenID = "ou_demo_bot"
			now := time.Now()
			b.nowFn = func() time.Time { return now }
			var patches, mentions int
			b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
				if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
					return fixtureMessage(path, "oc_demo", "omt_demo"), nil
				}

				switch {
				case m == "GET" && strings.HasSuffix(path, "/members"):
					return map[string]any{"has_more": false, "items": []any{map[string]any{"member_id": "ou_demo_alice", "name": "甲乙"}}}, nil
				case m == "POST" && strings.Contains(path, "batch_get_id"):
					return map[string]any{"user_list": []any{}}, nil
				case m == "PATCH" && strings.HasSuffix(path, "/om_demo_known"):
					patches++
					if patches == 1 {
						return nil, context.DeadlineExceeded
					}
					return map[string]any{}, nil
				case m == "POST" && strField(data, "msg_type") == "text":
					mentions++
					if patches != 2 {
						t.Error("mention before successful card update")
					}
					if !success {
						return nil, context.DeadlineExceeded
					}
					return map[string]any{"message_id": "om_demo_mention"}, nil
				}
				t.Errorf("unexpected call %s %s", m, path)
				return nil, errors.New("unexpected API call")
			}
			ctx := context.Background()
			in := completeInvestigationInput{RunID: r.ID, ReplyMarkdown: fmt.Sprintf(`已确认根因<ONCALL_META>{"run_id":%q,"root_cause":"超时","handoff_service":"demo.downstream.svc"}</ONCALL_META>`, r.ID)}
			first, err := b.CompletePersonaInvestigation(ctx, c.ID, in)
			if err != nil || first.Delivered || mentions != 0 || first.DeliveryStatus != "pending" {
				t.Fatal(first, err)
			}
			var sentAt int64
			if err = b.store.db.QueryRow("SELECT sent_at FROM oncall_deliveries WHERE run_id=?", r.ID).Scan(&sentAt); err != nil || sentAt != 0 {
				t.Fatal(err, sentAt)
			}
			now = now.Add(time.Hour)
			for range 3 {
				b.retryPendingDeliveries(ctx)
			}
			res, err := b.CompletePersonaInvestigation(ctx, c.ID, in)
			if err != nil || !res.Delivered || patches != 2 || mentions != 1 || res.Attempts != 2 {
				t.Fatal(res, err, patches, mentions)
			}
			if err = b.store.db.QueryRow("SELECT sent_at FROM oncall_deliveries WHERE run_id=?", r.ID).Scan(&sentAt); err != nil || sentAt != now.UnixMilli() {
				t.Fatal(err, sentAt)
			}
			if success && (res.HandoffStatus != "sent" || len(res.HandoffMentioned) != 1) {
				t.Fatal(res)
			}
			if !success && (res.HandoffStatus != "uncertain" || len(res.HandoffMentioned) != 0) {
				t.Fatal(res)
			}
		})
	}
}

func TestDeliveryBadAcknowledgementAndPolicyChange(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply map[string]any
	}{
		{"nil", nil}, {"rejected", map[string]any{"ok": false}}, {"api_failure", map[string]any{"code": 12345}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, c, r := deliveryFixture(t, "om_demo_card")
			calls := 0
			b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
				if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
					return fixtureMessage(path, "oc_demo", "omt_demo"), nil
				}

				if m != "PATCH" {
					t.Fatal("unexpected request", m, path)
				}
				calls++
				return tc.reply, nil
			}
			ctx := context.Background()
			got, err := b.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{RunID: r.ID, Error: "排查中断"})
			if err != nil || got.Delivered || got.MessageID != "" || got.DeliveryStatus != "pending" || got.RunStatus != "failed" || got.DeliveryError == "" {
				t.Fatalf("bad response %+v, %v", got, err)
			}
			b.blockedChatIDs = map[string]bool{c.ChatID: true}
			b.nowFn = func() time.Time { return time.Now().Add(time.Minute) }
			b.retryPendingDeliveries(ctx)
			got, err = b.deliveryResult(*c, r.ID)
			if err != nil || calls != 1 || got.Delivered || got.DeliveryStatus != "failed" || got.DeliveryError != "destination_unavailable" {
				t.Fatalf("policy change not enforced: %+v %v calls=%d", got, err, calls)
			}
		})
	}
}
