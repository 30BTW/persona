package acceptgap

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCloseoutStrictBindingRejectsSwappedDistinctiveWord(t *testing.T) {
	match := acceptlanding.DeclinesGap
	gap := CloseoutGaps("Run production smoke tests", "")

	// A follow-up that runs staging smoke tests must not absorb the production gap, even though
	// most of the prose overlaps.
	wrongFollowUp := NewDisposition([]string{"Run production smoke tests"}, "Run staging smoke tests", "todo_follow").
		WithFollowUp("Run staging smoke tests", "Execute the staging smoke suite.")
	if err := AcceptedGapError(nil, gap, "split", "", wrongFollowUp, match); err == nil {
		t.Fatal("staging follow-up covered the production Closeout gap")
	}

	// The same swap through a registered covered-by carrier fails closed too.
	wrongCoveredBy := NewDisposition(nil, "", "").
		WithCoveredBy("todo_carrier", "Run staging smoke tests", "Staging smoke tests pass")
	if err := AcceptedGapError(nil, gap, "carried", "", wrongCoveredBy, match); err == nil {
		t.Fatal("staging covered-by carrier absorbed the production Closeout gap")
	}

	// The genuinely matching production carrier still settles the gap.
	right := NewDisposition([]string{"Run production smoke tests"}, "Run production smoke tests", "todo_follow").
		WithFollowUp("Production verification", "Run production smoke tests against the release cluster.")
	if err := AcceptedGapError(nil, gap, "split", "", right, match); err != nil {
		t.Fatalf("matching production follow-up must cover the gap: %v", err)
	}
}

func TestCloseoutBridgeRequiresDualScopeAndCarrierCoverage(t *testing.T) {
	match := acceptlanding.DeclinesGap
	const gapText = "Add integration tests for task acceptance"
	checks := []assistantwire.ReviewCheck{{Criterion: gapText, Met: false, Evidence: "Not run"}}
	closeout := CloseoutGaps(gapText, "")

	// The exact attack: the unmet check and the Closeout Missing share wording, the deferred scope
	// matches it, but the linked follow-up is an unrelated cancellation task. The check must not
	// enter the bridge set, so the Closeout gap stays refused.
	unrelated := NewDisposition([]string{gapText}, gapText, "todo_follow").
		WithFollowUp("Add integration tests for task cancellation", "Cancellation flow coverage.")
	if err := AcceptedGapError(checks, closeout, "split to follow-up", "", unrelated, match); err == nil {
		t.Fatal("scope-only check coverage bridged the Closeout gap through an unrelated follow-up")
	}

	// A follow-up whose carrier text genuinely carries the check admits it to the bridge set.
	covering := NewDisposition([]string{gapText}, gapText, "todo_follow").
		WithFollowUp("Acceptance coverage follow-up", "Add integration tests for task acceptance.")
	if err := AcceptedGapError(checks, closeout, "split", "", covering, match); err != nil {
		t.Fatalf("dual-covered check should bridge the identical Closeout gap: %v", err)
	}

	// A leading action verb and morphological variants remain compatible with strict binding when the
	// disposition text covers the full gap wording.
	variantChecks := []assistantwire.ReviewCheck{{Criterion: "Run production canary validation pending live release window", Met: false, Evidence: "pending"}}
	variantGap := CloseoutGaps("Production canary validation pending live release window", "")
	variant := NewDisposition([]string{"Run production canary validation"}, "Run production canary validation pending live release window", "todo_follow").
		WithFollowUp("Run production canary validation pending live release window", "")
	if err := AcceptedGapError(variantChecks, variantGap, "split", "", variant, match); err != nil {
		t.Fatalf("criterion with action verb must still bind the reworded gap: %v", err)
	}
	telemetryGap := CloseoutGaps("Staging telemetry alert pipeline verification", "")
	telemetry := NewDisposition(nil, "Verify staging telemetry alert pipeline", "todo_follow").
		WithFollowUp("Verify staging telemetry alert pipeline.", "")
	if err := AcceptedGapError(nil, telemetryGap, "split", "", telemetry, match); err != nil {
		t.Fatalf("verify/verification morphological variant must bind: %v", err)
	}
}

func TestCloseoutBridgeRejectsFuzzyWordSwap(t *testing.T) {
	covered := []string{"Run production smoke tests"}
	if BridgesCoveredGap("Run staging smoke tests", covered) {
		t.Fatal("fuzzy bridge must not connect production and staging smoke tests")
	}
	if !BridgesCoveredGap("Run production smoke tests", []string{"Run production smoke tests on release"}) {
		t.Fatal("a criterion that covers the gap with extra context must bridge")
	}
	if BridgesCoveredGap("Run production smoke tests on release", covered) {
		t.Fatal("a shorter criterion must not bridge a more specific gap")
	}
}
