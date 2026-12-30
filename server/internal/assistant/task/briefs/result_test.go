package briefs

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The card's one line for a shortfall: only criteria not met, the first three and how many more; nothing when all
// were met or only some were not checked (#10380).
func TestNotMetLine(t *testing.T) {
	r := &BriefResult{Criteria: []BriefCriterion{{Criterion: "PR merged", State: "met"},
		{Criterion: "a test covers it", State: "not_met"}, {Criterion: "changelog", State: "unchecked"}}}
	if got, want := NotMetLine(i18n.En, r), "**Not met**: a test covers it"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, c := range []string{"b", "c", "d", "e"} {
		r.Criteria = append(r.Criteria, BriefCriterion{Criterion: c, State: "not_met"})
	}
	if got, want := NotMetLine(i18n.En, r), "**Not met**: a test covers it; b; c and 2 more"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if NotMetLine(i18n.En, nil) != "" || NotMetLine(i18n.En, &BriefResult{Criteria: []BriefCriterion{{Criterion: "x", State: "unchecked"}}}) != "" {
		t.Fatal("a line with nothing missed")
	}
}
