package acceptgap

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestBridgesCoveredGapConstrainsReference pins the one-way bridge direction: a generic verified check can never
// settle a more specific Closeout gap; the bridge reference must cover the gap tokens.
func TestBridgesCoveredGapConstrainsReference(t *testing.T) {
	gap := "Run production smoke tests"
	if BridgesCoveredGap(gap, []string{"Run smoke tests"}) {
		t.Fatal("generic Met:true check must not bridge the specific production gap")
	}
	metChecks := []assistantwire.ReviewCheck{{Criterion: "Run smoke tests", Met: true, Evidence: "ran"}}
	d := NewDisposition(nil, "Run smoke tests", "todo_follow").WithFollowUp("Run smoke tests", "")
	if err := AcceptedGapError(metChecks, CloseoutGaps(gap, ""), "ok", "", d, func(string, string) bool { return false }); err == nil {
		t.Fatal("Met:true generic check bridged the specific production gap")
	}
	unmet := []assistantwire.ReviewCheck{{Criterion: "Run smoke tests", Met: false, Evidence: "x"}}
	if err := AcceptedGapError(unmet, CloseoutGaps(gap, ""), "split", "", d, func(string, string) bool { return false }); err == nil {
		t.Fatal("double-covered generic unmet check bridged the specific production gap")
	}
	specific := []assistantwire.ReviewCheck{{Criterion: "Run production smoke tests", Met: true}}
	dSpecific := NewDisposition(nil, "Run production smoke tests", "todo_follow").WithFollowUp("Run production smoke tests", "")
	if err := AcceptedGapError(specific, CloseoutGaps(gap, ""), "ok", "", dSpecific, func(string, string) bool { return false }); err != nil {
		t.Fatalf("specific Met:true criterion should bridge the identical gap: %v", err)
	}
}

func TestAcceptanceGapTextCorrespondenceIsConservative(t *testing.T) {
	for _, tc := range []struct {
		name, a, b string
		want       bool
	}{
		{"normalized exact", "Production  validation", "production validation", true},
		{"added closeout word", "Production validation", "Production sign-off and validation", true},
		{"same topic with extra action", "Production validation", "Complete production validation on a real release", true},
		{"one long shared word", "production", "production sign-off", false},
		{"unrelated prose", "Documentation polish", "Production sign-off and validation", false},
		{"generic shared words", "remaining work", "missing validation pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Correspond(tc.a, tc.b); got != tc.want {
				t.Fatalf("correspond(%q, %q)=%v want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestCoversWithTitle(t *testing.T) {
	followTitle := "Post-merge release follow-up"
	followParts := FollowUpParts(
		followTitle,
		"1. Complete production validation on a real release cluster.\n2. Verify staging telemetry alert pipeline.\n3. Documentation polish for README examples.",
		"Verify canary rollback drill",
	)

	for _, tc := range []struct {
		name          string
		scope         string
		followUpID    string
		followUpTitle string
		followUp      []string
		gapText       string
		gapCriterion  string
		want          bool
	}{
		{
			name:          "title scope bridges to notes gap",
			scope:         "Post-merge release follow-up",
			followUpID:    "todo_follow",
			followUpTitle: followTitle,
			followUp:      followParts,
			gapText:       "Production validation on a real release cluster",
			want:          true,
		},
		{
			name:          "title scope bridges to done_when criterion",
			scope:         "Post-merge release follow-up",
			followUpID:    "todo_follow",
			followUpTitle: followTitle,
			followUp:      followParts,
			gapText:       "Canary rollback drill pending",
			want:          true,
		},
		{
			name:          "title scope fails closed for uncovered gap",
			scope:         "Post-merge release follow-up",
			followUpID:    "todo_follow",
			followUpTitle: followTitle,
			followUp:      followParts,
			gapText:       "Database migration schema lock audit",
			want:          false,
		},
		{
			name:          "sibling note bullet cannot cover another note item",
			scope:         "Documentation polish for README examples",
			followUpID:    "todo_follow",
			followUpTitle: followTitle,
			followUp:      followParts,
			gapText:       "Production validation on a real release cluster",
			want:          false,
		},
		{
			name:          "multi-clause scope settles each listed gap",
			scope:         "Production canary validation; Telemetry alert pipeline verification; Rollback rehearsal",
			followUpID:    "todo_follow",
			followUpTitle: "Follow up remaining checks",
			followUp:      FollowUpParts("Follow up remaining checks", ""),
			gapText:       "Telemetry alert pipeline verification pending real traffic",
			want:          true,
		},
		{
			name:          "multi-clause scope fails closed on unrelated gap",
			scope:         "Production canary validation; Telemetry alert pipeline verification; Rollback rehearsal",
			followUpID:    "todo_follow",
			followUpTitle: "Follow up remaining checks",
			followUp:      FollowUpParts("Follow up remaining checks", ""),
			gapText:       "Database migration rollback drill",
			want:          false,
		},
		{
			name:          "punctuation difference normalized by Mentions",
			scope:         "Production validation - real cluster",
			followUpID:    "todo_follow",
			followUpTitle: "Follow up remaining checks",
			followUp:      FollowUpParts("Follow up remaining checks", ""),
			gapText:       "Production validation (real cluster).",
			want:          true,
		},
		{
			name:          "missing followUpID always fails closed",
			scope:         "Post-merge release follow-up",
			followUpID:    "",
			followUpTitle: followTitle,
			followUp:      followParts,
			gapText:       "Production validation on a real release cluster",
			want:          false,
		},
		{
			name:          "missing scope always fails closed",
			scope:         "   ",
			followUpID:    "todo_follow",
			followUpTitle: followTitle,
			followUp:      followParts,
			gapText:       "Production validation on a real release cluster",
			want:          false,
		},
		{
			name:         "empty gapText fails closed when criterion is unrelated",
			scope:        "Unrelated typo cleanup",
			followUpID:   "todo_follow",
			gapText:      "",
			gapCriterion: "Verify canary rollback drill",
			want:         false,
		},
		{
			name:         "whitespace gapText fails closed when criterion is unrelated",
			scope:        "Unrelated typo cleanup",
			followUpID:   "todo_follow",
			gapText:      "   \t\n  ",
			gapCriterion: "Verify canary rollback drill",
			want:         false,
		},
		{
			name:         "empty gapText still matches explicit gapCriterion",
			scope:        "Verify canary rollback drill",
			followUpID:   "todo_follow",
			gapText:      "",
			gapCriterion: "Verify canary rollback drill",
			want:         true,
		},
		{
			name:       "empty gapText and empty criterion fail closed",
			scope:      "Post-merge release follow-up",
			followUpID: "todo_follow",
			gapText:    "",
			want:       false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CoversWithTitle(tc.scope, tc.followUpID, tc.followUpTitle, tc.followUp, tc.gapText, tc.gapCriterion)
			if got != tc.want {
				t.Fatalf("CoversWithTitle()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestBridgesCoveredGap(t *testing.T) {
	// Only stable criterion text is ever added to the bridge set; the Closeout gap must be covered by the
	// reference (gap -> criterion), so a verbose/specific Closeout line cannot be settled by a generic check.
	covered := []string{
		"完成线上灰度验收",
		"Production canary validation on live release",
	}
	if !BridgesCoveredGap("Production canary validation", covered) {
		t.Fatal("a specific criterion covering the Closeout gap must bridge")
	}
	if BridgesCoveredGap("Production canary validation on live release", []string{"Production canary validation"}) {
		t.Fatal("a shorter generic criterion must not bridge a more specific Closeout gap")
	}
	if BridgesCoveredGap("Database migration rollback drill", covered) {
		t.Fatal("unrelated Closeout gap must not be bridged")
	}
	if BridgesCoveredGap("Another task not run", []string{"Not run"}) {
		t.Fatal("a function-word-only criterion must not bridge an unrelated Closeout gap")
	}
	// Unverified evidence wording is not a bridge reference even when it overlaps the Closeout line.
	if BridgesCoveredGap("Run production smoke tests", []string{"Run staging smoke tests"}) {
		t.Fatal("swapped qualifier must not bridge")
	}
}

func TestDeclinesAndRefusalError(t *testing.T) {
	exactMatch := func(text, gap string) bool {
		return strings.Contains(strings.ToLower(text), "no follow-up: "+strings.ToLower(gap)+". reason:")
	}
	if !Declines("No follow-up: Production validation. Reason: retired.", "long >300 rune evidence pending", "Production validation", exactMatch) {
		t.Fatal("expected criterion decline to match")
	}
	if Declines("No follow-up: Other criterion. Reason: retired.", "long >300 rune evidence pending", "Production validation", exactMatch) {
		t.Fatal("wrong criterion must not decline")
	}
	err := RefusalError("check evidence", 2, strings.Repeat("x", 320), "Production validation")
	if err == nil || !strings.Contains(err.Error(), "check evidence, check 2") || !strings.Contains(err.Error(), `criterion "Production validation"`) {
		t.Fatalf("unexpected refusal error: %v", err)
	}
}

func TestScopePartsPreservesDottedTokens(t *testing.T) {
	parts := ScopeParts("Verify v2.1 API in auth.go; Run production validation.")
	want := []string{
		"Verify v2.1 API in auth.go; Run production validation.",
		"Verify v2.1 API in auth.go",
		"Run production validation",
	}
	if !slices.Equal(parts, want) {
		t.Fatalf("ScopeParts() = %#v want %#v", parts, want)
	}
}
