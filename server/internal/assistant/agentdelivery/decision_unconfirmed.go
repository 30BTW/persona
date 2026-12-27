package agentdelivery

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// An answer can stay unconfirmed: a busy Agent only says "queued", and an answer lost on the way is "unknown". Its
// computer looks for the message for two hours and remembers it for a day (node/echo.go, echoWithin and echoKeep), so
// waiting longer proves nothing. The supervisor then gets it, once, and is told to look before passing it on.
const (
	// The HandbackReason of an answer handed over because nobody could say it arrived, of one a stopped Agent keeps
	// queued and does not take by itself, of one its runtime holds for review because it may have arrived, and of one
	// that left with the start of a new Agent, which may run without anybody knowing.
	handbackUnconfirmed = "unconfirmed"
	handbackParked      = "parked"
	handbackHeld        = "held"
	handbackSuccessor   = "successor"
	// confirmAtRest is how long an Agent that is not busy has to show the answer.
	confirmAtRest = 30 * time.Minute
	// confirmMost is how long any Agent has.
	confirmMost = 2 * time.Hour
	// confirmSettles is how long what a look shows has to last: between its turns an Agent is idle for a moment, and
	// a message it takes is for a moment neither queued nor in the conversation.
	confirmSettles = 2 * time.Minute
	// confirmLate is how long after it was sent an answer already handed over is still looked for.
	confirmLate = 24 * time.Hour
)

// Where a session row shows a message.
const (
	notQueued  = iota
	queuedNext // among the messages the Agent takes by itself
	queuedHeld // queued, and waiting for its owner's review
	queuedDim  // not to be told: a shown message is cut short
)

// decisionWait is what the sweeps saw of an answer that waits for its Agent.
type decisionWait struct {
	// Since is when the answer was first sent, or when a sweep first found it unsent.
	Since time.Time `json:"since,omitzero"`
	// Listed: the Agent's row showed the answer among its queued messages.
	Listed bool `json:"listed,omitempty"`
	// OutSince is when the answer stopped being about to be taken from that queue.
	OutSince time.Time `json:"out_since,omitzero"`
	// RestSince is when the Agent was first seen not busy.
	RestSince time.Time `json:"rest_since,omitzero"`
	// Doubtful: nobody can say that a busy Agent has the answer queued.
	Doubtful bool `json:"doubtful,omitempty"`
}

// handoffTexts are the message keys the supervisor gets such an answer with, by HandbackReason.
var handoffTexts = map[string]string{
	handbackUnconfirmed: "assistant-reports.decision_not_confirmed",
	handbackParked:      "assistant-reports.decision_parked",
	handbackHeld:        "assistant-reports.decision_held",
	handbackSuccessor:   "assistant-reports.decision_with_new_agent",
}

type unconfirmedAnswer struct {
	error
	text string
}

// HandoffText is the message key for telling the supervisor of an answer that did not arrive because of cause.
func HandoffText(cause error) string {
	if unconfirmed, ok := errors.AsType[unconfirmedAnswer](cause); ok {
		return unconfirmed.text
	}
	return "assistant-reports.decision_not_delivered"
}

// InQueue reports that a busy Agent has the answer queued and takes it next, as far as the last look could say.
func (r *decisionAnswerReceipt) InQueue() bool {
	return r.Unsettled() && r.ProbePhase == proto.SessionDeliveryQueued && !r.OwnershipBlocked && !r.Wait.Doubtful
}

// Ended reports that something else closed the round at accepted while its answer was still being confirmed: the
// supervisor took the decision back, or the owner settled it in the Agent's chat.
func (r *decisionAnswerReceipt) Ended(accepted time.Time) bool {
	return r != nil && r.Delivery == Verifying && !accepted.IsZero()
}

// neverSent reports that the answer is known not to have left for its Agent.
func (r decisionAnswerReceipt) neverSent() bool {
	return r.answerUnsubmitted() && (r.ProbeID != "" || !r.NeedsReconcile)
}

// see is one look at row, the recipient (found), among the rows its computer listed (known). It returns the
// HandbackReason, and the message key that says why, when the answer's time is up.
func (w decisionWait) see(text, msgID string, row proto.Session, found, known bool, now time.Time) (next decisionWait, handback, why string) {
	w.Since = cmp.Or(w.Since, now)
	busy := found && (row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked)
	atRest := known && (!found || slices.Contains([]string{proto.StatusIdle, proto.StatusDone, proto.StatusOffline, proto.StatusInterrupted}, row.Status))
	place := notQueued
	if found {
		place = queuedOn(row, text)
		withdrawn := row.Hierarchy != nil && slices.Contains(row.Hierarchy.WithdrawnQueuedIDs, wireids.ClientMsgID(msgID))
		w.Listed = w.Listed || withdrawn || place == queuedNext || place == queuedHeld
	}
	w.Doubtful = !busy || w.Listed && place != queuedNext
	since := func(at time.Time, holds bool) time.Time { // a look that shows nothing either way starts it over too
		if !holds {
			return time.Time{}
		}
		return cmp.Or(at, now)
	}
	w.OutSince = since(w.OutSince, w.Listed && place != queuedDim && (atRest || busy && place != queuedNext))
	w.RestSince = since(w.RestSince, atRest)
	lasts := func(at time.Time) bool { return !at.IsZero() && now.Sub(at) >= confirmSettles }
	switch {
	case lasts(w.OutSince) && place == queuedHeld:
		return w, handbackHeld, "assistant-reports.answer_held"
	case lasts(w.OutSince) && place == queuedNext:
		return w, handbackParked, "assistant-reports.answer_parked"
	case lasts(w.OutSince):
		return w, handbackUnconfirmed, "assistant-reports.answer_left_queue"
	case lasts(w.RestSince) && now.Sub(w.Since) >= confirmAtRest, now.Sub(w.Since) >= confirmMost:
		return w, handbackUnconfirmed, "assistant-reports.answer_not_seen"
	}
	return w, "", ""
}

// queuedOn is where row shows text. Only a terminal's screen cuts a queued message short.
func queuedOn(row proto.Session, text string) int {
	text = strings.Join(strings.Fields(text), " ")
	place := notQueued
	for i, q := range row.Queued {
		q = strings.Join(strings.Fields(q), " ")
		cut := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(q, "..."), "…"))
		switch {
		case text != "" && strings.Contains(q, text), cut != q && cut != "" && strings.Contains(text, cut):
			if row.Hierarchy != nil && slices.Contains(row.Hierarchy.QueuedUnconfirmed, i) {
				return queuedHeld
			}
			return queuedNext
		case cut != q:
			place = queuedDim
		}
	}
	return place
}

// Overdue takes one look at an answer no sweep could confirm, saves what changed, and reports whether it did. When
// the answer's time is up it saves the obligation to hand it over (HandbackPending). rows is nil when the recipient's
// computer could not be asked.
func (r *decisionAnswerReceipt) Overdue(rows []proto.Session, now time.Time, lang i18n.Lang,
	persist func(previous, next *DecisionAnswerReceipt) error) (changed bool, err error) {
	if !r.WithSuccessor && r.Wait.Since.IsZero() && now.Sub(r.UpdatedAt) >= confirmLate {
		return false, nil // from before answers had a limit: long past telling anyone
	}
	row, found := r.OriginalTarget(rows)
	next := *r
	wait, reason, why := r.Wait.see(r.RelayText, r.ProbeID, row, found, r.ProbeMachine != "" && len(rows) > 0, now)
	if next.Wait = wait; reason != "" {
		switch {
		case r.neverSent():
			reason, why = supervisorHandoff, neverSentText
		case r.WithSuccessor:
			reason, why = handbackSuccessor, "assistant-reports.answer_start_unheard"
		default:
			next.TemporaryLinkedAt = time.Time{} // the Agent may be at work on it: it keeps the task
		}
		next.LastError = i18n.T(lang, why)
		if r.WithSuccessor {
			next.LastError = r.SuccessorRuntime + ": " + cmp.Or(r.LastError, next.LastError) // which engine, and what its start ended with
		}
		if err := (decisionProbe{receipt: r, persist: persist}).handback(next, reason); err != nil {
			return false, err
		}
		return true, nil
	}
	if next.Wait == r.Wait {
		return false, nil
	}
	if err := persist(r, &next); err != nil {
		return false, err
	}
	*r = next
	return true, nil
}

const neverSentText = "assistant-reports.answer_not_through"

// HandedUnconfirmed reports that the supervisor has the answer, though it may still show up at its Agent.
func (r *decisionAnswerReceipt) HandedUnconfirmed() bool {
	return r != nil && r.Delivery == "none" && handoffTexts[r.HandbackReason] != "" && time.Since(r.Wait.Since) < confirmLate
}

// Arrived looks once more for an answer already handed over. True: its Agent has it, and r now says so.
func (r *decisionAnswerReceipt) Arrived(ctx context.Context, call func(context.Context, string, string, any, any) error) bool {
	if !r.HandedUnconfirmed() || decisionEcho(ctx, r.ProbeMachine, r.recipientEntity(), r.ProbeID, call) != proto.EchoSeen {
		return false
	}
	r.Delivery, r.HandbackReason, r.LastError, r.NeedsReconcile = "sent", "", "", false
	r.ProbePhase, r.ConfirmedAt = proto.SessionDeliveryDelivered, time.Now().UTC()
	r.TemporaryLinkedAt, r.UpdatedAt = time.Time{}, time.Now().UTC()
	return true
}

// Over is r once its task has finished or is gone, with hand as Follow returned it: the supervisor does not get it any
// more. An answer known not to have reached its Agent is told as refused. Where one that may have reached it ended,
// nobody can say: nothing stays of it, and the hub's record of the app's write stays unconfirmed.
func (r decisionAnswerReceipt) Over(hand error) DecisionAnswerReceipt {
	_, unconfirmed := errors.AsType[unconfirmedAnswer](hand)
	switch {
	case hand == nil && r.HandedUnconfirmed():
		r.HandbackReason = "" // whether it turns up after all makes no difference now
	case unconfirmed, hand == nil && r.Unsettled() && r.Wait.Since.IsZero(): // or from before answers had a limit
		return decisionAnswerReceipt{DecisionAskedAt: r.DecisionAskedAt}
	case hand != nil:
		r.Delivery = "blocked"
	}
	return r
}

// open reports that something may still come of r, the answer of an ended round: it is on its way, it is settled
// and a hub that was away has not heard so (bus.go tells the last day's again when it connects), or it did not arrive
// and its Agent still has the link to the task that it was given for it.
func (r *decisionAnswerReceipt) open() bool {
	return r.Unsettled() || r.NeedsTemporaryCleanup() || r != nil && r.Delivery != "" && time.Since(r.UpdatedAt) < confirmLate
}

// Follows reports that a sweep has something to do for r, the answer of an ended round: to look for it, to release its
// Agent's link, or to forget it.
func (r *decisionAnswerReceipt) Follows() bool {
	return r.Unsettled() || r.NeedsTemporaryCleanup() || r.HandedUnconfirmed() || !r.open()
}

// Replaced keeps the answers of rounds that ended before their Agent was seen to have them: a newer round took their
// place, or the round was dropped. Without it neither the owner nor the supervisor would hear of them.
type Replaced struct {
	current map[string]decisionAnswerReceipt // by task: the round's answer that is still on its way
	left    map[string][]decisionAnswerReceipt
}

func (b *Replaced) init() {
	if b.current == nil {
		b.current, b.left = map[string]decisionAnswerReceipt{}, map[string][]decisionAnswerReceipt{}
	}
}

// Loaded takes the answers saved with task's round.
func (b *Replaced) Loaded(task string, left []DecisionAnswerReceipt) {
	if b.init(); len(left) > 0 {
		b.left[task] = slices.Clone(left)
	}
}

// Saving takes task's round as it is about to be saved, and returns the answers to save with it: those of the rounds
// before it that something may still come of.
func (b *Replaced) Saving(task string, asked, accepted time.Time, answer *DecisionAnswerReceipt) []DecisionAnswerReceipt {
	b.init()
	if was, ok := b.current[task]; ok && !was.DecisionAskedAt.Equal(asked) {
		b.leave(task, was)
	}
	delete(b.current, task)
	if !answer.Ended(accepted) && (answer.open() || answer != nil && answer.Delivery == "blocked") {
		was := *answer
		was.DecisionAskedAt = asked
		b.current[task] = was
	}
	b.keep(task, func(r decisionAnswerReceipt) bool { return !r.DecisionAskedAt.Equal(asked) })
	return slices.Clone(b.left[task])
}

// leave ends the round of r, whose answer goes on. One its Agent refused waited for the owner to send it again, which
// the round's end rules out: it goes to the supervisor.
func (b *Replaced) leave(task string, r decisionAnswerReceipt) {
	if r.Delivery == "blocked" {
		r.Delivery, r.HandbackReason, r.ProbePhase = "pending", supervisorHandoff, proto.SessionDeliveryRejected
	}
	b.keep(task, func(x decisionAnswerReceipt) bool { return !x.DecisionAskedAt.Equal(r.DecisionAskedAt) })
	b.left[task] = append(slices.Clone(b.left[task]), r)
}

// Dropped returns the answers to save for the tasks that have no round any more.
func (b *Replaced) Dropped(has func(task string) bool) map[string][]DecisionAnswerReceipt {
	for task, r := range b.current {
		if !has(task) {
			b.leave(task, r)
			delete(b.current, task)
		}
	}
	out := b.Left()
	maps.DeleteFunc(out, func(task string, _ []DecisionAnswerReceipt) bool { return has(task) })
	return out
}

func (b *Replaced) keep(task string, wanted func(decisionAnswerReceipt) bool) {
	kept := slices.DeleteFunc(slices.Clone(b.left[task]), func(r decisionAnswerReceipt) bool { return !wanted(r) })
	if b.left[task] = kept; len(kept) == 0 {
		delete(b.left, task)
	}
}

// Left are the answers of ended rounds that are still on their way, by task.
func (b *Replaced) Left() map[string][]DecisionAnswerReceipt {
	out := make(map[string][]DecisionAnswerReceipt, len(b.left))
	for task, list := range b.left {
		out[task] = slices.Clone(list)
	}
	return out
}

// Set stores r, the answer of an ended round of task, or forgets it once nothing is left to look for. It reports
// whether that changed anything.
func (b *Replaced) Set(task string, r DecisionAnswerReceipt) bool {
	wanted := r.open()
	if wanted && slices.Contains(b.left[task], r) {
		return false
	}
	existed := slices.ContainsFunc(b.left[task], func(x decisionAnswerReceipt) bool {
		return x.DecisionAskedAt.Equal(r.DecisionAskedAt)
	})
	if !wanted && !existed {
		return false
	}
	b.init()
	b.keep(task, func(x decisionAnswerReceipt) bool { return !x.DecisionAskedAt.Equal(r.DecisionAskedAt) })
	if wanted {
		b.left[task] = append(slices.Clone(b.left[task]), r)
	}
	return true
}

// KeepsLink reports that the link r's Agent was given for r is not to be released now: a newer answer is on its way to
// that Agent, or to one not chosen yet. When a newer one arrived there, or may have, the Agent is at work on it, and
// the link is no longer r's to release. Nor is it once the task is over: nothing is waited for then, and the task needs
// the links of the Agents at work on it to close them. An answer that left with a new Agent (WithSuccessor) uses no
// link of the old one.
func (b *Replaced) KeepsLink(task string, r *DecisionAnswerReceipt, over bool) bool {
	if r == nil {
		return false
	}
	keeps := false
	for _, newer := range append([]decisionAnswerReceipt{b.current[task]}, b.left[task]...) {
		same := newer.ProbeMachine == r.ProbeMachine && newer.ProbeSession != "" &&
			(newer.ProbeSession == r.ProbeSession || r.originalEntity() != "" && newer.originalEntity() == r.originalEntity()) // one Agent, two addresses
		switch {
		case !newer.DecisionAskedAt.After(r.DecisionAskedAt) || !same && newer.ProbeSession != "" || newer.WithSuccessor:
		case newer.Unsettled() || newer.Delivery == "blocked": // the owner may send a refused one again
			keeps = true
			if over {
				r.TemporaryLinkedAt = time.Time{}
			}
		case same && (newer.Delivery == "sent" || handoffTexts[newer.HandbackReason] != ""):
			r.TemporaryLinkedAt = time.Time{}
			return true
		}
	}
	return keeps
}

// Settle is Set for r, which was was before this look, and saves it. What cannot be saved is as it was again, and the
// next look comes to it anew.
func (b *Replaced) Settle(task string, was, r DecisionAnswerReceipt, save func() error) (changed bool, err error) {
	prev := slices.Clone(b.left[task])
	if !b.Set(task, r) {
		return false, nil
	}
	if err := save(); err != nil {
		b.init()
		if len(prev) == 0 {
			delete(b.left, task)
		} else {
			b.left[task] = prev
		}
		return false, err
	}
	return true, nil
}

// Follow takes one look at the answer of an ended round, which is never sent again. It returns why the supervisor
// gets it now (nil: not now), and whether its Agent turned out to have it after it was handed over.
func (r *decisionAnswerReceipt) Follow(ctx context.Context, call func(context.Context, string, string, any, any) error,
	rows []proto.Session, now time.Time, lang i18n.Lang) (hand error, late bool) {
	if !r.Unsettled() {
		return nil, r.Arrived(ctx, call)
	}
	keep := func(_, _ *DecisionAnswerReceipt) error { return nil } // the caller saves r
	if !r.HandbackPending() {
		lost := r.Delivery == "pending" && r.neverSent()
		if !lost {
			var confirmed bool
			if confirmed, lost = r.Observation(ctx, call); confirmed {
				r.Delivery, r.HandbackReason, r.LastError, r.NeedsReconcile = "sent", "", "", false
				if r.ProbeID != "" {
					r.ProbePhase = proto.SessionDeliveryDelivered
				}
				r.ConfirmedAt = cmp.Or(r.ConfirmedAt, now)
				r.TemporaryLinkedAt, r.UpdatedAt = time.Time{}, now
				return nil, false
			}
		}
		if lost {
			next := *r
			next.LastError = i18n.T(lang, neverSentText)
			_ = (decisionProbe{receipt: r, persist: keep}).handback(next, supervisorHandoff)
		} else {
			_, _ = r.Overdue(rows, now, lang, keep)
		}
	}
	if hand = r.HandbackCause(lang); hand != nil {
		r.Delivery, r.NeedsReconcile, r.UpdatedAt = "none", false, now
		r.Wait.Since = cmp.Or(r.Wait.Since, now)
	}
	return hand, false
}
