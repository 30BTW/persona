package acceptance

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Asking the owner: a round is claimed first, so that nobody asks twice while its words are written, and then kept in
// the claim's place with the card that went out.

// ClaimVerification claims task's "Please verify" and returns the cards that are dead with it. again: the owner is to
// look after all, so a round already passed gives way to a new one. ok is false when a round of the task stands.
func (b *Book) ClaimVerification(ctx context.Context, task string, t Task, again bool) (earlier []string, ok bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return nil, false
	}
	old := b.asks[task]
	if old != nil && !old.Stale(t) && (old.Answer.HandbackPending() ||
		(old.AskedAt.IsZero() || !old.Conclusion) && !(again && !old.AskedAt.IsZero() && !old.AcceptedAt.IsZero())) {
		return nil, false
	}
	if old != nil {
		if old.Open(t) {
			// A decision waits for the owner: a turn that says "deployed" meanwhile does not take its place (#3804). Once
			// it is settled, the next deployed turn asks.
			return nil, false
		}
		earlier = old.earlierCards()
	}
	b.asks[task] = &Ask{Earlier: earlier}
	return earlier, true
}

// ClaimConclusion claims task's conclusion, or its decision, asked at (zero: now). A later conclusion takes the place of
// the one before, whose cards are dead from then on. A task whose deployed work asks to be verified this round gets no
// second card for a done one. A decision is not that: it stands in for a "Please verify" still being written, which then
// gives way (#3804).
func (b *Book) ClaimConclusion(ctx context.Context, task string, t Task, decision bool, asked time.Time) (earlier []string, at time.Time, ok bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return nil, asked, false
	}
	if old := b.asks[task]; old != nil {
		if old.Answer.HandbackPending() && !old.Stale(t) || !decision && (old.AskedAt.IsZero() || !old.Conclusion && !old.Stale(t)) {
			return nil, asked, false
		}
		earlier = old.earlierCards()
	}
	if asked.IsZero() {
		asked = time.Now().UTC()
	}
	claim := &Ask{Earlier: earlier}
	if decision {
		claim.deciding = asked
	}
	b.asks[task] = claim
	return earlier, asked, true
}

// Prepare saves the complete ask a behind its claim before its card is sent, so that a restart can send the same card
// again (#10393). ok is false when a decision took its place; an error leaves a for a later sweep, which must save it
// before sending too.
func (b *Book) Prepare(ctx context.Context, task string, a Ask, t Task) (_ Ask, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return a, false, ErrStore
	}
	c := b.asks[task]
	if !a.Conclusion && c.stands(t) {
		return a, false, nil
	}
	if c.claimFor(&a) {
		a.Earlier = c.Earlier
		c.prepared = new(a.clone())
	}
	if err := b.save(ctx); err != nil {
		if c == nil || c.claimFor(&a) {
			b.asks[task] = new(a.clone())
		}
		return a, false, err
	}
	return a, true, nil
}

// SaveStory saves the story a's card will tell on its claim or on the round that is sent again.
func (b *Book) SaveStory(ctx context.Context, task string, a *Ask, t Task) error {
	if b.host.Settings() == nil {
		return nil // no durable ledger to keep ahead of the card
	}
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return ErrStore
	}
	target := b.asks[task]
	if target != nil && target.AskedAt.IsZero() {
		target = target.prepared
	}
	if !target.sameState(a) || !target.Open(t) {
		return db.ErrTodoStateConflict
	}
	previous := target.Story
	target.Story = a.Story
	if err := b.save(ctx); err != nil {
		target.Story = previous
		return err
	}
	return nil
}

// Keep puts a in its claim's place. It is false when a newer state of the task owns the place; a's card, if it went out,
// is then an earlier round's. An ask that cannot be saved is kept in memory, and one held for a briefing is not held.
func (b *Book) Keep(ctx context.Context, task string, a Ask, t Task) bool {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return false
	}
	c := b.asks[task]
	lost := !a.Conclusion && c.stands(t)
	if !lost && a.IsDecision() && b.host.Settings() != nil {
		// Its own claim is never left behind, though the to-do is closed or reopened: it holds back every "Please verify".
		lost = c != nil && !c.claimFor(&a) && !(c.sameState(&a) && c.Open(t))
	}
	if lost {
		if a.MessageID != "" {
			c.cardOfEarlier(a.MessageID)
			b.saveOrLog(ctx)
		}
		return false
	}
	if c != nil && c.AskedAt.IsZero() {
		a.Earlier = c.Earlier // it also has a card of the round before that a retry posted meanwhile
	}
	kept := new(a.clone())
	b.asks[task] = kept
	if err := b.save(ctx); err != nil {
		b.logf("acceptance: save: %v", err)
		if kept.ForBriefing { // not written: it is pushed now, not held in memory only
			kept.ForBriefing, kept.NoCard = false, false
		}
	}
	return true
}

// KeepAccepted keeps a card-less and accepted by the supervising assistant, in one write: a decision asked a moment
// later must not be what a second look at the book accepts. ok is false when a decision stands, or with an error: the
// ask is kept, waiting, since accepted only in memory it would wait again after a restart.
func (b *Book) KeepAccepted(ctx context.Context, task string, a Ask, t Task) (_ Ask, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return a, false, ErrStore
	}
	c := b.asks[task]
	if c.stands(t) {
		return a, false, nil
	}
	if c != nil && c.AskedAt.IsZero() {
		a.Earlier = c.Earlier
	}
	a.NoCard, a.ByAssistant, a.AcceptedAt = true, true, time.Now().UTC()
	kept := new(a.clone())
	b.asks[task] = kept
	if err := b.save(ctx); err != nil {
		kept.AcceptedAt = time.Time{}
		return a, false, err
	}
	return a, true, nil
}

// RestoreVerification puts fresh in task's place when the owner is to verify it and has nothing usable to pass.
func (b *Book) RestoreVerification(ctx context.Context, task string, fresh Ask, t Task) (restored bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return false, nil
	}
	old := b.asks[task]
	if old != nil {
		if old.AskedAt.IsZero() || !old.Conclusion && !old.ByAssistant && !old.BySupervisor && old.AcceptedAt.IsZero() && !old.Stale(t) {
			return false, nil
		}
		fresh.Earlier = old.earlierCards()
	}
	err := b.place(ctx, task, new(fresh.clone()))
	return err == nil, err
}

// ---- cards ----

// sweeps is task's round asked at while due says so. over drops it: the to-do is gone, or the round ended or is stale.
func (b *Book) sweeps(ctx context.Context, task string, asked time.Time, t Task, policy string, due func(*Ask) bool) (a *Ask, over bool) {
	a = b.round(task, asked)
	if a == nil || !due(a) {
		return nil, false // gone, passed, or a new round asked since the sweep began
	}
	if !t.known || a.Ended(t, policy) || a.Stale(t) {
		b.drop(ctx, task)
		return nil, true
	}
	return a, false
}

// Card returns the round asked at whose card is to be sent now, saved so that its key is never sent from memory alone.
// The bot may not be known (its status could not be read: tried again later) or not take cards, and quiet holds back
// everything but decisions; then, and past acceptPostWindow, the round stays card-less. over: it was dropped.
func (b *Book) Card(ctx context.Context, task string, asked time.Time, t Task, policy string, known, takesCards, quiet bool, now time.Time) (_ Ask, send, over bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) || t.known && t.returned {
		return Ask{}, false, false // back with its supervisor: its facts stay, no card goes out until it is asked again
	}
	a, over := b.sweeps(ctx, task, asked, t, policy, (*Ask).CardDue)
	if a == nil {
		return Ask{}, false, over
	}
	from := a.AskedAt
	if a.PushedAt.After(from) { // held for a briefing first
		from = a.PushedAt
	}
	late := now.Sub(from) > acceptPostWindow
	if late {
		b.logf("task %s: acceptance: its card did not go out within %v: kept without one", task, acceptPostWindow)
	}
	if late || known && !takesCards || quiet && !a.IsDecision() {
		a.NoCard = true
		b.saveOrLog(ctx)
		return Ask{}, false, false
	}
	if !known {
		return Ask{}, false, false
	}
	if err := b.save(ctx); err != nil {
		b.logf("task %s: acceptance: save before retry: %v", task, err)
		return Ask{}, false, false
	}
	return a.clone(), true, false
}

// Reminder returns the round asked at whose card is to go out again today. over: it was dropped.
func (b *Book) Reminder(ctx context.Context, task string, asked time.Time, t Task, policy string, today time.Time) (_ Ask, send, over bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, false
	}
	a, over := b.sweeps(ctx, task, asked, t, policy, func(a *Ask) bool { return a.reminderDue(today) })
	if a == nil {
		return Ask{}, false, over
	}
	return a.clone(), true, false
}

// CardPosted keeps mid, the card of the round as sent, with what was readied for it. passed is that round when it was
// passed while the card went out, for the card to say so. When another round asks by now, the card is an earlier one's.
func (b *Book) CardPosted(ctx context.Context, task string, sent *Ask, mid string, visualUpdated bool) (passed *Ask) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return nil
	}
	a := b.asks[task]
	if a.sameState(sent) {
		a.keepPrepared(sent, visualUpdated)
		a.MessageID, a.Messages = mid, append(a.Messages, mid)
		if sent.AcceptedAt.IsZero() && !a.AcceptedAt.IsZero() {
			passed = new(a.clone())
		}
	} else if a != nil {
		a.cardOfEarlier(mid)
	}
	b.saveOrLog(ctx)
	return passed
}

// CardPrepared keeps what was readied for the card of the round as sent though it did not go out, so that the next try
// uses the same evidence and the current story.
func (b *Book) CardPrepared(ctx context.Context, task string, sent *Ask, visualUpdated bool) {
	if visualUpdated || sent.IsDecision() {
		b.note(ctx, task, sent.AskedAt, func(a *Ask) bool {
			if a.sameState(sent) {
				a.keepPrepared(sent, visualUpdated)
				return true
			}
			return false
		})
	}
}

// ReminderPosted keeps mid, today's reminder of the round as sent; passed is as CardPosted's.
func (b *Book) ReminderPosted(ctx context.Context, task string, sent *Ask, mid string, now time.Time) (passed *Ask) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return nil
	}
	a := b.asks[task]
	if a == nil {
		return nil
	}
	if a.AskedAt.Equal(sent.AskedAt) {
		a.RemindedAt = now.UTC()
		a.Messages = append(a.Messages, mid)
		if !a.AcceptedAt.IsZero() {
			passed = new(a.clone())
		}
	} else {
		a.cardOfEarlier(mid)
	}
	b.saveOrLog(ctx)
	return passed
}

// OverduePosted keeps mid, the card that says the round as sent is past its deadline, while that round stands as it did.
func (b *Book) OverduePosted(ctx context.Context, task string, sent *Ask, mid string, visualUpdated bool) {
	b.note(ctx, task, sent.AskedAt, func(a *Ask) bool {
		if !a.sameState(sent) {
			return false
		}
		a.keepPrepared(sent, visualUpdated)
		a.Messages = append(a.Messages, mid)
		return true
	})
}

// RefreshStory saves the story a decision raised again is told with, and marks its cards for redrawing; StoryRedrawn
// takes the mark off once they are. ok is false when that round is over, or with an error: the old story is back then,
// and the mark stays for the next sweep to try again.
func (b *Book) RefreshStory(ctx context.Context, task string, raised *Ask, t Task) (_ Ask, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, false, ErrStore
	}
	a := b.asks[task]
	if !a.sameState(raised) || !a.Open(t) {
		return Ask{}, false, nil
	}
	previous := a.Story
	a.Story, a.StoryRefresh = raised.Story, true
	if err := b.save(ctx); err != nil {
		a.Story = previous
		return Ask{}, false, err
	}
	return a.clone(), true, nil
}

func (b *Book) StoryRedrawn(ctx context.Context, task string, drawn *Ask, t Task) error {
	_, _, err := b.change(ctx, task, drawn.AskedAt, func(a *Ask) bool {
		if !a.sameState(drawn) || !a.Open(t) {
			return false
		}
		a.StoryRefresh = false
		return true
	})
	return err
}

// ---- briefings and pushes ----

// Briefed: a briefing reached the owner with the rounds in listed, each asked at its time: held decisions were put to
// them, so they are not pushed later. asked: its card had their buttons, which is today's reminder as well.
func (b *Book) Briefed(ctx context.Context, listed map[string]time.Time, asked bool) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return
	}
	for task, at := range listed {
		a := b.round(task, at)
		if a == nil {
			continue
		}
		if asked {
			a.RemindedAt = time.Now().UTC()
		}
		a.toldByBriefing()
	}
	b.saveOrLog(ctx)
}

// Unpushed keeps that the push of the decision asked at did not reach the owner when it was raised.
func (b *Book) Unpushed(ctx context.Context, task string, asked time.Time) {
	b.note(ctx, task, asked, func(a *Ask) bool { a.Unpushed = true; return true })
}

// EndWait ends the hold of the decision asked at, or marks one whose push was due as pushed; false when it is neither.
// pushed (zero: none) is when it was pushed, which makes a held one's card due. A failed write stays ended in memory
// rather than resending every minute.
func (b *Book) EndWait(ctx context.Context, task string, asked, pushed time.Time) bool {
	_, ended := b.note(ctx, task, asked, func(a *Ask) bool {
		if !a.Held() && !a.Unpushed && a.RaisedAt.IsZero() {
			return false
		}
		if !pushed.IsZero() {
			a.PushedAt, a.NoCard = pushed.UTC(), a.NoCard && !a.ForBriefing
		}
		a.ForBriefing, a.Unpushed, a.RaisedBy = false, false, ""
		return true
	})
	return ended
}

// PushesDue are the decisions held for a briefing or whose push did not go out or is due again, and the last push of
// any that was raised again.
func (b *Book) PushesDue(ctx context.Context) (due map[string]Ask, last time.Time) {
	defer b.mu.Unlock()
	b.lock(ctx)
	return b.pick(func(_ string, a *Ask) bool {
		if !a.RaisedAt.IsZero() && a.PushedAt.After(last) {
			last = a.PushedAt
		}
		return a.Held() || a.IsDecision() && a.AcceptedAt.IsZero() && a.AgentReply == nil && (a.Unpushed || !a.RaisedAt.IsZero())
	}), last
}

// MainTold records that the main conversation is told of the decision asked at while it is held; false when it was.
func (b *Book) MainTold(ctx context.Context, task string, asked time.Time) bool {
	_, told := b.note(ctx, task, asked, func(a *Ask) bool {
		if !a.MainToldAt.IsZero() {
			return false
		}
		a.MainToldAt = time.Now().UTC()
		return true
	})
	return told
}

// Retarget makes conversation to the one that raised the open asks of tasks that from raised.
func (b *Book) Retarget(ctx context.Context, from, to string, tasks map[string]bool) error {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return nil
	}
	changed := false
	for task := range tasks {
		if a := b.asks[task]; a != nil && a.AcceptedAt.IsZero() && a.RaisedBy == from {
			a.RaisedBy, changed = to, true
		}
	}
	if !changed {
		return nil
	}
	return b.save(ctx)
}
