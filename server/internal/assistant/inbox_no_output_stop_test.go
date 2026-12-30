//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/quiet"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxNoOutputConversationStopDoesNotSpendItsRetry(t *testing.T) {
	for _, phase := range []string{"before receipt", "replayed receipt", "manager reload"} {
		t.Run(phase, func(t *testing.T) {
			ctx := context.Background()
			s, f, todo := inboxRetryService(t, todoTestDB(t))
			s.inboxToAgent(ctx, inboxRetryEvent(todo.ID, "stopped-review"))
			sent := sentToAgent(f)
			prompt, before := sent[len(sent)-1], len(sent)
			items := turnPage("stopped-external-turn", "", true)
			items[0].Text = prompt
			f.setItems(items...)
			f.setSessions("box", turnRow(proto.StatusWorking, 10, ""))
			s.taskWorking(ctx, "box", "s1", turns.StartRow{})
			s.tasks.quiet.NoteStop("box", "s1", s.taskStretch(todo))
			row := turnRow(proto.StatusDone, 11, "")
			f.setSessions("box", row)
			s.tasks.quiet.Ended("box", "s1", time.Now())
			if phase == "before receipt" {
				s.taskInboxTurnEnded(ctx, todo, row, items, true)
			}
			s.taskTurnSettled(ctx, "box", "s1")
			if e, ok, _ := s.tasks.turns.Lookup(ctx, todo.ID); !ok || e.Silent != proto.TurnErrorStopped {
				t.Fatalf("the conversation stop lost its upstream verdict: %+v", e)
			}
			if phase == "manager reload" {
				// Rebuild the ledger over the same persistent store and start an empty quiet book: the first Lookup
				// restores the verdict from the ledger, as a restart does.
				s.tasks.quiet = quiet.Book{}
				s.tasks.turns = reloadTestTurnsLedger(s)
			}
			if !s.recoverTurn(ctx, todo, row) {
				t.Fatal("the recorded stopped turn was not recoverable")
			}
			if got := len(sentToAgent(f)); got != before {
				t.Fatalf("a conversation stop spent the event retry: sends=%d, want %d", got, before)
			}
			if got := unhandledInboxSignals(s); len(got) != 0 {
				t.Fatalf("a conversation stop escalated an external event: %+v", got)
			}
			if !s.tasks.turns.InboxRecipient(ctx, todo.ID, "box", "s1") {
				t.Fatal("the stopped turn acknowledged its unhandled event")
			}
			inboxRetryTurn(s, f, "resumed-external-empty", prompt, "", 20)
			if got := len(sentToAgent(f)); got != before+1 {
				t.Fatalf("the stop consumed the resumed event's one retry: sends=%d, want %d", got, before+1)
			}
		})
	}
}
