package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Non-destructive supervision wakes during reviewNeedsUser (#13112).
//
// When external information linked to an open task arrives while the task is waiting on an owner decision
// (Supervision.State == reviewNeedsUser), engineering delivers the signal to the task's supervisor without
// mutating or dismissing the pending needs_user card upfront. Supervision evaluates in natural language whether
// the new facts resolve or supersede the pending ask:
//   - If still needed by the owner: supervision_finish(visibility="silent") leaves the original card untouched.
//   - If resolved or superseded: task_review transitions the task, records the natural-language supersession reason,
//     and automatically clears the stale needs_user card across clients (never fabricating an owner click).

const sigNeedsUserExternalInfo = "needs_user_external_info"

// needsUserWakeEligible reports whether t is an open supervised task currently waiting on an owner needs_user decision
// (not already returned to supervision for recheck/restate).
func needsUserWakeEligible(t Todo) bool {
	if !taskOpen(t) || t.Supervision == nil {
		return false
	}
	return t.Supervision.StateOf(t) == todobook.ReviewNeedsUser && !ownerDecisionReturned(t.Supervision)
}

// needsUserRoundKey returns a stable identifier for t's currently open needs_user round, truncated to microsecond
// precision so keys stay identical across Postgres round-trips and restarts.
func (s *Service) needsUserRoundKey(t Todo) string {
	if a, ok := s.accept.Ask(t.ID); ok && a.IsDecision() && a.AcceptedAt.IsZero() && !a.AskedAt.IsZero() && !a.Stale(taskFacts(t)) {
		return a.AskedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	if r := triageLatestReview(t.Supervision); r != nil && r.Verdict == todobook.ReviewNeedsUser && !r.At.IsZero() {
		return r.At.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	if t.Supervision != nil && t.Supervision.Waits != nil && !t.Supervision.Waits.Work.IsZero() {
		return t.Supervision.Waits.Work.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	if t.Supervision != nil && !t.Supervision.UpdatedAt.IsZero() {
		return t.Supervision.UpdatedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	return "open"
}

// pendingNeedsUserSummary returns a concise read-only summary (question, recommendation) of t's open needs_user ask.
func (s *Service) pendingNeedsUserSummary(t Todo) (question, recommend string) {
	if a, ok := s.accept.Ask(t.ID); ok && a.IsDecision() && a.AcceptedAt.IsZero() && !a.Stale(taskFacts(t)) {
		question = clip(oneLine(cmp.Or(a.Reason, a.Changed)), 240)
		recommend = clip(oneLine(a.Recommend), 120)
	}
	if question == "" {
		if r := triageLatestReview(t.Supervision); r != nil && r.Verdict == todobook.ReviewNeedsUser {
			question = clip(oneLine(cmp.Or(r.Reason, r.Note)), 240)
			if recommend == "" {
				recommend = clip(oneLine(r.Recommend), 120)
			}
		}
	}
	if question == "" && t.Supervision != nil && t.Supervision.Waits != nil {
		question = clip(oneLine(t.Supervision.Waits.Reason), 240)
	}
	if question == "" {
		question = clip(oneLine(t.Title), 120)
	}
	return question, recommend
}

// emitNeedsUserExternalInfo emits an idempotent, non-destructive wake to task t's supervisor when external
// information arrives while t is in reviewNeedsUser. It never mutates the task's supervision state or ask card.
func (s *Service) emitNeedsUserExternalInfo(ctx context.Context, t Todo, source, summary, signalKey string, panes ...turns.UnlinkedPane) bool {
	if !needsUserWakeEligible(t) {
		return false
	}
	g := superviseSignal{
		Key:            strings.TrimSpace(signalKey),
		Unlinked:       panes,
		ExternalSource: clip(oneLine(strings.TrimSpace(source)), 160),
		Detail:         clip(oneLine(strings.TrimSpace(summary)), 500),
	}
	return s.enqueueNeedsUserExternalInfo(ctx, t, g, s.needsUserRoundKey(t))
}

func (s *Service) needsUserPRFeedbackSignal(ctx context.Context, t Todo, ev prRoutedEvent, round string) (superviseSignal, bool) {
	return s.needsUserExternalInfoSignal(ctx, t, superviseSignal{
		Key:            ev.supervisorKey(),
		PRURL:          ev.PRURL,
		PREventID:      ev.EventID,
		Report:         ev.Kind,
		ExternalSource: ev.EventURL,
		Detail:         prEventNotice + "\nEvent: " + ev.Kind + "\n" + ev.feedbackContent(),
	}, round)
}

func (s *Service) enqueueNeedsUserExternalInfo(ctx context.Context, t Todo, g superviseSignal, round string) bool {
	g, ok := s.needsUserExternalInfoSignal(ctx, t, g, round)
	return ok && s.signalReplacing(nil, g)
}

func (s *Service) needsUserExternalInfoSignal(ctx context.Context, t Todo, g superviseSignal, round string) (superviseSignal, bool) {
	if g.Detail == "" || g.Key == "" {
		return superviseSignal{}, false
	}
	if s.agentSupervised(t) {
		// A coding task leader works without permission prompts and does not hold the owner's needs_user card;
		// route external info to the supervising conversation above it.
		up, _ := s.supervisorAboveTask(ctx, t)
		if up == "" {
			return superviseSignal{}, false
		}
		g.To = up
	}
	g.Todo, g.Kind = t.ID, sigNeedsUserExternalInfo
	g.Key += "@round:" + round
	return g, true
}

// emitNeedsUserInboxInfo is emitNeedsUserExternalInfo for Inbox item in, about none of another task's PRs as far as
// its caller could read them: the wake keeps the item, and its recheck reads them again (under the wake's own key).
func (s *Service) emitNeedsUserInboxInfo(ctx context.Context, t Todo, in prompts.SuperviseInbox, key string) {
	if source, summary := prompts.FormatInboxExternalInfo(in); needsUserWakeEligible(t) {
		g := superviseSignal{Key: key, Inbox: &in, ExternalSource: clip(oneLine(source), 160), Detail: clip(oneLine(summary), 500)}
		s.enqueueNeedsUserExternalInfo(ctx, t, g, s.needsUserRoundKey(t))
	}
}

// needsUserExternalInfoStillHolds revalidates a queued external-info wake right before delivery: the task is still in
// the same needs_user round and still delivers the PR the wake, or its Inbox item, is about (the error: roles unread).
func (s *Service) needsUserExternalInfoStillHolds(ctx context.Context, t Todo, g superviseSignal) (bool, error) {
	delivers, err := needsUserWakeEligible(t), error(nil)
	if delivers && g.PRURL != "" {
		delivers, err = s.stageDelivery(ctx, t.ID, g.PRURL)
	}
	if delivers && g.Inbox != nil {
		delivers, err = s.inboxItemSendable(ctx, t, g.Inbox)
		if err != nil {
			return false, err
		}
	}
	if round := "@round:" + s.needsUserRoundKey(t); !delivers || g.PREventID == "" {
		return delivers && strings.HasSuffix(g.Key, round), err
	} else if p := s.prFeedbackBinding(t, g.PRURL); p != nil {
		return g.Key == (prRoutedEvent{PRURL: p.URL, HeadSHA: p.HeadOID, Kind: g.Report, EventID: g.PREventID}).supervisorKey()+round, nil
	}
	return false, nil
}

// needsUserExternalInfoEntry builds the localized prompt payload for a needs_user_external_info supervision entry.
func (s *Service) needsUserExternalInfoEntry(ctx context.Context, t Todo, source, summary string) *prompts.NeedsUserExternalInfo {
	question, recommend := s.pendingNeedsUserSummary(t)
	return &prompts.NeedsUserExternalInfo{
		Language:         answerLanguage(string(s.botLang(ctx))),
		Source:           clip(oneLine(strings.TrimSpace(source)), 160),
		Summary:          clip(oneLine(strings.TrimSpace(summary)), 500),
		PendingQuestion:  question,
		PendingRecommend: recommend,
	}
}

// hasOpenNeedsUserAsk reports whether t currently has an unanswered owner decision card.
func (s *Service) hasOpenNeedsUserAsk(t Todo) bool {
	a, ok := s.accept.Ask(t.ID)
	return ok && a.IsDecision() && a.AcceptedAt.IsZero() && !a.Stale(taskFacts(t))
}

// maybeWakeNeedsUserForPR checks newly observed PR status facts for an open task in reviewNeedsUser and emits
// idempotent wakes for meaningful external updates (merged, closed, approved, changes_requested, CI transitions,
// conflicts) without touching the pending needs_user card. Returns true when a merged PR was owned by an open
// needs_user ask card so applyPRStatus does not double-emit sigPRMerged for the same merge (#13100, #13112).
func (s *Service) maybeWakeNeedsUserForPR(ctx context.Context, t Todo, prev *stages.TodoPRStatus, status stages.TodoPRStatus, wake func(superviseSignal)) bool {
	if !needsUserWakeEligible(t) {
		return false
	}
	normURL := cmp.Or(triageNormalizePRURL(status.URL), strings.TrimSpace(status.URL))
	if normURL == "" {
		return false
	}
	round := s.needsUserRoundKey(t)
	emit := func(summary, key string) {
		g := superviseSignal{Key: key, Detail: clip(oneLine(summary), 500), ExternalSource: clip(status.URL, 160), PRURL: status.URL}
		if g, ok := s.needsUserExternalInfoSignal(ctx, t, g, round); ok {
			wake(g)
		}
	}

	switch status.State {
	case "merged":
		if !s.hasOpenNeedsUserAsk(t) {
			return false
		}
		if prev == nil || prev.State != "merged" {
			summary := fmt.Sprintf("PR %s was merged.", status.URL)
			emit(summary, "pr:"+normURL+":merged")
		}
		return true
	case "closed":
		if prev == nil || prev.State != "closed" {
			summary := fmt.Sprintf("PR %s was closed without merging.", status.URL)
			emit(summary, "pr:"+normURL+":closed")
		}
		return false
	}

	if status.State != "open" {
		return false
	}

	claimed := status.Own && status.HeadOID != "" && inboxlink.FilesCI(status.URL) // tellNeedsUserCI tells of its failures
	status.News(prev, normURL, claimed, emit)
	return false
}

// tellNeedsUserCI tells the supervisor of a failure the Inbox claim took while t waits on the owner, as its item in the
// Inbox does not (superviseInbox), unless t was told of it before it asked. Told is what the outbox holds.
func (s *Service) tellNeedsUserCI(ctx context.Context, t Todo, p stages.TodoPRStatus, previous *stages.TodoPRStatus, wake func(superviseSignal) error) error {
	if !needsUserWakeEligible(t) {
		return nil
	}
	box, ok := s.todoOutbox()
	if !ok {
		return errors.New("missing CI receipt store")
	}
	key, passes := "inbox.ci_told."+namedClientID(t.ID+"\ninbox.ci_recovered."+namedClientID(taskapp.NormalizePRURL(p.URL)+"\n"+p.HeadOID)), stages.CILedgerKey(p.URL, p.HeadOID, namedClientID)
	failure, err := p.CIFailure(key, previous, namedClientID)
	if err != nil {
		return err
	}
	return box.TellActivity(ctx, failure, passes, t.ID, func(at time.Time) bool {
		return s.inboxLinks().ToldCI(t.ID, stages.CIRow(namedClientID, passes, at))
	}, func(n todoruntime.Notice) error {
		p, err := p.Announced(n)
		if err != nil {
			return err
		}
		summary, id := p.CINews(taskapp.NormalizePRURL(p.URL), namedClientID(n.Failure()))
		g, ok := s.needsUserExternalInfoSignal(ctx, t, superviseSignal{Key: id, Detail: clip(summary, 500), ExternalSource: clip(p.URL, 160), PRURL: p.URL,
			Telling: todoruntime.NewTelling(key, n.At(), "")}, s.needsUserRoundKey(t))
		if !ok {
			return todoruntime.ErrNotSent
		}
		return box.Sent(ctx, wakeDeliveryKey(g), wake(g))
	})
}

// ciToldElsewhere: the PR status, not the Inbox, tells t's Agent or supervisor of a CI item, or has yet to look at the
// pull request since a notification of it came.
func (s *Service) ciToldElsewhere(ctx context.Context, t Todo, it *record.InboxItem) bool {
	ci, asks := s.inboxLinks().CIOf(it), needsUserWakeEligible(t)
	if p := todobook.PrFacts(t, ci.URL()); p != nil && inboxlink.FilesCI(p.URL) {
		return ci.ToldElsewhere(p.Own, p.CheckedAt, time.Now(), asks || t.CIGoesToAgent(p.URL, s.inboxTodoForwardOn(ctx), false, s.prEventsRouteToAgentOn(ctx)))
	}
	return ci.Filed() && asks
}

// needsUserAgentTurn wakes t's supervisor when one of t's agents ended a turn while t still waits on an open owner
// decision (#14899): the agent may have gone on (the supervisor sent it more, or it went on by itself) and found what
// answers or replaces the question. The turn that raised the decision is no news, nor is one its review came after.
// Nothing is changed on the task or its card; the supervisor decides as for any external information (#13112). followed
// false: the message waits in this manager's memory alone, since it could not be saved.
func (s *Service) needsUserAgentTurn(ctx context.Context, t Todo, c turns.TaskDoneCheck, err error) (followed bool) {
	e, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
	if !ok || e.Session == "" || e.At.IsZero() {
		return true
	}
	turnAt := cmp.Or(e.RecoveredEndAt, e.At)
	if r := triageLatestReview(t.Supervision); r != nil && r.Verdict == todobook.ReviewNeedsUser && !turnAt.After(r.At) {
		return true
	}
	summary := c.Reason
	if err != nil && summary == "" {
		summary = fmt.Sprintf("agent %s/%s ended a turn; it could not be judged: %s", e.Machine, short(e.Session), clip(err.Error(), 120))
	}
	if summary == "" {
		summary = fmt.Sprintf("agent %s/%s ended a turn (%s)", e.Machine, short(e.Session), cmp.Or(c.Verdict, "unjudged"))
	}
	source := fmt.Sprintf("agent turn %s/%s", e.Machine, short(e.Session))
	key := fmt.Sprintf("agent_turn:%s/%s@%s", e.Machine, e.Session, e.At.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano))
	if len(c.Unlinked) > 0 {
		source = "agent turn"
	}
	if s.emitNeedsUserExternalInfo(ctx, t, source, summary, key, c.Unlinked...) {
		s.logf("task %s: agent turn while the owner decides: supervisor told", t.ID)
		return true
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	return !slices.ContainsFunc(slices.Collect(maps.Values(b.pending)), func(g superviseSignal) bool {
		return g.Todo == t.ID && g.Kind == sigNeedsUserExternalInfo && strings.HasPrefix(g.Key, key) // raised again, it is saved again
	})
}
