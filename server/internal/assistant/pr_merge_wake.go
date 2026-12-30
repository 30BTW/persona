package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Idempotent PR-merge review wake for open supervised tasks (#13100, #14049).
//
// When applyPRStatus observes an open supervised task's delivery PR transition to merged (and no other delivery PR of
// that task remains open), a park waiting on that PR continues using the existing supervisequeue.SigReview path, while other tasks,
// including ones parked on something else (a date, a person), receive a durable, idempotent sigPRMerged wake without
// mutating Supervision.State, without ending an unrelated park, and without blindly marking the task done.

// prMergeSignalKey returns the canonical signal key for a merged delivery PR.
func prMergeSignalKey(prURL string) string {
	norm := taskapp.NormalizePRURL(prURL)
	if norm == "" {
		return ""
	}
	return norm + "@merged"
}

func prMergeSignalKeyFor(prURL, generation string) string {
	key := prMergeSignalKey(prURL)
	if key != "" && generation != "" {
		key += "@" + generation
	}
	return key
}

func concernGeneration(t Todo) string {
	if !t.IsConcern() || t.ReopenedAt == nil || t.ReopenedAt.IsZero() {
		return ""
	}
	return t.ReopenedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// checkUnparkedPRMerged verifies that t is an unparked open supervised task whose delivery PR prURL is observed as
// merged and that no other bound delivery PR of t remains open or unobserved.
// A non-nil error indicates a transient store read failure (caller should retry rather than drop permanently).
func (s *Service) checkUnparkedPRMerged(ctx context.Context, t Todo, prURL string) ([]string, bool, error) {
	if t.DoneAt != nil || t.Cancelled() || t.StartError != "" || isAskTodo(t.ID) {
		return nil, false, nil
	}
	if t.IsConcern() {
		if todobook.TodoHasActiveAgent(t) {
			return nil, false, nil
		}
		for _, c := range s.realPartOfChildren(t) {
			if c.DoneAt == nil {
				return nil, false, nil
			}
		}
	} else {
		if t.Supervision == nil || t.Supervision.ExternalPRWake() != nil {
			return nil, false, nil
		}
		// A park that waits on this PR is woken by its own supervisequeue.SigReview path (applyPRStatus). Any other park (a date, someone
		// else, a handoff to another task) stays parked, but its supervisor still hears that the delivery is complete (#14049).
		held := t.Supervision.Parking()
		if todobook.ParkWaitsOnPR(held, prURL) {
			return nil, false, nil
		}
		switch t.Supervision.StateOf(t) {
		case todobook.ReviewAccepted, todobook.ReviewCancelled, reviewClosing, todobook.ReviewUserCheck:
			return nil, false, nil
		}
	}
	prURL = strings.TrimSpace(prURL)
	if prURL == "" || (t.PRURL != prURL && !slices.Contains(t.PRs, prURL)) || !s.stages().Follows(t.ID, prURL) {
		return nil, false, nil
	}
	delivery, err := s.todoDeliveryPRs(ctx, t)
	if err != nil {
		return nil, false, err
	}
	targetKey := taskapp.NormalizePRURL(prURL)
	if targetKey == "" {
		return nil, false, nil
	}
	inDelivery := false
	for _, u := range delivery {
		if taskapp.NormalizePRURL(u) == targetKey {
			inDelivery = true
			break
		}
	}
	if !inDelivery || (!t.IsConcern() && todobook.ParkWaitsOnPR(t.Supervision.Parking(), delivery...)) {
		return nil, false, nil
	}
	targetFacts, ok := todobook.TodoObservedPRState(t, prURL)
	if !ok || !strings.EqualFold(targetFacts.State, "merged") {
		return nil, false, nil
	}
	var otherMerged []string
	seen := map[string]bool{targetKey: true}
	for _, u := range delivery {
		k := taskapp.NormalizePRURL(u)
		if k == "" || k == targetKey {
			continue
		}
		f, ok := todobook.TodoObservedPRState(t, u)
		if !ok || (!strings.EqualFold(f.State, "merged") && (t.IsConcern() || !strings.EqualFold(f.State, "closed"))) {
			return nil, false, nil
		}
		if strings.EqualFold(f.State, "merged") && !seen[k] {
			seen[k] = true
			otherMerged = append(otherMerged, u)
		}
	}
	return otherMerged, true, nil
}

// prMergeWakeRecorded reports whether (todoID, prURL, merged) already has a persisted wake marker.
func (s *Service) prMergeWakeRecorded(ctx context.Context, todoID, prURL string, generation ...string) (bool, error) {
	gen := ""
	if len(generation) > 0 {
		gen = generation[0]
	}
	key := wakemarks.MergeKey(todoID, prURL, gen)
	if key == "" {
		return false, nil
	}
	if box, ok := s.todoOutbox(); ok {
		g := superviseSignal{Todo: todoID, Kind: sigPRMerged, Key: prMergeSignalKeyFor(prURL, gen)}
		e, found, err := box.Lookup(ctx, wakeDeliveryKey(g))
		if err != nil || found {
			return found && e.State() == todoruntime.Acked(), err
		}
	}
	return s.todos.markers.MergeRecorded(ctx, key)
}

// prMergeWakeTold records the PRs and child sets carried by delivered closeout signals.
func (s *Service) prMergeWakeTold(ctx context.Context, list []superviseSignal) {
	var merged []superviseSignal
	var coveredParents []superviseSignal
	for _, g := range legacyTodoSignals(list) {
		switch g.Kind {
		case sigParentCloseout:
			if len(g.MergedPRs) > 0 {
				merged = append(merged, g)
			}
		case sigPRMerged:
			merged = append(merged, g)
			if g.ClosedChildren != nil {
				coveredParents = append(coveredParents, superviseSignal{Todo: g.Todo, Kind: sigParentCloseout, Key: g.ClosedChildren.Key, To: g.To})
			}
		}
	}
	merges := make([]wakemarks.Merge, 0, len(merged))
	for _, g := range merged {
		merges = append(merges, wakemarks.NewMerge(g.Todo, g.PRURL, g.GenerationKey, g.MergedPRs))
	}
	s.todos.markers.RememberMerged(ctx, merges)
	parents := make([]wakemarks.Delivered, 0, len(coveredParents))
	for _, g := range coveredParents {
		parents = append(parents, wakemarks.NewDelivered(g.Todo, g.Key, g.To))
	}
	s.todos.markers.RememberParents(ctx, parents)
}

// clearSentPRMerged removes in-memory sent markers for sigPRMerged signals dropped as moot before delivery.
func (s *Service) clearSentPRMerged(list []superviseSignal) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range list {
		if g.Kind == sigPRMerged && b.sent[g.id()] == g.Key {
			delete(b.sent, g.id())
		}
	}
}

// hasPendingReviewSignal reports whether a supervisequeue.SigReview wake is already queued for todoID.
func (s *Service) hasPendingReviewSignal(todoID string) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.pending[(superviseSignal{Todo: todoID, Kind: supervisequeue.SigReview}).id()]
	return ok
}

// maybeEmitUnparkedPRMerged emits one durable, idempotent sigPRMerged wake when an unparked open supervised task's
// delivery PR transitions to merged (or is observed merged while sitting in stage: merge / waiting supervision) and no
// other delivery PR of the task remains open. Parked tasks (including unrelated active parks) and tasks already
// carrying a PR-park or pending supervisequeue.SigReview wake are left untouched.
func (s *Service) maybeEmitUnparkedPRMerged(ctx context.Context, todoID, prURL string, held *TaskReview, parkWoke, wasOpen bool, preStage string) error {
	if parkWoke || todobook.ParkWaitsOnPR(held, prURL) {
		return nil
	}
	cur, ok := s.todoNow(todoID)
	if !ok {
		return nil
	}
	if !cur.IsConcern() {
		if cur.Supervision == nil || todobook.ParkWaitsOnPR(cur.Supervision.Parking(), prURL) || cur.Supervision.ExternalPRWake() != nil {
			return nil
		}
		if s.hasPendingReviewSignal(cur.ID) {
			return nil
		}
		st := cur.Supervision.StateOf(cur)
		recoverPRRead := st == todobook.ReviewPending && deliveryverify.CanRecoverPendingReviewMerge(todoDeliveryVerification(cur))
		if st == todobook.ReviewPending && !wasOpen && !recoverPRRead {
			return nil
		}
		// A parked task's supervisor is not watching its PRs: a delivery PR first read merged while it waits (one only in
		// its repository links, polled since #14049) is news too, once per PR (the marker below).
		if !wasOpen && !recoverPRRead && preStage != "merge" && st != todobook.ReviewNeedsUser && st != reviewTimedOut && st != todobook.ReviewRework && st != todobook.ReviewParked {
			return nil
		}
	}
	otherMerged, ready, err := s.checkUnparkedPRMerged(ctx, cur, prURL)
	if err != nil || !ready {
		return err
	}
	generation := concernGeneration(cur)
	recorded, err := s.prMergeWakeRecorded(ctx, cur.ID, prURL, generation)
	if err != nil {
		return err
	}
	if recorded {
		return nil
	}
	g := superviseSignal{
		Todo:          cur.ID,
		Kind:          sigPRMerged,
		PRURL:         prURL,
		MergedPRs:     append([]string{}, otherMerged...),
		Key:           prMergeSignalKeyFor(prURL, generation),
		GenerationKey: generation,
	}
	if cur.IsConcern() {
		if children, evidence, ready, err := s.checkParentCloseoutReady(ctx, cur); err == nil && ready {
			key := parentCloseoutKey(cur, children)
			if !s.pendingConcernCloseout(cur.ID, func(g superviseSignal) bool { return g.Kind == sigParentCloseout && g.Key == key }) {
				g.ClosedChildren = &concernClosedChildren{Key: key, Children: evidence}
			}
		}
	}
	return s.enqueueTodoWake(ctx, g)
}

// prMergedDigestEntry builds and revalidates a sigPRMerged supervision entry at delivery time, returning retry=true on
// transient repository-store read failures.
func (s *Service) prMergedDigestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.DoneAt != nil || !t.IsConcern() && (t.Supervision == nil || g.ClosedChildren != nil) {
		return prompts.SuperviseEntry{}, false, false
	}
	otherMerged, ready, err := s.checkUnparkedPRMerged(ctx, t, g.PRURL)
	if err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	generation := concernGeneration(t)
	if !ready || prMergeSignalKeyFor(g.PRURL, generation) != g.Key {
		return prompts.SuperviseEntry{}, false, false
	}
	lang := answerLanguage(string(s.botLang(ctx)))
	if g.To == "" && t.Supervision != nil && s.isLeaderRef(t.Supervision.Supervisor) {
		lang = "English"
	}
	v := t.Supervision
	if g.MergedPRs != nil {
		otherMerged = g.MergedPRs // legacy queued relays render as before, with receipts only for their primary PR
	}
	wake := prompts.PRMergedWake{Language: lang, PRURL: g.PRURL, OtherPRs: otherMerged, Parked: parkedReason(v), Concern: t.IsConcern()}
	if g.ClosedChildren != nil {
		wake.Children = g.ClosedChildren.Children
	}
	e := prompts.SuperviseEntry{
		ID:     t.ID,
		Title:  t.Title,
		Kind:   sigPRMerged,
		Detail: prompts.RenderPRMergedWake(wake),
		Link:   todoLink(web, t.ID),
		Quiet:  t.Quiet,
	}
	if v != nil {
		e.DoneWhen, e.Round = v.DoneWhen, v.Round
		e.LastReview = s.lastReviewEntry(ctx, v)
	}
	s.setEntryTaskContext(ctx, t, web, &e)
	s.briefEntry(ctx, t.ID, &e)
	return e, true, false
}

// parkedReason is what task supervision v is parked for, "" when it is not parked.
func parkedReason(v *Supervision) string {
	if r := v.Parking(); r != nil {
		return r.Reason
	}
	return ""
}
