package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/coalesce"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/proto"
)

// Opt-in routing of actionable PR events to an open to-do's bound Agent (#12607, #16782).
//
// When enabled, feedback is sent to an idle Agent, queued behind its current turn, or recorded for the
// supervisor if the Agent is stopped. Conflicts, CI failures, and changes-requested reviews can also resume it.

const (
	prEventKindConflict        = inboxcontext.PREventConflict
	prEventKindCIFailure       = inboxcontext.PREventCIFailure
	prEventKindReview          = inboxcontext.PREventReview
	prEventKindMerged          = inboxcontext.PREventMerged
	prEventKindClosed          = inboxcontext.PREventClosed
	prEventKindComment         = inboxcontext.PREventComment
	prEventKindBatch           = inboxcontext.PREventBatch
	prEventKindDiscussionBatch = inboxcontext.PREventDiscussionBatch
	prEventKindStale           = inboxcontext.PREventStale

	prEventRouteDedupKey = "assistant.pr_event_route_dedup"

	prEventBodyLimit = inboxcontext.UntrustedBodyLimit

	prEventNotice = inboxcontext.PREventNotice
)

type prRoutedEvent struct {
	Inbox       bool   `json:",omitempty"`
	ActivityKey string `json:",omitempty"`
	TodoID      string
	PRURL       string
	HeadSHA     string
	Kind        string
	EventID     string
	ReviewState string
	Author      string
	Body        string
	EventURL    string
	CheckName   string
	CheckCount  int
	Summary     string
	CheckedAt   time.Time // the observation that selected the feedback
	Feedback    []prFeedbackRecord
	ParkAt      time.Time `json:",omitzero"`
}

func parkedPREvent(held *TaskReview, status stages.TodoPRStatus) bool {
	return held != nil && !held.At.IsZero() && !status.CheckedAt.Before(held.At) &&
		(todobook.ParkWaitsOnPR(held, status.URL) || todobook.ExternalParkPRURL(held) == triageNormalizePRURL(status.URL))
}

func (ev prRoutedEvent) isFeedback() bool {
	return ev.followsPRDiscussion() || ev.Kind == prEventKindBatch || ev.Kind == prEventKindStale ||
		ev.Kind == prEventKindReview && ev.ReviewState == "COMMENTED"
}

func (ev prRoutedEvent) followsPRDiscussion() bool {
	return ev.Kind == prEventKindComment || ev.Kind == prEventKindDiscussionBatch
}

func (ev prRoutedEvent) identityHead() string {
	if ev.followsPRDiscussion() {
		return "" // discussion already queued to the supervisor follows the entire PR
	}
	return ev.HeadSHA
}

func (ev prRoutedEvent) supervisorKey() string {
	return fmt.Sprintf("%s@%s:%s:%s", ev.PRURL, ev.identityHead(), ev.Kind, ev.EventID)
}

type prEventRouteRecord struct {
	FallbackPending bool   `json:"fallback_pending,omitempty"`
	NeedsUserRound  string `json:"needs_user_round,omitempty"`
}

// prEventDedupeKey preserves the existing head-scoped keys and gives each issue comment a key stable across heads.
func prEventDedupeKey(ev prRoutedEvent) string {
	prURL := cmp.Or(triageNormalizePRURL(ev.PRURL), strings.TrimSpace(ev.PRURL))
	raw, _ := json.Marshal([]string{ev.TodoID, prURL, ev.identityHead(), ev.Kind, ev.EventID})
	return string(raw)
}

// extractPREvents returns actionable PR events observed on a PR an open to-do delivers, for the current status pass.
func extractPREvents(t Todo, cur stages.TodoStage, held *TaskReview, status stages.TodoPRStatus) []prRoutedEvent {
	// A parked PR's merge or close wakes the supervisor to accept, not the Agent that already reported (the owner,
	// 2026-12-08); pr_merged / pr_closed envelopes #25098 queued still deliver.
	if !taskOpen(t) || status.State != "open" || status.HeadOID == "" || status.URL != cur.PR && !slices.Contains(cur.PRs, status.URL) {
		return nil
	}
	parked := parkedPREvent(held, status)
	var events []prRoutedEvent
	if status.Conflicts {
		events = append(events, prRoutedEvent{
			TodoID:   t.ID,
			PRURL:    status.URL,
			HeadSHA:  status.HeadOID,
			Kind:     prEventKindConflict,
			EventID:  "conflict",
			EventURL: status.URL,
		})
	}
	if (status.URL == cur.PR || parked) && status.Checks == "failure" {
		events = append(events, prFailureEvent(status, t.ID, parked, held))
	}
	if status.URL == cur.PR || parkReviewChangeRequested(held, status) {
		switch {
		case status.ActionableReview.State == "CHANGES_REQUESTED":
			r := status.ActionableReview
			eventID := strings.ToLower(r.State)
			if r.ID > 0 {
				eventID = prReviewEventID(r.ID)
			} else if !r.SubmittedAt.IsZero() {
				eventID = strings.ToLower(r.State) + ":" + r.SubmittedAt.UTC().Format(time.RFC3339Nano)
			}
			events = append(events, prRoutedEvent{
				TodoID:      t.ID,
				PRURL:       status.URL,
				HeadSHA:     status.HeadOID,
				Kind:        prEventKindReview,
				EventID:     eventID,
				ReviewState: r.State,
				Author:      r.Author,
				Body:        r.Body,
				EventURL:    cmp.Or(r.URL, status.URL),
			})
		case status.Review == "changes_requested" && status.ChangesRequestedAt != nil:
			events = append(events, prRoutedEvent{
				TodoID:      t.ID,
				PRURL:       status.URL,
				HeadSHA:     status.HeadOID,
				Kind:        prEventKindReview,
				EventID:     "changes_requested:" + status.ChangesRequestedAt.UTC().Format(time.RFC3339Nano),
				ReviewState: "CHANGES_REQUESTED",
				EventURL:    status.URL,
			})
		}
	}
	if parked && status.SubmittedReview.ID > 0 && status.SubmittedReview.SubmittedAt.After(held.At) &&
		!status.SubmittedReview.SubmittedAt.After(status.CheckedAt) &&
		!slices.ContainsFunc(events, func(ev prRoutedEvent) bool { return ev.EventID == prReviewEventID(status.SubmittedReview.ID) }) {
		events = append(events, prRoutedEvent{TodoID: t.ID, PRURL: status.URL, HeadSHA: status.HeadOID,
			Kind: prEventKindReview, EventID: prReviewEventID(status.SubmittedReview.ID),
			ReviewState: status.SubmittedReview.State, EventURL: status.URL})
	}
	for i := range events {
		events[i].CheckedAt = status.CheckedAt
		if parked {
			events[i].ParkAt = held.At
		}
	}
	return events
}

// prCoalesceClass maps a routed PR event to the urgency class used by the shared cross-channel window (#34981).
func prCoalesceClass(ev prRoutedEvent) coalesce.PRClass {
	switch ev.Kind {
	case prEventKindMerged, prEventKindClosed:
		return coalesce.PRClassTerminal
	case prEventKindConflict:
		return coalesce.PRClassConflict
	case prEventKindReview:
		if strings.EqualFold(ev.ReviewState, "CHANGES_REQUESTED") {
			return coalesce.PRClassReview
		}
		return coalesce.PRClassFeedback // commented/approved review carries its own identity
	case prEventKindCIFailure:
		return coalesce.PRClassCI
	default:
		return coalesce.PRClassFeedback // comment / review batch / stale fallback
	}
}

// prCoalesceVerdict feeds one PR-status-route announcement to the bounded cross-channel window. The window is
// announcement-only: durable outbox envelopes and ledger rows remain authoritative and are never dropped here.
func (s *Service) prCoalesceVerdict(ev prRoutedEvent, parked bool) coalesce.Verdict {
	obs := coalesce.NewPRObservation(
		coalesce.NewPRKey(ev.TodoID, triageNormalizePRURL(ev.PRURL)),
		ev.HeadSHA,
		prCoalesceClass(ev),
		coalesce.PRSourceStatus,
		time.Now().UTC(),
	).WithEventID(ev.EventID).WithParked(parked)
	return s.prFeedback.prWindow.Decide(obs)
}

// inboxPRObservation builds the Inbox parked-fallback observation for a linked PR. The Inbox channel only knows
// the PR URL and item, so its coarse class is derived from the cached PR facts the status router classifies and
// its event identity is left empty; the window's cross-source rule correlates the two channels. A non-PR URL has
// no status-route claims and therefore always emits. The caller peeks before delivering and commits only after
// the fallback is accepted, so a failed relay cannot poison its own retry (#34981).
func (s *Service) inboxPRObservation(t Todo, canonicalURL string) coalesce.PRObservation {
	class := coalesce.PRClassFeedback
	head := ""
	if f := todobook.PrFacts(t, canonicalURL); f != nil {
		head = f.HeadOID
		class = coalesce.ClassifyInboxPR(f.State, f.Review, f.Checks, f.Conflicts)
	}
	parked := t.Supervision != nil && t.Supervision.Parking() != nil
	return coalesce.NewPRObservation(
		coalesce.NewPRKey(t.ID, triageNormalizePRURL(canonicalURL)),
		head, class, coalesce.PRSourceInbox, time.Now().UTC(),
	).WithParked(parked)
}

func (d prFeedbackDelivery) event(todoID string, status stages.TodoPRStatus) prRoutedEvent {
	first := d.Records[0]
	ev := prRoutedEvent{
		TodoID: todoID, PRURL: status.URL, HeadSHA: status.HeadOID, CheckedAt: status.CheckedAt,
		EventID: first.ID, EventURL: first.URL, Author: first.Author, Body: first.Preview,
		Kind: prEventKindComment,
	}
	if !first.isIssueComment() {
		ev.Kind, ev.ReviewState = prEventKindReview, "COMMENTED"
	}
	if len(d.Records) == 1 && !d.Fallback {
		return ev
	}
	ev.Feedback = d.Records
	ev.EventURL, ev.Author, ev.Body, ev.ReviewState = status.URL, "", "", ""
	ev.EventID = "batch:" + first.ID
	if slices.ContainsFunc(d.Records, func(r prFeedbackRecord) bool { return !r.isIssueComment() }) {
		ev.Kind = prEventKindBatch
		if slices.ContainsFunc(d.Records, prFeedbackRecord.isIssueComment) {
			ev.Kind = prEventKindDiscussionBatch
		}
	}
	if d.Fallback {
		ev.Kind = prEventKindStale
		ev.EventID = "fallback:" + first.ID
	} else if d.HeadSHA != status.HeadOID && ev.Kind == prEventKindDiscussionBatch {
		// Keep the original delivery ID across retries. Old reviews apply to the old diff.
		ev.Feedback = slices.DeleteFunc(slices.Clone(d.Records), func(r prFeedbackRecord) bool {
			return !r.isIssueComment()
		})
	}
	return ev
}

func prEventFallbackSignal(todoID string, ev prRoutedEvent, cause error) superviseSignal {
	detail := ev.message().Fallback(cause)
	signal := superviseSignal{
		Todo:   todoID,
		Kind:   sigPREvent,
		PRURL:  ev.PRURL,
		Report: ev.Kind,
		Key:    ev.supervisorKey(),
		Detail: detail,
	}
	if ev.isFeedback() {
		signal.PREventID = ev.EventID
		if ev.Kind == prEventKindReview {
			signal.Detail += " Review: " + ev.EventURL + "\n" + ev.feedbackContent()
		}
	}
	return signal
}

// prEventSignalStillHolds holds a queued PR event only for a PR the task still delivers, never one it only waits on.
func (s *Service) prEventSignalStillHolds(ctx context.Context, t Todo, g superviseSignal) bool {
	if !s.stagePRDelivers(ctx, t.ID, g.PRURL) {
		return false
	}
	ev := prRoutedEvent{PRURL: g.PRURL, Kind: g.Report, EventID: g.PREventID}
	if ev.followsPRDiscussion() {
		return g.PREventID != "" && g.Key == ev.supervisorKey() && s.prFeedbackBinding(t, g.PRURL) != nil &&
			!needsUserWakeEligible(t)
	}
	if t.PRURL != g.PRURL && !slices.Contains(t.PRs, g.PRURL) {
		return false
	}
	if p := todobook.TodoParking(t); p != nil && todobook.ExternalParkPRURL(p) == triageNormalizePRURL(g.PRURL) && p.ExternalPR != nil {
		f := p.ExternalPR // the park's observation has no checks: a CI failure is held by the PR's own facts below
		if strings.HasPrefix(g.Key, g.PRURL+"@"+f.HeadOID+":") && f.State == "open" && g.Report != prEventKindCIFailure {
			return g.Report == prEventKindReview
		}
	}
	p := todobook.PrFacts(t, g.PRURL)
	if p == nil {
		return false
	}
	if !strings.HasPrefix(g.Key, p.URL+"@"+p.HeadOID+":") {
		return false
	}
	if g.Report == prEventKindMerged || g.Report == prEventKindClosed {
		return g.Report == "pr_"+p.State
	}
	if p.State != "open" || p.HeadOID == "" {
		return false
	}
	switch g.Report {
	case prEventKindBatch, prEventKindStale:
		ev.HeadSHA = p.HeadOID
		return g.PREventID != "" && g.Key == ev.supervisorKey() && s.prFeedbackBinding(t, g.PRURL) != nil &&
			!needsUserWakeEligible(t)
	case prEventKindCIFailure:
		return p.Checks == "failure" && !prfacts.CIFailureEpisode(g.Key).Before(p.FailureEpisodeAt)
	case prEventKindReview:
		if g.PREventID != "" || parkedPREvent(todobook.TodoParking(t), *p) {
			return t.PRURL == g.PRURL && s.stages().PR(t.ID) == g.PRURL && !needsUserWakeEligible(t)
		}
		return p.Review == "changes_requested"
	default:
		return false
	}
}

// deliverPREventToAgent resolves the open to-do's bound Agent and delivers the PR event:
//   - alive & idle -> direct DeviceSessionSend
//   - alive & working -> DeviceSessionSend (queued cleanly behind the current turn)
//   - stopped (non-user stop) -> guarded resumeAllowed + resumeAndSend with original session context
//   - no usable Agent / machine offline / user or unknown stop / resume refused -> error (caller falls back to supervisor,
//     which may resume an unknown stop itself with agent_send)
func (s *Service) deliverPREventToAgent(ctx context.Context, t Todo, ev prRoutedEvent, dedupeKey string, beforeSend func(string, string, string) error) (todoNodeReceipt, error) {
	cur, ok := s.todoNow(t.ID)
	if !ok || !taskOpen(cur) {
		return todoNodeReceipt{}, errors.New("task is no longer open")
	}
	if !slices.ContainsFunc(cur.Agents, func(a TodoAgent) bool { return a.ReleasedAt == nil && a.DismissedAt == nil }) {
		return todoNodeReceipt{}, errors.New("task has no bound agent")
	}
	agents := s.taskAgents(ctx, cur)
	var usable []proto.Session
	for _, c := range agents {
		if c.Assistant {
			continue
		}
		if c.SourceKind != "" && (c.Capabilities == nil || !c.Capabilities.Send) && !stoppedAgent(c) {
			continue
		}
		usable = append(usable, c)
	}
	if len(usable) == 0 {
		return todoNodeReceipt{}, errors.New("no reachable bound agent session")
	}
	live, lastStopped := liveTaskAgents(usable)
	prompt := formatPREventForAgent(cur, ev)
	msgID := namedClientID("pr_event\n" + dedupeKey)

	if len(live) > 0 {
		c := pickTaskAgent(live)
		am, lookupErr := s.taskDevice(ctx, c.MachineID)
		if lookupErr != nil {
			return todoNodeReceipt{}, lookupErr
		}
		params := map[string]any{
			"session_id":    c.SessionID,
			"text":          prompt,
			"client_msg_id": msgID,
		}
		wait := 90 * time.Second
		if c.Status == proto.StatusOffline {
			wait = 5 * time.Minute
		}
		if contextFull(c) && compactable(c) {
			params["compact_if_full"] = true
			wait = compactSendWait
		}
		if err := beforeSend(am.ID, c.SessionID, msgID); err != nil {
			return todoNodeReceipt{}, err
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
		defer cancel()
		var sent todoNodeReceipt
		if err := s.call(sctx, am.ID, DeviceSessionSend, params, &sent); err != nil {
			return todoNodeReceipt{}, err
		}
		if !sent.OK && !sent.queued() {
			return todoNodeReceipt{}, &completedNodeWriteError{errors.New("the node did not confirm PR event delivery")}
		}
		s.progressMade(am.ID, c.SessionID, time.Now())
		// Register the PR-channel observation with the shared window for every successful live delivery, even
		// when this conversation has no feed origin to append to. The verdict gates only the audit receipt:
		// collapse it when the Inbox fallback already announced this same PR head, and debounce rapid parked
		// churn (#34981). The Agent send above is durable and unaffected.
		verdict := s.prCoalesceVerdict(ev, !ev.ParkAt.IsZero())
		if cur.Origin != "" && verdict == coalesce.VerdictEmit {
			if _, err := s.appendFeedAt(sctx, cur.Origin, feedRouted, cur.ID, map[string]string{
				"text": prompt, "from": routedFromAssistant,
				"machine_id": am.ID, "session_id": c.SessionID,
			}, time.Now()); err != nil {
				s.logf("task %s: PR event delivery feed: %v", cur.ID, err)
			}
		}
		return sent, nil
	}

	if lastStopped.SessionID == "" {
		return todoNodeReceipt{}, errors.New("no usable bound agent")
	}
	// Discussion goes to the supervisor when its Agent is stopped.
	if ev.ParkAt.IsZero() && (ev.isFeedback() || ev.Kind == prEventKindReview && !strings.EqualFold(ev.ReviewState, "CHANGES_REQUESTED")) {
		return todoNodeReceipt{}, errors.New("stopped agent is not resumed for PR discussion feedback")
	}
	am, lookupErr := s.taskDevice(ctx, lastStopped.MachineID)
	if lookupErr != nil {
		return todoNodeReceipt{}, lookupErr
	}
	self := cur.Origin
	if self == "" && cur.Supervision != nil {
		self = cur.Supervision.Supervisor
	}
	if err := eventMayResume(lastStopped); err != nil {
		return todoNodeReceipt{}, err
	}
	why := cleanWhy(fmt.Sprintf("PR %s on %s@%s", ev.Kind, ev.PRURL, shortSHA(ev.HeadSHA)))
	if err := s.resumeAllowed(ctx, self, am, lastStopped, why, nil, resumeReview{}); err != nil {
		return todoNodeReceipt{}, err
	}
	params := map[string]any{
		"session_id":    lastStopped.SessionID,
		"text":          prompt,
		"client_msg_id": msgID,
	}
	if err := beforeSend(am.ID, lastStopped.SessionID, msgID); err != nil {
		return todoNodeReceipt{}, err
	}
	if _, err := s.resumeAndSend(ctx, self, am, lastStopped, params, why, prompt, "", nil); err != nil {
		return todoNodeReceipt{}, err
	}
	// A post-compact input has its own receipt.
	return todoNodeReceipt{agentSendReply: agentSendReply{OK: true, Queued: contextFull(lastStopped)}}, nil
}

func (ev prRoutedEvent) message() inboxcontext.PREvent {
	msg := inboxcontext.NewPREvent(ev.Kind, ev.PRURL, ev.HeadSHA, ev.EventURL).
		Review(ev.ReviewState, ev.Author, ev.Body).Checks(ev.CheckName, ev.CheckCount, ev.Summary)
	for _, r := range ev.Feedback {
		msg.AddFeedback(r.isIssueComment(), r.Author, r.URL, r.Preview)
	}
	return msg
}

func (ev prRoutedEvent) feedbackContent() string { return ev.message().FeedbackContent() }

func formatPREventForAgent(t Todo, ev prRoutedEvent) string {
	return ev.message().ForAgent(t.Title, t.ID)
}

func prFailureEvent(status stages.TodoPRStatus, id string, parked bool, held *TaskReview) prRoutedEvent {
	eventID := prfacts.CIFailureEventID(status.FailingCheck.Digest, status.FailingCheck.ID,
		status.FailingCheck.Name, status.FailureEpisodeAt)
	ev := prRoutedEvent{
		TodoID:     id,
		PRURL:      status.URL,
		HeadSHA:    status.HeadOID,
		Kind:       prEventKindCIFailure,
		EventID:    eventID,
		EventURL:   cmp.Or(status.FailingCheck.URL, status.URL),
		CheckName:  status.FailingCheck.Name,
		CheckCount: status.FailingCheck.Count,
		Summary:    status.FailingCheck.Summary,
	}
	ev.CheckedAt = status.CheckedAt
	if parked {
		ev.ParkAt = held.At
	}
	return ev
}
