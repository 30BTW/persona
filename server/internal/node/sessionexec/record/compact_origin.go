//persona:layer library
package record

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// NewAutomaticCompact begins a pending attribution at the transcript end.
func NewAutomaticCompact(afterSeq int, history string) recordwire.AutomaticCompact {
	return recordwire.AutomaticCompact{AfterSeq: afterSeq, History: history}
}

// PendingAutomaticCompacts returns the records still waiting for a boundary.
func PendingAutomaticCompacts(records []recordwire.AutomaticCompact) bool {
	return slices.ContainsFunc(records, func(r recordwire.AutomaticCompact) bool { return r.Boundary == "" })
}

// DropPendingAutomaticCompacts removes the unresolved records after a failed
// or interrupted automatic compaction; a later manual boundary must never be
// claimed by it.
func DropPendingAutomaticCompacts(records []recordwire.AutomaticCompact) []recordwire.AutomaticCompact {
	return slices.DeleteFunc(slices.Clone(records), func(r recordwire.AutomaticCompact) bool { return r.Boundary == "" })
}

// BindAutomaticCompactBoundary marks the record matching afterSeq and history
// with the boundary id when the transcript scan reaches one. It returns the
// updated records and whether anything changed.
func BindAutomaticCompactBoundary(records []recordwire.AutomaticCompact, afterSeq int, history, boundary string) ([]recordwire.AutomaticCompact, bool) {
	if boundary == "" {
		return records, false
	}
	next := slices.Clone(records)
	changed := false
	for i := range next {
		if next[i].Boundary == "" && next[i].History == history && next[i].AfterSeq == afterSeq {
			next[i].Boundary = boundary
			changed = true
		}
	}
	return next, changed
}
