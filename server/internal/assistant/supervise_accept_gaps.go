package assistant

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/proto"
)

var acceptanceEvidenceHasGap = acceptlanding.EvidenceHasGap

var acceptanceReportLabels = acceptlanding.ReportLabels

const (
	acceptanceGapCriterionSource = "unmet criterion"
	acceptanceGapEvidenceSource  = "check evidence"
	acceptanceGapMissingSource   = "Closeout Missing"
	acceptanceGapWaitingSource   = "Closeout Waiting"
)

// acceptanceGap keeps the unstable report text together with the check and, when
// available, the current done_when criterion that gives it a stable identity.
type acceptanceGap struct {
	Text       string
	Criterion  string
	CheckIndex int
	Source     string
}

// acceptanceGapDisposition is the supervisor's deferred-scope hand-off. Follow-up
// existence and linkage are enforced again by the review write boundary.
type acceptanceGapDisposition struct {
	scope         string
	followUpID    string
	followUp      Todo
	followUpKnown bool
	// coveredBy is the open task the supervisor registered as carrying the remaining work (#31238). It is an
	// explicit disposition at the same trust level as a bound follow-up, but does not require a deferred_scope line.
	coveredBy      Todo
	coveredByKnown bool
	doneWhen       []string
}

func (s *Service) acceptanceGapDisposition(doneWhen []string, scope, followUpID string) acceptanceGapDisposition {
	d := acceptanceGapDisposition{scope: scope, followUpID: followUpID, doneWhen: doneWhen}
	if followUpID != "" {
		d.followUp, d.followUpKnown = s.todoNow(followUpID)
	}
	return d
}

// withCoveredBy attaches the validated covered-by target to the gap disposition.
func (d acceptanceGapDisposition) withCoveredBy(t Todo) acceptanceGapDisposition {
	d.coveredBy, d.coveredByKnown = t, true
	return d
}

func checkAcceptanceGap(check assistantwire.ReviewCheck, index int, doneWhen []string) (acceptanceGap, bool) {
	criterion := acceptgap.StableCriterion(check.Criterion, doneWhen)
	switch {
	case !check.Met:
		return acceptanceGap{Text: check.Criterion, Criterion: criterion, CheckIndex: index + 1, Source: acceptanceGapCriterionSource}, true
	case acceptanceEvidenceHasGap(check.Evidence):
		return acceptanceGap{Text: check.Evidence, Criterion: criterion, CheckIndex: index + 1, Source: acceptanceGapEvidenceSource}, true
	default:
		return acceptanceGap{}, false
	}
}

// acceptedGapError guards concrete unfinished-work signals even when model-led review
// accepts a short note. Dispositions are recorded in the review, not inferred from optimism.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	var gaps []acceptanceGap
	for i, check := range checks {
		if gap, ok := checkAcceptanceGap(check, i, disposition.doneWhen); ok {
			gaps = append(gaps, gap)
		}
	}
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		// Apply the same task attribution as reportedTaskPR: a latest turn that
		// answers another request, a peer/side/injected exchange, or a reply older
		// than the link is not this task's report and cannot gate it. Unlike the PR
		// reader, re-fetch a clipped final report in full so a Missing/Waiting line
		// past the preview limit is still seen (ARK review #21629).
		items, _, _, attributed := s.attributedTaskTurn(readCtx, t, agent)
		var answer string
		if attributed {
			_, preview := turnread.Exchange(items)
			answer = s.taskAnswer(readCtx, agent.MachineID, agent.SessionID, items, preview)
		}
		cancel()
		if !attributed {
			continue
		}
		if report := deliveryCloseout(acceptanceReportLabels.Replace(answer)); report != "" {
			if c, _, ok := closeout.Parse(report); ok {
				// An outstanding Closeout Waiting line is the same hand-off signal as
				// Missing: bare acceptance must name a disposition for it too (#21629).
				if c.Missing != "" {
					gaps = append(gaps, acceptanceGap{Text: c.Missing, Source: acceptanceGapMissingSource})
				}
				if c.Waiting != "" {
					gaps = append(gaps, acceptanceGap{Text: c.Waiting, Source: acceptanceGapWaitingSource})
				}
			}
		}
	}
	// The existing write-boundary guard validates that this follow-up is open and linked.
	for _, gap := range gaps {
		if disposition.covers(gap) {
			continue
		}
		if !acceptlanding.DeclinesGap(note+"\n"+reason, gap.Text) {
			location := gap.Source
			if gap.CheckIndex > 0 {
				location = fmt.Sprintf("%s, check %d", gap.Source, gap.CheckIndex)
			}
			criterionHint := ""
			if gap.Criterion != "" && acceptgap.NormalizedWords(gap.Criterion) != acceptgap.NormalizedWords(gap.Text) {
				criterionHint = fmt.Sprintf(" For this check, deferred_scope may name its current criterion %q instead of unstable or clipped evidence text.", clip(gap.Criterion, 300))
			}
			return fmt.Errorf("bare accepted refused: outstanding acceptance gap (%s) %q. Use rework, needs_user, deferred_scope naming the criterion or the linked follow-up's title/scope with an open linked follow_up_todo_id, or record No follow-up: <exact gap>. <reason> in note.%s nothing was written", location, clip(gap.Text, 300), criterionHint)
		}
	}
	return nil
}

// Require the named gap on the disposition line: a generic no-follow-up statement
// must not erase a different missing check. Text after the named gap must give the rationale.

// covers reports whether the supervisor named this gap through the deferred scope (acceptgap.Covers), or explicitly
// registered an open task that carries the remaining work (#31238). A valid covered-by target is itself the disposition:
// the relation is audited on the task and the target's terminal state wakes the supervisor for a look-back, so the gap
// is not silently dropped.
func (d acceptanceGapDisposition) covers(gap acceptanceGap) bool {
	if d.coveredByKnown && d.coveredBy.ID != "" {
		return true
	}
	var followUp []string
	if d.followUpKnown {
		followUp = acceptgap.FollowUpParts(d.followUp.Title, d.followUp.Notes)
	}
	return acceptgap.Covers(d.scope, d.followUpID, followUp, gap.Text, gap.Criterion)
}

// Deferred or explicitly declined checks remain unmet in the persisted review. Only
// their acceptance-proof requirement is settled; unrelated criteria still need proof.
func completeGapReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	proof := slices.Clone(checks)
	for i, check := range proof {
		gap, unfinished := checkAcceptanceGap(check, i, doneWhen)
		if unfinished && (disposition.covers(gap) || acceptlanding.DeclinesGap(note+"\n"+reason, gap.Text)) {
			// Validate shape/coverage with the disposition as proof. Never persist this copy:
			// the original unmet check and its evidence remain in the review audit.
			proof[i].Met = true
			proof[i].Evidence = "Explicit gap disposition recorded in the review"
		}
	}
	return taskapp.CompleteReviewCriteriaError(doneWhen, proof)
}

func (s *Service) acceptLandingGuards(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck) error {
	cfg := s.settings(ctx)
	on := func(p *bool) bool { return p != nil && *p }
	brief, _ := s.committedBriefOfTodo(t.ID)
	links := make([]string, len(a.Links))
	for i, l := range a.Links {
		links[i] = l.URL
	}
	facts := func(rep string, items []proto.Item, code bool) acceptlanding.ReviewFacts {
		return acceptlanding.ReviewFacts{TaskID: t.ID, Goal: brief.Goal, CompletionMode: brief.CompletionModeNow, TaskPRURL: t.PRURL, Link: a.Link, Links: links, Checks: checks, Note: a.Note, Reason: a.Reason, DeferredScope: a.DeferredScope, FollowUpTodoID: a.FollowUpTodoID, Report: rep, TurnItems: items, CodeContext: code, PRURLPattern: ciPRURL.MatchString, OtherReviewLink: otherReviewLink, Clip: clip}
	}
	if on(cfg.AcceptGoalLandingCheck) {
		if err := acceptlanding.G1Refusal(facts("", nil, false), true); err != nil {
			return err
		}
	}
	if on(cfg.AcceptUnlandedFollowupRequired) || on(cfg.HandoffRequiresStructure) {
		rep, items := s.landingReportItems(ctx, t)
		if on(cfg.AcceptUnlandedFollowupRequired) {
			criteria := []string{}
			if t.Supervision != nil {
				for _, c := range t.Supervision.Criteria {
					criteria = append(criteria, c.Criterion)
				}
			}
			rp, _, _, _, _ := s.todoLinkedDeliveryRefs(context.Background(), t.ID, t.PRURL)
			code := acceptlanding.CodeContext(brief.Goal, criteria, t.PRURL, t.PRs, len(rp))
			if err := acceptlanding.G2Refusal(facts(rep, nil, code), true); err != nil {
				return err
			}
		}
		if on(cfg.HandoffRequiresStructure) {
			if err := acceptlanding.G3Refusal(facts(rep, items, false), true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) landingReportItems(ctx context.Context, t Todo) (string, []proto.Item) {
	for _, ag := range t.Agents {
		if ag.ReleasedAt != nil || ag.DismissedAt != nil {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		items, _, _, ok := s.attributedTaskTurn(c, t, ag)
		ans := ""
		if ok {
			_, prev := turnread.Exchange(items)
			ans = s.taskAnswer(c, ag.MachineID, ag.SessionID, items, prev)
		}
		cancel()
		if ok {
			return deliveryCloseout(acceptanceReportLabels.Replace(ans)), items
		}
	}
	return "", nil
}
