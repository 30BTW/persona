package acceptgap

import "testing"

func TestReviewCoveredRequiresCarrierCorrespondence(t *testing.T) {
	findings := "P1 auth token refresh race in auth.go"
	criteria := []string{"Unit tests pass"}
	if !ReviewCovered("Fix auth token refresh race", "todo_follow", "Follow up auth token refresh race", "", criteria, findings, "") {
		t.Fatal("matching follow-up and scope did not cover the review findings")
	}
	if ReviewCovered("Documentation polish", "todo_follow", "Update README documentation", "Polish examples", criteria, findings, "") {
		t.Fatal("unrelated follow-up must not cover the review findings")
	}
	if !ReviewCovered("", "todo_cover", "Carry auth token refresh race fix", "", criteria, findings, "") {
		t.Fatal("matching covered-by carrier text did not cover the review findings")
	}
	if ReviewCovered("", "todo_cover", "Update README documentation", "", criteria, findings, "") {
		t.Fatal("unrelated covered-by carrier must not cover the review findings")
	}
	if ReviewCovered("", "", "Follow up auth token refresh race", "", criteria, findings, "") {
		t.Fatal("empty carrier id must fail closed")
	}
	if ReviewCovered("Fix auth token refresh race", "todo_follow", "Follow up auth token refresh race", "", criteria, "", "") {
		t.Fatal("empty review text must fail closed")
	}
	if !ReviewCovered("Investigate review timeout", "todo_follow", "Review timeout follow-up", "", criteria, "", "Review timeout") {
		t.Fatal("failure text fallback did not cover a matching follow-up")
	}
	multi := "P1 auth token refresh race in auth.go\nP2 database migration rollback drill"
	if ReviewCovered("Fix auth token refresh race", "todo_follow", "Follow up auth token refresh race", "", criteria, multi, "") {
		t.Fatal("covering only one of several review findings must fail closed")
	}
	// A deferred scope that names the finding is not enough when the linked task itself carries unrelated work.
	if ReviewCovered("Fix auth token refresh race", "todo_follow", "Update README documentation", "Documentation polish", criteria, findings, "") {
		t.Fatal("scope matching the finding must not cover an unrelated carrier task")
	}
	if ReviewCovered("Investigate review timeout", "todo_follow", "Update README documentation", "", criteria, "", "Review timeout") {
		t.Fatal("scope matching the failure text must not cover an unrelated carrier task")
	}
	if ReviewCovered("Documentation polish", "todo_follow", "Follow up auth token refresh race", "", criteria, findings, "") {
		t.Fatal("matching carrier must not cover an unrelated deferred scope")
	}
	if !ReviewCovered("Fix auth token refresh race", "todo_follow", "Post-merge follow-up", "Complete auth token refresh race fix", criteria, findings, "") {
		t.Fatal("matching scope and carrier notes did not cover the review findings")
	}
	if !ReviewCovered("Fix auth token refresh race", "todo_follow", "Post-merge follow-up", "", []string{"Complete auth token refresh race fix"}, findings, "") {
		t.Fatal("matching scope and carrier done_when did not cover the review findings")
	}
	// Same shared words but a different work item: both scope and carrier must bind to the finding itself.
	sameWords := "Add integration tests for task acceptance"
	differentWork := "Add integration tests for task cancellation"
	if ReviewCovered(differentWork, "todo_follow", differentWork, "", criteria, sameWords, "") {
		t.Fatal("same shared words with a different work item must not cover the review finding")
	}
	if !ReviewCovered(sameWords, "todo_follow", sameWords, "", criteria, sameWords, "") {
		t.Fatal("exact work item must still cover the review finding")
	}
	// A carrier that drops the distinguishing finding word fails even when the scope matches.
	if ReviewCovered(sameWords, "todo_follow", differentWork, "", criteria, sameWords, "") {
		t.Fatal("carrier naming a different work item must not cover the review finding")
	}
}

func TestReviewCoveredSentencePunctuationDoesNotDeleteDistinctiveWords(t *testing.T) {
	criteria := []string{"Unit tests pass"}
	// A sentence-final period must not turn "acceptance." into position metadata and drop the
	// distinguishing word, which would let a cancellation task cover the acceptance finding.
	findingPeriod := "Add integration tests for task acceptance."
	differentWork := "Add integration tests for task cancellation"
	if ReviewCovered(differentWork, "todo_follow", differentWork, "", criteria, findingPeriod, "") {
		t.Fatal("sentence-final period must not make acceptance metadata: cancellation task covered the acceptance finding")
	}
	if !ReviewCovered("Add integration tests for task acceptance", "todo_follow",
		"Add integration tests for task acceptance.", "", criteria, findingPeriod, "") {
		t.Fatal("the same work item with sentence punctuation must still cover")
	}

	// Comma and parenthesis variants keep the distinctive word too.
	for _, finding := range []string{
		"Add integration tests for task acceptance,",
		"(Add integration tests for task acceptance)",
		"Add integration tests for task acceptance!",
		"Add integration tests for task acceptance?",
	} {
		if ReviewCovered(differentWork, "todo_follow", differentWork, "", criteria, finding, "") {
			t.Fatalf("punctuated finding %q was stripped of its distinguishing word", finding)
		}
	}

	// Dotted semantic identifiers and configuration keys are substantive tokens, not file metadata.
	configFinding := "Wire tasks.require_owner_acceptance into the gate"
	configCarrier := "Wire tasks.require_owner_cancellation into the gate"
	if ReviewCovered(configCarrier, "todo_follow", configCarrier, "", criteria, configFinding, "") {
		t.Fatal("dotted config key with a different terminal segment must not cover the finding")
	}
	if !ReviewCovered(configFinding, "todo_follow", configFinding, "", criteria, configFinding, "") {
		t.Fatal("the exact dotted config key must still cover")
	}
}

func TestReviewCoveredRealPositionMetadataIsOptional(t *testing.T) {
	criteria := []string{"Unit tests pass"}
	// A genuine path with a line reference is metadata and stays optional; the work words bind.
	finding := "P1 auth token refresh race in internal/assistant/acceptgap/review_cover.go:47-55"
	carrier := "Follow up auth token refresh race"
	if !ReviewCovered(carrier, "todo_follow", carrier, "", criteria, finding, "") {
		t.Fatal("matching work words with real path:line metadata must cover the finding")
	}
	// A bare source file with a line anchor is metadata too.
	anchored := "P2 migration rollback drill in db/todo_supervision.go#L519"
	if !ReviewCovered("Migration rollback drill", "todo_follow", "Migration rollback drill", "", criteria, anchored, "") {
		t.Fatal("file#LLine metadata must stay optional while work words bind")
	}
}

func TestIsPositionMetadataClassification(t *testing.T) {
	for _, tc := range []struct {
		chunk string
		want  bool
	}{
		{"review_cover.go", true},
		{"review_cover.go:47", true},
		{"review_cover.go:47-55", true},
		{"todo_supervision.go#L519", true},
		{"todo_supervision.go:455#L519", true},
		{"internal/assistant/x.go", true},
		{"./docs/README.md", true},
		{"config.yaml", true},
		{"query.sql:12", true},
		{"acceptance.", false},
		{"acceptance", false},
		{"tasks.require_owner_acceptance", false},
		{"v2.1", false},
		{"e.g.", false},
		{"cancellation", false},
	} {
		if got := isPositionMetadata(tc.chunk); got != tc.want {
			t.Errorf("isPositionMetadata(%q)=%v want %v", tc.chunk, got, tc.want)
		}
	}
}

// TestSlashPhraseIsIdentityNotPosition pins the narrowed slash-metadata rule: slash-separated work nouns stay
// identity tokens while real path/line suffixes remain position metadata.
func TestSlashPhraseIsIdentityNotPosition(t *testing.T) {
	for _, chunk := range []string{"backup/restore", "login/logout", "read/write", "blocking/failed", "Missing/Waiting"} {
		if isPositionMetadata(chunk) {
			t.Fatalf("%q must be a substantive slash phrase, not position metadata", chunk)
		}
	}
	for _, chunk := range []string{"server/acceptance.go:123", "internal/assistant/x.go", "./docs/README.md", "/usr/local/bin/personad", "../foo/bar"} {
		if !isPositionMetadata(chunk) {
			t.Fatalf("%q must be position metadata", chunk)
		}
	}
	if !CoversRequirement("Verify backup/restore", "Verify backup/restore") {
		t.Fatal("identical slash phrase must cover itself")
	}
	if CoversRequirement("Verify backup/restore", "Verify login/logout") {
		t.Fatal("backup/restore must not be covered by login/logout")
	}
	if !CoversRequirement("Verify backup/restore", "server/internal/x.go:133 Verify backup/restore") {
		t.Fatal("body slash phrase after a real path prefix must still bind")
	}
}

// TestCoversRequirementPolarityConsistent pins negation polarity in both directions.
func TestCoversRequirementPolarityConsistent(t *testing.T) {
	if CoversRequirement("Enable logging", "Do not enable logging") {
		t.Fatal("Enable logging must not be covered by Do not enable logging")
	}
	if CoversRequirement("Do not enable logging", "Enable logging") {
		t.Fatal("Do not enable logging must not be covered by Enable logging")
	}
	if !CoversRequirement("Do not enable logging", "Do not enable logging") {
		t.Fatal("identical negated statement must cover itself")
	}
	if !CoversRequirement("Enable logging", "Enable logging") {
		t.Fatal("identical affirmative statement must cover itself")
	}
	if CoversRequirement("Do not enable logging", "Enable logging now") {
		t.Fatal("negated requirement must not be covered by an affirmative candidate")
	}
}
