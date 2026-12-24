package codereview

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestClipFindingsDetectsMiddleCut(t *testing.T) {
	var b strings.Builder
	b.WriteString("P1 head authentication token refresh race in auth.go\n")
	for i := 0; i < 3000; i++ {
		b.WriteString("filler line number ")
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString("\n")
	}
	b.WriteString("P1 MIDDLE blocking payment reconciliation defect in billing.go\n")
	for i := 0; i < 3000; i++ {
		b.WriteString("more filler ")
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString("\n")
	}
	b.WriteString("P2 tail deployment rollback drill\n")
	raw := b.String()
	if len([]rune(raw)) <= 2*FindingMaxRunes {
		t.Fatalf("fixture must exceed the clip threshold: %d runes", len([]rune(raw)))
	}
	clipped, truncated := ClipFindings(raw)
	if !truncated {
		t.Fatal("ClipFindings must report the middle cut")
	}
	if !FindingsHaveCutMarker(clipped) {
		t.Fatal("clipped findings must carry the exact standalone cut marker")
	}
	if strings.Contains(clipped, "MIDDLE blocking payment reconciliation defect") {
		t.Fatal("the middle blocking finding must be removed from the persisted preview")
	}
}

func TestTruncatedFindingsRefuseTextCoverageButAllowOwnerPaths(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	blocking := assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID("t1"), RunState: assistantwire.AutoReviewRunStateBlocking,
		Outcome: assistantwire.AutoReviewOutcomeBlocking, StartedAt: now.Add(-time.Minute), Now: now,
		Findings:          "P1 head auth race\n" + strings.Repeat("x ", 20000) + "\n…\nP2 tail rollback drill",
		FindingsTruncated: true,
	}
	linked := NewAcceptDisposition("", "todo_follow", "auth race rollback drill", "", "", "", false).
		WithFollowUp("Fix auth token refresh race and rollback drill", "")
	if err := AcceptQualityRefusal(blocking, 0, 0, linked, 30*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "truncated") {
		t.Fatalf("truncated findings must refuse text follow-up coverage, got %v", err)
	}
	covered := NewAcceptDisposition("", "", "", "todo_carrier", "", "", false).
		WithCoveredBy("Fix auth token refresh race and rollback drill", "")
	if err := AcceptQualityRefusal(blocking, 0, 0, covered, 30*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "truncated") {
		t.Fatalf("truncated findings must refuse covered-by text coverage, got %v", err)
	}
	// Non-text lawful dispositions remain available.
	for _, d := range []AcceptDisposition{
		NewAcceptDisposition("", "", "", "", "", "", true),
		NewAcceptDisposition("", "", "", "", "dec_owner", "", false),
		NewAcceptDisposition("", "", "", "", "", "owner explicitly accepted the bounded preview", false),
		NewAcceptDisposition("cannot", "", "", "", "", "", false),
	} {
		if err := AcceptQualityRefusal(blocking, 0, 0, d, 30*time.Minute); err != nil {
			t.Fatalf("non-text disposition must stay allowed for truncated findings: %v", err)
		}
	}
}

func TestHistoricalCutMarkerRefusesTextCoverage(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	// A pre-bool ledger record: only the exact standalone U+2026 marker is present.
	historical := assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID("t1"), RunState: assistantwire.AutoReviewRunStateBlocking,
		Outcome: assistantwire.AutoReviewOutcomeBlocking, StartedAt: now.Add(-time.Minute), Now: now,
		Findings: "P1 head auth race\n" + strings.Repeat("word ", 6000) + "\n…\nP2 tail drill",
	}
	if !FindingsHaveCutMarker(historical.Findings) {
		t.Fatal("fixture must contain the standalone marker")
	}
	linked := NewAcceptDisposition("", "todo_follow", "auth race drill", "", "", "", false).
		WithFollowUp("Fix auth race drill", "")
	if err := AcceptQualityRefusal(historical, 0, 0, linked, 30*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "truncated") {
		t.Fatalf("historical marker record must be treated as truncated, got %v", err)
	}
}

func TestInlineEllipsisDoesNotTriggerTruncation(t *testing.T) {
	if FindingsHaveCutMarker("P1 flaky test ... see the logs for details") {
		t.Fatal("inline ASCII ellipsis must not be treated as a ClipMiddle cut marker")
	}
	if FindingsHaveCutMarker("P1 a long thought… continues on the same line") {
		t.Fatal("an attached U+2026 ellipsis must not be treated as the standalone cut marker")
	}
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	in := assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID("t1"), RunState: assistantwire.AutoReviewRunStateBlocking,
		Outcome: assistantwire.AutoReviewOutcomeBlocking, StartedAt: now.Add(-time.Minute), Now: now,
		Findings: "P1 auth token refresh race ...",
	}
	linked := NewAcceptDisposition("", "todo_follow", "Fix auth token refresh race", "", "", "", false).
		WithFollowUp("Follow up auth token refresh race", "")
	if err := AcceptQualityRefusal(in, 0, 0, linked, 30*time.Minute); err != nil {
		t.Fatalf("ordinary inline ellipsis must not block text coverage: %v", err)
	}
}
