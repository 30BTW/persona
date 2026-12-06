package models

import (
	"testing"
)

func TestReplacementPriorityAndTaskClassification(t *testing.T) {
	if pAgy, pClaude, pWrapper, pPi, pCodex :=
		replacementPriority("agy", "agy"),
		replacementPriority("claude", "claude"),
		replacementPriority("gw-custom", ""),
		replacementPriority("pi", "pi"),
		replacementPriority("codex", "codex"); !(pAgy < pClaude && pClaude == pWrapper && pWrapper < pPi && pPi < pCodex) {
		t.Fatalf("unexpected priority order: agy=%d claude=%d wrapper=%d pi=%d codex=%d",
			pAgy, pClaude, pWrapper, pPi, pCodex)
	}

	cases := []struct {
		name string
		tier string
		desc string
		want bool
	}{
		{name: "dev tier", tier: "dev", desc: "Development, debugging and research", want: false},
		{name: "core tier", tier: "core", desc: "Core design and implementation", want: false},
		{name: "research tier", tier: "research", desc: "Long-context research", want: false},
		{name: "deploy tier", tier: "deploy", desc: "Follow a runbook", want: true},
		{name: "ops tier", tier: "ops", desc: "Routine operations", want: true},
		{name: "localized ops desc", tier: "custom", desc: "按手册执行运维部署", want: true},
		{name: "mixed dev and deploy stays non-ops", tier: "dev-deploy", desc: "Development and deployment", want: false},
	}
	for _, tc := range cases {
		if got := IsRunbookOpsTier(tc.tier, tc.desc); got != tc.want {
			t.Errorf("%s: isRunbookOpsTier(%q, %q) = %v, want %v", tc.name, tc.tier, tc.desc, got, tc.want)
		}
	}
}
