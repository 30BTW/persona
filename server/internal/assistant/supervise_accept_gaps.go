package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
)

var acceptanceEvidenceHasGap = acceptlanding.EvidenceHasGap

type acceptanceGapDisposition = acceptgap.Disposition

func coveredByGapDisposition(d acceptanceGapDisposition, t Todo) acceptanceGapDisposition {
	var criteria []string
	if t.Supervision != nil {
		criteria = t.Supervision.DoneWhen
	}
	return d.WithCoveredBy(t.ID, t.Title, t.Notes, criteria...)
}

func (s *Service) acceptanceGapDisposition(doneWhen []string, scope, followUpID string) acceptanceGapDisposition {
	d := acceptgap.NewDisposition(doneWhen, scope, followUpID)
	if followUpID != "" {
		followUp, _ := s.todoNow(followUpID)
		var criteria []string
		if followUp.Supervision != nil {
			criteria = followUp.Supervision.DoneWhen
		}
		d = d.WithFollowUp(followUp.Title, followUp.Notes, criteria...)
	}
	return d
}

type acceptedGapCheck = acceptgap.AcceptedGapCheck

// acceptedGapError guards explicit unmet criteria (!check.Met) and structured Closeout
// Missing/Waiting lines so they carry a recorded disposition; Met: true evidence wording is
// advisory only.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) (acceptedGapCheck, error) {
	for i, check := range checks {
		if check.Met && acceptanceEvidenceHasGap(check.Evidence) {
			s.logf("task %s: advisory acceptance evidence wording on met check %d: %s", t.ID, i+1, clip(oneLine(check.Evidence), 120))
		}
	}
	gaps, err := s.acceptanceCloseoutGaps(ctx, t)
	if err != nil {
		return acceptedGapCheck{}, err
	}
	return acceptgap.NewAcceptedGapCheck(gaps), acceptgap.AcceptedGapError(checks, gaps, note, reason, disposition, acceptlanding.DeclinesGap)
}

// acceptanceCloseoutGaps reads active worker agents' attributed latest-turn Closeout Missing
// and Waiting lines. A clipped final report is re-fetched in full; when that read fails the
// acceptance is refused retryably instead of treating an unread report as gap-free.
func (s *Service) acceptanceCloseoutGaps(ctx context.Context, t Todo) ([]acceptgap.Gap, error) {
	var gaps []acceptgap.Gap
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil || agent.Source == sourceReview || agent.SessionID == "" {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		items, _, clipped, attributed, readFailed := s.attributedTaskTurn(readCtx, t, agent)
		cancel()
		if readFailed {
			return nil, acceptgap.UnverifiableCloseoutError(t.ID)
		}
		if !attributed {
			continue
		}
		_, answer := turnread.Exchange(items)
		if clipped {
			whole, ok := s.taskFiles().AnswerWhole(ctx, agent.MachineID, agent.SessionID, items, answer)
			if !ok {
				return nil, acceptgap.UnverifiableCloseoutError(t.ID)
			}
			answer = whole
		}
		report := closeout.DeliveryBlock(acceptlanding.ReportLabels.Replace(answer))
		if report == "" {
			continue
		}
		missing, waiting, ok := closeout.Gaps(report)
		if !ok {
			continue
		}
		gaps = append(gaps, acceptgap.CloseoutGapLines(missing, waiting)...)
	}
	return gaps, nil
}

// Deferred or explicitly declined checks remain unmet in the persisted review. Only
// their acceptance-proof requirement is settled; unrelated criteria still need proof.
func completeGapReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	return taskapp.CompleteReviewCriteriaError(doneWhen, acceptgap.CompleteCriteria(doneWhen, checks, note, reason, disposition, acceptlanding.DeclinesGap))
}
