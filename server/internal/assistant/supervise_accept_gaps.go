package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Evidence must explicitly name unfinished verification; ordinary negative research findings
// and quoted historical prose are not completion signals.
var acceptanceGapEvidence = lazyre.New(`(?i)(?:^|[;；\n.,，。!?！？][[:space:]]*)(?:missing[[:space:]:：]|not (?:yet )?(?:run|tested|verified)(?:[[:space:].:;]|$)|untested(?:[[:space:].:;]|$)|(?:(?:ci|build|checks?)[[:space:]:：]+(?:(?:is|are|was|were)[[:space:]]+)?(?:still[[:space:]]+)?)?pending(?:[[:space:].,;:!?]|$)|not yet(?:[[:space:].,;:!?]|$)|still missing[[:space:]]|未验证|未测试|未执行|尚未验证|还缺|缺少)|(?:verification|validation|acceptance|tests?)[[:space:]]+(?:is |are |was |were )?(?:still )?(?:missing|pending|not (?:yet )?(?:run|verified|complete))(?:[[:space:].:;]|$)|待(?:验证|测试|验收|执行)|未(?:完成|验证|测试|执行)|仍缺(?:少)?|尚缺`) // i18n-ignore: evidence supplied by agents

// Any explicit "<noun> pending" / "<noun> is still pending" report is an
// unfinished signal, beyond the ci/checks/verification nouns above. It is
// evaluated separately so a directly negated tail ("it is not pending") can be
// excluded; RE2 has no negative lookahead to put that in one expression.
var genericPendingEvidence = lazyre.New(`(?i)[a-z][a-z-]*(?:[[:space:]]+[a-z][a-z-]*){0,2}[[:space:]]+(?:(?:is|are|was|were|been)[[:space:]]+)?(?:still[[:space:]]+)?pending[[:space:]]*$`)
var negatedPendingTail = lazyre.New(`(?i)\bnot\b(?:[[:space:]]+(?:is|are|was|were|been|still|yet|actually|currently|now))*[[:space:]]+pending[[:space:]]*$`)

// A pending-item description can report completion rather than an unfinished status.
// Match the complete statement, so later unfinished work cannot be exempted with it.
// The be verb is optional: "Pending checks complete" is as completed as "are complete".
var completedPendingEvidence = lazyre.New(`(?i)^pending[[:space:]]+(?:checks?|tests?|work|items?|verification|validation|acceptance)[[:space:]]+(?:(?:are|is|were|was)[[:space:]]+)?\b(?:complete|completed|done|finished|resolved)$`)

// A conjunction can join a negated clause to a later, un-negated gap claim with
// no punctuation. Split it first so the negation exempts only its own clause and
// the joined clause is still evaluated (ARK reviews #21629). "yet" is not split:
// it would break the "not yet" gap phrase; a comma before "yet" already splits.
var contrastClauseBoundary = lazyre.New(`(?i)[[:space:]]+(?:but|however|and|while)\b[,:]?[[:space:]]+`)

// Evaluate each statement separately: an explicit negation such as "No tests pending"
// must not hide a real pending status in the next statement.
func acceptanceEvidenceHasGap(text string) bool {
	text = contrastClauseBoundary.ReplaceAllString(text, "; ")
	// i18n-ignore: CJK punctuation are statement separators, not user copy.
	for _, statement := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune(";；\n.,，。!?！？", r) // i18n-ignore: statement separators
	}) {
		statement = strings.TrimSpace(statement)
		lower := strings.ToLower(statement)
		if strings.HasPrefix(lower, "no ") || strings.HasPrefix(lower, "nothing ") || strings.HasPrefix(lower, "there is no ") || strings.HasPrefix(lower, "there are no ") {
			continue
		}
		if completedPendingEvidence.MatchString(statement) {
			continue
		}
		if acceptanceGapEvidence.MatchString(statement) {
			return true
		}
		if genericPendingEvidence.MatchString(statement) && !negatedPendingTail.MatchString(statement) {
			return true
		}
	}
	return false
}

// Older agents used a translated Missing label. Normalize only whole field prefixes;
// deliveryCloseout still enforces a complete, final, unquoted report.
var acceptanceReportLabels = strings.NewReplacer("\n- 还缺：", "\n- Missing: ", "\n- 还缺:", "\n- Missing:") // i18n-ignore: legacy report field

// acceptedGapError guards concrete unfinished-work signals even when model-led review
// accepts a short note. Dispositions are recorded in the review, not inferred from optimism.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []assistantwire.ReviewCheck, note, reason, scope, followUpID string) error {
	var gaps []string
	for _, check := range checks {
		if !check.Met {
			gaps = append(gaps, check.Criterion)
		} else if acceptanceEvidenceHasGap(check.Evidence) {
			gaps = append(gaps, check.Evidence)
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
					gaps = append(gaps, c.Missing)
				}
				if c.Waiting != "" {
					gaps = append(gaps, c.Waiting)
				}
			}
		}
	}
	// The existing write-boundary guard validates that this follow-up is open and linked.
	for _, gap := range gaps {
		if followUpID != "" && strings.Contains(strings.ToLower(oneLine(scope)), strings.ToLower(oneLine(gap))) {
			continue
		}
		if !reviewDeclinesGap(note+"\n"+reason, gap) {
			return fmt.Errorf("bare accepted refused: outstanding acceptance gap %q (criterion not met or evidence missing). Use rework, needs_user, deferred_scope with an open linked follow_up_todo_id, or record No follow-up: <exact gap>. <reason> in note. nothing was written", clip(gap, 300))
		}
	}
	return nil
}

// Require the named gap on the disposition line: a generic no-follow-up statement
// must not erase a different missing check. Text after the named gap must give the rationale.
func reviewDeclinesGap(text, gap string) bool {
	gap = strings.ToLower(oneLine(gap))
	if gap == "" {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.ToLower(strings.TrimLeft(strings.TrimSpace(line), "-* "))
		for _, prefix := range []string{"no follow-up:", "不做：", "不做:"} { // i18n-ignore: existing explicit supervisor disposition labels
			if disposition, ok := strings.CutPrefix(line, prefix); ok {
				rationale, namesGap := strings.CutPrefix(strings.TrimSpace(disposition), gap)
				if !namesGap || rationale == "" {
					continue
				}
				first := []rune(rationale)[0]
				if !unicode.IsSpace(first) && !unicode.IsPunct(first) {
					continue
				}
				rationale = strings.TrimLeftFunc(rationale, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
				for _, label := range []string{"reason:", "reason：", "理由:", "理由：", "原因:", "原因："} { // i18n-ignore: supervisor rationale labels
					if rest, ok := strings.CutPrefix(rationale, label); ok {
						rationale = rest
						break
					}
				}
				if strings.IndexFunc(rationale, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) >= 0 {
					return true
				}
			}
		}
	}
	return false
}

// Deferred or explicitly declined checks remain unmet in the persisted review. Only
// their acceptance-proof requirement is settled; unrelated criteria still need proof.
func completeGapReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason, scope, followUpID string) error {
	proof := slices.Clone(checks)
	for i, check := range proof {
		gap := check.Criterion
		unfinished := !check.Met
		if check.Met && acceptanceEvidenceHasGap(check.Evidence) {
			gap, unfinished = check.Evidence, true
		}
		if unfinished && (followUpID != "" && strings.Contains(strings.ToLower(oneLine(scope)), strings.ToLower(oneLine(gap))) || reviewDeclinesGap(note+"\n"+reason, gap)) {
			// Validate shape/coverage with the disposition as proof. Never persist this copy:
			// the original unmet check and its evidence remain in the review audit.
			proof[i].Met = true
			proof[i].Evidence = "Explicit gap disposition recorded in the review"
		}
	}
	return taskapp.CompleteReviewCriteriaError(doneWhen, proof)
}
