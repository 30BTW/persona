package source

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const reviewTimeout = 5 * time.Minute

// RouteRefs are the outside things whose routes are to be looked up for the items that wait for that. They are held out
// of the old automatic paths while the decision is pending.
func (d *Desk) RouteRefs(items []ledger.Ref) map[assistantwire.ExternalRef]bool {
	refs := map[assistantwire.ExternalRef]bool{}
	d.aside(func(b *Pass) {
		for _, r := range items {
			it := b.Of(r)
			if it == nil {
				continue
			}
			if !it.CheckingRoute() {
				continue
			}
			for _, event := range it.CapturedMoves() {
				for _, ref := range event.Path {
					refs[ref] = true
				}
			}
		}
	})
	return refs
}

// Route applies the routes found to the items that wait for them. unknown says they could not be read: a scoped item then
// needs the user. owner is the user's name: what they wrote themselves goes no route.
func (d *Desk) Route(items []ledger.Ref, routes taskapp.ExternalRoutes, unknown bool, owner string, now time.Time) {
	d.aside(func(b *Pass) {
		for _, r := range items {
			it := b.Of(r)
			if it == nil || !it.CheckingRoute() {
				continue
			}
			moves := routes.Captured(it.CapturedMoves())
			it.RouteChecked(moves)
			if len(moves) == 0 {
				continue
			}
			if it.VisibilityExcluded || b.Muted(it) != nil || OwnWriting(it, owner, nil) {
				it.RouteChecked(nil)
				continue
			}
			if !it.Open() {
				moves = slices.DeleteFunc(moves, func(e assistantwire.ExternalInboxEvent) bool {
					return !e.EntityState.IsTerminal() || !routes.Watched(e.Path)
				})
				for i := range moves {
					moves[i].WatchOnly = true
				}
				it.RouteChecked(moves)
				continue
			}
			if !routes.Scoped(it.ExternalPath) {
				continue
			}
			it.ExternalRouteOf = it.Last
			if unknown || it.Urgent || it.OwnerOK() {
				it.TriagedAt = it.Last
				it.Tier = record.TierAction
			} else if it.Tier == "" {
				it.Tier = record.TierFYI
			}
			if it.Tier == record.TierAction {
				b.Explain(it)
			}
			b.prepareReview(it, routes, now)
		}
	})
}

// prepareReview reserves the review before the first list update. The worker checks live recipients again after triage,
// before it grants any write access.
func (b *Pass) prepareReview(it *record.InboxItem, routes taskapp.ExternalRoutes, now time.Time) {
	if it.Handled() || record.CurrentSuggestion(it) != nil || it.TriagedAt == it.Last && it.Tier != record.TierAction && it.Group == nil {
		return
	}
	if p := b.Policy(it); p != nil && (p.Tier == record.TierNoise || p.Tier == record.TierFYI) {
		return
	}
	key, at := routes.SupervisorReview(it.CapturedMoves(), it.Last, it.ExternalAsked, now)
	if key != "" {
		if it.Urgent {
			at = now
		}
		b.beginReview(it, key, assistantwire.SessionRef{}, now).DeadlineAt = at.Add(reviewTimeout)
	}
}

func (b *Pass) beginReview(it *record.InboxItem, key string, to assistantwire.SessionRef, now time.Time) *assistantwire.InboxExternalReview {
	// A provisional tier while that recipient checks whether the owner needs to act.
	tier := b.dir.RuleTier(it)
	switch {
	case it.Urgent || it.OwnerOK():
		tier = record.TierAction
	case tier == "" || tier == record.TierNoise:
		tier = record.TierFYI
	}
	if it.Tier = tier; tier == record.TierAction {
		b.Explain(it)
	}
	it.Handling = &assistantwire.InboxHandling{Owner: record.HandlingOwner, State: record.HandlingLooking, Since: &now}
	// A completed or revoked request must not be rearmed by an outbox retry.
	it.ExternalAsked = key
	it.ExternalReviewGen = max(it.ExternalReviewGen, 1)
	if it.TriagedAt != it.Last {
		it.TriagedAt, it.TriageRev = it.Last, 0
	}
	r := &assistantwire.InboxExternalReview{SessionRef: to,
		EventKey: key, SourceCursor: it.Last, Generation: it.ExternalReviewGen, DeadlineAt: now.Add(reviewTimeout)}
	it.ExternalReview = r
	return r
}

// store saves a write of its own step; ErrNotPersisted when it was not kept.
func (d *Desk) store(ctx context.Context, w *ledger.Write, what string) error {
	if w != nil && d.book.SaveWrites(ctx, []*ledger.Write{w}, what)[w.Ref().ID()] {
		return ledger.ErrNotPersisted
	}
	return nil
}

// RegisterReview gives the review of what the worker has to conversation to, and returns the turn it answers with; "" when
// the item needs no review any more, or another conversation has it.
func (d *Desk) RegisterReview(ctx context.Context, work assistantwire.ExternalInboxWork, to assistantwire.SessionRef, now time.Time) (turn string, err error) {
	var w *ledger.Write
	d.aside(func(b *Pass) {
		it := b.Item(string(work.InboxID))
		if it == nil || !it.Open() || it.Last != work.Cursor || it.ExternalRouteOf != work.Cursor || record.CurrentSuggestion(it) != nil ||
			it.ExternalReview == nil && (it.Handled() || it.ExternalAsked == work.Key) || b.Filing(it) {
			return
		}
		prior := it.ExternalReview
		if prior != nil {
			if !inboxreconcile.MatchesReview(prior, work.Key, it.Last, it.ExternalReviewGen, now) || !it.ReviewPending() {
				return
			}
			if prior.SessionID != "" {
				if prior.SessionID == to.SessionID && prior.MachineID == to.MachineID {
					turn = inboxreconcile.ReviewTurn(prior)
				}
				return
			}
		}
		w = ledger.BeginWrite(it)
		r := b.beginReview(it, work.Key, to, now)
		if prior != nil {
			r.DeadlineAt = prior.DeadlineAt
		}
		b.Settle(w)
		turn = inboxreconcile.ReviewTurn(r)
	})
	if err := d.store(ctx, w, "the Inbox supervisor review"); err != nil {
		return "", err
	}
	return turn, nil
}

// ExpireReviews ends the reviews that nobody finished in time: their items need the user.
func (d *Desk) ExpireReviews(ctx context.Context, now time.Time) (err error) {
	var writes []*ledger.Write
	d.aside(func(b *Pass) {
		b.Kept(func(it *record.InboxItem) {
			if !it.Open() || it.ExternalReview == nil || now.Before(it.ExternalReview.DeadlineAt) || b.Filing(it) {
				return
			}
			w := ledger.BeginWrite(it)
			pending := it.ReviewPending() && it.ExternalReview.SourceCursor == it.Last
			it.InvalidateExternalReview()
			if pending {
				it.Tier, it.Reason = record.TierAction, i18n.T(b.UserLang(), "assistant-inbox_agent.timeout")
				it.NameCommand(b.name(it.Source), it.Reason)
				b.NoteTier(it)
			}
			b.Settle(w)
			writes = append(writes, w)
		})
	})
	for _, w := range writes {
		if failed := d.store(ctx, w, "an expired Inbox review"); failed != nil && !w.Superseded() {
			err = failed
		}
	}
	return err
}

// ErrSuggestionWaits: the item's suggestion is to be answered before another is offered.
var ErrSuggestionWaits = errors.New("external to-do confirmation is waiting for the current Inbox suggestion")

// OfferTodo suggests title as a to-do for what the worker has.
func (d *Desk) OfferTodo(ctx context.Context, work assistantwire.ExternalInboxWork, title string, now time.Time) (err error) {
	var w *ledger.Write
	d.aside(func(b *Pass) {
		it := b.Item(string(work.InboxID))
		if it == nil || !it.Open() || it.Last != work.Cursor || it.ExternalAsked == work.Key && it.ExternalReview == nil || title == "" ||
			it.ExternalReview != nil && !it.CanClassifyReview(work) {
			return
		}
		if record.CurrentSuggestion(it) != nil {
			err = ErrSuggestionWaits
			return
		}
		w = ledger.BeginWrite(it)
		it.SuggestSeq++
		if it.ExternalReview != nil {
			it.InvalidateExternalReview()
		}
		it.ExternalAsked, it.Tier = work.Key, record.TierAction
		b.Explain(it)
		it.Suggestion = &record.InboxSuggestion{Version: it.SuggestSeq, Kind: record.SuggestTodo, Text: title, At: now, Note: work.Summary, SourceOf: work.Key}
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainHandling, At: now,
			Text: i18n.T(b.UserLang(), "assistant-inbox_chain.suggested_todo"), Detail: title})
		b.Settle(w)
	})
	if err != nil {
		return err
	}
	return d.store(ctx, w, "the external to-do confirmation")
}

// Judge gives the item the tier the worker's judgement of its newest message says.
func (d *Desk) Judge(ctx context.Context, work assistantwire.ExternalInboxWork, tier string) error {
	var w *ledger.Write
	d.aside(func(b *Pass) {
		it := b.Item(string(work.InboxID))
		if work.SharedCursor || it == nil || !it.Open() || it.ExternalRouteOf != work.Cursor || it.Last != work.Cursor ||
			it.ExternalReview == nil && (it.Handled() || it.ExternalAsked == work.Key) || record.CurrentSuggestion(it) != nil ||
			it.ExternalReview != nil && !it.CanClassifyReview(work) {
			return
		}
		w = ledger.BeginWrite(it)
		if it.ExternalReview != nil {
			it.InvalidateExternalReview()
			it.ExternalAsked = ""
		}
		if it.Urgent || it.OwnerOK() {
			tier = record.TierAction
		}
		it.Tier, it.TriagedAt, it.TriagedBy, it.TriageRev = tier, it.Last, "model", record.TierRev
		if tier == record.TierAction {
			b.Explain(it)
		}
		b.NoteTier(it)
		b.Settle(w)
	})
	return d.store(ctx, w, "the external Inbox classification")
}

// Gate is the tier the user's own rules and the item decide for what the worker has: "" leaves it to the model. there is
// false when the Inbox does not have the item; readable says whether its source may be read under the visibility.
// For automatic connector work, snapshot the matching cursor under the same lock so
// the caller can check PR evidence outside the Inbox without observing a different item.
func (d *Desk) Gate(work assistantwire.ExternalInboxWork, visibility *assistantwire.InboxVisibilityConfig, readable func(source string) bool) (tier string, current *record.InboxItem, there bool) {
	d.aside(func(b *Pass) {
		it := b.Item(string(work.InboxID))
		if there = it != nil; there {
			tier = b.gate(it, work, visibility, readable)
			if tier != record.TierNoise && work.ManualTask == "" && it.Last == work.Cursor && it.Connector != nil {
				current = &record.InboxItem{Kind: it.Kind, UpdatedAt: it.UpdatedAt, Connector: &assistantwire.InboxConnector{URL: it.Connector.URL, HeadOID: it.Connector.HeadOID}}
			}
		}
	})
	return tier, current, there
}

func (b *Pass) gate(it *record.InboxItem, work assistantwire.ExternalInboxWork, visibility *assistantwire.InboxVisibilityConfig, readable func(string) bool) string {
	newest := it.Last == work.Cursor
	switch {
	case it.VisibilityExcluded || !readable(it.Source) || b.Excluded(it, visibility):
		return record.TierNoise
	case work.ManualTask != "": // The owner explicitly asked to forward the selected snapshot.
		return record.TierAction
	case !slices.Equal(it.ExternalPath, work.Path) || b.Muted(it) != nil:
		return record.TierNoise
	case !it.Open() && work.EntityState.IsTerminal():
		return taskapp.TerminalWatchOnly
	case !it.Open():
		return record.TierNoise
	case work.Key != "" && it.ExternalAsked == work.Key && it.ExternalReview == nil && !work.WatchOnly && !taskapp.ResumeExternalPlan(work.Plan):
		return record.TierNoise
	case work.WatchOnly: // Standalone watches apply the owner's own filter, with no task follow-up.
		return ""
	case newest && it.Urgent:
		return taskapp.ImmediateAction
	case newest && it.OwnerOK():
		return record.TierAction
	}
	// A configured noise/FYI policy holds even before the worker's model pass.
	if p := b.Policy(it); p != nil && (p.Tier == record.TierNoise || p.Tier == record.TierFYI) {
		if p.Tier == record.TierNoise && work.EntityState.IsTerminal() {
			return taskapp.TerminalWatchOnly
		}
		return p.Tier
	}
	judged := newest && it.TriagedAt == work.Cursor
	if judged && it.Tier == record.TierNoise {
		if work.EntityState.IsTerminal() {
			return taskapp.TerminalWatchOnly
		}
		return record.TierNoise
	}
	// The legacy reservation stamped the cursor with no triage revision. Grouping fallbacks
	// also stamp it, but their structural tier does not authorize a human update.
	if judged && it.TriageRev > 0 && (it.Group == nil || it.TriagedBy == "model") &&
		(it.Tier == record.TierFYI && it.ExternalReview == nil || it.Tier == record.TierAction && !taskapp.HumanConversationRef(work.Ref, it.Kind)) {
		return it.Tier
	}
	if work.Signal == assistantwire.ExternalInboxSignalAction {
		return record.TierAction
	}
	return ""
}
