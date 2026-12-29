package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestAlertNonRootCardRespectsSilentReplyAndDispatchGuardrails(t *testing.T) {
	b := monitoringBot(t)
	b.cfg.AlertAutoReply = false
	ctx := context.Background()

	var writes atomic.Int32
	mock := b.customLarkAPI
	b.customLarkAPI = func(ctx context.Context, m, path string, q map[string]string, d map[string]any) (map[string]any, error) {
		if m != "GET" {
			writes.Add(1)
		}
		if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, "oc_demo", ""), nil
		}
		return mock(ctx, m, path, q, d)
	}

	// Ingest root alert card + follow-up repeat alert card for the same incident.
	if err := b.ingestAlert(ctx, "oc_demo", "om_alert_1", "1700000001000", `{"title":"[critical] DB latency","incident_id":"inc_42"}`); err != nil {
		t.Fatal(err)
	}
	if err := b.ingestAlert(ctx, "oc_demo", "om_alert_2", "1700000002000", `{"title":"[critical] DB latency repeat","incident_id":"inc_42"}`); err != nil {
		t.Fatal(err)
	}
	// Record a human mention referencing the root alert card (stored only in oncall_alert_refs).
	if err := b.store.ReferenceAlert("oc_demo", "om_human_1", "om_alert_1"); err != nil {
		t.Fatal(err)
	}

	// 1. SendLightweightReply AND outwardSummary must reject empty reply_to, root alert card, AND follow-up alert card.
	for _, blockedTarget := range []string{"", "om_alert_1", "om_alert_2"} {
		req := oncallReplyReq{ChatID: "oc_demo", ReplyToMessageID: blockedTarget, Text: "automated reply"}
		if _, err := b.SendLightweightReply(ctx, req); err == nil {
			t.Fatalf("SendLightweightReply unexpectedly allowed alert target %q when AlertAutoReply=false", blockedTarget)
		}
		raw, _ := json.Marshal(req)
		if _, err := b.outwardSummary(ctx, "feishuoncall_reply", raw); err == nil {
			t.Fatalf("outwardSummary unexpectedly approved alert target %q when AlertAutoReply=false", blockedTarget)
		}
	}

	// 2. Human mention referencing the alert must still be allowed.
	humanReq := oncallReplyReq{ChatID: "oc_demo", ReplyToMessageID: "om_human_1", Text: "human question reply"}
	rawHuman, _ := json.Marshal(humanReq)
	if _, err := b.outwardSummary(ctx, "feishuoncall_reply", rawHuman); err != nil {
		t.Fatalf("outwardSummary rejected valid human reply: %v", err)
	}
	if _, err := b.SendLightweightReply(ctx, humanReq); err != nil {
		t.Fatalf("SendLightweightReply rejected valid human reply: %v", err)
	}
	if writes.Load() != 1 {
		t.Fatalf("expected exactly 1 write (human reply), got %d", writes.Load())
	}

	// 3. DispatchExternalTrigger on the non-root alert card (om_alert_2) must run silently when AlertAutoReply=false.
	skip := true
	resp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		MessageID:        "om_alert_2",
		Text:             "investigate repeat alert",
		SkipPersonaEvent: &skip,
	})
	if err != nil || !resp.Accepted {
		t.Fatalf("dispatch om_alert_2 failed: resp=%+v err=%v", resp, err)
	}
	job, err := b.store.GetPersonaJobByRun(resp.RunID)
	if err != nil || job == nil || job.TriggerType != silentAlertRun {
		t.Fatalf("non-root alert card did not enforce silentAlertRun: job=%+v err=%v", job, err)
	}
	out, err := b.CompletePersonaInvestigation(ctx, resp.CaseID, completeInvestigationInput{
		RunID:         resp.RunID,
		ReplyMarkdown: "silent analysis complete",
	})
	if err != nil || out.DeliveryStatus != "skipped" {
		t.Fatalf("expected silent skipped delivery for non-root alert card, got %+v err=%v", out, err)
	}
	if writes.Load() != 1 {
		t.Fatalf("silent non-root alert dispatch wrote to Feishu: writes=%d", writes.Load())
	}

	// 4. Subsequent dispatch against another follow-up/recovery card of the same already-bound alert must dedupe.
	if err := b.ingestAlert(ctx, "oc_demo", "om_alert_3", "1700000003000", `{"title":"[已恢复][critical] DB latency","incident_id":"inc_42"}`); err != nil {
		t.Fatal(err)
	}
	dup, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		MessageID:        "om_alert_3",
		Text:             "recovery alert",
		SkipPersonaEvent: &skip,
	})
	if err != nil || !dup.Deduped || dup.Accepted {
		t.Fatalf("expected non-root recovery alert card to dedupe, got %+v err=%v", dup, err)
	}
	// Replying to the recovery alert card must also be blocked.
	if _, err := b.SendLightweightReply(ctx, oncallReplyReq{ChatID: "oc_demo", ReplyToMessageID: "om_alert_3", Text: "reply to recovery"}); err == nil {
		t.Fatal("SendLightweightReply allowed reply to recovery alert card when AlertAutoReply=false")
	}
}

func seedSentPendingHandoff(t *testing.T, s *oncallStore, chatID, msgID string, now int64, corruptPayload bool) (*oncallCase, *oncallRun) {
	t.Helper()
	c, err := s.CreateCase(createCaseInput{ChatID: chatID, ThreadID: "omt_demo", Title: "handoff case", RootMessageID: msgID})
	if err != nil {
		t.Fatal(err)
	}
	r := deliveryRun(t, s, c, msgID)
	r.Status, r.OutputText = "completed", "已确认根因"
	meta := parsedOncallMeta{
		runEvidence:    runEvidence{Kind: "diagnosis", RootCause: "timeout"},
		RunID:          r.ID,
		HandoffService: "demo.downstream.svc",
	}
	if _, _, err := s.finishRun(*c, *r, meta, casePatch{}); err != nil {
		t.Fatal(err)
	}
	d, err := s.claimDelivery(c.ID, r.ID, now)
	if err != nil || d == nil {
		t.Fatalf("claimDelivery failed: %v %v", d, err)
	}
	if err := s.finishDelivery(d, "sent", "", msgID, "pending", nil, now); err != nil {
		t.Fatal(err)
	}
	if corruptPayload {
		if _, err := s.db.Exec("UPDATE oncall_deliveries SET payload='{invalid-json' WHERE run_id=?", r.ID); err != nil {
			t.Fatal(err)
		}
	}
	return c, r
}

func TestHandoffRecoveryPreventsStarvationAndRetiresPermanentFailures(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	s, err := openOncallStore(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	writeTestDomainOwners(t, cfg.DataDir)

	b := newFeishuBot(s, cfg, nil)
	b.botOpenID = "ou_demo_bot"
	clock := time.Unix(1_700_000_000, 0)
	b.nowFn = func() time.Time { return clock }

	// Seed >16 dead handoffs (6 blocked chat, 6 deleted message, 6 corrupted payload) older than valid rows.
	var deadRuns []string
	for i := range 6 {
		chatID := fmt.Sprintf("oc_blocked_%d", i)
		b.blockedChatIDs[chatID] = true
		_, r := seedSentPendingHandoff(t, s, chatID, fmt.Sprintf("om_blk_%d", i), clock.Add(time.Duration(i)*time.Second).UnixMilli(), false)
		deadRuns = append(deadRuns, r.ID)
	}
	for i := range 6 {
		_, r := seedSentPendingHandoff(t, s, "oc_demo", fmt.Sprintf("om_deleted_%d", i), clock.Add(time.Duration(10+i)*time.Second).UnixMilli(), false)
		deadRuns = append(deadRuns, r.ID)
	}
	for i := range 6 {
		_, r := seedSentPendingHandoff(t, s, "oc_demo", fmt.Sprintf("om_corrupt_%d", i), clock.Add(time.Duration(20+i)*time.Second).UnixMilli(), true)
		deadRuns = append(deadRuns, r.ID)
	}

	// Seed 1 transient-verify handoff and 1 immediately valid handoff behind all 18 dead rows.
	transCase, transRun := seedSentPendingHandoff(t, s, "oc_demo", "om_transient_1", clock.Add(30*time.Second).UnixMilli(), false)
	validCase, validRun := seedSentPendingHandoff(t, s, "oc_demo", "om_valid_1", clock.Add(31*time.Second).UnixMilli(), false)

	var memberCalls, mentionCalls, transientVerifyCalls atomic.Int32
	b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
		switch {
		case m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/"):
			id := filepath.Base(path)
			if strings.HasPrefix(id, "om_deleted_") {
				return nil, errLarkRejected
			}
			if id == "om_transient_1" && transientVerifyCalls.Add(1) == 1 {
				return nil, context.DeadlineExceeded
			}
			return fixtureMessage(path, "oc_demo", "omt_demo"), nil
		case m == "GET" && strings.HasSuffix(path, "/members"):
			memberCalls.Add(1)
			return map[string]any{"has_more": false, "items": []any{map[string]any{"member_id": "ou_demo_alice", "name": "甲乙"}}}, nil
		case m == "POST" && strings.Contains(path, "batch_get_id"):
			return map[string]any{"user_list": []any{}}, nil
		case m == "POST" && strField(data, "msg_type") == "text":
			n := mentionCalls.Add(1)
			return map[string]any{"message_id": fmt.Sprintf("om_handoff_%d", n)}, nil
		default:
			t.Errorf("unexpected API call %s %s", m, path)
			return nil, errors.New("unexpected")
		}
	}

	// Sweep 1 retires the first 16 dead rows; sweep 2 retires the remaining 2 dead rows,
	// defers om_transient_1 with backoff, and delivers om_valid_1 immediately!
	clock = clock.Add(time.Minute)
	b.retryPendingDeliveries(context.Background())
	b.retryPendingDeliveries(context.Background())

	for _, runID := range deadRuns {
		var status string
		if err := s.db.QueryRow("SELECT handoff_status FROM oncall_deliveries WHERE run_id=?", runID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "skipped" {
			t.Fatalf("dead handoff %s stayed %q instead of skipped", runID, status)
		}
	}
	validRes, err := b.deliveryResult(*validCase, validRun.ID)
	if err != nil || validRes.HandoffStatus != "sent" {
		t.Fatalf("valid handoff starved behind dead rows: %+v err=%v", validRes, err)
	}
	transRes, err := b.deliveryResult(*transCase, transRun.ID)
	if err != nil || transRes.HandoffStatus != "pending" {
		t.Fatalf("transient handoff should remain pending for backoff retry, got %+v err=%v", transRes, err)
	}
	// Member lookup must NOT have been called for any of the 18 dead or transient-failed rows.
	if memberCalls.Load() != 1 {
		t.Fatalf("expected 1 listChatMembers call (only om_valid_1), got %d", memberCalls.Load())
	}

	// Immediate sweep within backoff window must NOT re-verify om_transient_1.
	b.retryPendingDeliveries(context.Background())
	if transientVerifyCalls.Load() != 1 {
		t.Fatalf("transient handoff ignored backoff window: verifyCalls=%d", transientVerifyCalls.Load())
	}

	// Advance past backoff -> om_transient_1 recovers and sends once.
	clock = clock.Add(deliveryBackoff[0] + time.Second)
	b.retryPendingDeliveries(context.Background())
	transRes2, err := b.deliveryResult(*transCase, transRun.ID)
	if err != nil || transRes2.HandoffStatus != "sent" || mentionCalls.Load() != 2 {
		t.Fatalf("transient handoff did not recover after backoff: %+v err=%v mentions=%d", transRes2, err, mentionCalls.Load())
	}
}

func TestThrottledLarkEnvelopeKeepsHandoffAndDeliveryRetryable(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")
	t.Run("cli_rate_limit_envelopes_are_classified_and_private", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			script string
		}{
			{"code_99991400", `echo '{"code":99991400,"msg":"example-private"}'`},
			{"code_230429", `echo '{"code":230429,"msg":"example-private"}'`},
			{"code_230020", `echo '{"code":230020,"msg":"example-private"}'`},
			{"code_99991429", `echo '{"code":99991429,"msg":"example-private"}'`},
			{"string_99991400", `echo '{"code":"99991400","msg":"example-private"}'`},
			{"cli_rate_limit_type", `echo '{"ok":false,"error":{"type":"rate_limit","subtype":"rate_limited","message":"example-private"}}'`},
			{"cli_http_429", `echo '{"ok":false,"error":{"http_status":429,"message":"example-private"}}'`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				useCLIStub(t, tc.script)
				bot := newFeishuBot(nil, defaultExtConfig(), nil)
				_, err := bot.larkAPI(context.Background(), "GET", "/open-apis/im/v1/messages/om_demo", nil, nil)
				if !errors.Is(err, errLarkRateLimited) || errors.Is(err, errLarkRejected) {
					t.Fatalf("got err=%v, want errLarkRateLimited (not errLarkRejected)", err)
				}
				if strings.Contains(err.Error(), "example-private") {
					t.Fatalf("rate-limit error leaked CLI output: %v", err)
				}
				if got := classifyHandoffError(err); got != "rate_limited" {
					t.Fatalf("classifyHandoffError = %q, want rate_limited", got)
				}
			})
		}
	})

	t.Run("handoff_defers_and_recovers_after_throttled_lookup", func(t *testing.T) {
		cfg := defaultExtConfig()
		cfg.DataDir = t.TempDir()
		s, err := openOncallStore(cfg.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		writeTestDomainOwners(t, cfg.DataDir)

		b := newFeishuBot(s, cfg, nil)
		b.botOpenID = "ou_demo_bot"
		clock := time.Unix(1_700_000_000, 0)
		b.nowFn = func() time.Time { return clock }

		c, r := seedSentPendingHandoff(t, s, "oc_demo", "om_throttled_ho", clock.UnixMilli(), false)
		var lookupCalls, mentionCalls atomic.Int32
		b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
			switch {
			case m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/"):
				switch lookupCalls.Add(1) {
				case 1:
					return map[string]any{"code": float64(99991400), "msg": "request trigger frequency limit"}, nil
				case 2:
					return map[string]any{"code": float64(230429), "msg": "frequency limit"}, nil
				default:
					return fixtureMessage(path, "oc_demo", "omt_demo"), nil
				}
			case m == "GET" && strings.HasSuffix(path, "/members"):
				return map[string]any{"has_more": false, "items": []any{map[string]any{"member_id": "ou_demo_alice", "name": "甲乙"}}}, nil
			case m == "POST" && strings.Contains(path, "batch_get_id"):
				return map[string]any{"user_list": []any{}}, nil
			case m == "POST" && strField(data, "msg_type") == "text":
				mentionCalls.Add(1)
				return map[string]any{"message_id": "om_throttled_sent"}, nil
			default:
				return nil, fmt.Errorf("unexpected api %s %s", m, path)
			}
		}

		// First sweep hits 99991400: must defer (remain pending), NOT permanently skip.
		b.retryPendingDeliveries(context.Background())
		res1, err := b.deliveryResult(*c, r.ID)
		if err != nil || res1.HandoffStatus != "pending" || mentionCalls.Load() != 0 {
			t.Fatalf("99991400 lookup must defer handoff, got %+v err=%v mentions=%d", res1, err, mentionCalls.Load())
		}

		// Second sweep after backoff hits 230429: must still defer, NOT skip.
		clock = clock.Add(deliveryBackoff[0] + time.Second)
		b.retryPendingDeliveries(context.Background())
		res2, err := b.deliveryResult(*c, r.ID)
		if err != nil || res2.HandoffStatus != "pending" || mentionCalls.Load() != 0 {
			t.Fatalf("230429 lookup must defer handoff, got %+v err=%v mentions=%d", res2, err, mentionCalls.Load())
		}

		// Third sweep after backoff succeeds and delivers owner mention once.
		clock = clock.Add(deliveryBackoff[0] + time.Second)
		b.retryPendingDeliveries(context.Background())
		res3, err := b.deliveryResult(*c, r.ID)
		if err != nil || res3.HandoffStatus != "sent" || mentionCalls.Load() != 1 {
			t.Fatalf("handoff did not recover after throttling cleared: %+v err=%v mentions=%d", res3, err, mentionCalls.Load())
		}
	})

	t.Run("card_delivery_retries_after_throttled_lookup", func(t *testing.T) {
		b, c, r := deliveryFixture(t, "om_rate_target")
		clock := time.Unix(1_700_000_000, 0)
		b.nowFn = func() time.Time { return clock }

		var verifyCalls, patchCalls atomic.Int32
		b.customLarkAPI = func(_ context.Context, m, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			if m == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
				if verifyCalls.Add(1) == 1 {
					return map[string]any{"code": float64(99991400), "msg": "frequency limit"}, nil
				}
				return fixtureMessage(path, c.ChatID, c.ThreadID), nil
			}
			if m == "PATCH" {
				patchCalls.Add(1)
				return map[string]any{}, nil
			}
			return map[string]any{}, nil
		}

		res1, err := b.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID: r.ID, ReplyMarkdown: "限流恢复后应送达。",
		})
		if err != nil {
			t.Fatal(err)
		}
		if res1.DeliveryStatus != "pending" || res1.DeliveryError != "rate_limited" || patchCalls.Load() != 0 {
			t.Fatalf("throttled verifyDestination should stay pending with rate_limited, got %+v patches=%d", res1, patchCalls.Load())
		}
		clock = clock.Add(time.Minute)
		b.retryPendingDeliveries(context.Background())
		res2, err := b.deliveryResult(*c, r.ID)
		if err != nil || !res2.Delivered || res2.DeliveryStatus != "sent" || patchCalls.Load() != 1 {
			t.Fatalf("delivery did not recover after rate limit cleared: %+v err=%v patches=%d", res2, err, patchCalls.Load())
		}
	})
}

// TestHandoffOutboxStateMachine20Seeds verifies the handoff recovery state machine against
// a deterministic reference model across 20 seeds with anti-vacuity transition coverage (REVIEW.md:56-60).
func TestHandoffOutboxStateMachine20Seeds(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")
	type modelEntry struct {
		status       string // pending, skipped, uncertain, sent
		nextAt       int64
		verifyMode   int // 0=ok, 1=transient, 2=permanent, 3=rate_limited
		replyFail    bool
		blocked      bool
		corrupt      bool
		mentionSends int
	}

	coverage := map[string]int{
		"transient_defer":  0,
		"rate_limit_defer": 0,
		"backoff_skip":     0,
		"permanent_skip":   0,
		"blocked_skip":     0,
		"corrupt_skip":     0,
		"reply_uncertain":  0,
		"sent_ok":          0,
	}

	for seed := uint64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*7919+13))
		cfg := defaultExtConfig()
		cfg.DataDir = t.TempDir()
		s, err := openOncallStore(cfg.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		writeTestDomainOwners(t, cfg.DataDir)
		b := newFeishuBot(s, cfg, nil)
		b.botOpenID = "ou_demo_bot"
		clock := time.Unix(1_700_000_000, 0)
		b.nowFn = func() time.Time { return clock }

		const nItems = 5
		model := make(map[string]*modelEntry, nItems)
		runByMsg := make(map[string]string, nItems)
		msgByRun := make(map[string]string, nItems)
		caseByRun := make(map[string]*oncallCase, nItems)
		chatByRun := make(map[string]string, nItems)

		for i := range nItems {
			chatID := fmt.Sprintf("oc_sm_%d_%d", seed, i)
			msgID := fmt.Sprintf("om_sm_%d_%d", seed, i)
			corrupt := i == 0 && rng.IntN(2) == 0
			c, r := seedSentPendingHandoff(t, s, chatID, msgID, clock.Add(time.Duration(i)*time.Millisecond).UnixMilli(), corrupt)
			m := &modelEntry{
				status:     "pending",
				verifyMode: rng.IntN(4),
				replyFail:  rng.IntN(3) == 0,
				corrupt:    corrupt,
			}
			if !corrupt && rng.IntN(4) == 0 {
				m.blocked = true
				b.blockedChatIDs[chatID] = true
			}
			model[r.ID] = m
			runByMsg[msgID] = r.ID
			msgByRun[r.ID] = msgID
			caseByRun[r.ID] = c
			chatByRun[r.ID] = chatID
		}

		var mu sync.Mutex
		actualSends := map[string]int{}
		b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/"):
				msgID := filepath.Base(path)
				runID := runByMsg[msgID]
				m := model[runID]
				switch m.verifyMode {
				case 1:
					return nil, errLarkFailed
				case 2:
					return nil, errLarkRejected
				case 3:
					return map[string]any{"code": float64(99991400), "msg": "frequency limit"}, nil
				default:
					return fixtureMessage(path, chatByRun[runID], "omt_demo"), nil
				}
			case method == "GET" && strings.HasSuffix(path, "/members"):
				return map[string]any{"has_more": false, "items": []any{map[string]any{"member_id": "ou_demo_alice", "name": "甲乙"}}}, nil
			case method == "POST" && strings.Contains(path, "batch_get_id"):
				return map[string]any{"user_list": []any{}}, nil
			case method == "POST" && strField(data, "msg_type") == "text":
				// Extract message id from /open-apis/im/v1/messages/<msgID>/reply
				trimmed := strings.TrimPrefix(path, "/open-apis/im/v1/messages/")
				msgID := strings.TrimSuffix(trimmed, "/reply")
				runID := runByMsg[msgID]
				actualSends[runID]++
				if model[runID].replyFail {
					return nil, context.DeadlineExceeded
				}
				return map[string]any{"message_id": "om_ack_" + runID}, nil
			default:
				return nil, fmt.Errorf("unexpected api %s %s", method, path)
			}
		}

		for step := range 10 {
			// Mutate environment randomly: heal transient errors, advance clock, or block a chat.
			switch rng.IntN(4) {
			case 0:
				clock = clock.Add(5 * time.Second) // inside 15s backoff window
			case 1:
				clock = clock.Add(deliveryBackoff[0] + time.Second) // past backoff
			case 2:
				for _, m := range model {
					if m.verifyMode == 1 || m.verifyMode == 3 {
						m.verifyMode = 0
					}
				}
				clock = clock.Add(deliveryBackoff[0] + time.Second)
			case 3:
				for runID, m := range model {
					if m.status == "pending" && !m.blocked && rng.IntN(3) == 0 {
						m.blocked = true
						b.blockedChatIDs[chatByRun[runID]] = true
						break
					}
				}
			}

			// Compute reference model transition for this sweep.
			nowMs := clock.UnixMilli()
			for _, m := range model {
				if m.status != "pending" {
					continue
				}
				if m.nextAt > nowMs {
					coverage["backoff_skip"]++
					continue
				}
				switch {
				case m.corrupt:
					m.status = "skipped"
					coverage["corrupt_skip"]++
				case m.blocked:
					m.status = "skipped"
					coverage["blocked_skip"]++
				case m.verifyMode == 1:
					m.nextAt = nowMs + deliveryBackoff[0].Milliseconds()
					coverage["transient_defer"]++
				case m.verifyMode == 3:
					m.nextAt = nowMs + deliveryBackoff[0].Milliseconds()
					coverage["rate_limit_defer"]++
				case m.verifyMode == 2:
					m.status = "skipped"
					coverage["permanent_skip"]++
				default:
					m.mentionSends++
					if m.replyFail {
						m.status = "uncertain"
						coverage["reply_uncertain"]++
					} else {
						m.status = "sent"
						coverage["sent_ok"]++
					}
				}
			}

			b.retryPendingDeliveries(context.Background())

			for runID, want := range model {
				var gotStatus string
				if err := s.db.QueryRow("SELECT handoff_status FROM oncall_deliveries WHERE run_id=?", runID).Scan(&gotStatus); err != nil {
					t.Fatalf("seed=%d step=%d run=%s query err: %v", seed, step, runID, err)
				}
				if gotStatus != want.status {
					t.Fatalf("seed=%d step=%d run=%s status=%q, want %q (model=%+v)", seed, step, runID, gotStatus, want.status, want)
				}
				mu.Lock()
				gotSends := actualSends[runID]
				mu.Unlock()
				if gotSends != want.mentionSends || gotSends > 1 {
					t.Fatalf("seed=%d step=%d run=%s sends=%d, want %d (at-most-once violated)", seed, step, runID, gotSends, want.mentionSends)
				}
			}
		}
		_ = s.Close()
	}

	for name, count := range coverage {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised across 20 seeds", name)
		}
	}
}

// TestIntakeRecoveryStateMachine20Seeds verifies the intake_pending recovery state machine
// against a deterministic reference model across 20 seeds with anti-vacuity coverage (REVIEW.md:56-60).
func TestIntakeRecoveryStateMachine20Seeds(t *testing.T) {
	coverage := map[string]int{
		"done_cleanup":             0,
		"confirmed_blocked_commit": 0,
		"unconfirmed_blocked_drop": 0,
		"corrupt_json_drop":        0,
		"orphan_key_drop":          0,
		"pending_job_resume":       0,
		"transient_job_retry":      0,
	}

	for seed := uint64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewPCG(seed+100, seed*3571+17))
		b := routingBot(t)
		sender := &intakeSender{}
		b.sender = sender
		clock := time.Unix(1_700_100_000, 0)
		b.nowFn = func() time.Time { return clock }

		// Seed >16 poisoned rows to also verify non-starvation of valid pending jobs behind them.
		// 1. Stale rows already in processed_events (done == true).
		for i := range 5 {
			key := fmt.Sprintf("event:msg:om_done_%d_%d", seed, i)
			if _, err := b.store.db.Exec("INSERT INTO processed_events(event_key,created_at) VALUES(?,?)", key, clock.UnixMilli()); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(intakeRecord{ChatID: "oc_demo"})
			if _, err := b.store.db.Exec("INSERT INTO intake_pending(event_key,payload,retry_at) VALUES(?,?,0)", key, string(raw)); err != nil {
				t.Fatal(err)
			}
			coverage["done_cleanup"]++
		}
		// 2. Corrupt JSON payload rows.
		for i := range 4 {
			key := fmt.Sprintf("event:msg:om_badjson_%d_%d", seed, i)
			if _, err := b.store.db.Exec("INSERT INTO intake_pending(event_key,payload,retry_at) VALUES(?, '{broken', 0)", key); err != nil {
				t.Fatal(err)
			}
			coverage["corrupt_json_drop"]++
		}
		// 3. Unknown orphan key rows.
		for i := range 4 {
			key := fmt.Sprintf("orphan:key:%d:%d", seed, i)
			raw, _ := json.Marshal(intakeRecord{ChatID: "oc_demo"})
			if _, err := b.store.db.Exec("INSERT INTO intake_pending(event_key,payload,retry_at) VALUES(?,?,0)", key, string(raw)); err != nil {
				t.Fatal(err)
			}
			coverage["orphan_key_drop"]++
		}
		// 4. Unconfirmed blocked-chat rows.
		blockedChat := fmt.Sprintf("oc_blk_%d", seed)
		b.blockedChatIDs[blockedChat] = true
		for i := range 4 {
			key := fmt.Sprintf("event:msg:om_blk_%d_%d", seed, i)
			raw, _ := json.Marshal(intakeRecord{ChatID: blockedChat})
			if _, err := b.store.db.Exec("INSERT INTO intake_pending(event_key,payload,retry_at) VALUES(?,?,0)", key, string(raw)); err != nil {
				t.Fatal(err)
			}
			coverage["unconfirmed_blocked_drop"]++
		}

		// 5. Confirmed dispatch whose chat was LATER blocked: bookkeeping must still commit!
		confChat := fmt.Sprintf("oc_conf_blk_%d", seed)
		cConf, err := b.store.CreateCase(createCaseInput{ChatID: confChat, RootMessageID: "om_conf_1", Title: "confirmed"})
		if err != nil {
			t.Fatal(err)
		}
		rConf, err := b.store.CreateRun(createRunInput{CaseID: cConf.ID, TriggerMessageID: "om_conf_1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.store.CreatePersonaJob(createPersonaJobInput{CaseID: cConf.ID, RunID: rConf.ID, ChatID: confChat, Status: "pending"}); err != nil {
			t.Fatal(err)
		}
		confKey := fmt.Sprintf("dispatch:msg:om_conf_%d", seed)
		rawConf, _ := json.Marshal(intakeRecord{Confirmed: true, ChatID: confChat, CaseID: cConf.ID, RunID: rConf.ID})
		if _, err := b.store.db.Exec("INSERT INTO intake_pending(event_key,payload,retry_at) VALUES(?,?,0)", confKey, string(rawConf)); err != nil {
			t.Fatal(err)
		}
		b.blockedChatIDs[confChat] = true
		coverage["confirmed_blocked_commit"]++

		// 6. Real pending dispatch job behind all 18 poisoned rows.
		cJob, err := b.store.CreateCase(createCaseInput{ChatID: "oc_demo", RootMessageID: "om_job_1", Title: "pending job"})
		if err != nil {
			t.Fatal(err)
		}
		rJob, err := b.store.CreateRun(createRunInput{CaseID: cJob.ID, TriggerMessageID: "om_job_1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.store.CreatePersonaJob(createPersonaJobInput{CaseID: cJob.ID, RunID: rJob.ID, ChatID: "oc_demo", Status: "pending"}); err != nil {
			t.Fatal(err)
		}
		jobKey := fmt.Sprintf("dispatch:msg:om_job_%d", seed)
		rawJob, _ := json.Marshal(intakeRecord{ChatID: "oc_demo", CaseID: cJob.ID, RunID: rJob.ID})
		if _, err := b.store.db.Exec("INSERT INTO intake_pending(event_key,payload,retry_at) VALUES(?,?,0)", jobKey, string(rawJob)); err != nil {
			t.Fatal(err)
		}

		// Randomly fail sender on first sweep for half the seeds to test retry backoff via b.now().
		failFirst := rng.IntN(2) == 0
		if failFirst {
			sender.fail.Store(true)
			coverage["transient_job_retry"]++
		}

		// Sweep twice to drain >16 batch rows.
		b.retryPendingIntake(context.Background())
		b.retryPendingIntake(context.Background())

		if failFirst {
			sender.fail.Store(false)
			// Advance clock past 30s retry_at and sweep concurrently with another goroutine under -race.
			clock = clock.Add(35 * time.Second)
			var wg sync.WaitGroup
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					b.retryPendingIntake(context.Background())
				}()
			}
			wg.Wait()
		}
		coverage["pending_job_resume"]++

		// Invariants:
		// 1. intake_pending is completely drained (0 zombie rows).
		var remaining int
		if err := b.store.db.QueryRow("SELECT COUNT(*) FROM intake_pending").Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("seed=%d: intake_pending leaked %d zombie rows (err=%v)", seed, remaining, err)
		}
		// 2. Confirmed blocked-chat job finished bookkeeping without resending.
		doneConf, _, err := b.store.intakeStatus(confKey)
		if err != nil || !doneConf {
			t.Fatalf("seed=%d: confirmed blocked-chat receipt did not commit: done=%v err=%v", seed, doneConf, err)
		}
		jConf, err := b.store.GetPersonaJobByRun(rConf.ID)
		if err != nil || jConf == nil || jConf.Status != "dispatched" {
			t.Fatalf("seed=%d: confirmed blocked-chat job stayed %+v err=%v", seed, jConf, err)
		}
		// 3. Unconfirmed blocked-chat rows were NOT added to processed_events.
		if doneBlk, _, err := b.store.intakeStatus(fmt.Sprintf("event:msg:om_blk_%d_0", seed)); err != nil || doneBlk {
			t.Fatalf("seed=%d: unconfirmed blocked row wrongly marked processed", seed)
		}
		// 4. Valid pending job behind the 18 poisoned rows was delivered exactly once.
		jValid, err := b.store.GetPersonaJobByRun(rJob.ID)
		if err != nil || jValid == nil || jValid.Status != "dispatched" {
			t.Fatalf("seed=%d: pending job starved or failed: %+v err=%v", seed, jValid, err)
		}
		if sender.count() != 1 {
			t.Fatalf("seed=%d: expected exactly 1 delivered intake event, got %d", seed, sender.count())
		}
	}

	for name, count := range coverage {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: intake transition %q was never exercised", name)
		}
	}
}

func TestMCPDoPanicUnblocksWaitersAndPreCanceledFailsClosed(t *testing.T) {
	store, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := defaultExtConfig()
	cfg.MentionPolicyPath = filepath.Join(t.TempDir(), "policy.json")
	bot := newFeishuBot(store, cfg, nil)
	app := newExtensionApp("test")
	app.bot = bot
	app.store = store
	app.cfg = cfg
	app.policyLoader = newMentionPolicyLoader(cfg.MentionPolicyPath)

	// 1. Pre-canceled context must fail closed without mutating policy file on disk.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = app.mcpDo(canceledCtx, wire.MCPToolDoParams{
		Contribution: "feishuoncall_policy_update",
		RequestID:    "req_pre_canceled",
		Args:         wire.MCPToolArguments(`{"add_blocked_chats":[{"id":"oc_should_not_persist"}]}`),
	})
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("expected canceled error, got %v", err)
	}
	if _, statErr := os.Stat(cfg.MentionPolicyPath); !os.IsNotExist(statErr) {
		t.Fatalf("pre-canceled mcpDo mutated policy file on disk")
	}

	// 2. Panic inside mcpDoOnce must recover, unblock concurrent waiters, clean inflightRequests, and allow retry.
	entered := make(chan struct{})
	release := make(chan struct{})
	var shouldPanic atomic.Bool
	shouldPanic.Store(true)
	bot.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		switch {
		case method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/chats/"):
			return map[string]any{"name": "Demo", "chat_mode": "group"}, nil
		case method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/"):
			return fixtureMessage(path, "oc_demo", ""), nil
		case method == "POST":
			if shouldPanic.Load() {
				close(entered)
				<-release
				panic("simulated handler crash")
			}
			return map[string]any{"message_id": "om_recovered_reply"}, nil
		default:
			return map[string]any{}, nil
		}
	}

	req := wire.MCPToolDoParams{
		Contribution: "feishuoncall_reply",
		RequestID:    "req_panic_recovery",
		Args:         wire.MCPToolArguments(`{"chat_id":"oc_demo","text":"hello","reply_to_message_id":"om_t1"}`),
	}
	errCh := make(chan error, 2)
	go func() {
		_, callErr := app.mcpDo(context.Background(), req)
		errCh <- callErr
	}()
	<-entered

	waiterReady := make(chan struct{})
	go func() {
		close(waiterReady)
		_, callErr := app.mcpDo(context.Background(), req)
		errCh <- callErr
	}()
	<-waiterReady
	// Wait until waiter has observed the in-flight entry (still 1 entry in inflightRequests), then trigger panic.
	close(release)

	for range 2 {
		select {
		case gotErr := <-errCh:
			if gotErr == nil {
				t.Fatal("expected error from panicked mcpDo")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("waiter deadlocked after panic in mcpDoOnce")
		}
	}

	app.mu.Lock()
	inflightLen := len(app.inflightRequests)
	app.mu.Unlock()
	if inflightLen != 0 {
		t.Fatalf("inflightRequests leaked after panic: len=%d", inflightLen)
	}

	// Retry with the same RequestID must now succeed cleanly.
	shouldPanic.Store(false)
	res, err := app.mcpDo(context.Background(), req)
	if err != nil || !strings.Contains(res.Text, "om_recovered_reply") {
		t.Fatalf("retry after recovered panic failed: res=%+v err=%v", res, err)
	}
}

func TestMCPDoConcurrentOutcomeProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nCallers := rapid.IntRange(2, 6).Draw(rt, "nCallers")
		// 0=ok, 1=error, 2=panic
		mode := rapid.IntRange(0, 2).Draw(rt, "mode")

		store, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
		if err != nil {
			rt.Fatal(err)
		}
		defer store.Close()

		cfg := defaultExtConfig()
		bot := newFeishuBot(store, cfg, nil)
		var postCalls atomic.Int32
		bot.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			switch {
			case method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/chats/"):
				return map[string]any{"name": "Demo", "chat_mode": "group"}, nil
			case method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/"):
				return fixtureMessage(path, "oc_demo", ""), nil
			case method == "POST":
				postCalls.Add(1)
				switch mode {
				case 1:
					return nil, errLarkFailed
				case 2:
					panic("rapid boom")
				default:
					return map[string]any{"message_id": "om_rapid_ok"}, nil
				}
			default:
				return map[string]any{}, nil
			}
		}

		app := newExtensionApp("test")
		app.bot = bot
		app.store = store
		app.cfg = cfg

		req := wire.MCPToolDoParams{
			Contribution: "feishuoncall_reply",
			RequestID:    "req_prop_same",
			Args:         wire.MCPToolArguments(`{"chat_id":"oc_demo","text":"prop","reply_to_message_id":"om_t1"}`),
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, nCallers)
		texts := make([]string, nCallers)
		for i := range nCallers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				res, callErr := app.mcpDo(context.Background(), req)
				errs[idx] = callErr
				texts[idx] = res.Text
			}(i)
		}
		close(start)
		wg.Wait()

		app.mu.Lock()
		inflightLen := len(app.inflightRequests)
		_, cached := app.doneRequestIDs["req_prop_same"]
		app.mu.Unlock()
		if inflightLen != 0 {
			rt.Fatalf("inflightRequests leaked: %d", inflightLen)
		}
		if mode == 0 {
			if postCalls.Load() != 1 || !cached {
				rt.Fatalf("expected 1 POST and cached result, posts=%d cached=%v", postCalls.Load(), cached)
			}
			for i := range nCallers {
				if errs[i] != nil || texts[i] != texts[0] {
					rt.Fatalf("caller %d mismatch: err=%v text=%q", i, errs[i], texts[i])
				}
			}
		} else {
			if cached {
				rt.Fatal("failed/panicked call must not be cached in doneRequestIDs")
			}
			for i := range nCallers {
				if errs[i] == nil {
					rt.Fatalf("caller %d got nil error in failure mode %d", i, mode)
				}
			}
		}
	})
}

func TestBotStopCancelsJoinTimersAndLanePanicRecovers(t *testing.T) {
	b := routingBot(t)
	b.cfg.JoinDebounceMS = 60_000
	var writes atomic.Int32
	b.customLarkAPI = func(_ context.Context, method, _ string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method != "GET" {
			writes.Add(1)
		}
		return map[string]any{"message_id": "om_welcome"}, nil
	}

	minute := b.now().Unix() / 60
	if err := b.handleBotAddedEvent(context.Background(), map[string]any{"chat_id": "oc_demo", "name": "Demo"}, minute); err != nil {
		t.Fatal(err)
	}
	dedupeKey := fmt.Sprintf("bot_added:oc_demo:%d", minute)
	if unlock := b.store.lockIntake(context.Background(), dedupeKey, false); unlock != nil {
		unlock()
		t.Fatal("expected dedupeKey to be held while join debounce timer is pending")
	}

	b.Stop()

	// Stop must immediately cancel the timer, release the intake lock, and prevent welcome sends.
	unlock := b.store.lockIntake(context.Background(), dedupeKey, false)
	if unlock == nil {
		t.Fatal("Stop() failed to release pending join timer intake lock")
	}
	unlock()
	if writes.Load() != 0 {
		t.Fatalf("stopped bot sent %d writes", writes.Load())
	}

	// Enqueue on a shutdown bot must release unlock immediately without running.
	var shutdownUnlocked, shutdownRan atomic.Bool
	b.enqueue("chat:oc_demo", func() { shutdownUnlocked.Store(true) }, func() { shutdownRan.Store(true) })
	if !shutdownUnlocked.Load() || shutdownRan.Load() {
		t.Fatalf("shutdown enqueue invariant violated: unlocked=%v ran=%v", shutdownUnlocked.Load(), shutdownRan.Load())
	}

	// Lane panic recovery: start fresh bot, enqueue a panicking job followed by a normal job on the same lane.
	b2 := routingBot(t)
	var firstUnlocked atomic.Bool
	secondDone := make(chan struct{})
	b2.enqueue("chat:oc_panic", func() { firstUnlocked.Store(true) }, func() {
		panic("simulated lane handler panic")
	})
	b2.enqueue("chat:oc_panic", func() {}, func() {
		close(secondDone)
	})
	select {
	case <-secondDone:
	case <-time.After(3 * time.Second):
		t.Fatal("subsequent job on same lane starved after worker panic")
	}
	if !firstUnlocked.Load() {
		t.Fatal("panicking lane job did not release its unlock callback")
	}
}

func TestPollAlertsBoundsCyclesPagesAndContext(t *testing.T) {
	b := monitoringBot(t)

	// 1. Pre-canceled context returns immediately without API calls.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	var calls atomic.Int32
	b.customLarkAPI = func(_ context.Context, _, _ string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		calls.Add(1)
		return map[string]any{"items": []any{}}, nil
	}
	if err := b.pollAlerts(canceledCtx, "oc_demo", 1, 2); !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatalf("pre-canceled pollAlerts: err=%v calls=%d", err, calls.Load())
	}

	// 2. Two-token pagination cycle (t1 -> t2 -> t1) must terminate with an error.
	calls.Store(0)
	b.customLarkAPI = func(_ context.Context, _, _ string, params map[string]string, _ map[string]any) (map[string]any, error) {
		calls.Add(1)
		next := "t1"
		if params["page_token"] == "t1" {
			next = "t2"
		}
		return map[string]any{"items": []any{}, "has_more": true, "page_token": next}, nil
	}
	if err := b.pollAlerts(context.Background(), "oc_demo", 1, 2); err == nil || calls.Load() > 3 {
		t.Fatalf("expected cycle detection error within 3 calls, got err=%v calls=%d", err, calls.Load())
	}

	// 3. Unbounded distinct tokens with no timestamped items must stop at maxAlertHistoryPages with an error.
	calls.Store(0)
	b.customLarkAPI = func(_ context.Context, _, _ string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		n := calls.Add(1)
		return map[string]any{"items": []any{}, "has_more": true, "page_token": fmt.Sprintf("tok_%d", n)}, nil
	}
	if err := b.pollAlerts(context.Background(), "oc_demo", 1, 2); err == nil || calls.Load() != maxAlertHistoryPages {
		t.Fatalf("expected page limit error at %d calls, got err=%v calls=%d", maxAlertHistoryPages, err, calls.Load())
	}
}

func TestPollAlertsBacklogAdvancesCheckpointAndEscalates(t *testing.T) {
	b := monitoringBot(t)
	b.cfg.AlertPriorityAuto = true
	b.cfg.WarningDuration = 10 // 10 minutes
	b.cfg.WarningCount = 0
	const baseSec int64 = 1_700_000_000
	b.createdAt = time.Unix(baseSec, 0)
	ev := b.sender.(*fakeEventSender)

	// Build a 25-page (1,250-message) ascending history backlog spanning [baseSec, baseSec+624].
	// - Page 2 (idx 100, t=+50s): P1 alert evt-early -> must escalate on Tick 1.
	// - Page 3 (idx 150, t=+75s): WARNING alert evt-warn -> must NOT falsely escalate on Tick 1
	//   because Tick 1's observed horizon is t=+499s (< 600s WarningDuration), and it recovers on Page 22!
	// - Page 22 (idx 1100, t=+550s): recovery card for evt-warn -> suppresses WARNING on Tick 2.
	// - Page 24 (idx 1200, t=+600s): P1 alert evt-late -> must escalate on Tick 2 once backlog drains!
	const totalMsgs = 25 * 50
	allItems := make([]map[string]any, 0, totalMsgs)
	for i := range totalMsgs {
		tsSec := baseSec + int64(i/2)
		tsMs := tsSec*1000 + int64(i%2)*500
		var item map[string]any
		switch i {
		case 100:
			item = historyCard("om_early_p1", `{"incident_id":"evt-early","severity":"P1","title":"上游超时"}`)
		case 150:
			item = historyCard("om_warn_fire", `{"incident_id":"evt-warn","severity":"WARNING","title":"短暂抖动"}`)
		case 1100:
			item = historyCard("om_warn_rec", `{"incident_id":"evt-warn","status":"recovered","title":"已恢复"}`)
		case 1200:
			item = historyCard("om_late_p1", `{"incident_id":"evt-late","severity":"P1","title":"下游异常"}`)
		default:
			item = map[string]any{
				"message_id": fmt.Sprintf("om_chat_%d", i),
				"chat_id":    "oc_demo",
				"msg_type":   "text",
				"sender":     map[string]any{"id": "ou_human", "sender_type": "user"},
				"body":       map[string]any{"content": `{"text":"chat"}`},
			}
		}
		item["create_time"] = strconv.FormatInt(tsMs, 10)
		allItems = append(allItems, item)
	}

	var apiCalls atomic.Int32
	b.customLarkAPI = func(_ context.Context, method, path string, params map[string]string, _ map[string]any) (map[string]any, error) {
		if method != "GET" || path != "/open-apis/im/v1/messages" {
			return nil, fmt.Errorf("unexpected %s %s", method, path)
		}
		apiCalls.Add(1)
		startSec, _ := strconv.ParseInt(params["start_time"], 10, 64)
		endSec, _ := strconv.ParseInt(params["end_time"], 10, 64)
		var matched []any
		for _, item := range allItems {
			ms, _ := strconv.ParseInt(strField(item, "create_time"), 10, 64)
			sec := ms / 1000
			if sec >= startSec && sec <= endSec {
				matched = append(matched, item)
			}
		}
		offset := 0
		if tok := params["page_token"]; tok != "" {
			offset, _ = strconv.Atoi(strings.TrimPrefix(tok, "off_"))
		}
		endIdx := offset + 50
		hasMore := true
		if endIdx >= len(matched) {
			endIdx = len(matched)
			hasMore = false
		}
		resp := map[string]any{"items": matched[offset:endIdx], "has_more": hasMore}
		if hasMore {
			resp["page_token"] = fmt.Sprintf("off_%d", endIdx)
		}
		return resp, nil
	}

	since := map[string]int64{"oc_demo": baseSec}

	// Tick 1 at baseSec+900 (> 10min after evt-warn): must cap at 20 pages, advance since["oc_demo"],
	// escalate evt-early immediately, and NOT prematurely escalate evt-warn.
	b.pollAlertGroupsTick(context.Background(), since, baseSec+900)
	if apiCalls.Load() != maxAlertHistoryPages {
		t.Fatalf("tick 1 calls = %d, want %d", apiCalls.Load(), maxAlertHistoryPages)
	}
	if since["oc_demo"] <= baseSec || since["oc_demo"] >= baseSec+900 {
		t.Fatalf("tick 1 failed to advance checkpoint safely: got %d (base=%d)", since["oc_demo"], baseSec)
	}
	if len(ev.events) != 1 || !strings.Contains(ev.events[0].Body, "evt-early") {
		t.Fatalf("tick 1 events = %+v, want only evt-early", ev.events)
	}

	// Tick 2 at baseSec+960: resumes from advanced checkpoint, ingests pages 20..24 (including evt-warn recovery
	// and evt-late), escalates evt-late, keeps evt-warn unnotified, and advances checkpoint to now-5.
	b.pollAlertGroupsTick(context.Background(), since, baseSec+960)
	if since["oc_demo"] != baseSec+960-5 {
		t.Fatalf("tick 2 checkpoint = %d, want %d", since["oc_demo"], baseSec+960-5)
	}
	if len(ev.events) != 2 || !strings.Contains(ev.events[1].Body, "evt-late") {
		t.Fatalf("tick 2 events = %+v, want [evt-early, evt-late]", ev.events)
	}
	warnTopic, err := b.store.AlertByID("oc_demo", "evt-warn")
	if err != nil || warnTopic == nil || warnTopic.Status != "recovered" || warnTopic.Notified {
		t.Fatalf("evt-warn should be recovered and unnotified, got %+v err=%v", warnTopic, err)
	}

	// Single-second burst (>1,000 messages all in second start): checkpoint must still strictly advance
	// to start+1 when start < end so watchGroups never stalls on a congested second.
	burstBot := monitoringBot(t)
	burstBot.createdAt = time.Unix(baseSec, 0)
	burstBot.customLarkAPI = func(_ context.Context, _, _ string, params map[string]string, _ map[string]any) (map[string]any, error) {
		n := 0
		if tok := params["page_token"]; tok != "" {
			n, _ = strconv.Atoi(strings.TrimPrefix(tok, "p_"))
		}
		return map[string]any{
			"items": []any{map[string]any{
				"message_id":  fmt.Sprintf("om_burst_%d", n),
				"chat_id":     "oc_demo",
				"msg_type":    "text",
				"create_time": strconv.FormatInt(baseSec*1000+int64(n), 10),
			}},
			"has_more":   true,
			"page_token": fmt.Sprintf("p_%d", n+1),
		}, nil
	}
	nextStart, truncated, err := burstBot.pollAlertsWindow(context.Background(), "oc_demo", baseSec, baseSec+60)
	if err != nil || !truncated || nextStart != baseSec+1 {
		t.Fatalf("same-second burst: nextStart=%d truncated=%v err=%v, want %d/true/nil", nextStart, truncated, err, baseSec+1)
	}
}

// TestAlertHistoryBacklogStateMachine20Seeds verifies multi-tick history polling,
// backlog truncation checkpoint progression, and cursor error handling against a
// deterministic reference model across 20 seeds with anti-vacuity coverage (REVIEW.md:56-60).
func TestAlertHistoryBacklogStateMachine20Seeds(t *testing.T) {
	coverage := map[string]int{
		"normal_poll":        0,
		"multi_sec_truncate": 0,
		"same_sec_truncate":  0,
		"cursor_cycle_err":   0,
		"empty_cap_err":      0,
		"p1_notified":        0,
		"recovery_kept":      0,
	}

	const pageSize = 50
	for seed := uint64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewPCG(seed+500, seed*6151+29))
		b := monitoringBot(t)
		b.cfg.AlertPriorityAuto = true
		b.cfg.WarningDuration = 10
		b.cfg.WarningCount = 0
		baseSec := int64(1_700_200_000) + int64(seed)*10_000
		b.createdAt = time.Unix(baseSec, 0)
		ev := b.sender.(*fakeEventSender)

		type histMsg struct {
			sec      int64
			ms       int64
			item     map[string]any
			incident string
			kind     string // "chat", "p1", "warn", "recover"
		}
		var history []histMsg
		nextMsgID := 0
		appendMsg := func(sec, msOffset int64, kind, incident string) {
			nextMsgID++
			id := fmt.Sprintf("om_s%d_%d", seed, nextMsgID)
			var item map[string]any
			switch kind {
			case "p1":
				item = historyCard(id, fmt.Sprintf(`{"incident_id":%q,"severity":"P1","title":"故障"}`, incident))
			case "warn":
				item = historyCard(id, fmt.Sprintf(`{"incident_id":%q,"severity":"WARNING","title":"抖动"}`, incident))
			case "recover":
				item = historyCard(id, fmt.Sprintf(`{"incident_id":%q,"status":"recovered","title":"已恢复"}`, incident))
			default:
				item = map[string]any{
					"message_id": id,
					"chat_id":    "oc_demo",
					"msg_type":   "text",
					"sender":     map[string]any{"id": "ou_u", "sender_type": "user"},
					"body":       map[string]any{"content": `{"text":"msg"}`},
				}
			}
			ms := sec*1000 + msOffset
			item["create_time"] = strconv.FormatInt(ms, 10)
			history = append(history, histMsg{sec: sec, ms: ms, item: item, incident: incident, kind: kind})
		}

		faultMode := 0 // 0=normal, 1=cycle, 2=empty_cap
		var pageCalls atomic.Int32
		b.customLarkAPI = func(_ context.Context, _, _ string, params map[string]string, _ map[string]any) (map[string]any, error) {
			n := pageCalls.Add(1)
			switch faultMode {
			case 1:
				tok := "c1"
				if params["page_token"] == "c1" {
					tok = "c2"
				}
				return map[string]any{"items": []any{}, "has_more": true, "page_token": tok}, nil
			case 2:
				return map[string]any{"items": []any{}, "has_more": true, "page_token": fmt.Sprintf("empty_%d", n)}, nil
			}
			startSec, _ := strconv.ParseInt(params["start_time"], 10, 64)
			endSec, _ := strconv.ParseInt(params["end_time"], 10, 64)
			var matched []any
			for _, h := range history {
				if h.sec >= startSec && h.sec <= endSec {
					matched = append(matched, h.item)
				}
			}
			offset := 0
			if tok := params["page_token"]; tok != "" {
				offset, _ = strconv.Atoi(strings.TrimPrefix(tok, "off_"))
			}
			endIdx := offset + pageSize
			hasMore := true
			if endIdx >= len(matched) {
				endIdx = len(matched)
				hasMore = false
			}
			resp := map[string]any{"items": matched[offset:endIdx], "has_more": hasMore}
			if hasMore {
				resp["page_token"] = fmt.Sprintf("off_%d", endIdx)
			}
			return resp, nil
		}

		since := map[string]int64{"oc_demo": baseSec}
		nowSec := baseSec
		expectedP1 := map[string]bool{}
		recoveredWarn := map[string]bool{}

		for tick := range 6 {
			nowSec += 60
			faultMode = 0
			prevSince := since["oc_demo"]
			pageCalls.Store(0)

			// Inject deterministic mix of scenarios across seeds & ticks.
			scenario := (int(seed) + tick) % 5
			if rng.IntN(4) == 0 && tick > 0 {
				scenario = rng.IntN(5)
			}
			switch scenario {
			case 0: // Normal small tick with a P1 alert.
				inc := fmt.Sprintf("p1-%d-%d", seed, tick)
				appendMsg(nowSec-10, 100, "p1", inc)
				expectedP1[inc] = true
			case 1: // >20-page multi-second backlog with a WARNING that recovers after page 20 + late P1.
				wInc := fmt.Sprintf("warn-%d-%d", seed, tick)
				pInc := fmt.Sprintf("p1-late-%d-%d", seed, tick)
				baseSpan := prevSince
				if nowSec-baseSpan < 30 {
					nowSec = baseSpan + 60
				}
				for i := range maxAlertHistoryPages*pageSize + 120 {
					sec := baseSpan + int64(i/40)
					if sec > nowSec {
						sec = nowSec
					}
					switch i {
					case 10:
						appendMsg(sec, int64(i%40), "warn", wInc)
					case maxAlertHistoryPages*pageSize + 20:
						appendMsg(sec, int64(i%40), "recover", wInc)
						recoveredWarn[wInc] = true
					case maxAlertHistoryPages*pageSize + 60:
						appendMsg(sec, int64(i%40), "p1", pInc)
						expectedP1[pInc] = true
					default:
						appendMsg(sec, int64(i%40), "chat", "")
					}
				}
			case 2: // >20-page burst all inside second prevSince.
				burstSec := prevSince
				for i := range maxAlertHistoryPages*pageSize + 5 {
					appendMsg(burstSec, int64(i%1000), "chat", "")
				}
			case 3: // Cyclic cursor fault: checkpoint must stay unchanged.
				faultMode = 1
			case 4: // Empty infinite-page fault: checkpoint must stay unchanged.
				faultMode = 2
			}

			// Compute expected checkpoint from the same slice of history visible in [prevSince, nowSec].
			var visible []histMsg
			if faultMode == 0 {
				for _, h := range history {
					if h.sec >= prevSince && h.sec <= nowSec {
						visible = append(visible, h)
					}
				}
			}

			b.pollAlertGroupsTick(context.Background(), since, nowSec)

			switch faultMode {
			case 1:
				if since["oc_demo"] != prevSince || pageCalls.Load() > 3 {
					t.Fatalf("seed=%d tick=%d cycle fault: since=%d want %d calls=%d", seed, tick, since["oc_demo"], prevSince, pageCalls.Load())
				}
				coverage["cursor_cycle_err"]++
			case 2:
				if since["oc_demo"] != prevSince || pageCalls.Load() != maxAlertHistoryPages {
					t.Fatalf("seed=%d tick=%d empty cap fault: since=%d want %d calls=%d", seed, tick, since["oc_demo"], prevSince, pageCalls.Load())
				}
				coverage["empty_cap_err"]++
			default:
				if pageCalls.Load() > maxAlertHistoryPages {
					t.Fatalf("seed=%d tick=%d exceeded maxAlertHistoryPages: %d", seed, tick, pageCalls.Load())
				}
				if len(visible) > maxAlertHistoryPages*pageSize {
					var maxSec int64
					for _, h := range visible[:maxAlertHistoryPages*pageSize] {
						if h.sec > maxSec {
							maxSec = h.sec
						}
					}
					if maxSec > nowSec {
						maxSec = nowSec
					}
					wantSince := maxSec
					if maxSec <= prevSince {
						wantSince = prevSince + 1
						if wantSince > nowSec {
							wantSince = nowSec
						}
						coverage["same_sec_truncate"]++
					} else {
						coverage["multi_sec_truncate"]++
					}
					if since["oc_demo"] != wantSince {
						t.Fatalf("seed=%d tick=%d truncated since=%d, want %d (prev=%d now=%d)", seed, tick, since["oc_demo"], wantSince, prevSince, nowSec)
					}
				} else {
					if since["oc_demo"] != nowSec-5 {
						t.Fatalf("seed=%d tick=%d normal since=%d, want %d", seed, tick, since["oc_demo"], nowSec-5)
					}
					coverage["normal_poll"]++
				}
			}
		}

		// Drain any remaining backlog with clean ticks and verify every P1 alert was eventually notified
		// and every recovered WARNING stayed recovered.
		faultMode = 0
		for drain := range 10 {
			nowSec += 60
			b.pollAlertGroupsTick(context.Background(), since, nowSec)
			if since["oc_demo"] == nowSec-5 {
				break
			}
			if drain == 9 {
				t.Fatalf("seed=%d backlog failed to drain within 10 ticks: since=%d now=%d", seed, since["oc_demo"], nowSec)
			}
		}
		notifiedBodies := strings.Builder{}
		for _, e := range ev.events {
			notifiedBodies.WriteString(e.Body)
			notifiedBodies.WriteByte('\n')
		}
		allNotified := notifiedBodies.String()
		for inc := range expectedP1 {
			if !strings.Contains(allNotified, inc) {
				t.Fatalf("seed=%d P1 alert %q was never notified after backlog drained", seed, inc)
			}
			coverage["p1_notified"]++
		}
		for inc := range recoveredWarn {
			topic, err := b.store.AlertByID("oc_demo", inc)
			if err != nil || topic == nil || topic.Status != "recovered" {
				t.Fatalf("seed=%d WARNING %q not recovered: %+v err=%v", seed, inc, topic, err)
			}
			coverage["recovery_kept"]++
		}
	}

	for name, count := range coverage {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised across 20 seeds", name)
		}
	}
}

func TestProgressSyncerSuspectEscalationNotDelayedAndTimeoutFailureUnstamped(t *testing.T) {
	b := routingBot(t)
	b.brainDir = t.TempDir()
	ctx := context.Background()
	skip := true

	disp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID: "oc_demo", MessageID: "om_suspect_fast", Text: "suspect escalation test", SkipPersonaEvent: &skip,
	})
	if err != nil {
		t.Fatal(err)
	}
	const convID = "conv-suspect-fast"
	if _, err := b.BindPersonaSession(disp.CaseID, bindSessionInput{
		RunID: disp.RunID, PersonaSessionID: "agy-" + convID, AgyConversationID: convID,
	}); err != nil {
		t.Fatal(err)
	}
	run, _ := b.store.GetRun(disp.RunID)
	ts := time.UnixMilli(run.StartedAt).Add(5 * time.Second).UTC()
	writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl",
		makeJSONLine(t, map[string]any{
			"type":       "PLANNER_RESPONSE",
			"status":     "DONE",
			"created_at": ts.Format(time.RFC3339),
			"content":    fmt.Sprintf("初步结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"慢查询\",\"root_cause\":\"索引缺失\"}</ONCALL_META>", disp.RunID),
		}),
	)

	// Simulate 2 failures then success on ready notification so ReadyNotifyAttempts == 3.
	flaky := &flakyEventSender{failLeft: 2, failErr: errors.New("offline")}
	syncer := newProgressSyncer(b.cfg, b.store, b, flaky)
	syncer.brainDir = b.brainDir
	now := ts.Add(2 * time.Second)
	syncer.nowFn = func() time.Time { return now }

	_ = syncer.pollOnce(ctx)
	now = now.Add(5 * time.Second)
	_ = syncer.pollOnce(ctx)
	now = now.Add(9 * time.Second)
	_ = syncer.pollOnce(ctx)
	if len(flaky.snapshot()) != 1 {
		t.Fatalf("expected 1 ready notification, got %d", len(flaky.snapshot()))
	}

	// 1 second later, worker alters report hash -> escalates to suspect.
	// Suspect alert must fire IMMEDIATELY (not delayed by previous ready retry attempts!).
	writeTestTranscript(t, b.brainDir, convID, "transcript_full.jsonl",
		makeJSONLine(t, map[string]any{
			"type":       "PLANNER_RESPONSE",
			"status":     "DONE",
			"created_at": ts.Add(time.Second).Format(time.RFC3339),
			"content":    fmt.Sprintf("更正结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"慢查询\",\"root_cause\":\"锁竞争\"}</ONCALL_META>", disp.RunID),
		}),
	)
	now = now.Add(time.Second)
	if err := syncer.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	evs := flaky.snapshot()
	if len(evs) != 2 || evs[1].State != wire.AssistantEventState("review_required") {
		t.Fatalf("suspect escalation was delayed by prior ready attempts: events=%+v", evs)
	}

	// Review timeout: if CompletePersonaInvestigation fails (simulated via trigger), review_finished_at must remain 0.
	if _, err := b.store.db.Exec(`CREATE TRIGGER block_timeout_finish BEFORE UPDATE ON oncall_runs BEGIN SELECT RAISE(ABORT,'simulated'); END`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(defaultReviewTimeout + time.Minute)
	_ = syncer.pollOnce(ctx)
	ho, err := b.store.GetRunHandoff(disp.RunID)
	if err != nil || ho == nil || ho.ReviewFinishedAt != 0 {
		t.Fatalf("failed review-timeout completion prematurely stamped review_finished_at: %+v err=%v", ho, err)
	}
}

func TestUDSServerPreCanceledPanicAndBoundedConcurrency(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "fo-uds-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "test.sock")

	app := newExtensionApp("test")
	srv := newUDSMCPServer(sockPath, app)

	// 1. Pre-canceled Start(ctx) must fail without creating socket.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := srv.Start(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from pre-canceled Start, got %v", err)
	}
	if _, statErr := os.Lstat(sockPath); !os.IsNotExist(statErr) {
		t.Fatalf("pre-canceled Start created socket file")
	}

	// 2. Active server handles concurrent tools/list requests safely under -race.
	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	if err := srv.Start(runCtx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Stop()

	var wg sync.WaitGroup
	const burst = 40
	errs := make(chan error, burst)
	for range burst {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, callErr := callUDSRPC(sockPath, udsRPCRequest{Method: "tools/list"})
			if callErr != nil {
				errs <- callErr
				return
			}
			if !resp.OK || len(resp.Tools) == 0 {
				errs <- fmt.Errorf("unexpected response: %+v", resp)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for callErr := range errs {
		t.Fatalf("concurrent UDS RPC failed: %v", callErr)
	}

	// 3. Replace socket with a symlink; Stop() must NOT unlink the symlink (SetUnlinkOnClose(false) + Lstat+SameFile).
	movedSock := filepath.Join(sockDir, "moved.sock")
	if err := os.Rename(sockPath, movedSock); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(movedSock, sockPath); err != nil {
		t.Fatal(err)
	}
	srv.Stop()
	if st, lerr := os.Lstat(sockPath); lerr != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("Stop() removed symlink instead of preserving non-owned path: st=%v err=%v", st, lerr)
	}
	// Verify listener is closed.
	if conn, dialErr := net.DialTimeout("unix", movedSock, 100*time.Millisecond); dialErr == nil {
		_ = conn.Close()
		t.Fatal("listener remained open after Stop()")
	}

	// 4. Normal Stop() on an unreplaced socket must cleanly remove its own socket file.
	sockPath2 := filepath.Join(sockDir, "owned.sock")
	srv2 := newUDSMCPServer(sockPath2, app)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	if err := srv2.Start(ctx2); err != nil {
		t.Fatalf("srv2.Start failed: %v", err)
	}
	srv2.Stop()
	if _, statErr := os.Lstat(sockPath2); !os.IsNotExist(statErr) {
		t.Fatalf("Stop() failed to unlink its own socket file: %v", statErr)
	}
}
