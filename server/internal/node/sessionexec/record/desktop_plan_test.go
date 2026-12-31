package record

import (
	"testing"

	"pgregory.net/rapid"
)

// TestRapidDesktopPlanTransition drives the resume plan-state transition
// against an independent model.
func TestRapidDesktopPlanTransition(t *testing.T) {
	modes := []string{"", "default", "acceptEdits", "auto", "plan"}
	rapid.Check(t, func(rt *rapid.T) {
		currentPlan := rapid.Bool().Draw(rt, "currentPlan")
		currentThen := rapid.SampledFrom(modes).Draw(rt, "currentThen")
		askedThen := rapid.SampledFrom(modes).Draw(rt, "askedThen")

		gotPlan, gotThen, gotChanged := DesktopPlanTransition(currentPlan, currentThen, askedThen)

		wantThen := currentThen
		if askedThen != "" {
			wantThen = askedThen
		}
		wantChanged := !currentPlan || currentThen != wantThen
		if !gotPlan {
			rt.Fatalf("plan flag must become true")
		}
		if gotThen != wantThen {
			rt.Fatalf("then = %q, want %q (cur=%q asked=%q)", gotThen, wantThen, currentThen, askedThen)
		}
		if gotChanged != wantChanged {
			rt.Fatalf("changed = %v, want %v", gotChanged, wantChanged)
		}
	})
}
