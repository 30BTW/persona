package source

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// deferOwnerReply says whether a "replied" thing for open should wait for the settle pass instead of filing open now
// (deferred), and keeps its evidence on the item when so; changed is true only when that evidence is new, since the
// connector reports the same reply on every collect.
func (b *Pass) deferOwnerReply(open *record.InboxItem, t connector.InboxThing, now time.Time) (deferred, changed bool) {
	r := t.OwnerResponse
	if t.Done != connector.DoneReplied || r == nil || r.Kind != connectorwire.OwnerResponseReply || r.Position == "" ||
		!open.Open() {
		return false, false
	}
	if open.OwnSend(t.Last) || (t.Last != "" && t.Last == r.Position && open.OwnSend("")) {
		// Persona's own confirmed send already answered open.Last: keep open without storing evidence or falling
		// through to settleThing (including connectors whose t.Last is the reply position r.Position).
		return true, false
	}
	if SettledAtOrAfter(open.SettledOf, r.Position) {
		return true, false // filed on this reply once and reopened by hand: the same reply never files it again
	}
	if open.Tier == record.TierAction &&
		(open.OwnerResponse != nil && open.OwnerResponse.Position == r.Position || b.d.settling.seen[open.ID] == r.Position) {
		return true, false
	}
	b.d.host.OwnerActive(open.ChatKey(), r.At, now)
	canceledDebounce := false
	if a := open.Agent; a != nil && a.SessionID == "" && !a.DebounceUntil.IsZero() && !a.SavingRetry() {
		b.RoundWrite(open)
		a.Pending, a.Wake, a.Back, a.RetryAfter, a.DebounceUntil, a.DeferredAt, a.WakeSlot = nil, false, "", nil, time.Time{}, nil, false
		open.SetHandling(record.HandlingDone, "", now)
		canceledDebounce = true
	}
	if open.Tier == record.TierAction && blocksOwnerReplyFiling(open) {
		// Holding a non-replaceable suggestion/tombstone/attempt: the user/conversation workflow owns it, and a
		// repeated DoneReplied report must not file past that.
		return true, canceledDebounce
	}
	if open.Tier == record.TierAction && !open.VisibilityExcluded && !open.ExternallyRouted() &&
		!open.OwnSend("") && ConversationHandles(open) {
		// An active processing/retry turn owns this item: never file past it via settleThing. During savingRetry,
		// avoid mutating open under inbox_retry's write; otherwise keep the new evidence so settleInbox judges it
		// once handling settles back to HandlingDone/HandlingFailed.
		if open.Agent != nil && open.Agent.SavingRetry() {
			return true, false
		}
		return true, b.keepOwnerResponse(open, r) || canceledDebounce
	}
	if !ownerResponseJudged(open) {
		return false, canceledDebounce
	}
	return true, b.keepOwnerResponse(open, r) || canceledDebounce
}

// takeOwnerResponse records the evidence an ordinary (not done) move of open carries: a reaction is kept for the
// settle pass, and a move without one clears what the item held (the reaction was taken off, or new messages came
// after the user's reply). true when the item changed.
func (b *Pass) takeOwnerResponse(open *record.InboxItem, t connector.InboxThing) bool {
	r := t.OwnerResponse
	if r == nil || r.Kind != connectorwire.OwnerResponseReaction || r.Position == "" {
		if open.OwnerResponse == nil {
			return false
		}
		b.RoundWrite(open)
		open.OwnerResponse = nil
		return true
	}
	return b.keepOwnerResponse(open, r)
}

// keepOwnerResponse puts r on it when it is new and makes the next settle pass look at it.
func (b *Pass) keepOwnerResponse(it *record.InboxItem, r *connectorwire.OwnerResponse) bool {
	keep := *r
	keep.Text = textfmt.Clip(strings.TrimSpace(keep.Text), 1000)
	if it.OwnerResponse != nil && *it.OwnerResponse == keep {
		return false
	}
	b.RoundWrite(it)
	it.OwnerResponse = &keep
	if it.ExternallyRouted() && it.OwnerOK() {
		it.Tier = record.TierAction
		b.Explain(it)
	}
	b.JudgeAgain(it.ID)
	return true
}

// initOwnerResponse records a reaction on a newly admitted item so the settle pass judges it once triage makes it
// Needs you.
func initOwnerResponse(it *record.InboxItem, r *connectorwire.OwnerResponse) {
	if r == nil || r.Kind != connectorwire.OwnerResponseReaction || r.Position == "" {
		return
	}
	keep := *r
	keep.Text = textfmt.Clip(strings.TrimSpace(keep.Text), 1000)
	it.OwnerResponse = &keep
}

// suggestionVersion returns the item's current suggestion version, or 0 when none is present.
func SuggestionVersion(it *record.InboxItem) int {
	if g := record.CurrentSuggestion(it); g != nil {
		return g.Version
	}
	return 0
}

func SettleAllowed(it *record.InboxItem) bool {
	g := record.CurrentSuggestion(it)
	return g == nil || record.ReplaceableReplyDraft(it, g)
}

func blocksOwnerReplyFiling(it *record.InboxItem) bool { return !SettleAllowed(it) }

func SettledAtOrAfter(settledOf, pos string) bool {
	return pos != "" && settledOf != "" && (pos == settledOf || inboxcontext.PositionAfter(settledOf, pos))
}

// clearSupersededReplyDraft removes a waiting reply draft superseded by the owner's own response or settlement
// (including an old-app Agent draft mirror), recording any superseded on-demand text in RejectedReplyDrafts so reply
// policy cannot treat it as an owner-authored direct send, and leaving durable suggestion attempts untouched. When
// close is true, any bound processing conversation is closed with closeWhy and closed reports whether a stop notice was
// queued for delivery.
func (b *Pass) ClearSupersededDraft(it *record.InboxItem, closeWhy string, close bool, now time.Time) bool {
	if it.Suggestion != nil && it.Suggestion.OnDemand {
		it.RememberRejectedDraft(it.Suggestion.Text)
	}
	closed := false
	if close {
		closed = b.CloseHandling(it, closeWhy, now)
	}
	it.Suggestion = nil
	it.ReplyInstruction = nil
	it.ClearDraft()
	if !close && it.Agent != nil && it.Handling != nil {
		it.SetHandling(record.HandlingDone, "", now)
	}
	return closed
}

// ownerResponseJudged: an item whose evidence the settle pass judges rather than filing it on the report: open,
// visible, not externally routed, "Needs you", not actively handled by a conversation, not waiting on Persona's own
// send, with no suggestion other than a replaceable reply draft.
func ownerResponseJudged(it *record.InboxItem) bool {
	return it.Open() && !it.VisibilityExcluded && !it.ExternallyRouted() &&
		it.Tier == record.TierAction && !ConversationHandles(it) && !it.OwnSend("") && SettleAllowed(it)
}

func ConversationHandles(it *record.InboxItem) bool {
	h, a := it.Handling, it.Agent
	hState, aState := "", ""
	if h != nil {
		hState = h.State
	}
	var wake, hasDef, wakeSlot, savingRetry bool
	if a != nil {
		aState, wake, hasDef, wakeSlot, savingRetry = a.State, a.Wake, a.DeferredAt != nil, a.WakeSlot, a.SavingRetry()
	}
	return inboxreconcile.ConversationActivelyHandles(h != nil, hState, record.HandlingLooking, record.HandlingAgent, record.HandlingWaiting,
		a != nil, aState, record.AgentQueued, record.AgentRunning, wake, hasDef, wakeSlot, savingRetry)
}

// ownerResponseCandidate: an item the settle pass should judge now.
func OwnerResponseCandidate(it *record.InboxItem) bool {
	r := it.OwnerResponse
	return r != nil && r.Position != "" && !SettledAtOrAfter(it.SettledOf, r.Position) && ownerResponseJudged(it)
}
