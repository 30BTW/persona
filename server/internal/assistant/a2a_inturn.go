package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convinturn"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/proto"
)

// A child's report (completion, question, stuck state or progress) waits while its parent is on a turn (up to
// ownerTurnMax) or busy; it is kept here for the parent's next Persona tool call after the tool's own result, with the
// delivery text (budgetA2AReceipt), and claimed before showing so tool-call and ordinary delivery never both show it.
// The same book carries chain and to-do cards: showing one removes its queued relay or supervision entry (heldAsks)
// and starts the rung's hold (cardShownInTurn). Several entries become one block (inturn.Merge).

// inTurnNote is one in-turn entry: a child report, a held card, or a conversation relay (conv); each carries its
// delivery text, and the conv kind claims its durable relay queue entry by id when shown.
type inTurnNote struct {
	task, card string
	seq        int
	at         time.Time
	text       string
	relayed    bool // a chain card whose relay is queued too (relayChainCard)
	conv       *relayMsg
}

// a2aHoldInTurn keeps event i of task t, a child's report to assistant conversation to that cannot be delivered now,
// for that conversation's next tool call. A request (a message) is not a report and is never kept.
func (s *Service) a2aHoldInTurn(ctx context.Context, t *a2aTask, i int, to, from a2aRef, sess proto.Session) {
	e := t.Events[i]
	if e.Kind == "message" || !sess.Assistant || e.Delivery != a2aQueued || to.Session == "" {
		return
	}
	body, err := s.budgetA2AReceipt(ctx, t, &e, to, from)
	if err != nil {
		return
	}
	event := e
	event.Text = body
	s.a2aInTurn.Hold(to.Session, a2aDeliveryID(t.ID, e.Seq), time.Now(), inTurnNote{task: t.ID, seq: e.Seq,
		text: a2aPrompt(t, &event, from, string(s.lang(ctx)), "")})
}

// Only verified quotes need a book entry to suppress their separate owner notice.
func (s *Service) holdConversationInTurn(ctx context.Context, to string, msg relayMsg) {
	if msg.Quote == nil || to == "" || msg.Tool != "conversation_send" {
		return
	}
	text := relayText(msg, s.quoteWords(ctx, msg.Quote))
	s.a2aInTurn.Hold(to, convinturn.Key(relayMsgID(to, msg)), msg.At, inTurnNote{at: msg.At, text: text, conv: &msg})
}

// a2aAttachInTurn adds to res, the result of a tool call by assistant conversation session, what is kept for it that it
// has not received yet, as one block. It does so only when the result and block fit the inline budget: below the
// runtime output cap, an appended notice stays in the model-visible result instead of behind a spill-file path. When
// there is no room, nothing is taken or claimed, so every entry stays for a later small result or turn-end delivery.
func (s *Service) a2aAttachInTurn(ctx context.Context, session string, res proto.ToolResult) proto.ToolResult {
	budget, ok := inturn.InlineBudget(res)
	if !ok {
		return res
	}
	if merged := s.inTurnBlock(ctx, session, true, budget); merged != "" {
		res.Content = append(res.Content, proto.Content{Type: "text", Text: merged})
	}
	return res
}

// inTurnBlock takes at most the entries whose merged text fits maxBytes for conversation session that it has not
// received yet, claimed as delivered, as one block of text ("" for none). Entries that do not fit stay in the book.
// The assistant wake-merge path uses takeInTurnForWake instead so claims follow the wake RPC outcome. When includeConv
// is false, conversation relays stay in the book.
func (s *Service) inTurnBlock(ctx context.Context, session string, includeConv bool, maxBytes int) string {
	if session == "" {
		return ""
	}
	var texts []string
	now := time.Now()
	notes := s.a2aInTurn.TakeFitting(session, now, func(n inTurnNote) bool {
		return includeConv || n.conv == nil
	}, func(n inTurnNote) string { return n.text }, maxBytes)
	for _, n := range notes {
		if n.conv != nil {
			m := *n.conv
			once := relayMsgID(session, m)
			// Claim by stable id; dropQueued yields to a drain already in progress so end-of-turn delivery wins.
			if s.dropQueued(session, func(q relayMsg) bool {
				return q.Tool == "conversation_send" && q.TriedAt.IsZero() && relayMsgID(session, q) == once
			}) > 0 {
				s.relayDelivered(ctx, session, m)
				s.publish(ctx)
				texts = append(texts, n.text)
			}
			continue
		}
		if n.card != "" {
			// A card still waiting at this rung, not shown there yet; a chain card's relay goes with it, and one going in
			// right now is not shown again. A to-do's card then leaves the supervision entry (heldAsks).
			queued := !n.relayed || s.dropQueued(session, func(m relayMsg) bool { return m.CardRouted && m.Card == n.card && m.At.Equal(n.at) }) > 0
			if queued && s.cardShownInTurn(session, n.card, n.at) {
				texts = append(texts, n.text)
			}
			continue
		}
		if st, err := s.a2aStore(); err == nil {
			if claimed, err := s.a2aClaimInTurn(ctx, st, n.task, n.seq); err != nil {
				s.logf("A2A %s: keep the report for its delivery: %v", a2aDeliveryID(n.task, n.seq), err)
			} else if claimed {
				texts = append(texts, n.text)
			}
		}
	}
	// Reports, cards and verified quotes have priority. Ordinary relays use the remaining
	// budget in queue order, directly from durable state so they survive a restart.
	if includeConv && s.queuedFor(session) > 0 {
		words := s.quoteWords(ctx, nil)
		prefix := inturn.NewPrefix(texts, maxBytes)
		claimed := s.takeQueued(session, true, func(m relayMsg) bool {
			if prefix.Blocked() || m.Tool != "conversation_send" || m.Quote != nil || m.Due.After(now) || !m.TriedAt.IsZero() ||
				m.DeliveryQueued || m.NoWake || m.DeferredWake || m.Withdrawn || !m.DoubtedAt.IsZero() {
				return false
			}
			return prefix.Add(relayText(m, words))
		})
		if len(claimed) > 0 {
			texts = prefix.Texts()
			for _, m := range claimed {
				s.relayDelivered(ctx, session, m)
			}
			s.publish(ctx)
		}
	}
	return inturn.Merge(texts)
}

// wakeInTurnClaim records piggybacked reports and cards merged into an assistant wake prompt so their final
// delivery state (or rollback on a2aNoDelivery) follows the wake RPC outcome.
type wakeInTurnClaim struct {
	session string
	reports []claimedWakeReport
	cards   []claimedWakeCard
}

type claimedWakeReport struct {
	task string
	seq  int
	note inTurnNote
}

type claimedWakeCard struct {
	card       string
	at         time.Time
	prevSince  time.Time
	prevInTurn time.Time
	relays     []relayMsg
	note       inTurnNote
}

func (c wakeInTurnClaim) empty() bool {
	return len(c.reports) == 0 && len(c.cards) == 0
}

// takeInTurnForWake claims held reports (as sending) and cards (recording prior route/relay state) to merge into an
// assistant wake prompt (M3). Conversation relays are left in the book for the tool-result path.
func (s *Service) takeInTurnForWake(ctx context.Context, st a2aStore, session string) (string, wakeInTurnClaim) {
	claim := wakeInTurnClaim{session: session}
	if session == "" {
		return "", claim
	}
	var texts []string
	notes := s.a2aInTurn.TakeMatching(session, time.Now(), func(n inTurnNote) bool {
		return n.conv == nil
	})
	for _, n := range notes {
		if n.card != "" {
			var dropped []relayMsg
			queued := !n.relayed
			if n.relayed {
				dropped = s.takeQueued(session, false, func(m relayMsg) bool {
					return m.CardRouted && m.Card == n.card && m.At.Equal(n.at)
				})
				queued = len(dropped) > 0
			}
			if queued {
				if prevSince, prevInTurn, ok := s.cardShownInTurnWithPrev(session, n.card, n.at, true); ok {
					claim.cards = append(claim.cards, claimedWakeCard{
						card: n.card, at: n.at, prevSince: prevSince, prevInTurn: prevInTurn,
						relays: dropped, note: n,
					})
					texts = append(texts, n.text)
				}
			}
			continue
		}
		store := st
		if store == nil {
			var err error
			store, err = s.a2aStore()
			if err != nil {
				continue
			}
		}
		if claimed, err := s.a2aClaimInTurnWithDelivery(ctx, store, n.task, n.seq, a2aSending); err != nil {
			s.logf("A2A %s: keep the report for its delivery: %v", a2aDeliveryID(n.task, n.seq), err)
		} else if claimed {
			claim.reports = append(claim.reports, claimedWakeReport{task: n.task, seq: n.seq, note: n})
			texts = append(texts, n.text)
		}
	}
	return inturn.Merge(texts), claim
}

// finishWakeInTurn resolves or rolls back piggybacked reports and cards after an assistant wake RPC returns.
func (s *Service) finishWakeInTurn(ctx context.Context, st a2aStore, claim wakeInTurnClaim, receipt, reason string, noDelivery bool) {
	if claim.empty() {
		return
	}
	store := st
	if store == nil && len(claim.reports) > 0 {
		store, _ = s.a2aStore()
	}
	if noDelivery {
		for _, r := range claim.reports {
			if store == nil {
				continue
			}
			rolledBack, err := s.a2aRollbackInTurnWake(ctx, store, r.task, r.seq, reason)
			if err != nil {
				s.logf("A2A %s: restore piggybacked report after failed wake: %v", a2aDeliveryID(r.task, r.seq), err)
				continue
			}
			if rolledBack {
				s.a2aInTurn.Hold(claim.session, a2aDeliveryID(r.task, r.seq), time.Now(), r.note)
			}
		}
		restoredRelays := false
		for _, c := range claim.cards {
			if !s.undoCardShownInTurn(claim.session, c.card, c.at, c.prevSince, c.prevInTurn) {
				continue
			}
			if s.restoreQueued(claim.session, c.relays) {
				restoredRelays = true
			}
			s.a2aInTurn.Hold(claim.session, "card:"+c.card, time.Now(), c.note)
		}
		if restoredRelays {
			s.publish(ctx)
		}
		return
	}
	for _, c := range claim.cards {
		s.commitCardShownInTurnWake(claim.session, c.card, c.at)
	}
	// When the node accepted the combined prompt (including out.Queued -> a2aSending for the primary event),
	// finalize piggybacked reports as delivered because RelayMessageID only inspects the leading block.
	// Ambiguous RPC failures mark them uncertain alongside the primary event.
	targetReceipt := a2aDelivered
	if receipt == a2aUncertain {
		targetReceipt = a2aUncertain
	}
	if store == nil {
		return
	}
	for _, r := range claim.reports {
		if err := s.a2aReceipt(ctx, store, r.task, r.seq, targetReceipt); err != nil {
			s.logf("A2A %s: finalize piggybacked report (%s): %v", a2aDeliveryID(r.task, r.seq), targetReceipt, err)
		}
	}
}

// a2aClaimInTurn marks event seq of task id delivered when it still waits for its delivery (queued), and says whether
// it did: a report the delivery already sent, or is sending, is not shown again.
func (s *Service) a2aClaimInTurn(ctx context.Context, st a2aStore, id string, seq int) (bool, error) {
	return s.a2aClaimInTurnWithDelivery(ctx, st, id, seq, a2aDelivered)
}

func (s *Service) a2aClaimInTurnWithDelivery(ctx context.Context, st a2aStore, id string, seq int, delivery string) (bool, error) {
	for range 5 {
		t, err := decodeA2A(st.A2AGet(ctx, id))
		if err != nil || t == nil {
			return false, err
		}
		idx := a2aEventIndex(t, seq)
		if idx < 0 {
			return false, nil
		}
		e := &t.Events[idx]
		if e.Kind == "message" || e.Delivery != a2aQueued {
			return false, nil
		}
		e.Delivery, e.DeliveryReason = delivery, ""
		if delivery == a2aSending {
			e.Attempted = time.Now().UTC()
		}
		err = s.a2aSave(ctx, st, t)
		if errors.Is(err, errA2AConflict) {
			continue
		}
		if err != nil {
			return false, err
		}
		if delivery == a2aDelivered {
			s.a2aRecordDeliveredHop(ctx, t, *e)
			s.a2aSignal()
		}
		return true, nil
	}
	return false, errA2AConflict
}

func (e a2aEvent) supersededBy(later a2aEvent) bool {
	return e.Kind != "message" && relaypriority.A2ATerminal(later.State) ||
		e.Kind == "status" && (later.Kind == "message" && e.State == a2aInput ||
			(later.State == a2aInput || later.Kind == "message") && (e.State == a2aAuth || e.State == a2aWorking))
}

func a2aReportSuperseded(t *a2aTask, idx int) bool {
	e := t.Events[idx]
	for _, later := range t.Events[idx+1:] {
		if e.supersededBy(later) {
			return true
		}
	}
	return false
}

// a2aRollbackInTurnWake returns a wake-claimed piggybacked report from sending back to queued after a2aNoDelivery,
// or discards it if a newer answer or terminal event superseded it while the wake was in flight.
func (s *Service) a2aRollbackInTurnWake(ctx context.Context, st a2aStore, id string, seq int, reason string) (bool, error) {
	for range 5 {
		t, err := decodeA2A(st.A2AGet(ctx, id))
		if err != nil || t == nil {
			return false, err
		}
		idx := a2aEventIndex(t, seq)
		if idx < 0 {
			return false, nil
		}
		e := &t.Events[idx]
		if e.Kind == "message" || e.Delivery != a2aSending {
			return false, nil
		}
		superseded := a2aReportSuperseded(t, idx)
		if superseded {
			e.Delivery, e.Attempted, e.DeliveryReason = a2aDiscarded, time.Time{}, ""
		} else {
			e.Delivery, e.Attempted, e.DeliveryReason = a2aQueued, time.Time{}, reason
		}
		err = s.a2aSave(ctx, st, t)
		if errors.Is(err, errA2AConflict) {
			continue
		}
		if err != nil {
			return false, err
		}
		return !superseded, nil
	}
	return false, errA2AConflict
}
