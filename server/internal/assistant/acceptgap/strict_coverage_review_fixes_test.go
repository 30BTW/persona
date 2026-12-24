package acceptgap

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestStrictCoverageDirectionAndMorphology pins the P1 review fixes: one-way requirement->candidate coverage,
// no arbitrary four-byte prefix matching, and a single substantive token being enough for an exact short gap.
func TestStrictCoverageDirectionAndMorphology(t *testing.T) {
	cases := []struct {
		name        string
		requirement string
		candidate   string
		want        bool
	}{
		{"generic short candidate cannot cover specific requirement", "Run production smoke tests", "Run smoke tests", false},
		{"four byte prefix must not merge product with production", "Run production smoke tests", "Run product smoke tests", false},
		{"staging must not cover production", "Run production smoke tests", "Run staging smoke tests", false},
		{"exact short gap covers itself", "Verify backups", "Verify backups", true},
		{"different short object rejected", "Verify backups", "Verify metrics", false},
		{"long candidate with extra context covers short requirement", "Run production smoke tests", "Run production smoke tests after deploy", true},
		{"acceptance and cancellation stay distinct", "Add integration tests for task acceptance", "Add integration tests for task cancellation", false},
		{"exact acceptance phrase covers", "Add integration tests for task acceptance", "Add integration tests for task acceptance", true},
		{"verify verification root mapping", "Staging telemetry alert pipeline verification", "Verify staging telemetry alert pipeline", true},
		{"plural inflection", "Integration tests", "Integration test", true},
		{"delete versus verify stays distinct", "Delete backups", "Verify backups", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CoversRequirement(tc.requirement, tc.candidate); got != tc.want {
				t.Fatalf("CoversRequirement(%q, %q)=%v want %v", tc.requirement, tc.candidate, got, tc.want)
			}
		})
	}
}

// TestPositionMetadataIsRemovedAtItsOwnPositionOnly reproduces the review P1 #1 attack: a path chunk containing
// "acceptance" must not delete the same spelling from a body chunk.
func TestPositionMetadataIsRemovedAtItsOwnPositionOnly(t *testing.T) {
	const finding = "server/acceptance.go:123 Add integration tests for task acceptance."
	const cancellation = "Add integration tests for task cancellation"
	const acceptance = "Add integration tests for task acceptance"
	criteria := []string{"Unit tests pass"}

	if ReviewCovered(cancellation, "todo_follow", cancellation, "", criteria, finding, "") {
		t.Fatal("path-borne acceptance token must not be removed globally: cancellation covered the acceptance finding")
	}
	if !ReviewCovered(acceptance, "todo_follow", acceptance, "", criteria, finding, "") {
		t.Fatal("the body occurrence of acceptance must still bind the exact finding")
	}

	// The same attack through a structured Closeout gap and a linked follow-up disposition.
	gap := CloseoutGaps("server/acceptance.go:123 Add integration tests for task acceptance.", "")
	wrong := NewDisposition([]string{acceptance}, cancellation, "todo_follow").
		WithFollowUp(cancellation, "Cancellation flow coverage.")
	if err := AcceptedGapError(nil, gap, "split", "", wrong, func(string, string) bool { return false }); err == nil {
		t.Fatal("Closeout gap with path-prefixed acceptance must not be covered by a cancellation follow-up")
	}
	right := NewDisposition([]string{acceptance}, acceptance, "todo_follow").
		WithFollowUp(acceptance, "Acceptance flow coverage.")
	if err := AcceptedGapError(nil, gap, "split", "", right, func(string, string) bool { return false }); err != nil {
		t.Fatalf("exact acceptance follow-up must cover the path-prefixed gap: %v", err)
	}
}

// TestUnverifiedEvidenceCannotBridgeCloseoutGap reproduces review P1 #3: a Met=false check whose Evidence names
// the real production gap while its criterion/scope/carrier name staging must not bridge the production Closeout
// Missing line.
func TestUnverifiedEvidenceCannotBridgeCloseoutGap(t *testing.T) {
	const criterion = "Run staging smoke tests"
	checks := []assistantwire.ReviewCheck{{
		Criterion: criterion,
		Met:       false,
		Evidence:  "Run production smoke tests",
	}}
	closeout := CloseoutGaps("Run production smoke tests", "")

	wrong := NewDisposition([]string{criterion}, criterion, "todo_follow").
		WithFollowUp(criterion, "Staging smoke suite green.")
	if err := AcceptedGapError(checks, closeout, "split to follow-up", "", wrong, func(string, string) bool { return false }); err == nil {
		t.Fatal("unverified evidence bridged a production Closeout gap through a staging criterion")
	}

	// Positive control: the criterion itself names production and the carrier carries it.
	rightChecks := []assistantwire.ReviewCheck{{
		Criterion: "Run production smoke tests",
		Met:       false,
		Evidence:  "production run pending",
	}}
	right := NewDisposition([]string{"Run production smoke tests"}, "Run production smoke tests", "todo_follow").
		WithFollowUp("Run production smoke tests", "Production smoke suite pending.")
	if err := AcceptedGapError(rightChecks, closeout, "split", "", right, func(string, string) bool { return false }); err != nil {
		t.Fatalf("criterion-covered production gap must settle: %v", err)
	}
}

// TestShortTitleDroppingDistinctiveTokenRejected pins the P1 #2 direction at the disposition level: a short
// carrier title that drops a distinctive gap token (sign-off) must not absorb the Closeout gap.
func TestShortTitleDroppingDistinctiveTokenRejected(t *testing.T) {
	gap := CloseoutGaps("Production sign-off and validation", "")
	short := NewDisposition(nil, "Track production validation separately", "todo_follow").
		WithFollowUp("Production validation", "")
	if err := AcceptedGapError(nil, gap, "split", "", short, func(string, string) bool { return false }); err == nil {
		t.Fatal("short title dropping sign-off must not cover the full gap")
	}
	full := NewDisposition(nil, "Track production sign-off and validation separately", "todo_follow").
		WithFollowUp("Production sign-off and validation", "")
	if err := AcceptedGapError(nil, gap, "split", "", full, func(string, string) bool { return false }); err != nil {
		t.Fatalf("title carrying every gap token must cover: %v", err)
	}
}

// TestSingleTokenExactShortGapNotRejected pins the old "at least two tokens" rejection for identical short gaps.
func TestSingleTokenExactShortGapNotRejected(t *testing.T) {
	if !CoversRequirement("backups", "backups") {
		t.Fatal("single substantive token exact match must cover")
	}
	if CoversRequirement("backups", "metrics") {
		t.Fatal("single token mismatch must fail closed")
	}
	if CoversRequirement("", "anything") {
		t.Fatal("empty requirement must fail closed")
	}
}
