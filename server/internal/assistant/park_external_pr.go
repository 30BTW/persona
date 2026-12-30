package assistant

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/prwait"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
)

// admitPRWait applies draft/closed admission rules to a new PR-bound wait, not to one on the PR the current park (prior)
// waits on: the PR sweep owns its facts. Provider failures defer to observation; a draft terminal wait gets a warning.
func (s *Service) admitPRWait(ctx context.Context, e *ParkEvidence, prior *TaskReview) (string, error) {
	if e == nil || prior != nil && prior.Evidence != nil && prwait.SamePR(prior.Evidence.URL, e.URL) {
		return "", nil
	}
	b := prwait.NewBinding(e.URL, e.Kind, e.PREvent, e.Watch != nil)
	d := prwait.Check(ctx, b, func(c context.Context, repo string, n int) (prwait.Status, error) {
		f, ok := s.forge().(prStatusForge)
		if !ok {
			return prwait.Status{}, errPRWaitForgeUnavailable
		}
		st, err := f.PRStatus(c, repo, n)
		if err != nil {
			s.logf("PR wait admission: %s#%d status unavailable: %v", repo, n, err)
			return prwait.Status{}, err
		}
		return prwait.NewStatus(st.State, st.Draft), nil
	})
	return d.Warn(), prwait.RefusalError(d)
}

var errPRWaitForgeUnavailable = fmt.Errorf("PR status forge unavailable")

const (
	prEventMerged           = prwait.PREventMerged
	prEventTerminal         = prwait.PREventTerminal
	prEventTerminalOrReview = prwait.PREventTerminalOrReview
	externalPRReviewPrefix  = "external-pr@"
)

func externalParkAcceptsStatus(cur Todo, held *TaskReview, status stages.TodoPRStatus) bool {
	source := todobook.ExternalParkPRURL(held)
	if !taskOpen(cur) || source == "" || source != triageNormalizePRURL(status.URL) || held.At.IsZero() ||
		status.CheckedAt.IsZero() || status.CheckedAt.Before(held.At) ||
		status.State != "open" && status.State != "merged" && status.State != "closed" {
		return false
	}
	p := cur.Supervision.Parking()
	if p == nil || !p.At.Equal(held.At) || todobook.ExternalParkPRURL(p) != source ||
		todobook.ParkPREvent(p) != todobook.ParkPREvent(held) ||
		p.ExternalPR != nil && !status.CheckedAt.After(p.ExternalPR.CheckedAt) {
		return false
	}
	if f := todobook.PrFacts(cur, status.URL); f != nil && status.CheckedAt.Before(f.CheckedAt) {
		return false
	}
	return true
}

func (s *Service) applyExternalParkPRStatus(ctx context.Context, t Todo, held *TaskReview, status stages.TodoPRStatus, delivers, conflictRouted, reviewRouted bool, wake func(superviseSignal)) (bool, error) {
	source := todobook.ExternalParkPRURL(held)
	if source == "" || source != triageNormalizePRURL(status.URL) || held.At.IsZero() ||
		status.CheckedAt.IsZero() || status.CheckedAt.Before(held.At) ||
		status.State != "open" && status.State != "merged" && status.State != "closed" {
		return false, nil
	}
	observation := externalPRObservation{URL: source, State: status.State, CheckedAt: status.CheckedAt,
		HeadOID: status.HeadOID, Conflicts: status.Conflicts, Delivers: delivers, Review: status.SubmittedReview}
	hint := ""
	if status.State == "closed" { // closed unmerged: name the linked PRs that may continue it (#14049)
		hint = s.closedPRSuccessors(ctx, t, status.URL)
	}
	if t.Supervision.ExternalPRWakeFrom(held, status) {
		wake(superviseSignal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(t.Supervision), Detail: hint})
		return true, nil
	}
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		p := v.Parking()
		cur, ok := s.todoNow(t.ID)
		if !ok || !taskOpen(cur) || p == nil || !p.At.Equal(held.At) || todobook.ExternalParkPRURL(p) != source ||
			todobook.ParkPREvent(p) != todobook.ParkPREvent(held) ||
			p.ExternalPR != nil && !status.CheckedAt.After(p.ExternalPR.CheckedAt) {
			return false
		}
		if f := todobook.PrFacts(cur, status.URL); f != nil && status.CheckedAt.Before(f.CheckedAt) {
			return false
		}
		if status.State == "open" && !status.Draft && status.HeadOID != "" && status.CurrentHeadReviewed != nil {
			observation.CurrentHeadReviewed = status.CurrentHeadReviewed
			observation.ReadySince = status.CheckedAt
			if prev := p.ExternalPR; prev != nil && prev.HeadOID == observation.HeadOID && !prev.ReadySince.IsZero() {
				observation.ReadySince = prev.ReadySince
			}
		}
		p.ExternalPR = &observation
		if observation.WakesWithoutRouted(p, conflictRouted, reviewRouted) {
			v.State = todobook.ReviewPending
		}
		return true
	})
	if err != nil {
		return false, err
	}
	if changed && v.State == todobook.ReviewPending {
		wake(superviseSignal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(&v), Detail: hint})
		return true, nil
	}
	return false, nil
}

func (g superviseSignal) externalPRReview() bool {
	return g.Kind == supervisequeue.SigReview && strings.HasPrefix(g.Key, externalPRReviewPrefix)
}
