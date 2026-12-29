package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

func TestManagerLabAliasesAndExtraTiers(t *testing.T) {
	cases := map[string]string{
		"labs.sidebar_derived_nav": "assistant.sidebar_derived_nav",
		"labs.memory_dreaming":     "assistant.memory_dreaming",
		"labs.sota_tool_surface":   ToolSurfaceKey,
		"assistant.modules":        "modules",
	}
	for alias, canonical := range cases {
		if got := ManagerKey(alias); got != canonical {
			t.Errorf("ManagerKey(%q) = %q, want %q", alias, got, canonical)
		}
	}

	// Spending cap and workflow budget are money/runaway hard red lines (Tier 3).
	for _, key := range []string{SpendingCapSettingToolKey, WorkflowBudgetSettingToolKey} {
		if got := SettingRiskTier(key, "set", false, true); got != Tier3HardRedLine {
			t.Errorf("%s risk tier = %v, want Tier3HardRedLine", key, got)
		}
		if ReversibleSettingAutoApproved(key) || InternalFleetAutoApproved(key) {
			t.Errorf("%s must never be auto-approved", key)
		}
	}

	// Display-only Labs are Tier 1 reversible; model-cost or build-cache labs stay Tier 2.
	for _, key := range []string{"labs.readable_work_rows", "labs.covered_by_task", "labs.health_strength_atlas"} {
		if !ReversibleSettingAutoApproved(key) {
			t.Errorf("%s should be Tier 1 reversible", key)
		}
	}
	for _, key := range []string{"labs.collaboration_roles", "labs.worktree_build_cache", FeatureChannelKey} {
		if ReversibleSettingAutoApproved(key) || InternalFleetAutoApproved(key) {
			t.Errorf("%s must remain Tier 2 owner confirmation", key)
		}
	}
}

func TestExtraSettingsValidationAndPersistence(t *testing.T) {
	store := &platformtest.MemStore{}
	lim := spendcap.New()
	ctrl := workflowbudget.NewController(nil)

	type adapted struct {
		summary  string
		cardText func(i18n.Lang) string
		apply    func(context.Context) (string, error)
	}
	adapt := func(summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) (*adapted, error) {
		if err != nil {
			return nil, err
		}
		return &adapted{summary: summary, cardText: cardText, apply: apply}, nil
	}

	// Spending cap invalid field fails closed.
	scSet := SpendingCapSet(func() platform.Store { return store }, func() *spendcap.Limiter { return lim }, adapt)
	if _, err := scSet(t.Context(), json.RawMessage(`{"unknown":1}`)); err == nil {
		t.Fatal("spending_cap unknown field should fail")
	}
	ch, err := scSet(t.Context(), json.RawMessage(`{"enabled":true,"action":"warn_only","daily":{"max_cost_usd":25}}`))
	if err != nil || ch.apply == nil || !strings.Contains(ch.cardText(i18n.En), "25") {
		t.Fatalf("spending_cap valid set = %+v, %v", ch, err)
	}
	if _, err := ch.apply(t.Context()); err != nil {
		t.Fatalf("spending_cap apply: %v", err)
	}
	gotSC, err := SpendingCapGet(func() *spendcap.Limiter { return lim })(t.Context())
	if err != nil || !strings.Contains(gotSC, `"max_cost_usd":25`) {
		t.Fatalf("spending_cap get = %q (%v)", gotSC, err)
	}

	// Workflow budget invalid field fails closed.
	wbSet := WorkflowBudgetSet(func() platform.Store { return store }, func() *workflowbudget.Controller { return ctrl }, adapt)
	if _, err := wbSet(t.Context(), json.RawMessage(`{"bogus":true}`)); err == nil {
		t.Fatal("workflow_budget unknown field should fail")
	}
	ch, err = wbSet(t.Context(), json.RawMessage(`{"mode":"enforce","max_attempts":12}`))
	if err != nil || ch.apply == nil {
		t.Fatalf("workflow_budget valid set = %+v, %v", ch, err)
	}
	if _, err := ch.apply(t.Context()); err != nil {
		t.Fatalf("workflow_budget apply: %v", err)
	}
	gotWB, err := WorkflowBudgetGet(func() *workflowbudget.Controller { return ctrl })(t.Context())
	if err != nil || !strings.Contains(gotWB, `"max_attempts":12`) {
		t.Fatalf("workflow_budget get = %q (%v)", gotWB, err)
	}
}

func TestExtraProfileBoundsDefaultsAndTimezonePinning(t *testing.T) {
	type stubProfile struct {
		Zone                           timezone.Settings
		IdleCloseHours                 *int
		ArchiveClosedDays              *int
		StaleTodoUnstartedAfterMinutes *int
		ApprovalInlinePreviewMaxChars  *int
	}
	prof := stubProfile{Zone: timezone.Named("UTC")}
	cat := NewLabCatalog(
		func(context.Context) (stubProfile, bool) { return prof, true },
		func(context.Context) (stubProfile, bool) { return prof, true },
		func(context.Context, stubProfile) bool { return false },
		func(ch LabChange[stubProfile]) (LabChange[stubProfile], error) { return ch, nil },
		nil,
	)

	// 1. idle_close_hours: default 12, max 8760.
	idle := cat.profileIntEntry(IdleCloseHoursKey, "idle_close_hours", func(p *stubProfile) **int { return &p.IdleCloseHours }, 12, 0, 8760)
	if got, err := idle.get(t.Context()); err != nil || got != "12" {
		t.Fatalf("idle_close_hours unset default = %q (%v), want 12", got, err)
	}
	if _, err := idle.set(t.Context(), json.RawMessage(`8760`)); err != nil {
		t.Fatalf("idle_close_hours 8760 rejected: %v", err)
	}
	if _, err := idle.set(t.Context(), json.RawMessage(`8761`)); err == nil {
		t.Fatal("idle_close_hours 8761 must fail")
	}

	// 2. archive_closed_days: default 3, max 3650.
	arch := cat.profileIntEntry(ArchiveClosedDaysKey, "archive_closed_days", func(p *stubProfile) **int { return &p.ArchiveClosedDays }, 3, 0, 3650)
	if got, err := arch.get(t.Context()); err != nil || got != "3" {
		t.Fatalf("archive_closed_days unset default = %q (%v), want 3", got, err)
	}
	if _, err := arch.set(t.Context(), json.RawMessage(`3650`)); err != nil {
		t.Fatalf("archive_closed_days 3650 rejected: %v", err)
	}

	// 3. stale_todo_unstarted_after_minutes: accepts 1..10080.
	stale := cat.profileIntEntry(StaleTodoUnstartedAfterMinutesKey, "stale_todo_unstarted_after_minutes", func(p *stubProfile) **int { return &p.StaleTodoUnstartedAfterMinutes }, 360, 1, 10080)
	if _, err := stale.set(t.Context(), json.RawMessage(`1`)); err != nil {
		t.Fatalf("stale_todo_unstarted_after_minutes 1 rejected: %v", err)
	}
	if _, err := stale.set(t.Context(), json.RawMessage(`0`)); err == nil {
		t.Fatal("stale_todo_unstarted_after_minutes 0 must fail")
	}

	// 4. approval_inline_preview_max_chars: accepts 0 (reset to nil/8000) and 200..16000, rejects 80..199.
	preview := cat.approvalPreviewMaxCharsEntry(func(p *stubProfile) **int { return &p.ApprovalInlinePreviewMaxChars })
	if _, err := preview.set(t.Context(), json.RawMessage(`100`)); err == nil {
		t.Fatal("approval_inline_preview_max_chars 100 must be rejected")
	}
	ch, err := preview.set(t.Context(), json.RawMessage(`16000`))
	if err != nil {
		t.Fatalf("approval_inline_preview_max_chars 16000 rejected: %v", err)
	}
	_ = ch.Assign(&prof)
	if prof.ApprovalInlinePreviewMaxChars == nil || *prof.ApprovalInlinePreviewMaxChars != 16000 {
		t.Fatalf("approval_inline_preview_max_chars not assigned: %v", prof.ApprovalInlinePreviewMaxChars)
	}
	ch, err = preview.set(t.Context(), json.RawMessage(`0`))
	if err != nil {
		t.Fatalf("approval_inline_preview_max_chars 0 reset rejected: %v", err)
	}
	_ = ch.Assign(&prof)
	if prof.ApprovalInlinePreviewMaxChars != nil {
		t.Fatalf("approval_inline_preview_max_chars 0 should normalize to nil, got %d", *prof.ApprovalInlinePreviewMaxChars)
	}

	// 5. timezone: setting the same zone when TimezonePicked is nil/false must NOT report unchanged, and must pin it.
	tz := cat.timezoneEntry(func(p *stubProfile) *timezone.Settings { return &p.Zone })
	ch, err = tz.set(t.Context(), json.RawMessage(`"UTC"`))
	if err != nil {
		t.Fatalf("timezone UTC set failed: %v", err)
	}
	if _, unchanged := ch.Unchanged(); unchanged {
		t.Fatal("setting same timezone when timezone_picked is unset must not be treated as unchanged")
	}
	_ = ch.Assign(&prof)
	if string(prof.Zone.Choice()) != `{"timezone":"UTC","picked":true}` {
		t.Fatal("timezone explicit set did not pin TimezonePicked=true")
	}
	ch, err = tz.set(t.Context(), json.RawMessage(`"UTC"`))
	if err != nil {
		t.Fatalf("timezone UTC second set failed: %v", err)
	}
	if _, unchanged := ch.Unchanged(); !unchanged {
		t.Fatal("setting same timezone when already pinned should be unchanged")
	}
}
