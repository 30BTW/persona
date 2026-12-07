package taskapp

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestFindingsTakeoverPolicy(t *testing.T) {
	t.Run("eligibility", func(t *testing.T) {
		if !FindingsTakeoverEligible(true, true, "dir1", "conv1", false, false) {
			t.Fatal("eligible main caller for another supervisor was rejected")
		}
		for _, tc := range []struct {
			name         string
			main, origin bool
			sup          string
			bg, ref      bool
		}{
			{"non_main", false, true, "dir1", false, false},
			{"no_origin", true, false, "dir1", false, false},
			{"empty_supervisor", true, true, "", false, false},
			{"same_as_main", true, true, "conv1", false, false},
			{"background", true, true, "bg1", true, false},
			{"leader_ref", true, true, "box/a1", false, true},
		} {
			if FindingsTakeoverEligible(tc.main, tc.origin, tc.sup, "conv1", tc.bg, tc.ref) {
				t.Fatalf("case %s should not be eligible", tc.name)
			}
		}
	})

	t.Run("store_unavailable", func(t *testing.T) {
		if decided, allowed := FindingsTakeoverStoreUnavailable(true, true, true, true, true, true); !decided || allowed {
			t.Fatalf("archive store error must fail closed: decided=%v allowed=%v", decided, allowed)
		}
		if decided, allowed := FindingsTakeoverStoreUnavailable(false, false, false, false, false, false); decided || allowed {
			t.Fatalf("no store fact should remain undecided: decided=%v allowed=%v", decided, allowed)
		}
		for _, tc := range []struct {
			name                                     string
			archived, outside, deleted, inbox, aside bool
		}{
			{"archived", true, false, false, false, false},
			{"outside_direction", false, true, false, false, false},
			{"deleted", false, false, true, false, false},
			{"inbox", false, false, false, true, false},
			{"aside", false, false, false, false, true},
		} {
			if decided, allowed := FindingsTakeoverStoreUnavailable(false, tc.archived, tc.outside, tc.deleted, tc.inbox, tc.aside); !decided || !allowed {
				t.Fatalf("case %s = (%v, %v), want (true, true)", tc.name, decided, allowed)
			}
		}
	})

	t.Run("session_unavailable", func(t *testing.T) {
		cases := []struct {
			name string
			got  bool
			want bool
		}{
			{"listed_live_refused", FindingsTakeoverSessionUnavailable(true, true, false, true, true, false, false, false, true), false},
			{"listed_inactive_allowed", FindingsTakeoverSessionUnavailable(true, false, false, false, false, false, false, false, false), true},
			{"archived_row_allowed", FindingsTakeoverSessionUnavailable(false, false, true, false, false, false, false, false, false), true},
			{"offline_machine_refused", FindingsTakeoverSessionUnavailable(false, false, false, false, true, false, false, false, true), false},
			{"inventory_read_err_refused", FindingsTakeoverSessionUnavailable(false, false, false, true, false, false, false, false, true), false},
			{"inventory_live_refused", FindingsTakeoverSessionUnavailable(false, false, false, true, true, true, true, false, true), false},
			{"inventory_inactive_allowed", FindingsTakeoverSessionUnavailable(false, false, false, true, true, true, false, false, false), true},
			{"active_leader_absent_refused", FindingsTakeoverSessionUnavailable(false, false, false, true, true, false, false, true, true), false},
			{"non_leader_incomplete_inventory_refused", FindingsTakeoverSessionUnavailable(false, false, false, true, true, false, false, false, false), false},
			{"non_leader_absent_complete_inventory_allowed", FindingsTakeoverSessionUnavailable(false, false, false, true, true, false, false, false, true), true},
		}
		for _, tc := range cases {
			if tc.got != tc.want {
				t.Fatalf("%s = %v, want %v", tc.name, tc.got, tc.want)
			}
		}
	})
}

func TestFindingHelpers(t *testing.T) {
	if !ValidInvestigationFindingID("log_gap-1") || ValidInvestigationFindingID("bad id") {
		t.Fatal("unexpected finding ID validation")
	}
	if id, ok := FindingDropID("Drop investigation finding log_gap-1?"); !ok || id != "log_gap-1" {
		t.Fatalf("FindingDropID = (%q, %v)", id, ok)
	}
	if _, ok := FindingDropID("Drop something else?"); ok {
		t.Fatal("accepted non-drop question")
	}
	const next = "Diagnose the missing log"
	if FindingTextBinding("Do not "+next, next) {
		t.Fatal("negated title matched as finding binding")
	}
	if !FindingTextBinding(next, next) || !FindingTextBinding("note\nCompletes: "+next, next) || !FindingTextBinding("Finding: "+next, next) {
		t.Fatal("explicit finding reference did not match")
	}
	if !FindingDoneWhenHas([]string{"  Diagnose   the missing log "}, next) {
		t.Fatal("FindingDoneWhenHas did not match normalized spacing")
	}
	met := []db.TodoCriterion{{Criterion: next, State: "met", Evidence: "checked", By: "supervisor:conv1"}}
	if !FindingCriteriaSupervisorMet(met) || !FindingActionMet(met, next) {
		t.Fatal("supervisor-verified met criterion was rejected")
	}
	if FindingCriteriaSupervisorMet(nil) || FindingActionMet([]db.TodoCriterion{{Criterion: next, State: "met", Evidence: "checked", By: "agent"}}, next) {
		t.Fatal("non-supervisor or empty criteria unexpectedly passed")
	}
	if !ReviewChecksHaveEvidence([]assistantwire.ReviewCheck{{Met: true, Evidence: "proof"}}) ||
		ReviewChecksHaveEvidence([]assistantwire.ReviewCheck{{Met: true, Evidence: "  "}}) {
		t.Fatal("unexpected ReviewChecksHaveEvidence result")
	}
	if !OrphanCoversAgent("orphaned:box/a1,box/a2@123", "box", "a2") || OrphanCoversAgent("orphaned:box/a1@123", "box", "a2") || OrphanCoversAgent("other:box/a1@123", "box", "a1") {
		t.Fatal("unexpected OrphanCoversAgent result")
	}
	_, followUps, _, _, _, _, explicit, err := CleanFindingDisposition("f1", "", []string{" todo_1 ", "", "todo_2"}, "", "", "", "")
	if err != nil || !explicit || len(followUps) != 2 || followUps[0] != "todo_1" {
		t.Fatalf("CleanFindingDisposition followUps = (%v, %v, %v)", followUps, explicit, err)
	}
	if _, _, _, _, _, _, _, err := CleanFindingDisposition("f1", "", []string{"todo_1", "todo_1"}, "", "", "", ""); err == nil {
		t.Fatal("duplicate follow_up_todo_ids should fail")
	}
	if _, _, _, _, _, _, _, err := CleanFindingDisposition("f1", "todo_1", []string{"todo_2"}, "", "", "", ""); err == nil {
		t.Fatal("both follow_up_todo_id and follow_up_todo_ids should fail")
	}
	if _, _, _, _, _, _, _, err := CleanFindingDisposition("f1", "", nil, "", "checked", "dec_1", ""); err == nil {
		t.Fatal("multiple dispositions should fail")
	}
	seen := map[string]bool{}
	id, sum, nextAct, src, err := CleanInvestigationFinding(" f1 ", " Summary ", " Do next ", " report#1 ", seen)
	if err != nil || id != "f1" || sum != "Summary" || nextAct != "Do next" || src != "report#1" {
		t.Fatalf("CleanInvestigationFinding = (%q,%q,%q,%q,%v)", id, sum, nextAct, src, err)
	}
	if _, _, _, _, err := CleanInvestigationFinding("f1", "Dup", "Do next", "report#2", seen); err == nil {
		t.Fatal("duplicate finding id should fail")
	}
	if _, _, _, _, err := CleanInvestigationFinding("bad id", "Sum", "Do next", "report#2", seen); err == nil {
		t.Fatal("invalid finding id should fail")
	}
}
