package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// receiptRouteFixture drives applyReceiptRequest through the same guarded
// receipt write the manager route uses, backed by the in-memory CAS store.
type receiptRouteFixture struct {
	*testCASStore
}

func (f *receiptRouteFixture) host() *routeHostAdapter {
	return &routeHostAdapter{
		LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return f.load() },
		SaveFn: func(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return f.save(p, expected, now)
		},
		ApplyReceiptFn: func(_ context.Context, _ string, in assistantwire.RolePipelineReceipt, expected *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
			return ApplyReceipt(func() (*assistantwire.RolePipeline, error) {
				p, err := f.load()
				if err != nil || p == nil {
					return p, err
				}
				if expected != nil && (!sameStageRound(expected, p) ||
					(parallelStageOf(expected) || parallelStageOf(p)) && !sameParallelReceiptSeat(expected, p, in.SeatRole)) {
					return nil, ErrConflict
				}
				return p, CheckTurn(p, "")
			}, f.save, in, expected.Revision, now)
		},
	}
}

func TestParallelStartKeyReceiptWithoutSeatRoleTargetsExactSeat(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	p := parallelPipeline(t, 2, "@review", "@qa")
	head := LastProducedHead(p)
	if head == "" || !SeatStarted(p, 1, "@review", "box", "s-review", now) ||
		!SeatStarted(p, 1, "@qa", "box", "s-qa", now) {
		t.Fatal("could not prepare the active parallel round")
	}
	qaKey := findSeat(p, 1, "@qa").StartKey
	if qaKey == "" {
		t.Fatal("active seat has no start key")
	}
	f := &receiptRouteFixture{testCASStore: newTestCASStore(p)}
	req := assistantwire.RolePipelineReceiptRequest{
		Receipt:      assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass, Summary: "qa ok"},
		SeatStartKey: qaKey,
	}
	saved, decision, err := applyReceiptRequest(ctx, f.host(), "t1", req, now)
	if err != nil || !decision.Accepted || !decision.Waiting {
		t.Fatalf("start-key receipt: decision=%+v err=%v", decision, err)
	}
	for name, doc := range map[string]*assistantwire.RolePipeline{"saved": saved, "stored": mustLoad(t, f)} {
		qa, review := findSeat(doc, 1, "@qa"), findSeat(doc, 1, "@review")
		if qa.State != assistantwire.RolePipelineSeatStatePassed || review.State != assistantwire.RolePipelineSeatStateRunning {
			t.Fatalf("%s: receipt claimed the wrong seat: qa=%+v review=%+v", name, qa, review)
		}
	}
}

func TestParallelFinalReportReplayWithOnlyStartKey(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	p := parallelPipeline(t, 2, "@review", "@qa")
	head := LastProducedHead(p)
	if head == "" || !SeatStarted(p, 1, "@review", "box", "s-review", now) ||
		!SeatStarted(p, 1, "@qa", "box", "s-qa", now) {
		t.Fatal("could not prepare the active parallel round")
	}
	reviewKey, qaKey := findSeat(p, 1, "@review").StartKey, findSeat(p, 1, "@qa").StartKey
	f := &receiptRouteFixture{testCASStore: newTestCASStore(p)}
	h := f.host()
	first := assistantwire.RolePipelineReceiptRequest{
		Receipt:      seatReceipt(1, "@review", head, assistantwire.RoleVerdictPass),
		SeatStartKey: reviewKey,
	}
	if _, _, err := applyReceiptRequest(ctx, h, "t1", first, now); err != nil {
		t.Fatalf("first seat receipt: %v", err)
	}
	last := assistantwire.RolePipelineReceiptRequest{
		Receipt:      seatReceipt(1, "", head, assistantwire.RoleVerdictPass),
		SeatStartKey: qaKey,
	}
	saved, decision, err := applyReceiptRequest(ctx, h, "t1", last, now)
	if err != nil || !decision.Accepted || !decision.WaitReview || saved.State != assistantwire.RolePipelinePendingReview {
		t.Fatalf("final start-key receipt: saved=%+v decision=%+v err=%v", saved.State, decision, err)
	}
	replay, decision, err := applyReceiptRequest(ctx, h, "t1", last, now)
	if err != nil || !decision.Accepted || !decision.WaitReview || replay.State != assistantwire.RolePipelinePendingReview {
		t.Fatalf("final report replay: decision=%+v err=%v", decision, err)
	}
	cross := last
	cross.SeatStartKey = reviewKey
	if _, _, err := applyReceiptRequest(ctx, h, "t1", cross, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("sibling start key replayed the final report: %v", err)
	}
	mismatch := last
	mismatch.Receipt.SeatRole = "@review"
	if _, _, err := applyReceiptRequest(ctx, h, "t1", mismatch, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched role and start key: %v", err)
	}
	unknown := last
	unknown.SeatStartKey = "not-a-seat-start-key"
	if _, _, err := applyReceiptRequest(ctx, h, "t1", unknown, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("unknown start key: %v", err)
	}
}

func TestParallelStartKeyReceiptResolvesSeatAcrossCASRetry(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	p := parallelPipeline(t, 2, "@review", "@qa")
	head := LastProducedHead(p)
	if head == "" || !SeatStarted(p, 1, "@review", "box", "s-review", now) ||
		!SeatStarted(p, 1, "@qa", "box", "s-qa", now) {
		t.Fatal("could not prepare the active parallel round")
	}
	qaKey := findSeat(p, 1, "@qa").StartKey
	f := &receiptRouteFixture{testCASStore: newTestCASStore(p)}
	h := f.host()
	base := h.ApplyReceiptFn
	conflicted := false
	h.ApplyReceiptFn = func(ctx context.Context, id string, in assistantwire.RolePipelineReceipt, expected *assistantwire.RolePipeline, at time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
		if !conflicted {
			conflicted = true
			cur, err := f.load()
			if err != nil {
				return nil, assistantwire.RolePipelineDecision{}, err
			}
			sibling := seatReceipt(1, "@review", head, assistantwire.RoleVerdictPass)
			if _, _, err := ApplyReceipt(f.load, f.save, sibling, cur.Revision, at); err != nil {
				t.Fatalf("concurrent sibling receipt: %v", err)
			}
			return nil, assistantwire.RolePipelineDecision{}, ErrConflict
		}
		return base(ctx, id, in, expected, at)
	}
	req := assistantwire.RolePipelineReceiptRequest{
		Receipt:      assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass, Summary: "qa ok"},
		SeatStartKey: qaKey,
	}
	saved, decision, err := applyReceiptRequest(ctx, h, "t1", req, now)
	if err != nil || !decision.Accepted || !decision.WaitReview || saved.State != assistantwire.RolePipelinePendingReview {
		t.Fatalf("CAS retry with start-key receipt: state=%s decision=%+v err=%v", saved.State, decision, err)
	}
	got := mustLoad(t, f)
	for _, role := range []string{"@review", "@qa"} {
		if seat := findSeat(got, 1, assistantwire.CollaborationRoleSlug(role)); seat.State != assistantwire.RolePipelineSeatStatePassed || seat.Head != head {
			t.Fatalf("seat %s = %+v", role, seat)
		}
	}
}

func TestParallelStartKeyReceiptRefusesSharedStartKey(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	p := parallelPipeline(t, 2, "@review", "@qa")
	head := LastProducedHead(p)
	p.Stages[1].VerifySeats[1].StartKey = p.Stages[1].VerifySeats[0].StartKey
	shared := p.Stages[1].VerifySeats[0].StartKey
	if shared == "" {
		t.Fatal("parallel round has no start keys")
	}
	f := &receiptRouteFixture{testCASStore: newTestCASStore(p)}
	before := len(p.Attempts)
	req := assistantwire.RolePipelineReceiptRequest{
		Receipt:      assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass, Summary: "ambiguous"},
		SeatStartKey: shared,
	}
	if _, _, err := applyReceiptRequest(ctx, f.host(), "t1", req, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("shared start key: %v", err)
	}
	got := mustLoad(t, f)
	if len(got.Attempts) != before {
		t.Fatalf("ambiguous start key recorded an attempt: %+v", got.Attempts)
	}
	for _, seat := range got.Stages[1].VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePending {
			t.Fatalf("ambiguous start key changed a seat: %+v", seat)
		}
	}
	empty := assistantwire.RolePipelineReceiptRequest{Receipt: seatReceipt(1, "", head, assistantwire.RoleVerdictPass)}
	if _, _, err := applyReceiptRequest(ctx, f.host(), "t1", empty, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("parallel receipt without role, start key or revision: %v", err)
	}
}

func mustLoad(t *testing.T, f *receiptRouteFixture) *assistantwire.RolePipeline {
	t.Helper()
	p, err := f.load()
	if err != nil || p == nil {
		t.Fatalf("load pipeline: %v", err)
	}
	return p
}
