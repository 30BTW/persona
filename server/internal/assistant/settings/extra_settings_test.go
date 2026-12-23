package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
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
