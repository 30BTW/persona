package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// SegmentReader is the record store's one-lock segment projection.
type SegmentReader interface {
	SegmentState(id string) record.SegmentState
}

// SegmentRecords is the record store's segment state and commit operations. The assistant package owns the gate
// sequence; the store owns comparison, coverage and persistence.
type SegmentRecords interface {
	SegmentReader
	SealSegment(id string, superseded int64)
	RetireSegment(id string, epoch int64, whileIdle func(commit func()) bool) (busy, stale bool)
	RestoreSegment(id string, epoch int64) (stale bool)
}

// W122SegmentRuntimeState is the portable runtime-row projection used by the
// retirement busy gates.
type W122SegmentRuntimeState struct {
	present  bool
	listed   bool
	agy      bool
	row      proto.Session
	agyTurn  bool
	agySwarm bool
}

// NewW122SegmentRuntimeState builds the runtime projection.
func NewW122SegmentRuntimeState(present, listed, agy bool, row proto.Session, agyTurn, agySwarm bool) W122SegmentRuntimeState {
	return W122SegmentRuntimeState{present: present, listed: listed, agy: agy, row: row, agyTurn: agyTurn, agySwarm: agySwarm}
}

// Present reports whether a runtime owns the conversation.
func (r W122SegmentRuntimeState) Present() bool { return r.present }

// Listed reports whether the runtime lists the session.
func (r W122SegmentRuntimeState) Listed() bool { return r.listed }

// Agy reports whether the runtime is the Antigravity agent.
func (r W122SegmentRuntimeState) Agy() bool { return r.agy }

// Row returns the listed runtime session row.
func (r W122SegmentRuntimeState) Row() proto.Session { return r.row }

// AgyTurnActive reports an active Antigravity turn.
func (r W122SegmentRuntimeState) AgyTurnActive() bool { return r.agyTurn }

// AgySwarm reports Antigravity swarm work.
func (r W122SegmentRuntimeState) AgySwarm() bool { return r.agySwarm }

// W122SegmentRetireDeps lists the process, execution-lock and runtime operations the retire/restore flow uses. The
// record comparison and commit go through SegmentRecords; no write closure or store lock crosses this interface.
type W122SegmentRetireDeps interface {
	W122SegmentRefusalDeps

	W122SegmentsRetire(id string) (func(), bool)
	W122SegmentsRestore(id string) (func(), bool)
	W122WritesTryTake(id string) (func(), bool)
	W122LifeTryTake(id string) (func(), bool)
	W122SegmentHasInteraction(id string) bool
	W122InputIdle(id string) bool
	W122ActiveCompaction(id string) bool
	W122ProcessSession(id string) *Process
	W122RefreshCodexTasks(ctx context.Context, process *Process)
	W122RuntimeState(id string) W122SegmentRuntimeState
	// WithIdleProcess runs commit only while process still owns id and is idle under the process/connection locks;
	// it returns false when the process was replaced or busy.
	WithIdleProcess(id string, process *Process, commit func()) bool
	W122CancelRecovery(id string)
	W122SendHeld(ctx context.Context, id string)
}

// w122SegmentBusy builds the conversation-busy refusal with the given i18n key.
func w122SegmentBusy(d W122SegmentRefusalDeps, ctx context.Context, key string) error {
	return d.W122SegmentRefusal(W122InterruptCodeBusy, i18n.T(i18n.From(ctx), key))
}

// W122SegmentRetire seals or retires a conversation segment after the busy gates pass.
func W122SegmentRetire(d W122SegmentRetireDeps, rows SegmentRecords, ctx context.Context, id string, epoch, superseded int64) (any, error) {
	if superseded > 0 {
		// The seal after an activation: only the fence moves, so it never waits on the session's locks.
		rows.SealSegment(id, superseded)
		return map[string]bool{"ok": true}, nil
	}
	if err := W122SegmentEpochRefusal(d, rows, ctx, id, epoch, false); err != nil {
		return nil, err
	}
	segUnlock, ok := d.W122SegmentsRetire(id)
	if !ok {
		return nil, w122SegmentBusy(d, ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer segUnlock()
	unlock, ok := d.W122WritesTryTake(id)
	if !ok {
		return nil, w122SegmentBusy(d, ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer unlock()
	life, ok := d.W122LifeTryTake(id)
	if !ok {
		return nil, w122SegmentBusy(d, ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer life()
	if d.W122SegmentHasInteraction(id) || !d.W122InputIdle(id) || d.W122ActiveCompaction(id) {
		return nil, w122SegmentBusy(d, ctx, "assistant-conversation_segments.busy")
	}
	process := d.W122ProcessSession(id)
	if process != nil {
		d.W122RefreshCodexTasks(ctx, process)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if runtime := d.W122RuntimeState(id); runtime.Present() {
		row := runtime.Row()
		if row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || row.Starting ||
			len(row.Queued) > 0 || len(row.Background) > 0 || W122InterruptRowSubagentRunning(row) ||
			runtime.AgyTurnActive() || runtime.AgySwarm() {
			return nil, w122SegmentBusy(d, ctx, "rpc-errors.assistant_supervision_busy")
		}
	}
	// A card or input can arrive while the runtime is answering the background inventory probe.
	if d.W122SegmentHasInteraction(id) || !d.W122InputIdle(id) {
		return nil, w122SegmentBusy(d, ctx, "assistant-conversation_segments.busy")
	}
	busy, stale := rows.RetireSegment(id, epoch, func(commit func()) bool {
		return d.WithIdleProcess(id, process, commit)
	})
	if busy {
		return nil, w122SegmentBusy(d, ctx, "rpc-errors.assistant_supervision_busy")
	}
	if stale {
		return nil, segmentStaleError(d, ctx, true)
	}
	d.W122CancelRecovery(id)
	d.W122SendHeld(ctx, id) // it takes none any more: the owner is told of those that still waited
	return map[string]bool{"ok": true}, nil
}

// W122SegmentRestore lifts retirement after the fence and lock gates pass.
func W122SegmentRestore(d W122SegmentRetireDeps, rows SegmentRecords, ctx context.Context, id string, epoch int64) (any, error) {
	if err := W122SegmentEpochRefusal(d, rows, ctx, id, epoch, true); err != nil {
		return nil, err
	}
	segUnlock, ok := d.W122SegmentsRestore(id)
	if !ok {
		return nil, w122SegmentBusy(d, ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer segUnlock()
	st := rows.SegmentState(id)
	if !st.Found() {
		return map[string]bool{"ok": true}, nil
	}
	if err := segmentStaleError(d, ctx, st.Stale(epoch, true)); err != nil {
		return nil, err
	}
	if !st.Retired() {
		return map[string]bool{"ok": true}, nil
	}
	// Guard lifting SegmentRetired with typing and assistantLife so restoration
	// cannot interleave with a close, compaction, or interrupt on the retired session.
	unlock, ok := d.W122WritesTryTake(id)
	if !ok {
		return nil, w122SegmentBusy(d, ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer unlock()
	life, ok := d.W122LifeTryTake(id)
	if !ok {
		return nil, w122SegmentBusy(d, ctx, "rpc-errors.assistant_supervision_busy")
	}
	defer life()
	if stale := rows.RestoreSegment(id, epoch); stale {
		return nil, segmentStaleError(d, ctx, true)
	}
	return map[string]bool{"ok": true}, nil
}
