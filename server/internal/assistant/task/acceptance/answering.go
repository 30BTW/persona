package acceptance

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptfeedback"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ErrRoundOver says that the round named is not the one that waits: it was answered, ended or asked anew.
var ErrRoundOver = i18n.ErrEnglish("assistant-tasks.ask_stale")

var errFeedbackRoundChanged = errors.New("the verification round changed; the feedback was not sent")

// ---- passing a round, or taking its recommendation ----

// passes says whether a can be accepted: the round asked at (zero: the one that waits), by the button of card ("" : by
// no card), byDefault when nobody answered by the deadline. A Pass that was recorded and not followed through can be
// taken up again. A decision is accepted by taking its recommendation.
func (a *Ask) passes(asked time.Time, card string, byDefault bool, t Task) bool {
	if a == nil || a.AskedAt.IsZero() || !asked.IsZero() && !a.AskedAt.Equal(asked) || a.Stale(t) ||
		!a.AcceptedAt.IsZero() && !a.PassPending(t) || card != "" && card != a.MessageID && !slices.Contains(a.Messages, card) {
		return false
	}
	if a.IsDecision() && (a.Recommend == "" || t.known && a.Ended(t, "") || !a.RecheckAt.IsZero() || t.returned) {
		return false
	}
	return !byDefault || a.takesDefault(time.Now())
}

// Passable is task's round when passes says so, for the caller to look at what the to-do, its Agents and the owner's
// dismissals say of it. Pass and Take judge it again.
func (b *Book) Passable(ctx context.Context, task string, asked time.Time, card string, byDefault bool, t Task) (_ Ask, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, ErrStore
	}
	if a := b.asks[task]; a.passes(asked, card, byDefault, t) {
		return a.clone(), true, nil
	}
	return Ask{}, false, nil
}

// Pass accepts the round asked at that is no decision. One already passed (PassPending) is returned as it is, for what
// did not follow to follow.
func (b *Book) Pass(ctx context.Context, task string, asked time.Time, t Task) (_ Ask, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, ErrStore
	}
	a := b.asks[task]
	if !a.passes(asked, "", false, t) || a.IsDecision() {
		return Ask{}, false, nil
	}
	if a.AcceptedAt.IsZero() {
		a.AcceptedAt = time.Now().UTC()
		if err := b.save(ctx); err != nil {
			// Kept only in memory, it would wait again after a restart: not accepted, and nothing that follows one runs.
			a.AcceptedAt = time.Time{}
			b.logf("task %s: acceptance: save: %v", task, err)
			return Ask{}, false, unsaved(err)
		}
	}
	return a.clone(), true, nil
}

// TakePassBack makes the round asked at as it was before Pass (before: when it had been accepted, zero: it waited),
// since the to-do could not be closed after it.
func (b *Book) TakePassBack(ctx context.Context, task string, asked, before time.Time) {
	b.note(ctx, task, asked, func(a *Ask) bool { a.AcceptedAt = before; return true })
}

// Take saves the decision asked at before its recommendation is sent, so that nothing is sent that the store would not
// take. The decision stays open meanwhile, for the apps to show it whole; byDefault its deadline is handled.
func (b *Book) Take(ctx context.Context, task string, asked time.Time, byDefault bool, t Task) (_ Ask, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, ErrStore
	}
	a := b.asks[task]
	if !a.passes(asked, "", byDefault, t) || !a.IsDecision() {
		return Ask{}, false, nil
	}
	if byDefault {
		a.DueAt = time.Now().UTC()
	}
	if err := b.save(ctx); err != nil {
		if byDefault {
			a.DueAt = time.Time{}
		}
		b.logf("task %s: acceptance: save: %v", task, err)
		return Ask{}, false, unsaved(err)
	}
	taken := a.clone()
	taken.ByDefault = taken.ByDefault || byDefault
	return taken, true, nil
}

// Taken ends the decision asked at once its recommendation was taken, and returns it as it is then; ok is false when
// another round took its place meanwhile.
func (b *Book) Taken(ctx context.Context, task string, asked time.Time, byDefault bool) (_ Ask, ok bool) {
	return b.note(ctx, task, asked, func(a *Ask) bool {
		if a.AcceptedAt.IsZero() {
			a.AcceptedAt = time.Now().UTC()
		}
		if byDefault {
			a.ByDefault = true
			if a.DueAt.IsZero() {
				a.DueAt = a.AcceptedAt
			}
		}
		return true
	})
}

// AnsweredElsewhere marks the deadline of the decision asked at handled, because the owner answered it with a choice of
// their own, or one that may be with the Agent: no default is taken, whether or not that answer arrives.
func (b *Book) AnsweredElsewhere(ctx context.Context, task string, asked time.Time) bool {
	_, marked := b.note(ctx, task, asked, func(a *Ask) bool {
		if a.Deadline.IsZero() || !a.DueAt.IsZero() {
			return false
		}
		a.DueAt = time.Now().UTC()
		return true
	})
	return marked
}

// PassForSupervisor passes task's "Please verify" for its supervisor, as the owner's Pass would, and so a done or cannot
// conclusion its owner was to acknowledge. ok is false when there is none waiting (a decision, a claim, one passed
// already or stale), and for a big feature's "Please verify" (ownersToTry), which the owner tries themselves (#3205).
func (b *Book) PassForSupervisor(ctx context.Context, task string, t Task, ownersToTry bool) (_ Ask, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, ErrStore
	}
	a := b.asks[task]
	if a == nil || a.IsDecision() || a.AskedAt.IsZero() || !a.AcceptedAt.IsZero() || a.Stale(t) || !a.Conclusion && ownersToTry {
		return Ask{}, false, nil
	}
	a.AcceptedAt, a.BySupervisor = time.Now().UTC(), true
	if err := b.save(ctx); err != nil {
		a.AcceptedAt, a.BySupervisor = time.Time{}, false
		return Ask{}, false, unsaved(err)
	}
	return a.clone(), true, nil
}

// ---- answering in words, and ending a round ----

// AnsweredInWords ends the round asked at with the owner's words: a decision is answered, a verification is over with
// its feedback marker. A failed save leaves the round to be answered again.
func (b *Book) AnsweredInWords(ctx context.Context, task string, asked time.Time) (ended, decision bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return false, false, ErrStore
	}
	a := b.round(task, asked)
	if a == nil {
		return false, false, nil
	}
	var next *Ask
	if a.IsDecision() {
		next = new(*a)
		next.AcceptedAt = time.Now().UTC()
	}
	if err := b.place(ctx, task, next); err != nil {
		return false, false, unsaved(err)
	}
	return true, next != nil, nil
}

// EndAnswered ends the decision asked at with what the owner answered: one of the fixed responses, or a choice that
// went to the Agent or its supervisor (delivery). receipt is the answer's own when it was observed rather than recorded
// first. ErrRoundOver: it was answered another way, or asks something else.
func (b *Book) EndAnswered(ctx context.Context, task string, asked time.Time, response, chosen string, delivery string, receipt *agentdelivery.DecisionAnswerReceipt) (Ask, error) {
	ended, ok, err := b.change(ctx, task, asked, func(a *Ask) bool {
		if !a.AcceptedAt.IsZero() || !a.Answer.CanFinish(receipt) {
			return false
		}
		confirmed := time.Now().UTC()
		a.AcceptedAt, a.Response, a.Chosen, a.TextDelivery = receipt.AnsweredAt(confirmed), response, chosen, delivery
		a.OptionTaken = delivery == "" && response == "" && chosen != ""
		a.Answer = receipt.Settled(confirmed)
		return true
	})
	if err == nil && !ok {
		return ended, ErrRoundOver
	}
	return ended, unsaved(err)
}

// Explain keeps that the owner wants the decision asked at explained first: it goes on waiting.
func (b *Book) Explain(ctx context.Context, task string, asked time.Time, response string) {
	b.note(ctx, task, asked, func(a *Ask) bool { a.Response = response; return true })
}

// Supersede ends task's open or delivery-blocked decision because its supervision moved on, for reason; never as the
// owner's choice (#13112).
func (b *Book) Supersede(ctx context.Context, task, reason string) (_ Ask, ok bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false
	}
	a := b.asks[task]
	if a == nil || !a.IsDecision() || !a.AcceptedAt.IsZero() && !a.Blocked() {
		return Ask{}, false
	}
	if a.AcceptedAt.IsZero() {
		a.AcceptedAt = time.Now().UTC()
	}
	if !a.Deadline.IsZero() && a.DueAt.IsZero() {
		a.DueAt = a.AcceptedAt
	}
	if a.Blocked() {
		cp := *a.Answer
		cp.Delivery = "none"
		a.Answer = &cp
	}
	a.Superseded, a.SupersededReason = true, reason
	b.saveOrLog(ctx)
	return a.clone(), true
}

// BeginFeedback keeps the owner's feedback on the verification asked at before the task is reopened or its pipeline
// written, so that a failed step resumes in the same round. Feedback already being taken up is returned instead.
func (b *Book) BeginFeedback(ctx context.Context, task string, asked time.Time, feedback acceptfeedback.Round) (*acceptfeedback.Round, error) {
	var pending *acceptfeedback.Round
	_, begun, err := b.change(ctx, task, asked, func(a *Ask) bool {
		if pending = a.PendingFeedback(); pending != nil {
			return false
		}
		feedback.AskedAt = a.AskedAt
		a.Feedback = new(feedback)
		return true
	})
	switch {
	case err != nil:
		return nil, unsaved(err)
	case begun:
		return &feedback, nil
	case pending == nil:
		return nil, errFeedbackRoundChanged
	}
	return pending, nil
}

// EndFeedback clears the marker once the feedback was taken up whole, so that the old verification card is stale again.
func (b *Book) EndFeedback(ctx context.Context, task string, asked time.Time) error {
	_, _, err := b.change(ctx, task, asked, func(a *Ask) bool {
		had := a.Feedback != nil
		a.Feedback = nil
		return had
	})
	return unsaved(err)
}

// ---- deadlines and rechecks ----

// DefaultDue says that the deadline of the decision asked at passed with nothing done about it, and whether its
// recommendation can be taken by default.
func (b *Book) DefaultDue(ctx context.Context, task string, asked, now time.Time, t Task) (_ Ask, due, takes bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, false
	}
	a := b.round(task, asked)
	if !a.DeadlineDue(now) || a.Ended(t, "") || a.Stale(t) || t.returned {
		return Ask{}, false, false
	}
	return a.clone(), true, a.Recommend != "" && a.takesDefault(now)
}

// DeadlineHandled marks the deadline of the decision asked at handled without a default; false when it was already, the
// decision is over, or the mark could not be saved.
func (b *Book) DeadlineHandled(ctx context.Context, task string, asked, now time.Time, t Task) (bool, error) {
	_, handled, err := b.change(ctx, task, asked, func(a *Ask) bool {
		if !a.DeadlineDue(now) || a.Ended(t, "") || a.Stale(t) || t.returned {
			return false
		}
		a.DueAt = now.UTC()
		return true
	})
	return handled, err
}

// Recheck hands the decision as seen back to its supervisor at, or with at zero raises it with the owner again: without
// its old default, and with its cards to be redrawn. ok is false when it changed since it was seen.
func (b *Book) Recheck(ctx context.Context, task string, seen *Ask, at, now time.Time) (_ Ask, ok bool, _ error) {
	return b.change(ctx, task, seen.AskedAt, func(a *Ask) bool {
		if !a.AcceptedAt.IsZero() || a.AgentReply != nil || !a.RecheckAt.Equal(seen.RecheckAt) {
			return false
		}
		if a.RecheckAt = at; at.IsZero() {
			a.RaisedAt, a.DueAt, a.StoryRefresh = now.UTC(), now.UTC(), true
			if a.Reversible {
				a.Deadline = time.Time{}
			}
		}
		return true
	})
}

// ---- replies outside the card ----

// Replied pauses task's open decision for reply, written at reply.At in an Agent's or a supervisor's chat, until the
// supervisor read it: no default is taken meanwhile. first is false when a reply had already paused it. waiting is false
// when nothing answerable waits, or it was asked after the reply. A failed write must not let this process take the
// default either: the pause stands, and the sweep writes it again.
func (b *Book) Replied(ctx context.Context, task string, reply DecisionAgentReply, t Task) (_ Ask, first, waiting bool, err error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, false, ErrStore
	}
	a := b.asks[task]
	if a == nil || !a.answerable(t) || !reply.At.After(a.AskedAt) || a.IsFindingDrop() || reply.FromSupervisor && a.Held() {
		return Ask{}, false, false, nil
	}
	if a.AgentReply == nil {
		a.AgentReply, a.DueAt, first = new(reply), reply.At, true
		err = b.save(ctx)
	}
	return a.clone(), first, true, err
}

// HandledInChat ends the decision asked at with reply, which the Agent was given and has acted on: the supervisor
// verifies it. ok is false when it was answered or rechecked meanwhile.
func (b *Book) HandledInChat(ctx context.Context, task string, asked time.Time, reply DecisionAgentReply) (_ Ask, ok bool, _ error) {
	return b.change(ctx, task, asked, func(a *Ask) bool {
		if !a.AcceptedAt.IsZero() || !a.RecheckAt.IsZero() {
			return false
		}
		a.AgentReply, a.AcceptedAt, a.DueAt = new(reply), time.Now().UTC(), reply.At
		return true
	})
}

// KeepHandled puts a, a decision its Agent's chat had answered before it was asked, in task's place without asking it.
func (b *Book) KeepHandled(ctx context.Context, task string, a Ask) (Ask, error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return a, ErrStore
	}
	if old := b.asks[task]; old != nil {
		a.Earlier = old.earlierCards()
	}
	return a, b.place(ctx, task, new(a.clone()))
}

// RepliesUntold are the rounds whose reply the supervisor was not told of, saved again in case the first write failed.
func (b *Book) RepliesUntold(ctx context.Context) map[string]Ask {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return nil
	}
	pending := b.pick(func(_ string, a *Ask) bool { return a.replyUntold() })
	if len(pending) > 0 {
		if err := b.save(ctx); err != nil {
			b.logf("decision: persist pending agent replies: %v", err)
		}
	}
	return pending
}

func (a *Ask) replyUntold() bool {
	return a.AgentReply != nil && a.AgentReply.ToldAt.IsZero() && (a.AgentReply.Handled || a.AcceptedAt.IsZero())
}

// ReplyKey names the reply that paused or ended a, to the supervisor's queue.
func (a *Ask) ReplyKey() string {
	key := "agent-reply@" + a.AskedAt.UTC().Format(time.RFC3339Nano)
	if a.AgentReply != nil && a.AgentReply.Handled {
		key += "/handled"
	}
	return key
}

// ReplyTold keeps that the supervisor was told of the reply key names.
func (b *Book) ReplyTold(ctx context.Context, task, key string) error {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return ErrStore
	}
	a := b.asks[task]
	if a == nil || a.AgentReply == nil || a.ReplyKey() != key || !a.AgentReply.ToldAt.IsZero() {
		return nil
	}
	previous := a.AgentReply
	a.AgentReply = new(*previous)
	a.AgentReply.ToldAt = time.Now().UTC()
	if err := b.save(ctx); err != nil {
		a.AgentReply = previous
		return err
	}
	return nil
}

// ---- a recorded answer and its delivery ----

// RecordAnswer ends the decision asked at with row's answer, its delivery pending in receipt, in one transaction with
// row in decisions: nobody can replay or receive an answer before it is stored. It returns the round, row as stored and
// whether it is new there. saveImages stores the images that came with the answer when row's transaction did not take
// them: the round shows as answered once it has them. ErrRoundOver: another round waits, or this one is answered.
func (b *Book) RecordAnswer(ctx context.Context, decisions interface {
	InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
}, asked time.Time, row db.TodoDecisionRow, receipt *agentdelivery.DecisionAnswerReceipt, saveImages func() error) (_ Ask, _ db.TodoDecisionRow, first bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, row, false, ErrStore
	}
	task := row.TodoID
	cur := b.round(task, asked)
	if cur == nil || !cur.AcceptedAt.IsZero() || cur.Answer != nil {
		return Ask{}, row, false, ErrRoundOver
	}
	next := *cur
	next.AcceptedAt, next.Chosen, next.OptionTaken = row.CreatedAt, row.Choice, receipt.Answer != ""
	next.Response, next.TextDelivery, next.Answer, next.prepared = "", "", new(*receipt), nil
	next.Unsettled = b.replaced.Saving(task, asked, next.AcceptedAt, receipt)
	stored, first, err := agentdelivery.CommitAnswer(ctx, decisions, row, &next, func() error {
		b.asks[task] = &next
		err := b.save(ctx)
		b.asks[task] = cur
		return err
	}, ErrStore)
	if err != nil {
		b.replaced.Saving(task, asked, cur.AcceptedAt, cur.Answer)
		return Ask{}, row, false, err
	}
	if err := saveImages(); err != nil {
		return Ask{}, row, false, ErrStore
	}
	b.asks[task] = &next
	return next.clone(), stored, first, nil
}

// Delivered keeps receipt as how the answer of the round asked at went. settled: until now it was on its way. ok is
// false when that round has no answer to keep it for.
func (b *Book) Delivered(ctx context.Context, task string, asked time.Time, receipt agentdelivery.DecisionAnswerReceipt) (_ Ask, settled, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, false, ErrStore
	}
	a := b.round(task, asked)
	if a == nil || a.Answer == nil {
		return Ask{}, false, false, nil
	}
	was := *a
	settled = a.Answer.Delivery == "pending"
	a.TextDelivery = agentdelivery.RecordedDelivery(a.Answer, &receipt, time.Now().UTC(), TextAgent, TextRecorded)
	a.Answer = &receipt
	if err := b.save(ctx); err != nil {
		*a = was
		return Ask{}, false, false, err
	}
	return a.clone(), settled, true, nil
}

// Intend saves next, what is about to be tried for the answer of the round asked at, in previous' place (nil: its first
// try). ErrRoundOver: previous is not what the book has.
func (b *Book) Intend(ctx context.Context, task string, asked time.Time, previous, next *agentdelivery.DecisionAnswerReceipt) error {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return ErrStore
	}
	a := b.round(task, asked)
	if a == nil || previous == nil && (!a.AcceptedAt.IsZero() || !a.Answer.InitialBindMatches(next)) || previous != nil && !a.Answer.SameAttempt(previous) {
		return ErrRoundOver
	}
	prior := a.Answer
	a.Answer = new(*next)
	if err := b.save(ctx); err != nil {
		a.Answer = next.AfterWriteFailure(prior)
		return unsaved(err)
	}
	return nil
}

// Replays are the rounds with an answer to follow up or, within retell, to tell the hub of again, and the answers whose
// round a newer one replaced. follow hears of each of those a sweep has something to do for while the book is held: a
// look under way has then saved what it saw, or still has the answer's key.
func (b *Book) Replays(ctx context.Context, retell time.Duration, follow func(task string, r agentdelivery.DecisionAnswerReceipt)) (asks map[string]Ask, replaced map[string][]agentdelivery.DecisionAnswerReceipt) {
	defer b.mu.Unlock()
	b.lock(ctx)
	asks = b.pick(func(_ string, a *Ask) bool { return a.Answer.NeedsReplay(retell) })
	replaced = b.replaced.Left()
	for task, list := range replaced {
		for _, r := range list {
			if r.Follows() {
				follow(task, r)
			}
		}
	}
	return asks, replaced
}

// ReplacedKeepsLink reports that the link given for r, the answer of a replaced round, is not to be released now; it
// takes the link out of r when it is no longer r's. over: the task is done.
func (b *Book) ReplacedKeepsLink(task string, r *agentdelivery.DecisionAnswerReceipt, over bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.replaced.KeepsLink(task, r, over)
}

// SettleReplaced keeps r, which was was before the last look, or forgets it when nothing is left to look for. The rest of
// the book is saved with it.
func (b *Book) SettleReplaced(ctx context.Context, task string, was, r agentdelivery.DecisionAnswerReceipt) (changed bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return false, ErrStore
	}
	return b.replaced.Settle(task, was, r, func() error { return b.save(ctx) })
}
