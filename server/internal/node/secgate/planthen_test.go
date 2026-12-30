package secgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPlanThenStateHelpers(t *testing.T) {
	t.Run("readonly_and_invalid_values", func(t *testing.T) {
		if got := ExitPlanThen(true, proto.ModeBypass, proto.ModeBypass); got != "" {
			t.Fatalf("ExitPlanThen(readonly) = %q, want empty", got)
		}
		if got := ExitPlanThen(false, "", proto.ModeBypass); got != proto.ModeBypass {
			t.Fatalf("ExitPlanThen(appMode fallback) = %q, want %q", got, proto.ModeBypass)
		}
		if got := ExitPlanThen(false, "stale_unknown", "acceptEdits"); got != "stale_unknown" {
			t.Fatalf("ExitPlanThen(raw PlanThen) = %q, want stale_unknown", got)
		}
		if got := ResolvedPlanAfterMode("stale_unknown", "acceptEdits", proto.ModeDefault, false); got != "acceptEdits" {
			t.Fatalf("ResolvedPlanAfterMode(stale PlanThen) = %q, want acceptEdits", got)
		}
		if got := ResolvedPlanAfterMode("", "unknown_mode", "also_invalid", false); got != proto.ModeDefault {
			t.Fatalf("ResolvedPlanAfterMode(invalid) = %q, want %q", got, proto.ModeDefault)
		}
		if got := ResolvedPlanAfterMode("", proto.ModePlan, proto.ModeBypass, false); got != proto.ModeBypass {
			t.Fatalf("ResolvedPlanAfterMode(res=plan) = %q, want %q", got, proto.ModeBypass)
		}
		if got := ResolvedPlanAfterMode(proto.ModeBypass, proto.ModeBypass, proto.ModeBypass, true); got != proto.ModeDefault {
			t.Fatalf("ResolvedPlanAfterMode(readonly) = %q, want %q", got, proto.ModeDefault)
		}
	})

	t.Run("decisions", func(t *testing.T) {
		if got := PlanDenyMessage(proto.Resolution{ReceiptMessage: "custom"}); got != "custom" {
			t.Fatalf("PlanDenyMessage(receipt) = %q", got)
		}
		if got := PlanDenyMessage(proto.Resolution{Feedback: "shrink scope"}); !containsAll(got, "打回了这个计划", "shrink scope") {
			t.Fatalf("PlanDenyMessage(feedback) = %q", got)
		}
		var ix proto.Interaction
		PrepareExitPlan([]byte(`{"plan":"Ship"}`), &ix, proto.ModeBypass, true)
		if ix.Kind != proto.IxPlan || ix.Plan != "Ship" || ix.PlanThen != proto.ModeBypass || !ix.PlanSelfEntered {
			t.Fatalf("PrepareExitPlan = %+v", ix)
		}
		dec := PlanAllowDecision([]byte(`{"plan":"p"}`), proto.ModeBypass)
		if dec["behavior"] != "allow" || len(dec["updatedPermissions"].([]any)) != 1 {
			t.Fatalf("PlanAllowDecision = %+v", dec)
		}
	})
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(s) == 0 || !stringsContains(s, sub) {
			return false
		}
	}
	return true
}

func stringsContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return len(sub) == 0
}

func TestPlanThenOfAndFlags(t *testing.T) {
	for _, tc := range []struct{ mode, then, want, flags string }{
		{"plan", proto.ModeBypass, proto.ModeBypass, " --allow-dangerously-skip-permissions"},
		{"plan", "acceptEdits", "acceptEdits", ""},
		{"plan", "", "", ""},
		{"plan", "plan", "", ""},
		{"plan", "workspace", "", ""},
		{"plan", "made-up", "", ""},
		{"default", proto.ModeBypass, "", ""}, // only a start in plan mode has a plan to follow
		{"", proto.ModeBypass, "", ""},
	} {
		if got := PlanThenOf(tc.mode, tc.then, proto.PermissionModes); got != tc.want {
			t.Errorf("PlanThenOf(%q, %q) = %q, want %q", tc.mode, tc.then, got, tc.want)
		}
		if got := PlanThenFlags(tc.mode, tc.then, proto.PermissionModes); got != tc.flags {
			t.Errorf("PlanThenFlags(%q, %q) = %q, want %q", tc.mode, tc.then, got, tc.flags)
		}
	}
}
