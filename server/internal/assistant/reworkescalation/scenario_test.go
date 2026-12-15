package reworkescalation

import (
	"encoding/json"
	"testing"
)

// The owner's live configuration: every economy collaboration tier is an ordered
// [seed, codex gpt-6.2-sol max] ladder. Two counted reworks must move the second
// decision to candidate 2 (the codex candidate).
func TestEconomyTierTwoReworksMoveToCandidateTwo(t *testing.T) {
	raw := json.RawMessage(`{
		"enabled": true,
		"idle_failure": true,
		"top_action": "retry_top",
		"excluded_kinds": ["external_input", "substantive_new"],
		"ladders": {"dev": ["retry", "next", "stay"], "core": ["retry", "next", "stay"],
			"review": ["retry", "next", "stay"], "writing": ["retry", "next", "stay"], "fast": ["retry", "next", "stay"]}
	}`)
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	// Candidate 0 (seed) advertises no effort levels; candidate 1 is codex.
	efforts := [][]string{nil, {"minimal", "low", "medium", "high", "xhigh", "max", "ultra"}}

	// First rework: one counted round -> retry on seed (same candidate).
	v1, k1 := []string{"rework"}, []string{"repeated_error"}
	p1 := PlanForRound(cfg, PlanInput("dev", "repeated_error", false, v1, k1, "", efforts[0], 0, 2))
	a1, idx1, _ := ResolveTarget(p1, 0, 2, efforts, "")
	if p1.Count != 1 || a1 != ActionRetry || idx1 != 0 {
		t.Fatalf("round1 = count%d %s idx%d, want retry/0", p1.Count, a1, idx1)
	}

	// Second rework: the ledger now has two counted rounds -> next candidate (codex, index 1).
	v2, k2 := []string{"rework", "rework"}, []string{"repeated_error", "low_roi_edge"}
	p2 := PlanForRound(cfg, PlanInput("dev", "low_roi_edge", false, v2, k2, "", efforts[0], 0, 2))
	a2, idx2, _ := ResolveTarget(p2, 0, 2, efforts, "")
	if p2.Count != 2 || a2 != ActionNext || idx2 != 1 {
		t.Fatalf("round2 = count%d %s idx%d, want next/1 (codex)", p2.Count, a2, idx2)
	}
}

// An excluded kind (the owner supplied external input) does not advance the ladder even after rounds.
func TestExcludedKindDoesNotAdvance(t *testing.T) {
	cfg := enabledCfg()
	v, k := []string{"rework", "rework"}, []string{"external_input", "external_input"}
	p := PlanForRound(cfg, PlanInput("dev", "external_input", false, v, k, "max", nil, 0, 2))
	if p.Action != ActionRetry || p.Count != 0 {
		t.Fatalf("external-input rounds must not count: %+v", p)
	}
}
