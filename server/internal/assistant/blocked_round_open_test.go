//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A round whose recorded answer the Agent's computer refused before anything was typed stays among the owner's asks,
// marked blocked with the answer it keeps, in Needs you; nothing that takes a round up again (the board and its
// reminders, the briefing's aged decisions, the batch, a default at the deadline) sees it; answering it again sends
// the recorded answer and closes it (#25490).
func TestBlockedRoundStaysOpenUntilAnsweredAgain(t *testing.T) {
	s, f, todo, _, a := recordedDecisionFixture(t)
	ctx := context.Background()
	asked := ownAsk{todo: todo.ID, kind: assistantwire.OwnerAskKindDecision, round: a.AskedAt.Format(timeKeyLayout)}
	answer := func() error {
		return s.answerDecision(ctx, asked, assistantwire.TodoAskAnswer{Option: "Ryokan Hanami"}, &assistantwire.TodoAskAnswered{})
	}
	failSends(f, &rpc.Error{Code: "dialog_open", Message: "a dialog is open"})
	if err := answer(); !errors.As(err, new(recordedRefusal)) {
		t.Fatalf("answer: %v, want a recorded refusal", err)
	}
	row := listedTodos(t, s)[todo.ID]
	ask, _ := row["ask"].(map[string]any)
	view, _ := row["view"].(map[string]any)
	asks, _ := view["asks"].([]any)
	var listed map[string]any
	for _, x := range asks {
		if m, _ := x.(map[string]any); m["delivery"] == "blocked" {
			listed = m
		}
	}
	if ask["delivery"] != "blocked" || ask["chosen"] != "Ryokan Hanami" || listed["chosen"] != "Ryokan Hanami" ||
		view["section"] != string(assistantwire.TodoListSectionNeedsYou) {
		t.Fatalf("the blocked round is not listed open: ask %v, view %v", ask, view)
	}
	pending, _ := s.pendingDecisionEntries(ctx, false)
	r := *askOf(s, todo.ID)
	r.Deadline = r.AskedAt
	if len(s.awaitingAcceptance(ctx)) != 0 || len(s.acceptanceRounds(ctx, true)) != 0 || len(pending) != 0 ||
		taskDeadlineDue(&r, r.AskedAt.Add(time.Hour)) {
		t.Fatalf("taken up again: board %d, sweeps %d, batch %d", len(s.awaitingAcceptance(ctx)), len(s.acceptanceRounds(ctx, true)), len(pending))
	}
	failSends(f, nil)
	sends := len(sentToAgent(f))
	if err := answer(); err != nil || len(sentToAgent(f)) != sends+1 {
		t.Fatalf("answered again: %v, %d sends", err, len(sentToAgent(f))-sends)
	}
	if got := askOf(s, todo.ID).Answer; got == nil || got.Delivery == decisionAnswerBlocked || listedAsk(t, s, todo.ID) != nil {
		t.Fatalf("still open after the resend: %+v", got)
	}
	s.waitWorkEvents()
}
