//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Design section 8 point 4: a child's report held behind its parent's owner turn reaches the parent in that turn, at its
// next Persona tool call, without the turn ending first; it is shown once, and not sent again after the turn.
func TestChildReportReachesTheParentAtItsNextToolCallInTheTurn(t *testing.T) {
	s, h, st, cfg, child, parent := a2aAssistantWakeFixture(t)
	ctx := t.Context()

	raw, _ := json.Marshal(map[string]any{"machine_id": child.Ref.Machine, "session_id": child.Ref.Session,
		"message_id": "inturn-req-1", "text": "Check the flight times."})
	res := s.a2aTool(ctx, parent, "a2a_send", raw)
	if res.IsError {
		t.Fatalf("a2a_send: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil || view.ID == "" {
		t.Fatalf("a2a_send view: %v (%s)", err, resultText(res))
	}
	task, err := decodeA2A(st.A2AGet(ctx, view.ID)) // the child got the request and asks its parent a question
	if err != nil || task == nil {
		t.Fatalf("load task: %v %v", task, err)
	}
	task.Events[0].Delivery = a2aDelivered
	task.Wake = true
	task.append(a2aReturn(task, a2aEvent{ID: "child-q-1", Kind: "status", State: a2aInput, Text: "Which airport, the city or the coast?"}))
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	seq := task.Events[len(task.Events)-1].Seq

	s.userSpoke(parent.Session) // the owner is in a turn with the parent: no message can deliver the report now
	sent := len(h.sentCalls())
	task = processMemA2A(t, s, st, cfg, view.ID)
	if got := task.Events[a2aEventIndex(task, seq)].Delivery; got != a2aQueued || len(h.sentCalls()) != sent {
		t.Fatalf("the report went out during the owner's turn: delivery %q, calls %d", got, len(h.sentCalls())-sent)
	}
	if !s.a2aOwnerTurnActive(parent.Session, time.Now()) {
		t.Fatal("the owner's turn ended: the test must show the report inside it")
	}

	out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("listed", false)) // its next tool call carries it
	if len(out.Content) != 2 || out.Content[0].Text != "listed" || !strings.Contains(out.Content[1].Text, "Which airport") {
		t.Fatalf("the tool call did not carry the child's report: %+v", out.Content)
	}
	task, _ = decodeA2A(st.A2AGet(ctx, view.ID))
	if got := task.Events[a2aEventIndex(task, seq)].Delivery; got != a2aDelivered {
		t.Fatalf("report delivery %q after the tool call showed it, want delivered", got)
	}
	if again := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("again", false)); len(again.Content) != 1 {
		t.Fatalf("the report was shown twice: %+v", again.Content) // once, and not sent again after the turn
	}
	h.mu.Lock()
	h.sessions[parent.Machine][0].Status = proto.StatusDone
	h.mu.Unlock()
	s.ownerRoundsSeen([]proto.Session{{SessionID: parent.Session, Assistant: true, Status: proto.StatusDone, Agent: "claude"}})
	processMemA2A(t, s, st, cfg, view.ID)
	for _, c := range h.sentCalls()[sent:] {
		if strings.Contains(string(c.Params), "Which airport") {
			t.Fatalf("the report was delivered again after the turn: %s", c.Params)
		}
	}
}

// A report the delivery already sent is not shown again by a tool call.
func TestDeliveredReportIsNotAttachedAgain(t *testing.T) {
	s, _, st, _, child, parent := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	raw, _ := json.Marshal(map[string]any{"machine_id": child.Ref.Machine, "session_id": child.Ref.Session,
		"message_id": "inturn-req-2", "text": "Book the hotel."})
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(s.a2aTool(ctx, parent, "a2a_send", raw))), &view); err != nil {
		t.Fatal(err)
	}
	task, _ := decodeA2A(st.A2AGet(ctx, view.ID))
	task.Events[0].Delivery = a2aDelivered
	task.Wake = true
	task.append(a2aReturn(task, a2aEvent{ID: "child-p-1", Kind: "status", State: a2aInput, Text: "Two rooms or one?"}))
	i := len(task.Events) - 1
	s.a2aHoldInTurn(ctx, task, i, parent, child.Ref, proto.Session{Assistant: true})
	task.Events[i].Delivery = a2aDelivered // the ordinary delivery won the race
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	if out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
		t.Fatalf("a delivered report was attached again: %+v", out.Content)
	}
}
