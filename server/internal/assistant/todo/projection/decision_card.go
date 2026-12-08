package projection

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// DecisionCard is the class and the secondary actions of the card of f's open ask (TodoDecisionAsk; #24104,
// spec/fixtures/card-actions), as the web client offers them today. Every ask can be put aside for later or not
// handled; Don't handle is disabled while no decision review waits on the owner (DecisionReview: the review the
// dismiss route takes, which refuses it otherwise). A decision the owner answers on its row (at least two labelled options, and not an expired form, which
// expired says) also offers Write another answer, and Ask in main chat while the decision is still theirs to make (the
// to-do open, its review needing them, the round not set aside). A decision is something to answer; the class of any
// other ask (a verification, a conclusion) is not decided here. A blocked decision (its recorded answer refused,
// #25490) takes only that answer again, its card's own answer: Later, and Don't handle, which hands the recorded answer
// to the supervisor (the asks route's decline, #25534), with no other way to answer it. No ask: no card.
func DecisionCard(f Facts, expired bool) *proto.PendingCard {
	a := f.Ask
	if a == nil {
		return nil
	}
	c := &proto.PendingCard{Actions: []proto.PendingCardAction{{Key: proto.PendingCardActionKeyLater},
		{Key: proto.PendingCardActionKeyDismiss, Disabled: f.DecisionReview == nil}}}
	if a.Outcome != outcomeDecide {
		return c
	}
	c.CardClass = proto.PendingCardClassAnswer
	if a.Delivery == deliveryBlocked {
		c.Actions[1].Disabled = false
		return c
	}
	labelled := 0
	for _, o := range a.Options {
		if strings.TrimSpace(o.Label) != "" {
			labelled++
		}
	}
	if expired || labelled < 2 {
		return c
	}
	if f.DoneAt == nil && reviewState(&f) == reviewNeedsUser && !roundDismissed(&f) && a.Verdict != "" {
		c.Actions = append(c.Actions, proto.PendingCardAction{Key: proto.PendingCardActionKeyAskInMain})
	}
	c.Actions = append(c.Actions, proto.PendingCardAction{Key: proto.PendingCardActionKeyWriteOther})
	return c
}

// roundDismissed: the owner chose Don't handle on the decision round waiting now, its latest review's (the web
// client's decisionDismissed). A dismissal of an earlier round does not count.
func roundDismissed(f *Facts) bool {
	d := f.DecisionReview
	if d == nil || d.DismissalID == "" {
		return false
	}
	if s := f.Supervision; s != nil && len(s.Reviews) > 0 && !s.Reviews[len(s.Reviews)-1].At.IsZero() {
		return d.ReviewAt.Equal(s.Reviews[len(s.Reviews)-1].At)
	}
	return true
}
