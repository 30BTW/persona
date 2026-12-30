package closeout

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSkipBriefForSupervisedTask(t *testing.T) {
	for _, supervised := range []bool{false, true} {
		for _, slim := range []bool{false, true} {
			for _, verified := range []bool{false, true} {
				for _, delivery := range []bool{false, true} {
					want := supervised && slim && verified && !delivery
					got := SkipBriefForSupervisedTask(supervised, slim, verified, delivery)
					if got != want {
						t.Errorf("SkipBriefForSupervisedTask(supervised=%v, slim=%v, verified=%v, delivery=%v) = %v, want %v",
							supervised, slim, verified, delivery, got, want)
					}
				}
			}
		}
	}
}

func TestFromSupervisorReportAndWork(t *testing.T) {
	t.Run("ordinary progress returns false", func(t *testing.T) {
		if _, _, ok := FromSupervisorReport("progress", "halfway done", []string{"step 1"}, "", "", "", "", ""); ok {
			t.Fatal("ordinary progress report must not derive a closeout")
		}
		if _, ok := WorkFromSupervisorReport("progress", "halfway done", nil, "", "working", "", "", "", i18n.En, "OK", "Skip"); ok {
			t.Fatal("ordinary progress report must not derive a work state")
		}
	})

	t.Run("done with delivery PR and evidence", func(t *testing.T) {
		pr := "https://github.com/example/app/pull/42"
		doc := "https://example.com/runbook"
		w, ok := WorkFromSupervisorReport(
			"done",
			"- Implemented retry backoff\n- Added regression tests\n",
			[]string{"go test ./... passed", "See " + pr + " and " + doc},
			pr,
			"done",
			"", "", "",
			i18n.En, "OK", "Skip",
		)
		if !ok {
			t.Fatal("expected work state for done report")
		}
		if w.Phase != proto.WorkDone || w.By != WorkByReport || w.Line != "Implemented retry backoff" {
			t.Fatalf("unexpected work state: %+v", w)
		}
		if w.Closeout == nil || w.Closeout.Status != proto.CloseoutDone || w.Closeout.Delivery != "pr" {
			t.Fatalf("unexpected closeout: %+v", w.Closeout)
		}
		if len(w.Closeout.Did) != 2 || w.Closeout.Did[0] != "Implemented retry backoff" || w.Closeout.Did[1] != "Added regression tests" {
			t.Fatalf("unexpected did lines: %+v", w.Closeout.Did)
		}
		if w.Closeout.Verified == "" {
			t.Fatal("expected verified field from evidence")
		}
		if len(w.Artifacts) != 2 || w.Artifacts[0] != (proto.WorkArtifact{Kind: proto.WorkArtifactPR, Ref: pr}) ||
			w.Artifacts[1] != (proto.WorkArtifact{Kind: proto.WorkArtifactURL, Ref: doc}) {
			t.Fatalf("unexpected artifacts: %+v", w.Artifacts)
		}
	})

	t.Run("done strips embedded closeout tags", func(t *testing.T) {
		text := "Patched the parser.\n\n<closeout status=\"done\" merged=\"n/a\" deployed=\"n/a\">\ndid: Patched the parser\n</closeout>"
		co, _, ok := FromSupervisorReport("done", text, nil, "", "", "", "", "")
		if !ok || co.Status != proto.CloseoutDone || len(co.Did) != 1 || co.Did[0] != "Patched the parser." {
			t.Fatalf("unexpected stripped closeout: %+v (ok=%v)", co, ok)
		}
	})

	t.Run("blocked without wait_state maps to external wait", func(t *testing.T) {
		w, ok := WorkFromSupervisorReport("blocked", "Missing staging database credentials", nil, "", "", "", "", "", i18n.En, "OK", "Skip")
		if !ok || w.Phase != proto.WorkBlocked || w.On != proto.WaitExternal || w.Line != "Missing staging database credentials" || w.By != WorkByReport {
			t.Fatalf("unexpected blocked work: %+v (ok=%v)", w, ok)
		}
		if w.Closeout == nil || w.Closeout.Status != proto.CloseoutBlocked || w.Closeout.Waiting != "Missing staging database credentials" {
			t.Fatalf("unexpected blocked closeout: %+v", w.Closeout)
		}
	})

	t.Run("question maps to user wait closeout", func(t *testing.T) {
		w, ok := WorkFromSupervisorReport("question", "Should we keep the legacy flag?", nil, "", "", "", "", "", i18n.En, "Proceed", "Skip")
		if !ok || w.Phase != proto.WorkBlocked || w.On != proto.WaitUser || w.Line != "Should we keep the legacy flag?" || w.By != WorkByReport {
			t.Fatalf("unexpected question work: %+v (ok=%v)", w, ok)
		}
		if w.Closeout == nil || w.Closeout.Status != proto.CloseoutBlocked || w.Closeout.Unblock != "user" {
			t.Fatalf("unexpected question closeout: %+v", w.Closeout)
		}
	})

	t.Run("phase waiting with external PR target", func(t *testing.T) {
		pr := "https://github.com/example/app/pull/99"
		w, ok := WorkFromSupervisorReport("progress", "Pushed patch and opened PR", nil, "", "waiting", "external", "Waiting for CI checks on PR", pr, i18n.En, "OK", "Skip")
		if !ok || w.Phase != proto.WorkBlocked || w.On != proto.WaitExternal || w.Line != "Waiting for CI checks on PR" || w.By != WorkByReport {
			t.Fatalf("unexpected waiting work: %+v (ok=%v)", w, ok)
		}
		if w.Closeout == nil || w.Closeout.Status != proto.CloseoutBlocked || w.Closeout.Unblock != "other" {
			t.Fatalf("unexpected waiting closeout: %+v", w.Closeout)
		}
		if len(w.Artifacts) != 1 || w.Artifacts[0] != (proto.WorkArtifact{Kind: proto.WorkArtifactPR, Ref: pr}) {
			t.Fatalf("unexpected waiting artifacts: %+v", w.Artifacts)
		}
	})

	t.Run("phase waiting on user sets unblock user", func(t *testing.T) {
		w, ok := WorkFromSupervisorReport("done", "Draft ready", nil, "", "waiting", "user", "Waiting for owner approval", "owner", i18n.En, "OK", "Skip")
		if !ok || w.Phase != proto.WorkBlocked || w.On != proto.WaitUser || w.Closeout == nil || w.Closeout.Unblock != "user" {
			t.Fatalf("unexpected user waiting work: %+v (ok=%v)", w, ok)
		}
	})
}

func TestHasCurrentTurnSupervisorReport(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	base := proto.WorkState{
		Phase:    proto.WorkDone,
		By:       WorkByReport,
		At:       t0.Add(10 * time.Second),
		Closeout: &proto.Closeout{Status: proto.CloseoutDone},
	}

	if !HasCurrentTurnSupervisorReport(base, time.Time{}) {
		t.Fatal("report should cover turn when no turn start was recorded")
	}
	if !HasCurrentTurnSupervisorReport(base, t0) {
		t.Fatal("report after turn start should cover current turn")
	}
	if !HasCurrentTurnSupervisorReport(base, base.At) {
		t.Fatal("report at exact turn start should cover current turn")
	}
	if HasCurrentTurnSupervisorReport(base, base.At.Add(time.Second)) {
		t.Fatal("prior turn report must not cover a newer turn")
	}

	settled := base
	settled.By = "rule"
	if HasCurrentTurnSupervisorReport(settled, t0) {
		t.Fatal("settled rule work state must not satisfy current-turn report check")
	}

	retired := base
	retired.RetiredAt = t0.Add(20 * time.Second)
	if HasCurrentTurnSupervisorReport(retired, t0) {
		t.Fatal("retired work state must not satisfy current-turn report check")
	}

	noCloseout := base
	noCloseout.Closeout = nil
	if HasCurrentTurnSupervisorReport(noCloseout, t0) {
		t.Fatal("work state without closeout must not satisfy current-turn report check")
	}
}

func TestMergeSupervisorWork(t *testing.T) {
	pr := proto.WorkArtifact{Kind: proto.WorkArtifactPR, Ref: "https://github.com/example/app/pull/42"}
	repDone := &proto.WorkState{
		Phase:     proto.WorkDone,
		Line:      "Implemented retry backoff",
		By:        WorkByReport,
		Artifacts: []proto.WorkArtifact{pr},
		Closeout:  &proto.Closeout{Status: proto.CloseoutDone, Did: []string{"Implemented retry backoff"}, Delivery: "pr"},
	}

	// Enriches generic runtime Done state with concrete report summary, closeout, and artifacts.
	merged := MergeSupervisorWork(&proto.WorkState{Phase: proto.WorkDone, Line: "Done"}, repDone, "Done")
	if merged.Phase != proto.WorkDone || merged.Line != "Implemented retry backoff" || merged.Closeout == nil || len(merged.Artifacts) != 1 || merged.Artifacts[0] != pr {
		t.Fatalf("unexpected merged done work: %+v", merged)
	}

	// Preserves report blocked state when task runtime is still working (empty Phase).
	repBlocked := &proto.WorkState{
		Phase:    proto.WorkBlocked,
		On:       proto.WaitExternal,
		Wait:     "Missing token",
		Line:     "Missing token",
		By:       WorkByReport,
		Closeout: &proto.Closeout{Status: proto.CloseoutBlocked, Waiting: "Missing token"},
	}
	mergedWorking := MergeSupervisorWork(&proto.WorkState{}, repBlocked, "Done")
	if mergedWorking.Phase != proto.WorkBlocked || mergedWorking.On != proto.WaitExternal || mergedWorking.Line != "Missing token" || mergedWorking.By != "rule" || mergedWorking.Closeout == nil {
		t.Fatalf("unexpected merged working->blocked state: %+v", mergedWorking)
	}

	// Preserves runtime's empty On for WaitUser while attaching closeout and artifacts.
	mergedWaitUser := MergeSupervisorWork(&proto.WorkState{Phase: proto.WorkBlocked, On: "", Wait: "Owner approval", Line: "Owner approval"}, repDone, "Done")
	if mergedWaitUser.Phase != proto.WorkBlocked || mergedWaitUser.On != "" || mergedWaitUser.Line != "Owner approval" || mergedWaitUser.Closeout == nil || len(mergedWaitUser.Artifacts) != 1 {
		t.Fatalf("unexpected merged wait_user state: %+v", mergedWaitUser)
	}
}
