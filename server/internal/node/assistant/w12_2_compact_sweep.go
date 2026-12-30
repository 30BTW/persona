package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Wave 12-2 compaction sweep decisions. The node root owns the session state,
// process map and compaction records; these functions hold the running-id
// scan and orphan-generation decision behind narrow ports.

const (
	w122CompactSweepExitedMessage    = "\u538b\u7f29\u65f6\u8fdb\u7a0b\u9000\u51fa\u4e86\uff0c\u6ca1\u6709\u538b\u5b8c"
	w122CompactSweepRestartedMessage = "\u538b\u7f29\u8fdb\u884c\u4e2d\u8fdb\u7a0b\u88ab\u91cd\u542f\uff0c\u538b\u7f29\u6ca1\u6709\u5b8c\u6210"
)

// W122CompactSweepDeps is the node surface the compaction sweep uses.
type W122CompactSweepDeps interface {
	RunningCompactionIDs() []string
	RunningCompactionStart(id string) (time.Time, bool)
	SweepProc(id string) *Process
	EndCompaction(id, failure string)
}

// W122CompactSweepCompactions ends running compaction records whose process
// is gone: it exited, or the node restarted under them. It also ends a running
// record whose registered process is alive but no longer compacting: an owner
// send that needed a process restart mid-compaction (#21579) stops the
// compacting process and registers a replacement that carries none of the
// compaction flags or generation, so without this the record stays running
// forever and the manager keeps the conversation's auto-compaction in flight.
//
// A flag-cleared live process is not always an orphan: the stream completion
// readers clear the compaction flags under p.mu and only afterwards call
// compactionEnded to move the record out of Running, so a sweep tick can land
// in that completion window (#21590 review P2). The process stamps
// compactionStartedAt with the record's StartedAt generation when a compaction
// starts; the sweep therefore only fails a flag-free live process when its
// generation does not match the running record (a replacement process has the
// zero generation). A live process that still carries compaction flags owns
// the compaction outright and is left alone.
func W122CompactSweepCompactions(d W122CompactSweepDeps) {
	for _, id := range d.RunningCompactionIDs() {
		recordStart, ok := d.RunningCompactionStart(id)
		if !ok {
			continue // the completion reader finalized it while the sweep was running
		}
		p := d.SweepProc(id)
		switch {
		case p == nil || !p.Alive():
			d.EndCompaction(id, w122CompactSweepExitedMessage)
		case p.CompactionInProgress():
			// The process still runs the compaction.
		case !recordStart.IsZero() && p.compactionIsOf(recordStart):
			// Same generation as the record: the completion reader cleared the
			// flags and is about to end the record.
		default:
			d.EndCompaction(id, w122CompactSweepRestartedMessage)
		}
	}
}

// W122CompactFinishRecord returns the terminal copy of a running compaction
// record: done without a failure, failed with it.
func W122CompactFinishRecord(c *proto.Compaction, now time.Time, failure string) *proto.Compaction {
	next := *c
	next.FinishedAt = &now
	next.State = proto.CompactionDone
	next.Error = ""
	if failure != "" {
		next.State = proto.CompactionFailed
		next.Error = failure
	}
	return &next
}

// W122CompactHealedRecord builds the done record for an overflow-only turn
// whose transcript was removed. It keeps the running record's start time when
// one existed.
func W122CompactHealedRecord(existing *proto.Compaction, now time.Time) *proto.Compaction {
	started := now
	if existing != nil && existing.State == proto.CompactionRunning && !existing.StartedAt.IsZero() {
		started = existing.StartedAt
	}
	return &proto.Compaction{State: proto.CompactionDone, StartedAt: started, FinishedAt: &now}
}
