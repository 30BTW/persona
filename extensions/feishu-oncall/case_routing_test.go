package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func routingBot(t *testing.T) *feishuBot {
	t.Helper()
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	cfg.AppID = "cli_demo"
	cfg.GroupMessagesOnly = true
	store, err := openOncallStore(filepath.Join(cfg.DataDir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	b := newFeishuBot(store, cfg, &fakeEventSender{})
	b.customLarkAPI = makeMockBotLarkAPI(nil)
	t.Cleanup(func() { b.Stop(); store.Close() })
	return b
}

func TestOncallScopedRepliesAndThreadEscalation(t *testing.T) {
	b := routingBot(t)
	ctx := context.Background()
	skipEv := true

	// 1. Create a main-stream Case (thread_id == "") via Main Agent dispatch.
	firstResp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		ChatName:         "排障主群",
		MessageID:        "om_first",
		Text:             "主消息流首诊异常",
		SkipPersonaEvent: &skipEv,
	})
	if err != nil || !firstResp.Accepted || firstResp.IsFollowup {
		t.Fatalf("first dispatch failed: resp=%+v err=%v", firstResp, err)
	}
	// Wait for placeholder card creation so last_card_message_id & bot_messages are recorded.
	var cardID string
	waitUntil(t, func() bool {
		c, _ := b.store.GetCase(firstResp.CaseID)
		if c != nil && c.LastCardMessageID != "" {
			cardID = c.LastCardMessageID
			return true
		}
		return false
	})
	finishDispatched(t, b)

	// 2. Main-stream replies to root message / card match the Case; plain human reply to human message does NOT trigger.
	ev := b.sender.(*fakeEventSender)
	send := func(chat, thread, id, parent, root string, mention bool) {
		t.Helper()
		msg := map[string]any{
			"chat_id": chat, "chat_type": "group", "thread_id": thread,
			"message_id": id, "parent_id": parent, "root_id": root, "content": `{"text":"demo"}`,
		}
		if mention {
			msg["mentions"] = []any{map[string]any{"id": b.cfg.AppID, "name": b.cfg.BotName}}
		}
		if err := b.HandleMessageEvent(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}

	// Plain human reply to human message (not bot card) -> ignored completely
	send("oc_demo", "", "om_example_human_ignore", "om_first", "", false)
	// Cross-chat reply quoting the card ID -> MUST NOT match oc_demo's case
	send("oc_other", "", "om_example_foreign_chat", cardID, "", false)
	waitUntil(t, func() bool { return b.Status().ActiveRuns == 0 && b.Status().QueuedRuns == 0 })
	ev.mu.Lock()
	if len(ev.events) != 0 {
		t.Fatalf("expected 0 events for non-bot human reply & cross-chat card reply, got %d", len(ev.events))
	}
	ev.mu.Unlock()

	// 3. CRITICAL BUG FIX: Reply to main-stream card (no @bot) escalated by Feishu into a NEW thread "omt_escalated".

	send("oc_demo", "omt_escalated", "om_example_card_escalated", cardID, cardID, false)
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 1 && b.Status().ActiveRuns == 0
	})
	ev.mu.Lock()
	escEv := ev.events[0]
	ev.mu.Unlock()
	if !strings.Contains(escEv.Body, "trigger_source: bot_card_reply") || !strings.Contains(escEv.Body, firstResp.CaseID) {
		t.Fatalf("expected escalated card reply to match %s with bot_card_reply, got:\n%s", firstResp.CaseID, escEv.Body)
	}
	// Verify atomic backfill in oncall_cases and bot_messages
	backfilledCase, err := b.store.GetCase(firstResp.CaseID)
	if err != nil || backfilledCase == nil || backfilledCase.ThreadID != "omt_escalated" {
		t.Fatalf("expected case.ThreadID backfilled to omt_escalated, got %+v err=%v", backfilledCase, err)
	}
	var bmThread string
	if err := b.store.db.QueryRow("SELECT thread_id FROM bot_messages WHERE message_id = ?", cardID).Scan(&bmThread); err != nil || bmThread != "omt_escalated" {
		t.Fatalf("expected bot_messages.thread_id backfilled to omt_escalated, got %q err=%v", bmThread, err)
	}
	// Subsequent thread lookup now hits FindCaseByThread directly.
	if found, err := b.store.FindCaseByThread("oc_demo", "omt_escalated"); err != nil || found == nil || found.ID != firstResp.CaseID {
		t.Fatalf("FindCaseByThread failed after backfill: %+v err=%v", found, err)
	}

	// 4. Strict isolation: a DIFFERENT non-empty thread "omt_other" MUST NEVER match omt_escalated!
	if crossThread, err := b.store.FindCaseByMessage("oc_demo", "omt_other", cardID, true); err != nil || crossThread != nil {
		t.Fatalf("distinct non-empty thread omt_other must NOT match omt_escalated case, got %+v err=%v", crossThread, err)
	}
	if crossChat, err := b.store.FindCaseByMessage("oc_other", "omt_escalated", cardID, true); err != nil || crossChat != nil {
		t.Fatalf("cross-chat lookup must NEVER match, got %+v err=%v", crossChat, err)
	}
	// BackfillCaseThreadID must never overwrite an existing non-empty thread_id.
	unchanged, err := b.store.BackfillCaseThreadID(firstResp.CaseID, "oc_demo", "omt_other")
	if err != nil || unchanged == nil || unchanged.ThreadID != "omt_escalated" {
		t.Fatalf("BackfillCaseThreadID overwrote existing thread_id: %+v err=%v", unchanged, err)
	}

	// 5. Main Agent dispatches the escalated card reply -> reuses firstResp.CaseID (no split case!).
	followResp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{
		ChatID:           "oc_demo",
		ThreadID:         "omt_escalated",
		MessageID:        "om_example_card_escalated",
		ParentID:         cardID,
		RootID:           cardID,
		Text:             "追问这个报错",
		SkipPersonaEvent: &skipEv,
	})
	if err != nil || !followResp.Accepted || !followResp.IsFollowup || followResp.CaseID != firstResp.CaseID {
		t.Fatalf("expected escalated dispatch to reuse %s, got %+v err=%v", firstResp.CaseID, followResp, err)
	}
	finishDispatched(t, b)

	// 6. Verify ListRecentCasesByChat returns recent cases in same chat ordered by updated_at DESC.
	recent, err := b.store.ListRecentCasesByChat("oc_demo", 5)
	if err != nil || len(recent) != 1 || recent[0].ID != firstResp.CaseID {
		t.Fatalf("unexpected ListRecentCasesByChat: %+v err=%v", recent, err)
	}
	var kind string
	if err := b.store.db.QueryRow("SELECT chat_type FROM oncall_chats WHERE chat_id='oc_demo'").Scan(&kind); err != nil || kind != "group" {
		t.Fatal("missing group provenance", kind, err)
	}
}

func TestOncallVerifiedChatKinds(t *testing.T) {
	b := routingBot(t)
	ctx := context.Background()
	b.SuppressBotAddedForChat("oc_added", time.Minute)
	if err := b.HandleBotAddedEvent(ctx, map[string]any{"chat_id": "oc_added"}); err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := b.store.db.QueryRow("SELECT chat_type FROM oncall_chats WHERE chat_id='oc_added'").Scan(&kind); err != nil || kind != "group" {
		t.Fatal(kind, err)
	}
	if err := b.store.RecordChatType("oc_direct", "p2p"); err != nil {
		t.Fatal(err)
	}
	if err := b.store.RecordChatType("oc_direct", "group"); err == nil {
		t.Fatal("upgraded private chat")
	}
	if err := b.store.RecordChatType("oc_other", "unknown"); err == nil {
		t.Fatal("accepted unknown kind")
	}
	for _, mode := range []string{"", "p2p", "unknown"} {
		b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			if method != "GET" {
				t.Errorf("unexpected %s request", method)
			}
			return map[string]any{"chat_mode": mode, "chat_type": "group"}, nil
		}
		if _, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_other", ChatName: "demo", Text: "demo"}); err == nil {
			t.Fatal("dispatched to unverified group", mode)
		}
	}
}

func TestOncallExternalCaseRoutingCaseRefAndForceNew(t *testing.T) {
	b := routingBot(t)
	ctx := context.Background()
	skipEv := true
	dispatch := func(req oncallDispatchReq) (*oncallDispatchResp, error) {
		req.SkipPersonaEvent = &skipEv
		return b.DispatchExternalTrigger(ctx, req)
	}

	a, err := dispatch(oncallDispatchReq{ChatID: "oc_demo", MessageID: "om_a", Text: "问题 A"})
	if err != nil {
		t.Fatal(err)
	}
	finishDispatched(t, b)

	second, err := dispatch(oncallDispatchReq{ChatID: "oc_demo", MessageID: "om_b", Text: "问题 B"})
	if err != nil {
		t.Fatal(err)
	}
	if a.CaseID == second.CaseID || second.IsFollowup {
		t.Fatal("unrelated external messages merged")
	}
	finishDispatched(t, b)

	// Duplicate dispatch with same message_id -> deduped
	if dup, err := dispatch(oncallDispatchReq{ChatID: "oc_demo", MessageID: "om_a", Text: "问题 A"}); err != nil || !dup.Deduped || dup.CaseID != a.CaseID {
		t.Fatalf("duplicate matched wrong case: %+v err=%v", dup, err)
	}

	// Internal case UI routing
	if ui, err := dispatch(oncallDispatchReq{caseID: a.CaseID, ChatID: "oc_demo", Text: "面板追问"}); err != nil || ui.CaseID != a.CaseID || !ui.IsFollowup {
		t.Fatalf("case UI routed to wrong case: %+v err=%v", ui, err)
	}
	finishDispatched(t, b)

	// Explicit case_ref attaches an independent top-level message to same-chat Case #1 (and backfills thread_id if empty)
	if _, err := b.SetCaseStatus(a.CaseID, "needs_correction", ""); err != nil {
		t.Fatal(err)
	}
	linked, err := dispatch(oncallDispatchReq{
		ChatID:    "oc_demo",
		CaseRef:   "#1",
		ThreadID:  "omt_linked_1",
		MessageID: "om_c",
		Text:      "纠偏：实际是下游配置过期",
	})
	if err != nil || !linked.Accepted || !linked.IsFollowup || linked.CaseID != a.CaseID {
		t.Fatalf("case_ref link failed: %+v err=%v", linked, err)
	}
	cAfterLink, _ := b.store.GetCase(a.CaseID)
	if cAfterLink.ThreadID != "omt_linked_1" || !strings.Contains(cAfterLink.CorrectionNotes, "下游配置过期") {
		t.Fatalf("expected thread backfill and correction_notes updated, got %+v", cAfterLink)
	}
	finishDispatched(t, b)

	// Cross-chat case_ref MUST be rejected without poisoning dispatch dedupe key!
	if _, err := dispatch(oncallDispatchReq{
		ChatID:    "oc_other",
		CaseRef:   "#1",
		MessageID: "om_cross_chat",
		Text:      "试图跨群挂靠",
	}); err == nil || !strings.Contains(err.Error(), "does not belong to chat") {
		t.Fatalf("expected cross-chat case_ref rejected, got err=%v", err)
	}
	// Retrying om_cross_chat without invalid case_ref succeeds cleanly (dedupe key not poisoned).
	retryOK, err := dispatch(oncallDispatchReq{
		ChatID:    "oc_other",
		MessageID: "om_cross_chat",
		Text:      "本群独立新问题",
	})
	if err != nil || !retryOK.Accepted || retryOK.Deduped {
		t.Fatalf("expected retry after rejected case_ref to succeed, got %+v err=%v", retryOK, err)
	}
	finishDispatched(t, b)

	// force_new_case skips thread reuse and opens a brand-new Case.
	forced, err := dispatch(oncallDispatchReq{
		ChatID:       "oc_demo",
		ThreadID:     "omt_linked_1",
		MessageID:    "om_forced_new",
		ForceNewCase: true,
		Text:         "同话题强开新 Case",
	})
	if err != nil || !forced.Accepted || forced.IsFollowup || forced.CaseID == a.CaseID {
		t.Fatalf("force_new_case did not create new case: %+v err=%v", forced, err)
	}
	finishDispatched(t, b)

	// Automatic parent_id escalation from main-stream Case b (thread_id == "") to new topic omt_b_esc
	escB, err := dispatch(oncallDispatchReq{
		ChatID:    "oc_demo",
		ThreadID:  "omt_b_esc",
		MessageID: "om_b_reply",
		ParentID:  "om_b",
		Text:      "回复主消息流 B 升格话题",
	})
	if err != nil || !escB.Accepted || !escB.IsFollowup || escB.CaseID != second.CaseID {
		t.Fatalf("expected parent_id escalation to reuse second case %s, got %+v err=%v", second.CaseID, escB, err)
	}
	cB, _ := b.store.GetCase(second.CaseID)
	if cB.ThreadID != "omt_b_esc" {
		t.Fatalf("expected second case thread_id backfilled to omt_b_esc, got %+v", cB)
	}
	finishDispatched(t, b)
}
