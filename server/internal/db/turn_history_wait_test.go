package db

import (
	"testing"
	"time"
)

func TestTurnHistoryWaitSurvivesScansAndPreservesRetries(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	turn, fence := turnResumeTestRow(t, d, "owner-1")
	read := func() TurnExecution {
		t.Helper()
		row, err := d.TurnExecutionForReply(ctx, turn.Machine, turn.Session, turn.ClientMsgID)
		if err != nil || row == nil {
			t.Fatalf("read turn: %v", err)
		}
		return *row
	}
	wait := func(snapshot TurnExecution) {
		t.Helper()
		if err := d.StartTurnHistoryWait(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	claim, err := d.ClaimTurnResume(ctx, fence, "first", time.Minute)
	if err != nil || claim == nil || claim.Reason != TurnClaimOK {
		t.Fatalf("first claim: %+v %v", claim, err)
	}
	claimed := read()
	wait(turn)
	if read().HistoryWaitAt != nil {
		t.Fatal("a stale reader started the claimed turn's wait")
	}
	wait(claimed)
	if got := read(); got.HistoryWaitAt == nil || !got.UpdatedAt.Equal(claimed.UpdatedAt) {
		t.Fatalf("claim time changed or wait missing: %+v", got)
	}
	if ok, err := d.ReopenRefusedTurn(ctx, claimed); err != nil || !ok {
		t.Fatalf("reopen: %v %v", ok, err)
	}
	refused := read()
	if refused.HistoryWaitAt != nil {
		t.Fatal("refusal inherited a stale wait")
	}
	wait(refused)
	first := read()
	wait(first)
	again := read()
	if first.HistoryWaitAt == nil || again.HistoryWaitAt == nil || !first.HistoryWaitAt.Equal(*again.HistoryWaitAt) ||
		!again.UpdatedAt.Equal(refused.UpdatedAt) || again.ResumeSpent() || again.Reason != TurnResumeRefused {
		t.Fatalf("wait reset or refusal lost: %+v", again)
	}
	retry, err := d.ClaimTurnResume(ctx, fence, "second", time.Minute)
	if err != nil || retry == nil || retry.Reason != TurnClaimOK || retry.Turn.Reason != TurnResumeLastTry || read().HistoryWaitAt != nil {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	wait(claimed)
	if read().HistoryWaitAt != nil {
		t.Fatal("a stale token started the retry's wait")
	}
}
