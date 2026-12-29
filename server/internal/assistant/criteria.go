package assistant

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func (v *Supervision) applyChecks(checks []ReviewCheck, at time.Time, by string) {
	v.Criteria = taskapp.ApplyReviewChecks(v.DoneWhen, v.Criteria, checks, at, by)
}

type criterionReport = assistantwire.CriterionReport

func cleanCriterionReports(reports []criterionReport, doneWhen []string) ([]criterionReport, error) {
	return taskapp.CleanCriterionReports(reports, doneWhen)
}

func (s *Service) recordCriterionReports(ctx context.Context, t Todo, machine, session string, reports []criterionReport, at time.Time) error {
	if len(reports) == 0 {
		return nil
	}
	if t.Supervision != nil && slices.ContainsFunc(t.Supervision.Criteria, func(c db.TodoCriterion) bool { return c.ReturnPending }) {
		for _, r := range reports {
			if r.Number < 1 || r.Number > len(t.Supervision.Criteria) || !t.Supervision.Criteria[r.Number-1].ReturnPending {
				return fmt.Errorf("criteria: owner requested rework only on returned entries")
			}
		}
	}
	for i := range reports {
		var err error
		reports[i].Artifacts, err = cleanCriterionArtifactsForSession(t, machine, session, reports[i].Artifacts, s.settings(ctx).PRValidation)
		if err != nil {
			return fmt.Errorf("criteria[%d].%w", reports[i].Number, err)
		}
	}
	moved := false // a reading changed: progress (supervise_progress.go)
	_, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		moved = false
		// A concurrent criteria edit must not attach this report to a different entry.
		cur, ok := s.taskOf(ctx, machine, session)
		if !ok || cur.ID != t.ID || cur.DoneAt != nil || !slices.Equal(v.DoneWhen, t.Supervision.DoneWhen) {
			return false
		}
		v.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
		if slices.ContainsFunc(v.Criteria, func(c db.TodoCriterion) bool { return c.ReturnPending }) {
			for _, r := range reports {
				if !v.Criteria[r.Number-1].ReturnPending {
					return false
				}
			}
		}
		for _, r := range reports {
			text := v.DoneWhen[r.Number-1]
			if old := v.Criteria[r.Number-1]; old.State != string(r.State) || old.Evidence != r.Evidence || !slices.Equal(old.Artifacts, r.Artifacts) {
				moved = true
			}
			v.Criteria[r.Number-1] = db.TodoCriterion{Criterion: text, State: string(r.State), Evidence: r.Evidence, Artifacts: slices.Clone(r.Artifacts),
				At: &at, By: "agent:" + machine + "/" + session, ReturnPending: v.Criteria[r.Number-1].ReturnPending, ReturnReason: v.Criteria[r.Number-1].ReturnReason}
			if len(r.Artifacts) > 0 {
				v.Criteria[r.Number-1].EvidenceAt = &at
			}
		}
		return true
	})
	if err == nil && !changed {
		return fmt.Errorf("task or done_when changed: read the current task and report again")
	}
	if err == nil && moved {
		s.progressMade(machine, session, at)
	}
	return err
}
