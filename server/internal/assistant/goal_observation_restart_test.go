package assistant

import (
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestZeroCriteriaGoalProductObservationsSurviveRestart(t *testing.T) {
	for _, kind := range []string{"pr", "deploy"} {
		t.Run(kind, func(t *testing.T) {
			database := todoTestDB(t)
			s, f := newQuietServiceOn(t, database)
			task, err := s.createTaskTodo(t.Context(), "Read report", "", "conv1", "", "")
			if err != nil {
				t.Fatal(err)
			}
			goal := "Review the research result"
			_, err = s.tbriefs.Create(t.Context(), s, briefs.BriefRecord{TaskContract: briefs.TaskContract{WorkMode: assistantwire.WorkModeResearch}, StartedBy: briefs.ByOwner, Goal: goal, DoneWhen: []string{}}, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-1"}
			if kind == "pr" {
				artifact = assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/example/demo/pull/99", HeadOid: "checked"}
			}
			_, _, err = s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
				v.Supervisor = "conv1"
				v.State = todobook.ReviewUserCheck
				v.DoneWhen = []string{}
				v.Reviews = []TaskReview{{At: time.Now().UTC().Add(-time.Minute), Verdict: todobook.ReviewAccepted, Checks: []ReviewCheck{{Criterion: goal, Met: true, Artifacts: []assistantwire.CriterionArtifact{artifact}}}}}
				return true
			})
			if err != nil {
				t.Fatal(err)
			}
			if kind == "pr" {
				s.observeCriterionPR(t.Context(), task.ID, stages.TodoPRStatus{URL: artifact.URL, State: "merged", HeadOID: "current", CheckedAt: time.Now().UTC()})
			} else {
				s.observeCriterionBuild(t.Context(), "build-2", time.Now().UTC())
			}
			before := s.withBrief(todoNow(s, task.ID))
			if before.GoalReview == nil || len(before.GoalReview.Artifacts) != 1 || before.GoalReview.Artifacts[0].Stale {
				t.Fatalf("goal-only %s observation missing before restart: %+v", kind, before.GoalReview)
			}
			wantState := assistantwire.CriterionObservedStateUnknown
			if kind == "pr" {
				wantState = "merged"
			}
			if before.GoalReview.Artifacts[0].ObservedState != wantState {
				t.Fatalf("unexpected proof state: %+v", before.GoalReview)
			}
			restarted := newServiceOn(t, f, database)
			if err := restarted.ensureTodosLoaded(t.Context()); err != nil {
				t.Fatal(err)
			}
			after := restarted.withBrief(todoNow(restarted, task.ID))
			if after.GoalReview == nil || len(after.GoalReview.Artifacts) != 1 || after.GoalReview.Artifacts[0].Stale || after.GoalReview.Artifacts[0].ObservedState != wantState || after.GoalReview.Artifacts[0].CurrentBuild != before.GoalReview.Artifacts[0].CurrentBuild || after.GoalReview.Artifacts[0].CurrentHeadOid != before.GoalReview.Artifacts[0].CurrentHeadOid {
				t.Fatalf("goal-only %s facts lost after restart: %+v", kind, after.GoalReview)
			}
			if len(after.Supervision.DoneWhen) != 0 || len(after.Brief.Criteria) != 0 {
				t.Fatal("restoring goal observations fabricated criteria")
			}
		})
	}
}
