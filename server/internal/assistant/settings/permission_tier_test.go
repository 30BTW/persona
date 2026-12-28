package settings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestValidatePermissionTierHTTP(t *testing.T) {
	yes := true
	no := false

	// Escalating to bypassPermissions or legacy autonomous requires confirm_autonomous: true.
	for _, raw := range []string{`"bypassPermissions"`, `"autonomous"`} {
		for _, confirm := range []*bool{nil, &no} {
			var out string
			code, err := ValidatePermissionTierHTTP(json.RawMessage(raw), confirm, &out)
			if err == nil || code != CodeFullAccessConfirmRequired || out != "" {
				t.Fatalf("raw=%s confirm=%v: got code=%q err=%v out=%q, want %s", raw, confirm, code, err, out, CodeFullAccessConfirmRequired)
			}
		}
		var out string
		code, err := ValidatePermissionTierHTTP(json.RawMessage(raw), &yes, &out)
		if err != nil || code != "" || out != proto.ModeBypass {
			t.Fatalf("raw=%s confirm=true: got code=%q err=%v out=%q", raw, code, err, out)
		}
	}

	// Downgrades and legacy values succeed without confirm_autonomous and normalize safely.
	cases := []struct {
		raw  string
		want string
	}{
		{`"default"`, proto.ModeDefault},
		{`"acceptEdits"`, dispatchcap.TierAcceptEdits},
		{`"auto"`, "auto"},
		{`"plan"`, proto.ModeDefault},
		{`"guided"`, proto.ModeDefault},
		{`"model_led"`, proto.ModeDefault},
	}
	for _, tc := range cases {
		var out string
		code, err := ValidatePermissionTierHTTP(json.RawMessage(tc.raw), nil, &out)
		if err != nil || code != "" || out != tc.want {
			t.Fatalf("raw=%s: got code=%q err=%v out=%q, want %q", tc.raw, code, err, out, tc.want)
		}
	}

	// Invalid payloads fail closed.
	for _, bad := range []string{`""`, `null`, `true`, `42`, `"invalid"`, `{}`} {
		var out string
		if _, err := ValidatePermissionTierHTTP(json.RawMessage(bad), &yes, &out); err == nil {
			t.Fatalf("raw=%s: expected error, got out=%q", bad, out)
		}
	}
}

func TestPermissionTierToolChangeAndRiskTier(t *testing.T) {
	if got := SettingRiskTier(PermissionTierKey, "set", false, true); got != Tier3HardRedLine {
		t.Fatalf("SettingRiskTier(%q) = %v, want Tier3HardRedLine", PermissionTierKey, got)
	}
	if !IsTemplateExcluded(PermissionTierKey) {
		t.Fatalf("%q must be excluded from settings templates", PermissionTierKey)
	}

	// Escalation to full access stamps DecisionInPerson so only the owner can approve.
	tier, summary, unchanged, class, cardFn, err := PermissionTierChange(json.RawMessage(`"bypassPermissions"`), dispatchcap.TierDefault, true)
	if err != nil || unchanged || tier != dispatchcap.TierFullAccess || class != proto.DecisionInPerson || cardFn == nil {
		t.Fatalf("escalation: tier=%q unchanged=%v class=%q err=%v", tier, unchanged, class, err)
	}
	if !strings.Contains(summary, "bypassPermissions") {
		t.Fatalf("summary = %q", summary)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if text := cardFn(lang); !strings.Contains(text, "default") || !strings.Contains(text, "bypassPermissions") {
			t.Fatalf("cardFn(%q) = %q", lang, text)
		}
	}

	// Unchanged legacy alias reports unchanged without store write.
	tier, summary, unchanged, class, _, err = PermissionTierChange(json.RawMessage(`"plan"`), dispatchcap.TierDefault, false)
	if err != nil || !unchanged || tier != dispatchcap.TierDefault || class != "" || !strings.Contains(summary, "unchanged") {
		t.Fatalf("unchanged legacy: tier=%q unchanged=%v class=%q summary=%q err=%v", tier, unchanged, class, summary, err)
	}

	// acceptEdits is a first-class canonical tier (not a legacy alias).
	tier, summary, unchanged, class, _, err = PermissionTierChange(json.RawMessage(`"acceptEdits"`), dispatchcap.TierDefault, true)
	if err != nil || unchanged || tier != dispatchcap.TierAcceptEdits || class != "" || strings.Contains(summary, "legacy") {
		t.Fatalf("acceptEdits change: tier=%q unchanged=%v class=%q summary=%q err=%v", tier, unchanged, class, summary, err)
	}

	// permission_tier and orchestration_policy share a BatchConflictGroup so contradictory batch writes fail deterministically.
	if BatchConflictGroup(PermissionTierKey) != BatchConflictGroup(OrchestrationPolicyKey) {
		t.Fatalf("expected %q and %q to share BatchConflictGroup, got %q vs %q",
			PermissionTierKey, OrchestrationPolicyKey, BatchConflictGroup(PermissionTierKey), BatchConflictGroup(OrchestrationPolicyKey))
	}

	// Missing store fails closed on actual change.
	if _, _, _, _, _, err := PermissionTierChange(json.RawMessage(`"auto"`), dispatchcap.TierDefault, false); err == nil {
		t.Fatal("expected error when store is absent")
	}

	// Unsynced persisted state (e.g. legacy profile without explicit permission_tier or mismatched derived fields)
	// must NOT be treated as unchanged even when target == before; escalating to bypassPermissions still stamps DecisionInPerson.
	if PermissionTierPersistedInSync("", proto.ModeBypass, OrchestrationGuided, nil, nil) {
		t.Fatal("empty explicit permission_tier must not report persistedInSync=true")
	}
	yes, no := true, false
	if !PermissionTierPersistedInSync(dispatchcap.TierFullAccess, proto.ModeBypass, OrchestrationAutonomous, &yes, &yes) {
		t.Fatal("fully synchronized bypassPermissions state should report persistedInSync=true")
	}
	if PermissionTierPersistedInSync(dispatchcap.TierFullAccess, proto.ModeBypass, OrchestrationGuided, &yes, &yes) ||
		PermissionTierPersistedInSync(dispatchcap.TierFullAccess, proto.ModeBypass, OrchestrationAutonomous, &no, &yes) ||
		PermissionTierPersistedInSync(dispatchcap.TierFullAccess, proto.ModeBypass, OrchestrationAutonomous, &yes, nil) {
		t.Fatal("mismatched derived fields must report persistedInSync=false")
	}
	tier, _, unchanged, class, cardFn, err = PermissionTierChangeWithSync(json.RawMessage(`"bypassPermissions"`), dispatchcap.TierFullAccess, false, true)
	if err != nil || unchanged || tier != dispatchcap.TierFullAccess || class != proto.DecisionInPerson || cardFn == nil {
		t.Fatalf("unsynced re-save to bypassPermissions: tier=%q unchanged=%v class=%q cardFn=%v err=%v", tier, unchanged, class, cardFn != nil, err)
	}
}

func TestApplyPermissionTierPatchGuardsLegacyEscalationAndPersistsEffects(t *testing.T) {
	yes := true
	no := false

	// When an explicit tier is active, a legacy default_permission_mode write to bypassPermissions
	// must fail closed unless confirm_autonomous=true.
	tier, defMode, orch := dispatchcap.TierDefault, proto.ModeDefault, OrchestrationGuided
	rev, watch := false, false
	revPtr, watchPtr := &rev, &watch
	for _, confirm := range []*bool{nil, &no} {
		err := ApplyPermissionTierPatch(false, false, "", "", proto.ModeBypass, confirm, &tier, &defMode, &orch, &revPtr, &watchPtr)
		if err != ErrFullAccessConfirmRequired {
			t.Fatalf("legacy bypass without confirm (%v): err=%v, want ErrFullAccessConfirmRequired", confirm, err)
		}
		if tier != dispatchcap.TierDefault || defMode != proto.ModeDefault || orch != OrchestrationGuided || *revPtr || *watchPtr {
			t.Fatalf("state mutated on refused legacy escalation: tier=%q def=%q orch=%q rev=%v watch=%v", tier, defMode, orch, *revPtr, *watchPtr)
		}
	}

	// With confirm_autonomous=true, legacy bypass escalates and updates all derived persisted fields.
	if err := ApplyPermissionTierPatch(false, false, "", "", proto.ModeBypass, &yes, &tier, &defMode, &orch, &revPtr, &watchPtr); err != nil {
		t.Fatalf("legacy bypass with confirm: %v", err)
	}
	if tier != dispatchcap.TierFullAccess || defMode != proto.ModeBypass || orch != OrchestrationAutonomous || !*revPtr || !*watchPtr {
		t.Fatalf("after confirmed legacy bypass: tier=%q def=%q orch=%q rev=%v watch=%v", tier, defMode, orch, *revPtr, *watchPtr)
	}

	// Legacy orchestration_policy=guided downgrade recomputes ALL persisted fields (for safe rollback).
	if err := ApplyPermissionTierPatch(false, true, "", OrchestrationGuided, "", nil, &tier, &defMode, &orch, &revPtr, &watchPtr); err != nil {
		t.Fatalf("legacy guided downgrade: %v", err)
	}
	if tier != dispatchcap.TierDefault || defMode != proto.ModeDefault || orch != OrchestrationGuided || *revPtr || *watchPtr {
		t.Fatalf("after legacy guided downgrade: tier=%q def=%q orch=%q rev=%v watch=%v", tier, defMode, orch, *revPtr, *watchPtr)
	}

	// Legacy default_permission_mode=auto updates tier and all derived persisted fields.
	if err := ApplyPermissionTierPatch(false, false, "", "", "auto", nil, &tier, &defMode, &orch, &revPtr, &watchPtr); err != nil {
		t.Fatalf("legacy auto write: %v", err)
	}
	if tier != dispatchcap.TierAuto || defMode != "auto" || orch != OrchestrationGuided || !*revPtr || *watchPtr {
		t.Fatalf("after legacy auto: tier=%q def=%q orch=%q rev=%v watch=%v", tier, defMode, orch, *revPtr, *watchPtr)
	}

	// Tool write reconciliation for assistant.orchestration_policy keeps explicit tier and persisted fields in sync.
	ReconcileOrchestrationPolicyWrite(OrchestrationAutonomous, &tier, &defMode, &orch, &revPtr, &watchPtr)
	if tier != dispatchcap.TierFullAccess || defMode != proto.ModeBypass || orch != OrchestrationAutonomous || !*revPtr || !*watchPtr {
		t.Fatalf("after ReconcileOrchestrationPolicyWrite(autonomous): tier=%q def=%q orch=%q rev=%v watch=%v", tier, defMode, orch, *revPtr, *watchPtr)
	}
	ReconcileOrchestrationPolicyWrite(OrchestrationGuided, &tier, &defMode, &orch, &revPtr, &watchPtr)
	if tier != dispatchcap.TierDefault || defMode != proto.ModeDefault || orch != OrchestrationGuided || *revPtr || *watchPtr {
		t.Fatalf("after ReconcileOrchestrationPolicyWrite(guided): tier=%q def=%q orch=%q rev=%v watch=%v", tier, defMode, orch, *revPtr, *watchPtr)
	}

	// Regression: setting orchestration_policy=autonomous when permission_tier is empty (pre-unification profile)
	// must populate PermissionTier and all derived fields rather than returning early.
	var emptyTier, legacyMode, legacyOrch string
	legacyMode = proto.ModeBypass
	var nilRev, nilWatch *bool
	ReconcileOrchestrationPolicyWrite(OrchestrationAutonomous, &emptyTier, &legacyMode, &legacyOrch, &nilRev, &nilWatch)
	if emptyTier != dispatchcap.TierFullAccess || legacyMode != proto.ModeBypass || legacyOrch != OrchestrationAutonomous ||
		nilRev == nil || !*nilRev || nilWatch == nil || !*nilWatch {
		t.Fatalf("ReconcileOrchestrationPolicyWrite(autonomous) with empty tier: tier=%q mode=%q orch=%q rev=%v watch=%v",
			emptyTier, legacyMode, legacyOrch, nilRev, nilWatch)
	}
}
