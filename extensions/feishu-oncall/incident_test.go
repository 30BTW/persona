package main

import (
	"context"
	"strings"
	"testing"
)

func TestIncidentGroupJoinAndReuse(t *testing.T) {
	b := routingBot(t)
	b.cfg.JoinDebounceMS = 1
	b.cfg.IncidentGroupsJSON = `{"oc_demo":""}`
	ctx := context.Background()
	if err := b.HandleBotAddedEvent(ctx, map[string]any{"chat_id": "oc_demo", "name": "应急沟通"}); err != nil {
		t.Fatal(err)
	}
	ev := b.sender.(*fakeEventSender)
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 1 && b.Status().ActiveRuns == 0
	})
	if n, _, err := b.store.CountCases(); err != nil || n != 0 {
		t.Fatalf("join created a case: %d %v", n, err)
	}
	if b.store.claimIncidentJoin("oc_demo") {
		t.Fatal("accepted repeat join")
	}
	skip := true
	first, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_demo", TriggerType: "bot_added", Text: "首诊", SkipPersonaEvent: &skip})
	if err != nil || !first.Accepted || first.IsFollowup {
		t.Fatalf("first dispatch: %+v %v", first, err)
	}
	finishDispatched(t, b)
	sendMention(t, b, "om_more", "帮忙看一下")
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 2 && b.Status().ActiveRuns == 0
	})
	ev.mu.Lock()
	body := ev.events[1].Body
	ev.mu.Unlock()
	if !strings.Contains(body, first.CaseID) {
		t.Fatal("top-level mention missed incident")
	}
	next, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_demo", MessageID: "om_more", Text: "追问", ForceNewCase: true, SkipPersonaEvent: &skip})
	if err != nil || !next.Accepted || !next.IsFollowup || next.CaseID != first.CaseID {
		t.Fatalf("followup: %+v %v", next, err)
	}
	finishDispatched(t, b)
	if n, _, err := b.store.CountCases(); err != nil || n != 1 {
		t.Fatalf("split incident: %d %v", n, err)
	}
	if c, err := b.store.FindCaseByMessage("oc_demo", "omt_other", "om_more", true); err != nil || c != nil {
		t.Fatalf("incident matched another thread: %+v %v", c, err)
	}
	if _, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_demo", ThreadID: "omt_other", MessageID: "om_other", CaseRef: first.CaseID, SkipPersonaEvent: &skip}); err == nil {
		t.Fatal("explicit case_ref bypassed thread isolation")
	}
}

func TestIncidentEscalationScopedAndAtomic(t *testing.T) {
	b := routingBot(t)
	b.cfg.IncidentGroupsJSON = `{"oc_example_temp":"oc_source/evt1","oc_invalid":"oc_source","oc_null":null,"oc_loop":"oc_loop/evt1"}`
	for _, id := range []string{"oc_invalid", "oc_loop", "oc_null", "oc_unknown"} {
		if b.incidentGroup(id) {
			t.Fatalf("invalid mapping enabled %s", id)
		}
	}
	ctx := context.Background()
	skip := true
	req := oncallDispatchReq{ChatID: "oc_example_temp", MessageID: "om_incident", Text: "应急排查", SkipPersonaEvent: &skip}
	if _, err := b.DispatchExternalTrigger(ctx, req); err == nil {
		t.Fatal("joined unverified alert")
	}
	if _, _, err := b.store.RecordAlert("oc_source", "om_alert", `{"incident_id":"evt1","severity":"P1","text":"confidential"}`); err != nil {
		t.Fatal(err)
	}
	summary := b.incidentSummary("oc_example_temp")
	if !strings.Contains(summary, "P1") || strings.Contains(summary, "confidential") || strings.Contains(summary, "oc_source") {
		t.Fatalf("invalid escalation summary: %s", summary)
	}
	b.blockedChatIDs["oc_source"] = true
	if b.incidentSummary("oc_example_temp") != "" {
		t.Fatal("summary of blocked chat")
	}
	if _, err := b.DispatchExternalTrigger(ctx, req); err == nil {
		t.Fatal("linked blocked chat")
	}
	delete(b.blockedChatIDs, "oc_source")
	r, err := b.DispatchExternalTrigger(ctx, req)
	if err != nil || !r.Accepted {
		t.Fatalf("failed after retry: %+v %v", r, err)
	}
	finishDispatched(t, b)
	var source, alert string
	if err := b.store.db.QueryRow("SELECT alert_chat_id,incident_id FROM oncall_incidents WHERE case_id=?", r.CaseID).Scan(&source, &alert); err != nil || source != "oc_source" || alert != "evt1" {
		t.Fatalf("archive reference: %s %s %v", source, alert, err)
	}
	if _, err := b.createDispatchCase(createCaseInput{ChatID: "oc_example_temp"}); err == nil {
		t.Fatal("double binding")
	}
	if n, _, err := b.store.CountCases(); err != nil || n != 1 {
		t.Fatalf("orphaned case: %d %v", n, err)
	}
	if _, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_source", CaseRef: r.CaseID, SkipPersonaEvent: &skip}); err == nil {
		t.Fatal("allowed reply to wrong chat")
	}
	b.cfg.IncidentGroupsJSON = `{"oc_example_temp":"oc_source/evt2"}`
	if _, err := b.incidentCase("oc_example_temp"); err == nil {
		t.Fatal("silently changed alert binding")
	}
}

func TestIncidentJoinRetry(t *testing.T) {
	b := routingBot(t)
	if !b.store.claimIncidentJoin("oc_demo") || b.store.claimIncidentJoin("oc_demo") {
		t.Fatal("join claims are not unique")
	}
	b.store.releaseIncidentJoin("oc_demo")
	if !b.store.claimIncidentJoin("oc_demo") {
		t.Fatal("delivery failure poisoned retry")
	}
}

func TestIncidentConfiguredAlertJoin(t *testing.T) {
	b := routingBot(t)
	b.cfg.JoinDebounceMS = 1
	b.cfg.AlertGroupsJSON = `{"oc_source":["cli_example_monitor"]}`
	b.cfg.IncidentGroupsJSON = `{"oc_example_temp":"oc_source/evt1"}`
	alerts, _, err := b.cfg.groupRoutes()
	if err != nil {
		t.Fatal(err)
	}
	b.alertGroups = alerts
	if _, _, err := b.store.RecordAlert("oc_source", "om_alert", `{"incident_id":"evt1","severity":"P1","text":"confidential"}`); err != nil {
		t.Fatal(err)
	}
	if err := b.HandleBotAddedEvent(context.Background(), map[string]any{"chat_id": "oc_example_temp", "name": "应急沟通"}); err != nil {
		t.Fatal(err)
	}
	ev := b.sender.(*fakeEventSender)
	waitUntil(t, func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return len(ev.events) == 1 && b.Status().ActiveRuns == 0
	})
	ev.mu.Lock()
	body := ev.events[0].Body
	ev.mu.Unlock()
	if !strings.Contains(body, "P1") || !strings.Contains(body, "incident_join") || strings.Contains(body, "confidential") || strings.Contains(body, "oc_source") {
		t.Fatalf("invalid join payload: %s", body)
	}
}
