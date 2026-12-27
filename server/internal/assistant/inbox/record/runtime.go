package record

import (
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// What only this process knows of an item: none of it is stored or listed. The fields stay unexported, because undoing
// a failed write goes through the exported ones by reflection and must leave these alone (the root's
// inboxBook.restore). The flows use them through the operations below.

// Timing is the item's draft clocks.
func (it *InboxItem) Timing() *inboxreconcile.Stages { return &it.timing }

// KeepNewestText keeps the newest message's full text, and whether it names the owner, for that message's event.
func (it *InboxItem) KeepNewestText(text string, mentioned bool) {
	it.lastText, it.lastTextOf, it.lastMentioned = text, it.Last, mentioned
}

// DropNewestText forgets the newest message's text: a later event must not carry it.
func (it *InboxItem) DropNewestText() { it.lastText, it.lastTextOf, it.lastMentioned = "", "", false }

// NewestText is the full text of the message at Last, "" when none is kept: never an earlier message's.
func (it *InboxItem) NewestText() string {
	if it.lastTextOf != it.Last {
		return ""
	}
	return it.lastText
}

// NewestMentionsOwner says the message at Last was kept as one that names the owner.
func (it *InboxItem) NewestMentionsOwner() bool { return it.lastMentioned && it.lastTextOf == it.Last }

// CaptureMoves adds source events and holds the item until their route is known.
func (it *InboxItem) CaptureMoves(events []assistantwire.ExternalInboxEvent) {
	it.externalMoves, it.externalChecking = append(it.externalMoves, events...), true
}

// CapturedMoves are the source events not saved yet.
func (it *InboxItem) CapturedMoves() []assistantwire.ExternalInboxEvent { return it.externalMoves }

// CheckingRoute says the captured events still wait for their route.
func (it *InboxItem) CheckingRoute() bool { return it.externalChecking }

// RouteChecked ends the wait with the events that go on.
func (it *InboxItem) RouteChecked(events []assistantwire.ExternalInboxEvent) {
	it.externalMoves, it.externalChecking = events, false
}

// MovesSaved drops the events a write stored; those captured meanwhile stay.
func (it *InboxItem) MovesSaved(sent []assistantwire.ExternalInboxEvent) {
	it.externalMoves = slices.DeleteFunc(it.externalMoves, func(e assistantwire.ExternalInboxEvent) bool {
		return slices.ContainsFunc(sent, func(saved assistantwire.ExternalInboxEvent) bool { return e.Key == saved.Key })
	})
}

// MarkReceived says the running collection brought the item a message.
func (it *InboxItem) MarkReceived() { it.receivedInCollection = true }

// TakeReceived says whether the running collection brought the item a message, once.
func (it *InboxItem) TakeReceived() bool {
	received := it.receivedInCollection
	it.receivedInCollection = false
	return received
}

// BeginReplyClassification numbers one more reply classification of the item.
func (it *InboxItem) BeginReplyClassification() uint64 {
	it.replyClassifySerial++
	return it.replyClassifySerial
}

// IsNewestClassification says no later reply classification began since serial's.
func (it *InboxItem) IsNewestClassification(serial uint64) bool {
	return it.replyClassifySerial == serial
}

// RebaseRuntime is postToInbox's rebase for the fields its reflect loop cannot read (reflect.Value.Interface panics on
// them): as for the exported ones, a value that changed on the live row while the post's IO was pending (latest differs
// from before) stays the live row's; otherwise it keeps what the post's apply gave it. A new unexported field of
// InboxItem belongs here (TestInboxPostRebaseCoversUnexportedFields).
func (it *InboxItem) RebaseRuntime(before, latest *InboxItem) {
	it.timing = latest.timing // Posting never starts a draft. The next version check retires a stale observation.
	if !reflect.DeepEqual(latest.externalMoves, before.externalMoves) {
		it.externalMoves = latest.externalMoves
	}
	if latest.externalChecking != before.externalChecking {
		it.externalChecking = latest.externalChecking
	}
	// lastText and lastTextOf need nothing: a fill sets them and noteReceived drops them in one step under b.mu.
	if latest.replyClassifySerial != before.replyClassifySerial {
		it.replyClassifySerial = latest.replyClassifySerial
	}
	if latest.receivedInCollection != before.receivedInCollection {
		it.receivedInCollection = latest.receivedInCollection
	}
}

// SavingRetry says an explicit retry waits for its row: the workers leave the agent alone meanwhile.
func (a *InboxAgent) SavingRetry() bool { return a.savingRetry }

// HoldForRetry keeps the workers off until RetrySettled.
func (a *InboxAgent) HoldForRetry() { a.savingRetry = true }

// RetrySettled lets the workers at the agent again: the retry's row was written or undone.
func (a *InboxAgent) RetrySettled() { a.savingRetry = false }

// NotesTold is how many notes were queued into Pending so far: what tells the ones queued since a delivery began.
func (a *InboxAgent) NotesTold() int { return a.told }

// NoteMerged counts a note that was merged into one already queued.
func (a *InboxAgent) NoteMerged() { a.told++ }

// UndoNotesTold puts the count back to what it was before a change whose row failed.
func (a *InboxAgent) UndoNotesTold(told int) { a.told = told }

// Signaled is how far the linked task's supervisor was told: the item's message count then, and its newest message.
func (a *InboxAgent) Signaled() (count int, last string) { return a.signaled, a.signaledOf }

// SignalUpTo records how far the linked task's supervisor was told.
func (a *InboxAgent) SignalUpTo(count int, last string) { a.signaled, a.signaledOf = count, last }

// DeliveryDue says no backoff holds the next note delivery at now.
func (a *InboxAgent) DeliveryDue(now time.Time) bool {
	return inboxreconcile.DeliveryReady(now, a.deliveryAfter)
}

// DeliveryHeldUntil is when a held note delivery is due again, false when nothing holds it.
func (a *InboxAgent) DeliveryHeldUntil() (time.Time, bool) {
	return a.deliveryAfter, !a.deliveryAfter.IsZero()
}

// DeliveryFailed holds the next note delivery, longer with each failure in a row.
func (a *InboxAgent) DeliveryFailed(now time.Time) {
	a.deliveryFails++
	a.deliveryAfter = now.Add(inboxreconcile.DeliveryBackoff(a.deliveryFails))
}

// HoldDelivery holds the next note delivery until at, without counting a failure.
func (a *InboxAgent) HoldDelivery(at time.Time) { a.deliveryAfter = at }

// ClearDeliveryBackoff lets the next note delivery go at once.
func (a *InboxAgent) ClearDeliveryBackoff() { a.deliveryFails, a.deliveryAfter = 0, time.Time{} }

// ClearTurnRetry drops the retries of an interrupted turn: their count, the "continue" notes and the wait they set.
// The wait of a failed delivery goes only with force.
func (a *InboxAgent) ClearTurnRetry(force bool) {
	a.TurnRetries = 0
	a.Pending, a.deliveryFails, a.deliveryAfter = inboxreconcile.ClearSupersededContinue(a.Pending,
		func(n InboxNote) bool { return n.Name == prompts.NoteContinue }, a.deliveryFails, a.deliveryAfter, force)
}

// BeginTurnDraft keeps the send-fact watermark read before turn started; known is false when it could not be read.
func (a *InboxAgent) BeginTurnDraft(turn string, seq int64, known bool) {
	a.turnDraftSeq, a.turnDraftSeqKnown, a.turnDraftSeqFor = seq, known, turn
}

// TurnDraftSeq is the watermark of the turn being processed, false when it is not known.
func (a *InboxAgent) TurnDraftSeq() (int64, bool) {
	if !a.turnDraftSeqKnown || a.turnDraftSeqFor != "" && a.turnDraftSeqFor != a.ProcessingTurn {
		return 0, false
	}
	return a.turnDraftSeq, true
}

// Sending says a sender in this process holds the attempt.
func (a *InboxSuggestionAttempt) Sending() bool { return a.active }

// SenderStarted gives the attempt to a sender in this process.
func (a *InboxSuggestionAttempt) SenderStarted() { a.active = true }

// SenderEnded says no sender in this process holds the attempt any more.
func (a *InboxSuggestionAttempt) SenderEnded() { a.active = false }

// BindApproval keeps what the owner approved: the payload's and the transport's hash, and the draft's own summary.
func (a *InboxSuggestionAttempt) BindApproval(payload, transport, draft string, unresolved int) {
	a.approvedPayloadHash, a.approvedTransportHash = payload, transport
	a.draftPayloadHash, a.unresolvedEntityCount = draft, unresolved
}

// Approved is the hashes of the payload and the transport the owner approved.
func (a *InboxSuggestionAttempt) Approved() (payload, transport string) {
	return a.approvedPayloadHash, a.approvedTransportHash
}

// DraftSummary is the approved draft's hash and how many of its mentions were unresolved.
func (a *InboxSuggestionAttempt) DraftSummary() (payload string, unresolved int) {
	return a.draftPayloadHash, a.unresolvedEntityCount
}

// FreezeTransport keeps the text a chosen sender puts out exactly as approved.
func (a *InboxSuggestionAttempt) FreezeTransport(send, audit string, mentions []connectorwire.OutboundMention, renderer string) {
	a.frozenSendText, a.frozenAuditText, a.frozenWireMentions, a.frozenRendererVersion, a.hasFrozenTransport = send, audit, mentions, renderer, true
}

// ThawTransport forgets a frozen text: the attempt goes out as its channel renders it.
func (a *InboxSuggestionAttempt) ThawTransport() {
	a.frozenSendText, a.frozenAuditText, a.frozenWireMentions, a.frozenRendererVersion, a.hasFrozenTransport = "", "", nil, "", false
}

// FrozenTransport is the frozen text with its mentions (a copy) and renderer, false when nothing is frozen.
func (a *InboxSuggestionAttempt) FrozenTransport() (send, audit string, mentions []connectorwire.OutboundMention, renderer string, frozen bool) {
	return a.frozenSendText, a.frozenAuditText, slices.Clone(a.frozenWireMentions), a.frozenRendererVersion, a.hasFrozenTransport
}

// SameStored says both attempts are stored alike, whatever this process knows of either.
func (a *InboxSuggestionAttempt) SameStored(b *InboxSuggestionAttempt) bool {
	x, y := *a, *b
	for _, v := range []*InboxSuggestionAttempt{&x, &y} {
		v.SenderEnded()
		v.BindApproval("", "", "", 0)
		v.ThawTransport()
	}
	return reflect.DeepEqual(x, y)
}
