package reworkescalation

import (
	"encoding/json"
	"testing"

	"pgregory.net/rapid"
)

// kindChoices covers both counted and isolated review kinds. An empty kind is a
// legacy/auto review and counts toward the ladder; the two listed kinds are the
// configured exclusions and must never spin the counter.
var kindChoices = []string{"", "repeated_error", "low_roi_edge", "external_input", "substantive_new"}

var ladderVerdictChoices = []string{"rework", "accepted"}

func isExcludedKind(kind string, excluded []string) bool {
	if kind == "" {
		return false
	}
	for _, e := range excluded {
		if e == kind {
			return true
		}
	}
	return false
}

// rapidWindowCounts models the documented window: qualifying reworks after the
// last accepted boundary, with excluded kinds contributing nothing. Every
// generated history ends in a rework, matching the production review call shape.
func rapidWindowCounts(verdicts, kinds []string, excluded []string) int {
	n := 0
	for i := len(verdicts) - 1; i >= 0; i-- {
		switch verdicts[i] {
		case "rework":
			if !isExcludedKind(kinds[i], excluded) {
				n++
			}
		case "accepted":
			return n
		}
	}
	return n
}

// TestRapidFailureWindowStateMachine replays bounded review sequences and checks
// that the ladder count and default action always agree with an independent
// window model. Excluded rounds and accepted boundaries must not inflate the count
// (anti-spin coverage), and the planner never names an action outside the closed set.
func TestRapidFailureWindowStateMachine(t *testing.T) {
	cfg := enabledCfg()
	excluded := cfg.ExcludedKinds()

	rapid.Check(t, func(rt *rapid.T) {
		length := rapid.IntRange(1, 10).Draw(rt, "length")
		verdicts := make([]string, 0, length)
		kinds := make([]string, 0, length)
		// Build a prefix that always ends on a rework: append accepted markers only
		// before the final rework round.
		for i := 0; i < length-1; i++ {
			verdicts = append(verdicts, rapid.SampledFrom(ladderVerdictChoices).Draw(rt, "verdict"))
			kinds = append(kinds, rapid.SampledFrom(kindChoices).Draw(rt, "kind"))
		}
		lastKind := rapid.SampledFrom(kindChoices).Draw(rt, "last-kind")
		verdicts = append(verdicts, "rework")
		kinds = append(kinds, lastKind)

		in := PlanInput("dev", lastKind, false, verdicts, kinds, "max", nil, 0, 3)
		plan := PlanForRound(cfg, in)

		// Closed action set.
		switch plan.Action {
		case ActionRetry, ActionEffortUp, ActionNext, ActionStay, TopOwner:
		default:
			rt.Fatalf("action %q outside the closed set", plan.Action)
		}

		if isExcludedKind(lastKind, excluded) {
			// An isolated current round keeps the ordinary send and advances nothing.
			if plan.Action != ActionRetry || plan.Count != 0 {
				rt.Fatalf("excluded current round kind=%q plan=%+v, want retry/count0", lastKind, plan)
			}
			return
		}

		wantCount := rapidWindowCounts(verdicts, kinds, excluded)
		if plan.Count != wantCount {
			rt.Fatalf("count=%d want %d for verdicts=%v kinds=%v", plan.Count, wantCount, verdicts, kinds)
		}
		if plan.Count < 1 {
			rt.Fatalf("qualifying final round must count at least one, got %d", plan.Count)
		}

		// Default ladder on a candidate that is never at the top (index 0, of 3).
		wantAction := ActionStay
		switch {
		case wantCount == 1:
			wantAction = ActionRetry
		case wantCount == 2:
			wantAction = ActionNext
		}
		if plan.Action != wantAction {
			rt.Fatalf("count=%d action=%q, want %q (verdicts=%v kinds=%v)",
				wantCount, plan.Action, wantAction, verdicts, kinds)
		}

		// A "next" decision must resolve to a valid in-range next candidate.
		if plan.Action == ActionNext {
			action, idx, _ := ResolveTarget(plan, 0, 3, [][]string{nil}, "max")
			if action != ActionNext || idx != 1 || idx >= 3 {
				rt.Fatalf("next target resolved to action=%q idx=%d outside [0,3)", action, idx)
			}
		}
	})
}

// TestRapidPlanRespectsCandidateBound generates arbitrary candidate positions and
// configurations and asserts the resolved continuation index never leaves the
// tier list and a next cell at the top is mapped to retry/owner.
func TestRapidPlanRespectsCandidateBound(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		candidate := rapid.IntRange(-1, 4).Draw(rt, "candidate")
		of := rapid.IntRange(1, 5).Draw(rt, "of")
		// Production routing rows are consistent: either an explicit override (-1)
		// or an index inside the tier list. Constrain to that reachable shape.
		if candidate >= of {
			candidate = -1
		}
		topAction := rapid.SampledFrom([]string{TopRetryTop, TopOwner}).Draw(rt, "top-action")

		cfg := enabledCfg()
		cfg.topAction = topAction
		cfg.ladders["dev"] = []string{ActionNext, ActionStay}

		// One counted failure selects the first cell ("next"); the planner then maps
		// that cell at the top to retry-top/owner, or keeps next with a valid index.
		verdicts := []string{"rework"}
		kinds := []string{"repeated_error"}
		in := PlanInput("dev", "repeated_error", false, verdicts, kinds, "max", nil, candidate, of)
		plan := PlanForRound(cfg, in)

		atTop := of <= 1 || candidate < 0 || candidate >= of-1
		if atTop {
			if plan.Action != ActionRetry && plan.Action != TopOwner {
				rt.Fatalf("top candidate must map next to retry/owner, got %q (%+v)", plan.Action, plan)
			}
		} else if plan.Action != ActionNext {
			rt.Fatalf("non-top candidate should keep next, got %q (%+v)", plan.Action, plan)
		}

		action, idx, _ := ResolveTarget(plan, candidate, of, [][]string{nil}, "max")
		switch action {
		case ActionNext:
			if idx != candidate+1 || idx < 0 || idx >= of {
				rt.Fatalf("next index %d out of range for candidate=%d of=%d", idx, candidate, of)
			}
		case ActionRetry, ActionStay, TopOwner, ActionEffortUp:
			if idx < -1 || (idx >= 0 && idx >= of) {
				rt.Fatalf("resolved index %d out of range for of=%d", idx, of)
			}
		default:
			rt.Fatalf("unexpected resolved action %q", action)
		}
	})
}

// TestRapidExcludedKindsAreNormalized checks that padding an accepted kind with
// whitespace is validated and then stored trimmed, so exclusion still applies.
func TestRapidExcludedKindsAreNormalized(t *testing.T) {
	kinds := []string{"", "external_input", "substantive_new", "repeated_error", "low_roi_edge"}
	rapid.Check(t, func(rt *rapid.T) {
		rawKinds := make([]string, 0, 3)
		want := make([]string, 0, 3)
		for i := 0; i < 3; i++ {
			k := rapid.SampledFrom(kinds).Draw(rt, "kind")
			if k == "" {
				// Empty entries are accepted but have no effect; skip them to keep the
				// normalization assertion about real kinds.
				continue
			}
			padded := "  " + k + "\t"
			rawKinds = append(rawKinds, padded)
			want = append(want, k)
		}
		if len(want) == 0 {
			return
		}
		doc, err := json.Marshal(map[string]any{"enabled": true, "excluded_kinds": rawKinds})
		if err != nil {
			rt.Fatal(err)
		}
		cfg, err := Parse(doc)
		if err != nil {
			rt.Fatalf("Parse(%v): %v", rawKinds, err)
		}
		got := cfg.ExcludedKinds()
		if len(got) != len(want) {
			rt.Fatalf("ExcludedKinds=%v want %v (trimmed)", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				rt.Fatalf("ExcludedKinds=%v want %v (trimmed)", got, want)
			}
			if cfg.Counts(want[i]) {
				rt.Fatalf("kind %q must be excluded after whitespace normalization", want[i])
			}
		}
	})
}

// TestParseTrimsExcludedKinds is the deterministic case for validation/storage
// symmetry: whitespace-padded entries are accepted and must be stored trimmed so
// exact matching in CountsTowardLadder still treats them as isolated rounds.
func TestParseTrimsExcludedKinds(t *testing.T) {
	cfg, err := Parse(json.RawMessage(`{"enabled":true,"excluded_kinds":[" external_input ","substantive_new"]}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := []string{"external_input", "substantive_new"}
	got := cfg.ExcludedKinds()
	if len(got) != len(want) {
		t.Fatalf("ExcludedKinds = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ExcludedKinds = %v, want trimmed %v", got, want)
		}
	}
	if cfg.Counts("external_input") || cfg.Counts("substantive_new") {
		t.Fatalf("whitespace-padded excluded kinds must remain isolated: %v", got)
	}
}
