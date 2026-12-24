package acceptgap

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCriterionGapAdvisoryAndUnmet(t *testing.T) {
	if _, ok := CriterionGap(assistantwire.ReviewCheck{Criterion: "Production validation", Met: true, Evidence: "CI pending"}, 0, []string{"Production validation"}); ok {
		t.Fatal("Met: true evidence wording must stay advisory and never create a criterion gap")
	}
	gap, ok := CriterionGap(assistantwire.ReviewCheck{Criterion: "Production validation", Met: false, Evidence: "Not run"}, 1, []string{"Production validation"})
	if !ok || gap.Source() != "unmet criterion" || gap.CheckIndex() != 2 || gap.Criterion() != "Production validation" {
		t.Fatalf("unmet criterion gap = %+v ok=%v", gap, ok)
	}
}

func TestCloseoutGapGatingDispositions(t *testing.T) {
	doneWhen := []string{"Ship code fix", "Complete production validation"}
	checks := []assistantwire.ReviewCheck{{Criterion: "Ship code fix", Met: true, Evidence: "PR merged"}}
	match := acceptlanding.DeclinesGap

	t.Run("bare closeout Missing and Waiting refused", func(t *testing.T) {
		for _, tc := range []struct {
			gaps []Gap
			want string
		}{
			{CloseoutGaps("Production validation", ""), "Closeout Missing"},
			{CloseoutGaps("", "Platform approval"), "Closeout Waiting"},
		} {
			err := AcceptedGapError(checks, tc.gaps, "All work is finished", "", NewDisposition(doneWhen, "", ""), match)
			if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("bare %s not refused: %v", tc.want, err)
			}
		}
	})

	t.Run("linked follow-up covers closeout gap", func(t *testing.T) {
		d := NewDisposition(doneWhen, "Production validation on a real release cluster", "todo_follow").
			WithFollowUp("Post-merge verification", "Production validation on a real release cluster.")
		if err := AcceptedGapError(checks, CloseoutGaps("Production validation on a real release cluster", ""), "Accepted with linked follow-up", "", d, match); err != nil {
			t.Fatalf("linked follow-up did not cover closeout gap: %v", err)
		}
		if err := AcceptedGapError(checks, CloseoutGaps("", "Platform approval"), "", "", d, match); err == nil {
			t.Fatal("unrelated closeout gap must fail closed")
		}
	})

	t.Run("covered unmet check bridges matching closeout gap", func(t *testing.T) {
		unmet := []assistantwire.ReviewCheck{
			{Criterion: "Ship code fix", Met: true, Evidence: "PR merged"},
			{Criterion: "Production canary validation pending live release", Met: false, Evidence: "Production validation is pending live release"},
		}
		d := NewDisposition(doneWhen, "Production canary validation pending live release", "todo_follow").
			WithFollowUp("Production canary validation pending live release", "Production canary validation pending live release.")
		if err := AcceptedGapError(unmet, CloseoutGaps("", "Production canary validation pending live release"), "Split to follow-up", "", d, match); err != nil {
			t.Fatalf("covered check criterion did not bridge closeout gap: %v", err)
		}
		if err := AcceptedGapError(unmet, CloseoutGaps("", "Database migration rollback drill"), "Split to follow-up", "", d, match); err == nil {
			t.Fatal("unrelated closeout gap must not be bridged by a covered check")
		}
	})

	t.Run("explicit no follow-up rationale settles closeout gap", func(t *testing.T) {
		note := "No follow-up: Production validation. Reason: The experiment was retired."
		if err := AcceptedGapError(checks, CloseoutGaps("Production validation", ""), note, "", NewDisposition(doneWhen, "", ""), match); err != nil {
			t.Fatalf("explicit decline did not settle closeout gap: %v", err)
		}
		if err := AcceptedGapError(checks, CloseoutGaps("Production validation", ""), "No follow-up: Production validation.", "", NewDisposition(doneWhen, "", ""), match); err == nil {
			t.Fatal("reason-free decline must not settle closeout gap")
		}
	})

	t.Run("covered-by task settles closeout gap only when carrier covers it", func(t *testing.T) {
		d := NewDisposition(doneWhen, "", "").WithCoveredBy("todo_carrier", "Complete production validation", "Production validation on a real release cluster")
		if err := AcceptedGapError(checks, CloseoutGaps("Production validation", ""), "Carried by open task", "", d, match); err != nil {
			t.Fatalf("covered-by disposition did not settle closeout gap: %v", err)
		}
		unrelated := NewDisposition(doneWhen, "", "").WithCoveredBy("todo_docs", "Update README documentation", "Documentation polish")
		if err := AcceptedGapError(checks, CloseoutGaps("Production validation", ""), "Carried by open task", "", unrelated, match); err == nil {
			t.Fatal("unrelated covered-by carrier must not settle closeout gap")
		}
		unknown := NewDisposition(doneWhen, "", "").WithCoveredBy("todo_carrier", "", "")
		if err := AcceptedGapError(checks, CloseoutGaps("Production validation", ""), "Carried by open task", "", unknown, match); err == nil {
			t.Fatal("covered-by without carrier text must fail closed")
		}
	})

	t.Run("scope-only linked follow-up cannot hide closeout gap behind unrelated carrier", func(t *testing.T) {
		d := NewDisposition(doneWhen, "Complete production validation", "todo_follow").
			WithFollowUp("Update README documentation", "Documentation polish")
		if err := AcceptedGapError(checks, CloseoutGaps("Production validation", ""), "Split to follow-up", "", d, match); err == nil {
			t.Fatal("unrelated follow-up carrier must not settle closeout gap")
		}
	})

	t.Run("complete criteria proof only marks disposed checks", func(t *testing.T) {
		unmet := []assistantwire.ReviewCheck{{Criterion: "Ship code fix", Met: false, Evidence: "Not run"}}
		d := NewDisposition(doneWhen, "Ship code fix", "todo_follow").WithFollowUp("Ship code fix", "")
		proof := CompleteCriteria(doneWhen, unmet, "Deferred", "", d, match)
		if !proof[0].Met || proof[0].Evidence != "Explicit gap disposition recorded in the review" || unmet[0].Met {
			t.Fatalf("proof=%+v original=%+v", proof, unmet)
		}
	})
}

// TestCloseoutFollowUpScopeAndCarrierBindSameGap pins the split-brain fix: title covering g plus unrelated
// scope/notes cannot release g; both the deferred scope and a follow-up carrier part must cover the same gap.
func TestCloseoutFollowUpScopeAndCarrierBindSameGap(t *testing.T) {
	for _, tc := range []struct {
		name   string
		title  string
		notes  string
		scope  string
		gap    string
		wantOK bool
	}{
		{"title covers gap, scope+notes unrelated", "Verify backups", "Update documentation", "Update documentation", "Verify backups", false},
		{"notes cover gap, title+scope unrelated", "Update documentation", "Verify backups", "Update documentation", "Verify backups", false},
		{"both scope and carrier cover gap", "Verify backups", "Backups verified", "Verify backups", "Verify backups", true},
		{"scope covers gap in a note", "Follow-up", "Verify backups", "Verify backups", "Verify backups", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := NewDisposition(nil, tc.scope, "todo_follow").WithFollowUp(tc.title, tc.notes)
			err := AcceptedGapError(nil, CloseoutGaps(tc.gap, ""), "split", "", d, func(string, string) bool { return false })
			if tc.wantOK && err != nil {
				t.Fatalf("expected disposition to cover gap: %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatal("split scope/carrier disposition released the gap")
			}
		})
	}
}
