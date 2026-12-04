package assistant

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A child's progress, seen in the parent's turn (the unified dispatch and supervision design, section 8 point 4). An
// A2A child's report to the conversation that dispatched it (completed, a question, stuck, progress) waits while that
// conversation's owner is on a turn (a2aOwnerTurnActive, up to ownerTurnMax) or it is busy: delivery needs it idle. The
// parent would see the report only once its turn ends, which can be half an hour. So the report is also kept here, and
// the parent's next Persona tool call in the same turn carries it, after the tool's own result, as the same text the
// delivery would have sent (its body budgeted as an expand_event, budgetA2AReceipt). The note claims the report as
// delivered (a2aClaimInTurn) before it is shown, so it is shown once: by the tool call, or by the later delivery,
// never both.

// a2aInTurnMax bounds how long a kept report waits for the parent's next tool call; a2aInTurnPer how many wait per
// conversation (the oldest go first): the delivery after the turn still has every report.
var (
	a2aInTurnMax = time.Hour
	a2aInTurnPer = 20
)

// a2aInTurnBook is the reports kept for conversations' next tool calls, by the conversation's session id.
type a2aInTurnBook struct {
	mu    sync.Mutex
	notes map[string][]a2aInTurnNote
}

// a2aInTurnNote is one report: task's event seq, delivered as text, kept at at.
type a2aInTurnNote struct {
	delivery, task string
	seq            int
	text           string
	at             time.Time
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
	note := a2aInTurnNote{delivery: a2aDeliveryID(t.ID, e.Seq), task: t.ID, seq: e.Seq,
		text: a2aPrompt(t, &event, from, string(s.lang(ctx)), ""), at: time.Now()}
	b := &s.a2aInTurn
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.notes == nil {
		b.notes = make(map[string][]a2aInTurnNote)
	}
	list := slices.DeleteFunc(b.notes[to.Session], func(n a2aInTurnNote) bool {
		return n.delivery == note.delivery || note.at.Sub(n.at) > a2aInTurnMax
	})
	list = append(list, note)
	if len(list) > a2aInTurnPer {
		list = list[len(list)-a2aInTurnPer:]
	}
	b.notes[to.Session] = list
}

// a2aTakeInTurn returns the reports kept for conversation session, oldest first, and forgets them.
func (s *Service) a2aTakeInTurn(session string, now time.Time) []a2aInTurnNote {
	b := &s.a2aInTurn
	b.mu.Lock()
	defer b.mu.Unlock()
	list := b.notes[session]
	delete(b.notes, session)
	return slices.DeleteFunc(list, func(n a2aInTurnNote) bool { return now.Sub(n.at) > a2aInTurnMax })
}

// a2aAttachInTurn adds to res, the result of a tool call by assistant conversation session, the reports kept for it
// that it has not received yet.
func (s *Service) a2aAttachInTurn(ctx context.Context, session string, res proto.ToolResult) proto.ToolResult {
	if session == "" {
		return res
	}
	notes := s.a2aTakeInTurn(session, time.Now())
	if len(notes) == 0 {
		return res
	}
	st, err := s.a2aStore()
	if err != nil {
		return res
	}
	for _, n := range notes {
		claimed, err := s.a2aClaimInTurn(ctx, st, n.task, n.seq)
		if err != nil {
			s.logf("A2A %s: keep the report for its delivery: %v", n.delivery, err)
			continue
		}
		if claimed {
			res.Content = append(res.Content, proto.Content{Type: "text", Text: n.text})
		}
	}
	return res
}

// a2aClaimInTurn marks event seq of task id delivered when it still waits for its delivery (queued), and says whether
// it did: a report the delivery already sent, or is sending, is not shown again.
func (s *Service) a2aClaimInTurn(ctx context.Context, st a2aStore, id string, seq int) (bool, error) {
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
		e.Delivery, e.DeliveryReason = a2aDelivered, ""
		err = s.a2aSave(ctx, st, t)
		if errors.Is(err, errA2AConflict) {
			continue
		}
		if err != nil {
			return false, err
		}
		s.a2aRecordDeliveredHop(ctx, t, *e)
		s.a2aSignal()
		return true, nil
	}
	return false, errA2AConflict
}
