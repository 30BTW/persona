package collab

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
	"pgregory.net/rapid"
)

// ctxCheckingStore wraps a Store and fails GetRun/PutRun immediately when ctx is already done,
// mirroring production SQLite store behavior.
type ctxCheckingStore struct {
	Store
}

func (s *ctxCheckingStore) GetRun(ctx context.Context, runID collabwire.GroupRunID) (collabwire.GroupRun, bool, error) {
	if err := ctx.Err(); err != nil {
		return collabwire.GroupRun{}, false, err
	}
	return s.Store.GetRun(ctx, runID)
}

func (s *ctxCheckingStore) PutRun(ctx context.Context, run collabwire.GroupRun) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.PutRun(ctx, run)
}

type cancelOnApproveTransport struct {
	*fakeTransport
	onApprove func(ctx context.Context) error
}

func (t *cancelOnApproveTransport) ApproveTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (func(context.Context) (collabwire.TurnDispatchOutput, error), error) {
	if err := t.onApprove(ctx); err != nil {
		return nil, err
	}
	return func(callCtx context.Context) (collabwire.TurnDispatchOutput, error) {
		return t.DispatchTurn(callCtx, req)
	}, nil
}

func TestEndOwnerWaitReclaimsUnusedBudgetWhenContextCanceled(t *testing.T) {
	clock := &slowClock{now: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
	store := &ctxCheckingStore{Store: NewMemoryStore()}
	eng := NewEngine(store, WithClock(clock.Now))
	group := newRoundtableGroup(t, eng)

	run := startTable(t, eng, group)
	before, err := eng.GetRun(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if before.ActiveTurn == nil {
		t.Fatal("expected active turn on started roundtable")
	}
	origRunDeadline := before.DeadlineAt
	origTurnExpiry := before.ActiveTurn.ExpiresAt

	turnCtx, cancel := context.WithCancel(context.Background())
	waited := 30 * time.Second
	tr := &cancelOnApproveTransport{
		fakeTransport: newFakeTransport(),
		onApprove: func(ctx context.Context) error {
			clock.pass(waited)
			cancel()
			<-ctx.Done()
			return ctx.Err()
		},
	}
	x := NewExecutor(eng, tr, nil)
	member, ok, err := store.GetMember(context.Background(), group, before.ActiveTurn.SpeakerID)
	if err != nil || !ok {
		t.Fatalf("GetMember = (%+v, %v, %v)", member, ok, err)
	}

	_, err = x.send(turnCtx, collabwire.TurnDispatchRequest{
		Permit: *before.ActiveTurn,
		Member: member,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("send err = %v, want context.Canceled", err)
	}

	after, err := eng.GetRun(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantRunDeadline := origRunDeadline.Add(waited)
	wantTurnExpiry := origTurnExpiry.Add(waited)
	if !after.DeadlineAt.Equal(wantRunDeadline) {
		t.Fatalf("run.DeadlineAt = %v, want %v (leaked %v)", after.DeadlineAt, wantRunDeadline, after.DeadlineAt.Sub(wantRunDeadline))
	}
	if after.ActiveTurn == nil || !after.ActiveTurn.ExpiresAt.Equal(wantTurnExpiry) {
		t.Fatalf("turn.ExpiresAt = %v, want %v", after.ActiveTurn.ExpiresAt, wantTurnExpiry)
	}
}

func TestEndOwnerWaitReclaimsUnusedBudgetOnExecutorClose(t *testing.T) {
	clock := &slowClock{now: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
	store := &ctxCheckingStore{Store: NewMemoryStore()}
	eng := NewEngine(store, WithClock(clock.Now))
	group := newRoundtableGroup(t, eng)

	waited := 45 * time.Second
	inApprove := make(chan struct{})
	tr := &cancelOnApproveTransport{
		fakeTransport: newFakeTransport(),
		onApprove: func(ctx context.Context) error {
			close(inApprove)
			<-ctx.Done()
			clock.pass(waited)
			return ctx.Err()
		},
	}
	x := NewExecutor(eng, tr, nil)
	x.Start()

	run := startTable(t, eng, group)
	origRunDeadline := run.DeadlineAt
	origTurnExpiry := run.ActiveTurn.ExpiresAt

	<-inApprove
	x.Close()

	after, err := eng.GetRun(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantRunDeadline := origRunDeadline.Add(waited)
	wantTurnExpiry := origTurnExpiry.Add(waited)
	if !after.DeadlineAt.Equal(wantRunDeadline) {
		t.Fatalf("run.DeadlineAt after Close = %v, want %v (leaked %v)", after.DeadlineAt, wantRunDeadline, after.DeadlineAt.Sub(wantRunDeadline))
	}
	if after.ActiveTurn == nil || !after.ActiveTurn.ExpiresAt.Equal(wantTurnExpiry) {
		t.Fatalf("turn.ExpiresAt after Close = %v, want %v", after.ActiveTurn.ExpiresAt, wantTurnExpiry)
	}
}

func TestEndOwnerWaitCancelBudgetConservationProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		elapsedSec := rapid.IntRange(-120, int(ownerApprovalWait/time.Second)+60).Draw(rt, "elapsedSec")
		elapsed := time.Duration(elapsedSec) * time.Second
		cancelDuringWait := rapid.Bool().Draw(rt, "cancelDuringWait")

		clock := &slowClock{now: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
		store := &ctxCheckingStore{Store: NewMemoryStore()}
		eng := NewEngine(store, WithClock(clock.Now))
		group := newRoundtableGroup(t, eng)
		run := startTable(t, eng, group)

		origRunDeadline := run.DeadlineAt
		origTurnExpiry := run.ActiveTurn.ExpiresAt
		member, ok, err := store.GetMember(context.Background(), group, run.ActiveTurn.SpeakerID)
		if err != nil || !ok {
			rt.Fatalf("GetMember: %v", err)
		}

		turnCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		tr := &cancelOnApproveTransport{
			fakeTransport: newFakeTransport(),
			onApprove: func(ctx context.Context) error {
				clock.pass(elapsed)
				if cancelDuringWait {
					cancel()
					<-ctx.Done()
					return ctx.Err()
				}
				return ErrDispatchDenied
			},
		}
		x := NewExecutor(eng, tr, nil)
		_, _ = x.send(turnCtx, collabwire.TurnDispatchRequest{
			Permit: *run.ActiveTurn,
			Member: member,
		})

		after, err := eng.GetRun(context.Background(), run.ID)
		if err != nil {
			rt.Fatalf("GetRun: %v", err)
		}
		effectiveWait := min(ownerApprovalWait, max(0, elapsed))
		// If elapsed exceeded turn expiry + ownerApprovalWait, moveTurnDeadlineLocked returns DeadlineExceeded
		// without changing deadlines, which is equivalent to unused == 0 (effectiveWait == ownerApprovalWait).
		wantRunDeadline := origRunDeadline.Add(effectiveWait)
		wantTurnExpiry := origTurnExpiry.Add(effectiveWait)
		if !after.DeadlineAt.Equal(wantRunDeadline) {
			rt.Fatalf("elapsed=%v cancel=%v: DeadlineAt=%v, want %v", elapsed, cancelDuringWait, after.DeadlineAt, wantRunDeadline)
		}
		if after.ActiveTurn == nil || !after.ActiveTurn.ExpiresAt.Equal(wantTurnExpiry) {
			rt.Fatalf("elapsed=%v cancel=%v: Turn.ExpiresAt=%v, want %v", elapsed, cancelDuringWait, after.ActiveTurn.ExpiresAt, wantTurnExpiry)
		}
	})
}
