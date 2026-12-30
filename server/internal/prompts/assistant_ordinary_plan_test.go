package prompts

import (
	"strings"
	"testing"
	"time"
)

func TestAssistantContextOrdinaryNotice(t *testing.T) {
	ordinary := RenderAssistantContext(AssistantContext{Ordinary: true, Snapshot: "- Now: 2026-12-29"})
	for _, want := range []string{
		"Ordinary conversation",
		"without direct plan supervision",
		"task_plan",
		"Start",
		"autonomous-eligible owner channel",
		"conversation_send",
		"task_plan_withdraw(plan_id, reason)",
	} {
		if !strings.Contains(ordinary, want) {
			t.Fatalf("ordinary context missing %q:\n%s", want, ordinary)
		}
	}
	if strings.Contains(ordinary, "(not Main or a direction leader)") {
		t.Fatalf("ordinary context still uses outdated role wording:\n%s", ordinary)
	}
	for _, other := range []AssistantContext{
		{Main: true, Owner: "Example", Snapshot: "snap"},
		{Leader: true, LeaderName: "Ops", Snapshot: "snap"},
		{Background: true, Snapshot: "snap"},
		{Snapshot: "snap"},
	} {
		if got := RenderAssistantContext(other); strings.Contains(got, "Ordinary conversation") {
			t.Fatalf("non-ordinary context %+v unexpectedly rendered ordinary notice:\n%s", other, got)
		}
	}
}

func TestRenderSnapshotScopedPlanWording(t *testing.T) {
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	base := Snapshot{
		Now:        at,
		Zone:       "UTC",
		Plans:      []SnapshotPlan{{Conversation: "side1", ID: "plan_side1", At: at, Titles: []string{"Update config"}, Tasks: 1}},
		PlansTotal: 1,
	}
	mainText := RenderSnapshot(base)
	if !strings.Contains(mainText, "主对话里的卡片") || !strings.Contains(mainText, "task_plan_withdraw") || !strings.Contains(mainText, "plan_side1") { // i18n-ignore: existing Chinese snapshot template heading
		t.Fatalf("unscoped snapshot missing main plan wording:\n%s", mainText)
	}
	base.Scoped = true
	scopedText := RenderSnapshot(base)
	if !strings.Contains(scopedText, "本对话里的卡片") || strings.Contains(scopedText, "主对话里的卡片") || !strings.Contains(scopedText, "task_plan_withdraw") || !strings.Contains(scopedText, "plan_side1") { // i18n-ignore: existing Chinese snapshot template heading
		t.Fatalf("scoped snapshot missing conversation-local plan wording:\n%s", scopedText)
	}
}
