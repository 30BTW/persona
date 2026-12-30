//persona:layer library
package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// FinishCompaction returns the terminal copy of a running compaction record: done without a failure,
// failed with it. It copies the record so the stored pointer is replaced only by the caller's write.
func FinishCompaction(c *proto.Compaction, now time.Time, failure string) *proto.Compaction {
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

// HealedCompaction builds the done record for an overflow-only turn whose transcript was
// removed. It keeps the running record's start time when one existed.
func HealedCompaction(existing *proto.Compaction, now time.Time) *proto.Compaction {
	started := now
	if existing != nil && existing.State == proto.CompactionRunning && !existing.StartedAt.IsZero() {
		started = existing.StartedAt
	}
	return &proto.Compaction{State: proto.CompactionDone, StartedAt: started, FinishedAt: &now}
}
