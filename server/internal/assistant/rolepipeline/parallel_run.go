package rolepipeline

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ParallelHost owns the live task binding and the device calls. The pipeline
// owns the round, including recovery when there is no live producer.
type ParallelHost interface {
	DeliveryHost
	Logf(string, ...any)
	Producer(context.Context, *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool)
	StartSeat(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineStage, assistantwire.RolePipelineStageSession, string) (proto.Session, error)
	LinkSeat(context.Context, assistantwire.RolePipelineStageSession, func(*assistantwire.RolePipeline) bool) error
	ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error
	ReleaseProducers(context.Context) error
	NextStage(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time)
}

func updateRound(ctx context.Context, h DeliveryHost, now time.Time, mutate func(*assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error)) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, p, expected, now)
		}, now, mutate)
}

// A task link is checked under the membership writer fence. A previous
// pipeline read can be stale when another writer has already retired a seat.
type seatStore struct{ PipelineStoreHost }

func (seatStore) Cached(string) *assistantwire.RolePipeline { return nil }

func SeatLinkCurrent(ctx context.Context, h PipelineStoreHost, id string, current func(*assistantwire.RolePipeline) bool) bool {
	if h.Store() != nil {
		h = seatStore{h}
	}
	p, err := LoadReadOnly(ctx, h, id)
	return err == nil && current != nil && current(p)
}

type seatLedger interface {
	ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error
	Save(context.Context, *assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error)
}

// The exit CAS already retained the batch. A failed unlink or a lost cleanup
// CAS leaves it for the recovery poller, which checks exact membership again.
func releaseRetired(ctx context.Context, h seatLedger, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipeline {
	if p == nil || len(p.RetiredSeats) == 0 {
		return p
	}
	ctx = context.WithoutCancel(ctx)
	cleared := true
	for _, seat := range p.RetiredSeats {
		if seat.SessionID == "" || h.ReleaseSeat(ctx, seat) != nil {
			cleared = false
		}
	}
	if cleared {
		next := Clone(p)
		next.RetiredSeats = nil
		if saved, err := h.Save(ctx, next, p.Revision, now); err == nil {
			return saved
		}
	}
	return p
}

func releaseManagerSeats(ctx context.Context, h ManagerHost, id string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipeline {
	if p != nil && len(p.RetiredSeats) > 0 {
		if ledger, ok := h.Delivery(id).(seatLedger); ok {
			return releaseRetired(ctx, ledger, p, now)
		}
	}
	return p
}

// ReleaseRetiredSeatsFor releases the seats a lifecycle close retained. The caller must not hold the task membership
// writer lock: releasing a seat re-enters it. A failure leaves the batch for the recovery poller.
func ReleaseRetiredSeatsFor(ctx context.Context, h ManagerHost, id string, p *assistantwire.RolePipeline, now time.Time) error {
	if p == nil || len(p.RetiredSeats) == 0 {
		return nil
	}
	releaseManagerSeats(ctx, h, id, p, now)
	return nil
}

var errSeatStartPending = errors.New("the verification seat start is not confirmed")
var errSeatStartHeld = errors.New("the verification seat is waiting for its task")

func parallelStartGuard(ctx context.Context, h DeliveryHost) error {
	facts := taskFactsOf(h, ctx)
	if facts.ReadFailed {
		return ErrTaskFactsUnavailable
	}
	if !h.On(ctx) || factsBlockAuto(facts) {
		return ErrConflict
	}
	return nil
}

// A previous manager could advance to verification and encounter a task
// gate before reserving any keys. Recover only the unassigned, current round
// with an upstream commit. Future stages are initialized with seats too.
func legacySeatReservation(p *assistantwire.RolePipeline, seat assistantwire.RolePipelineVerifySeat) bool {
	if seat.StartKey != "" || seat.MachineID != "" || seat.SessionID != "" || !seat.StartedAt.IsZero() {
		return false
	}
	head := LastProducedHead(p)
	return head != "" && (seat.Head == "" || seat.Head == head)
}

// PendingParallelStarts includes the window between committing the seat keys
// and starting the first goroutine. The manager polls this after a restart.
func PendingParallelStarts(p *assistantwire.RolePipeline) bool {
	if p == nil || !ParallelStageActive(p, p.Current) {
		return false
	}
	for _, seat := range p.Stages[p.Current].VerifySeats {
		if seat.State == assistantwire.RolePipelineSeatStatePending && (seat.StartKey != "" || legacySeatReservation(p, seat)) {
			return true
		}
	}
	return false
}

// ResolveRetiredSeat checks a start whose reply was lost before its round was
// retired. A pending or unreadable result keeps the release in the ledger.
func ResolveRetiredSeat(ctx context.Context, h DeliveryHost, seat assistantwire.RolePipelineVerifySeat) (assistantwire.RolePipelineVerifySeat, error) {
	return resolveSeatStart(ctx, h, seat)
}

// A started session is authoritative even when its original reply was lost.
// Only the device can establish that an attempted key is safe to abandon.
func resolveSeatStart(ctx context.Context, h DeliveryHost, seat assistantwire.RolePipelineVerifySeat) (assistantwire.RolePipelineVerifySeat, error) {
	key := seatTransportKey(seat)
	if key == "" || seat.MachineID == "" || seat.SessionID != "" || seat.State != assistantwire.RolePipelineSeatStatePending {
		return seat, nil
	}
	var status proto.StartStatus
	read, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := h.Call(read, string(seat.MachineID), proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: key}, &status)
	if err != nil {
		return seat, err
	}
	if status.State == proto.StartStatusStarted && status.SessionID != "" {
		seat.SessionID = assistantwire.RolePipelineSessionID(status.SessionID)
		return seat, nil
	}
	if status.State == proto.StartStatusUnknown && status.SessionID == "" && status.RetrySafe {
		return seat, nil
	}
	return seat, errSeatStartPending
}

// Commit a short-lived transport key after launch preparation, immediately
// before the RPC. Only the writer that wins this CAS may submit the attempt.
// A restart after the write uses start.status, including before reply storage.
func submitSeatStart(ctx context.Context, h DeliveryHost, launch *assistantwire.RolePipeline, role assistantwire.CollaborationRoleSlug, now time.Time) error {
	saved, _, err := updateRound(ctx, h, now, func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !sameParallelSeat(launch, cur, role) || cur.Delivery != nil {
			return assistantwire.RolePipelineDecision{}, false, errSeatStartPending
		}
		if parallelStartGuard(ctx, h) != nil {
			return assistantwire.RolePipelineDecision{}, false, errSeatStartHeld
		}
		seat := findSeat(cur, cur.Current, role)
		if seat.StartReservedAt.IsZero() {
			seat.StartReservedAt = now.UTC()
		}
		seat.StartRPCKey = proto.NewStartIdempotencyKey(now)
		seat.StartedAt = now.UTC().Truncate(time.Microsecond)
		return assistantwire.RolePipelineDecision{}, true, nil
	})
	if errors.Is(err, errSeatStartHeld) {
		return errSeatStartHeld
	}
	if err != nil {
		return errSeatStartPending
	}
	// Saving a key can itself outlive a gate or cancellation. The CAS
	// winner still knows it sent nothing, even if the seat was retired.
	current, err := h.Load(ctx)
	if err != nil || !sameParallelSeat(saved, current, role) || current.Delivery != nil ||
		parallelStartGuard(ctx, h) != nil || ctx.Err() != nil {
		return withdrawUnsentSeat(context.WithoutCancel(ctx), h, saved, *findSeat(saved, saved.Current, role))
	}
	// launch belongs to one worker. Fence its later receipt against this
	// exact attempt even when a concurrent dispatch has rotated the key.
	*findSeat(launch, launch.Current, role) = *findSeat(saved, saved.Current, role)
	return nil
}

// Only the caller that committed this fresh device key may withdraw it,
// and only before submitting its RPC. Keep all other retirements untouched.
func withdrawUnsentSeat(ctx context.Context, h DeliveryHost, saved *assistantwire.RolePipeline, attempt assistantwire.RolePipelineVerifySeat) error {
	exact := func(seat assistantwire.RolePipelineVerifySeat) bool {
		return seat.Role == attempt.Role && seat.MachineID == attempt.MachineID && seat.SessionID == "" &&
			seat.StartKey == attempt.StartKey && seat.StartRPCKey == attempt.StartRPCKey && seat.StartedAt.Equal(attempt.StartedAt)
	}
	_, _, err := updateRound(ctx, h, time.Now(), func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if cur.TodoID != saved.TodoID || !cur.CreatedAt.Equal(saved.CreatedAt) {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		changed := false
		if live := findSeat(cur, saved.Current, attempt.Role); live != nil && exact(*live) {
			live.StartRPCKey, live.StartedAt = "", time.Time{}
			changed = true
		}
		remove := func(seats []assistantwire.RolePipelineVerifySeat) []assistantwire.RolePipelineVerifySeat {
			remaining := slices.DeleteFunc(seats, exact)
			changed = changed || len(remaining) != len(seats)
			return remaining
		}
		cur.RetiredSeats = remove(cur.RetiredSeats)
		for i := range cur.RecoveryOps {
			op := &cur.RecoveryOps[i]
			op.RetiredSeats = remove(op.RetiredSeats)
		}
		return assistantwire.RolePipelineDecision{}, changed, nil
	})
	if err != nil {
		// Without a durable withdrawal, the attempt remains unconfirmed.
		return errSeatStartPending
	}
	return errSeatStartHeld
}

func seatStartUncertain(err error) bool {
	node, ok := errors.AsType[*rpc.Error](err)
	return ok && (node.Code == proto.CodeStartOutcomeUnknown || node.Code == proto.CodeStartIdempotencyExpired) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// Reserve every launch before a caller can acknowledge the dispatch. The
// snapshot passed to the asynchronous worker identifies exactly this round.
func queueParallel(ctx context.Context, h ManagerHost, id string, p *assistantwire.RolePipeline, now time.Time) error {
	host, ok := h.Delivery(id).(ParallelHost)
	if !ok {
		return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_no_runner")
	}
	saved, _, _, err := claimParallelStarts(ctx, host, p, now)
	if err != nil {
		return err
	}
	if PendingParallelStarts(saved) {
		h.ParallelDispatch(ctx, id, saved)
		return nil
	}
	for _, seat := range saved.Stages[saved.Current].VerifySeats {
		if seat.StartKey != "" && seat.SessionID != "" {
			return nil
		}
	}
	return localizedErr(ErrConflict, h.Lang(ctx), "assistant-role_pipeline.err_no_runner")
}

func claimParallelStarts(ctx context.Context, h ParallelHost, requested *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineStageSession, bool, error) {
	if err := parallelStartGuard(ctx, h); err != nil {
		return nil, assistantwire.RolePipelineStageSession{}, false, err
	}
	ref, linked := h.Producer(ctx, requested)
	assigned := slices.ContainsFunc(requested.Stages[requested.Current].VerifySeats, func(seat assistantwire.RolePipelineVerifySeat) bool {
		return seat.State == assistantwire.RolePipelineSeatStatePending && seat.MachineID != ""
	})
	if prior, ok := PriorStageSession(requested); ok && (!linked || assigned) {
		linked = linked && ref.MachineID == prior.MachineID && ref.SessionID == prior.SessionID && SameStagePath(ref.Cwd, prior.Cwd)
		ref = prior
	}
	head := LastProducedHead(requested)
	if head == "" || ref.MachineID == "" || ref.Cwd == "" {
		reason := "no workspace is available for the verification seats"
		if head == "" {
			reason = "there is no upstream commit to verify"
		}
		failParallelSeats(ctx, h, requested, reason)
		return nil, ref, linked, ErrConflict
	}
	index := requested.Current
	saved, _, err := updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !sameParallelSeat(requested, p, "") || p.Delivery != nil {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		if err := parallelStartGuard(ctx, h); err != nil {
			return assistantwire.RolePipelineDecision{}, false, err
		}
		stage := &p.Stages[index]
		if len(stage.VerifySeats) == 0 {
			stage.VerifySeats = InitialSeats(stage.ParallelRoles)
		}
		changed := LockParallelHead(p, index, head)
		for i := range stage.VerifySeats {
			seat := &stage.VerifySeats[i]
			if seat.Head != head {
				return assistantwire.RolePipelineDecision{}, false, ErrConflict
			}
			if seat.State != assistantwire.RolePipelineSeatStatePending || seat.SessionID != "" {
				continue
			}
			if seat.MachineID != "" && seat.MachineID != ref.MachineID {
				return assistantwire.RolePipelineDecision{}, false, ErrConflict
			}
			if seat.StartKey == "" {
				seat.StartKey, seat.StartReservedAt = proto.NewStartIdempotencyKey(now), now.UTC()
				changed = true
			}
			if seat.MachineID == "" {
				// Legacy, unassigned reservations never reached the device.
				if seat.StartReservedAt.IsZero() {
					seat.StartReservedAt = now.UTC()
				}
				seat.MachineID = ref.MachineID
				changed = true
			}
		}
		if changed && linked {
			BindStageSession(p, ref, now)
		}
		return assistantwire.RolePipelineDecision{}, changed, nil
	})
	return saved, ref, linked, err
}

// DispatchParallel starts independent read-only seats on the current producer's checkout.
func DispatchParallel(ctx context.Context, h ParallelHost, requested *assistantwire.RolePipeline) {
	if requested == nil || !ParallelStageActive(requested, requested.Current) {
		return
	}
	stageIndex, todoID := requested.Current, requested.TodoID
	// A prior round may still be resolving an in-flight launch. Its cleanup
	// uses exact assignment IDs and cannot hold up this separate dispatch.
	requested = releaseRetired(ctx, h, requested, time.Now())
	p, ref, linked, err := claimParallelStarts(ctx, h, requested, time.Now())
	if err != nil {
		h.Logf("task %s: prepare verification seats: %v", todoID, err)
		return
	}
	head := LastProducedHead(p)
	stage := p.Stages[stageIndex]
	var pending []assistantwire.CollaborationRoleSlug
	for _, seat := range stage.VerifySeats {
		if seat.State == assistantwire.RolePipelineSeatStatePending {
			pending = append(pending, seat.Role)
		}
	}
	if len(pending) == 0 {
		ScheduleSeatTimeout(ctx, h, stageIndex, p)
		return
	}
	var wg sync.WaitGroup
	var held atomic.Bool
	var mu sync.Mutex
	var finalP *assistantwire.RolePipeline
	var finalDec assistantwire.RolePipelineDecision
	for _, role := range pending {
		wg.Go(func() {
			seat := stage
			seat.Role, seat.ReadOnly, seat.Worktree = role, true, false
			current, err := h.Load(ctx)
			if err != nil || !sameParallelSeat(p, current, role) {
				return
			}
			if existing := findSeat(current, stageIndex, role); existing.SessionID != "" {
				linkPendingSeat(ctx, h, current, *existing, ref.Cwd)
				return
			}
			launch := Clone(current)
			var session proto.Session
			if parallelStartGuard(ctx, h) != nil {
				err = errSeatStartHeld
			} else {
				session, err = h.StartSeat(ctx, launch, seat, ref, head)
			}
			if errors.Is(err, errSeatStartHeld) {
				held.Store(true)
				return
			}
			if errors.Is(err, errSeatStartPending) || err == nil && session.SessionID == "" {
				return
			}
			result := SeatStartResult{Role: role, MachineID: ref.MachineID, SessionID: assistantwire.RolePipelineSessionID(session.SessionID)}
			if err != nil {
				result.Err = err.Error()
			}
			updated, dec, uerr := updateRound(ctx, h, time.Now(), func(current *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
				if !sameParallelSeat(launch, current, role) {
					return assistantwire.RolePipelineDecision{}, false, ErrConflict
				}
				if result.Err != "" {
					d, changed := ApplySeatStart(current, stageIndex, result, time.Now())
					return d, changed, nil
				}
				// A session can exist before its task membership does. Persist
				// the launch receipt so a restart retries only the link.
				pending := findSeat(current, stageIndex, role)
				pending.SessionID, pending.PendingAgent = result.SessionID, session.Agent
				pending.StartedAt = time.Now().UTC().Truncate(time.Microsecond)
				return assistantwire.RolePipelineDecision{}, true, nil
			})
			if uerr != nil {
				h.Logf("task %s: verification seat %s: %v", todoID, role, uerr)
			}
			if err == nil && result.SessionID != "" {
				if uerr == nil {
					linkPendingSeat(ctx, h, updated, *findSeat(updated, stageIndex, role), ref.Cwd)
				} else if errors.Is(uerr, ErrConflict) {
					obsolete := *findSeat(launch, stageIndex, role)
					obsolete.SessionID = result.SessionID
					releaseLateSeat(ctx, h, launch, obsolete)
				}
			}
			if uerr == nil && updated != nil && dec.State != "" && !dec.Waiting {
				mu.Lock()
				if finalP == nil {
					finalP, finalDec = updated, dec
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	reference := finalP
	if reference == nil {
		if latest, lerr := h.Load(ctx); lerr == nil {
			reference = latest
		}
	}
	// Clear superseded bindings too, without touching seats or replacements
	// that joined while the round was starting.
	if linked && !held.Load() && sameStageRound(p, reference) && stage.VerifyGeneration == reference.Stages[stageIndex].VerifyGeneration {
		if err := h.ReleaseProducers(ctx); err != nil {
			h.Logf("task %s: release producers: %v", todoID, err)
		}
	}
	if finalP != nil {
		finishParallelRound(ctx, h, finalP, stageIndex, finalDec, time.Now())
		return
	}
	if sameParallelSeat(p, reference, "") {
		ScheduleSeatTimeout(ctx, h, stageIndex, reference)
	}
}

// A seat can finish linking after another writer has closed its round. Never
// drop a failed unlink or let it target a newer membership of the same session.
func releaseLateSeat(ctx context.Context, h ParallelHost, p *assistantwire.RolePipeline, seat assistantwire.RolePipelineVerifySeat) {
	ctx = context.WithoutCancel(ctx)
	if err := h.ReleaseSeat(ctx, seat); err == nil {
		return
	}
	_, _, err := updateRound(ctx, h, time.Now(), func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !cur.CreatedAt.Equal(p.CreatedAt) || cur.TodoID != p.TodoID {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		return assistantwire.RolePipelineDecision{}, retainSeats(cur, []assistantwire.RolePipelineVerifySeat{seat}), nil
	})
	if err != nil {
		h.Logf("task %s: retain verification seat %s cleanup: %v", p.TodoID, seat.Role, err)
	}
}

func linkPendingSeat(ctx context.Context, h ParallelHost, p *assistantwire.RolePipeline, seat assistantwire.RolePipelineVerifySeat, cwd string) {
	current := func(live *assistantwire.RolePipeline) bool {
		return seat.State == assistantwire.RolePipelineSeatStatePending && seat.StartKey != "" && seat.SessionID != "" &&
			sameSeatAssignment(p, live, seat) && sameParallelSeat(p, live, seat.Role)
	}
	releaseIfRetired := func() {
		// A competing linker may have finished the exact assignment first.
		if live, err := h.Load(ctx); err == nil && !sameSeatAssignment(p, live, seat) {
			releaseLateSeat(ctx, h, p, seat)
		}
	}
	if live, err := h.Load(ctx); err != nil || !current(live) {
		if err == nil && !sameSeatAssignment(p, live, seat) {
			releaseLateSeat(ctx, h, p, seat)
		}
		return
	}
	link := assistantwire.RolePipelineStageSession{
		MachineID: seat.MachineID, SessionID: seat.SessionID, Cwd: cwd,
		Agent: seat.PendingAgent, ReadOnly: true, At: seat.StartedAt,
	}
	if err := h.LinkSeat(ctx, link, current); err != nil {
		releaseIfRetired()
		h.Logf("task %s: verification seat %s link: %v", p.TodoID, seat.Role, err)
		return
	}
	_, _, err := updateRound(ctx, h, time.Now(), func(live *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !current(live) {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		bound := findSeat(live, p.Current, seat.Role)
		bound.State, bound.PendingAgent = assistantwire.RolePipelineSeatStateRunning, ""
		return assistantwire.RolePipelineDecision{}, true, nil
	})
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
		releaseIfRetired()
	} else if err != nil {
		h.Logf("task %s: confirm verification seat %s link: %v", p.TodoID, seat.Role, err)
	}
}

func ScheduleSeatTimeout(ctx context.Context, h ParallelHost, stageIndex int, p *assistantwire.RolePipeline) {
	if !h.On(ctx) {
		return
	}
	ScheduleReceiptNudge(ctx, h, p)
	deadline, ok := NextSeatDeadline(p, stageIndex, SeatTimeout)
	if !ok {
		return
	}
	round := Clone(p)
	if time.Until(deadline) <= 0 {
		expireVerifySeats(ctx, h, round, 0)
		return
	}
	time.AfterFunc(time.Until(deadline), func() { expireVerifySeats(context.Background(), h, round, 0) })
}

func finishParallelRound(ctx context.Context, h ParallelHost, saved *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision, now time.Time) {
	if ParallelStageActive(saved, stageIndex) {
		ScheduleSeatTimeout(ctx, h, stageIndex, saved)
		return
	}
	if decision.State == "" {
		return
	}
	saved = releaseRetired(ctx, h, saved, now)
	h.NextStage(ctx, saved, decision, now)
}

// expireVerifySeats degrades timed-out seats to failed so a stuck seat never blocks the pipeline forever.
func expireVerifySeats(ctx context.Context, h ParallelHost, round *assistantwire.RolePipeline, attempt int) {
	stageIndex := round.Current
	if !h.On(ctx) {
		return
	}
	now := time.Now()
	saved, decision, err := updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !sameParallelSeat(round, p, "") {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		dec, changed := ExpireSeats(p, now, SeatTimeout)
		return dec, changed, nil
	})
	if err != nil {
		if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrConflict) {
			h.Logf("parallel verification stage %d: check seat deadlines: %v", stageIndex, err)
			if attempt < 2 {
				time.AfterFunc(time.Minute, func() { expireVerifySeats(context.Background(), h, round, attempt+1) })
			}
		}
		return
	}
	finishParallelRound(ctx, h, saved, stageIndex, decision, now)
}

// failParallelSeats fails every outstanding seat with reason (no upstream commit, no workspace) and settles.
func failParallelSeats(ctx context.Context, h ParallelHost, requested *assistantwire.RolePipeline, reason string) {
	stageIndex := requested.Current
	now := time.Now()
	saved, decision, err := updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !sameStageRound(requested, p) || !ParallelStageActive(p, stageIndex) || LastProducedHead(requested) != LastProducedHead(p) ||
			p.Stages[stageIndex].VerifyGeneration != requested.Stages[stageIndex].VerifyGeneration {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		changed := false
		for _, seat := range append([]assistantwire.RolePipelineVerifySeat(nil), p.Stages[stageIndex].VerifySeats...) {
			if sameParallelSeat(requested, p, seat.Role) && SeatFailed(p, stageIndex, seat.Role, reason, now) {
				changed = true
			}
		}
		if !changed {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		if dec, resolved := SettleSeats(p, now); resolved {
			return dec, true, nil
		}
		return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true, nil
	})
	if err != nil || saved == nil {
		h.Logf("parallel verification stage %d: %v", stageIndex, err)
		return
	}
	finishParallelRound(ctx, h, saved, stageIndex, decision, now)
}
