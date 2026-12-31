package sessioncache

import (
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/wireids"
)

// indexState is the paginated runtime list's opt-in book: the transport index plus which machines have an indexed
// pass, which passed rows were not byte-aligned for reuse, and the cross-machine fold references.
//
// Concurrency invariant: the hub's sessionsMu serializes Init/Enable/BeginPass/FinishPass/DropMachine/MachineIDs and
// every cross-fold transition, including ReindexCrossDependents' recursion guard. Init's callback performs the first
// machine indexing while that same mutex is held by the caller. TransportIndex has its own lock: ReplaceOwned,
// RemoveSource and Changed run under sessionsMu, while Query, Revision and Items may run concurrently from HTTP
// readers and take the index lock. The zero value is disabled: BeginPass reports ready=false and legacy pushes pay no
// indexing cost.
type indexState struct {
	once         sync.Once
	index        sessionlist.Index
	told         sessionlist.Index // the rows as extensions read them (Told)
	toldOn       bool
	machines     map[string]bool
	unaligned    map[string]bool
	crossFold    CrossFoldBook
	recentStarts RecentStarts
	legacy       LegacyListCache
}

// Legacy returns the bounded versioned-ETag and pre-compressed gzip cache for unpaged GET /api/v1/sessions.
// It has its own lock and may be used concurrently with or without sessionsMu.
func (s *IndexState) Legacy() *LegacyListCache { return &s.legacy }

// RecentStarts returns the short-lived exact-lookup fallback book for newly started sessions.
// It has its own lock and may be accessed concurrently with or without sessionsMu.
func (s *IndexState) RecentStarts() *RecentStarts { return &s.recentStarts }

// IndexState is the exported alias the hub's Hub field names.
type IndexState = indexState

// Init runs initialize once, for the first paginated reader. The caller holds sessionsMu across initialize.
func (s *IndexState) Init(initialize func()) { s.once.Do(initialize) }

// TransportIndex is the lock-protected row index itself. Readers may query it without sessionsMu; writes from a
// session pass still run under sessionsMu to preserve push ordering.
func (s *IndexState) TransportIndex() *sessionlist.Index { return &s.index }

// Enabled reports whether a paginated reader initialized the index. Caller holds sessionsMu.
func (s *IndexState) Enabled() bool { return s.machines != nil }

// Enable marks the index live. The first paginated reader uses Reset instead; tests and early opt-in use Enable.
// Caller holds sessionsMu.
func (s *IndexState) Enable() {
	if s.machines == nil {
		s.machines = map[string]bool{}
	}
}

// Reset starts the first indexed fleet pass with no stale machine entry, as the original one-time initialization
// did. Caller holds sessionsMu.
func (s *IndexState) Reset() { s.machines = map[string]bool{} }

// BeginPass reports whether the index is live for mid and whether encoded rows may be reused. A machine whose last
// pass was not aligned never reuses indexed payloads until an aligned pass succeeds. Caller holds sessionsMu.
func (s *IndexState) BeginPass(mid string) (reuse, ready bool) {
	if s.machines == nil {
		return false, false
	}
	return !s.unaligned[mid], true
}

// FinishPass records both the alignment result and the current pass. Tests use it; the hub's write path calls
// NoteAlignment, ReplaceOwned and MarkIndexed in that historical order. Caller holds sessionsMu.
func (s *IndexState) FinishPass(mid string, aligned bool) {
	s.NoteAlignment(mid, aligned)
	s.MarkIndexed(mid)
}

// NoteAlignment records whether mid's encoded rows aligned with their own ids. It runs before the index replacement,
// as the original pass did. Caller holds sessionsMu.
func (s *IndexState) NoteAlignment(mid string, aligned bool) {
	if aligned {
		delete(s.unaligned, mid)
		return
	}
	if s.unaligned == nil {
		s.unaligned = map[string]bool{}
	}
	s.unaligned[mid] = true
}

// MarkIndexed records that mid has a current indexed pass. It runs after the index replacement. Caller holds
// sessionsMu.
func (s *IndexState) MarkIndexed(mid string) {
	if s.machines == nil {
		s.machines = map[string]bool{}
	}
	s.machines[mid] = true
}

// ArchivedTold takes what came with mid's archived rows: rows, those that are new or changed, and withheld, the sessions the manager gives
// nobody a row of, nil for those told before. What is kept here of one apart from the machine's lists goes: a start's answer, and the
// pages still to come of a list or a search that has it. It may be called without sessionsMu.
func (s *IndexState) ArchivedTold(mid string, rows []proto.Session, withheld *[]wireids.SessionID) {
	s.recentStarts.ReconcileListed(mid, rows)
	if withheld == nil {
		return
	}
	s.recentStarts.Withhold(mid, *withheld)
	ids := make([]string, len(*withheld))
	for i, id := range *withheld {
		ids[i] = sessionlist.ListID(mid, id.String())
	}
	s.index.Withhold(mid, ids)
	s.told.Withhold(mid, ids)
}

// Indexed reports whether mid has an indexed pass. Caller holds sessionsMu.
func (s *IndexState) Indexed(mid string) bool { return s.machines[mid] }

// MachineIDs returns the machines with an indexed pass. Caller holds sessionsMu; the order is map order and callers
// must not depend on it.
func (s *IndexState) MachineIDs() []string {
	ids := make([]string, 0, len(s.machines))
	for mid := range s.machines {
		ids = append(ids, mid)
	}
	return ids
}

// DropMachine removes mid's index source and pass/alignment book. Cross-fold reconciliation stays with the hub so it
// can re-index dependents before forgetting the parent. Caller holds sessionsMu.
func (s *IndexState) DropMachine(mid string) {
	s.index.RemoveSource(mid)
	s.told.RemoveSource(mid)
	s.legacy.InvalidateMachine(mid)
	delete(s.machines, mid)
	delete(s.unaligned, mid)
	s.index.Withhold(mid, nil)
	s.told.Withhold(mid, nil)
	s.recentStarts.Withhold(mid, nil)
}

// UpdateCrossFold reconciles childMid's parent references after one indexed pass. Caller holds sessionsMu.
func (s *IndexState) UpdateCrossFold(childMid string, parentMachines map[string]bool) {
	s.crossFold.Update(childMid, parentMachines)
}

// HasCrossFolds reports whether any child currently references a parent machine across machine boundaries.
// Caller holds sessionsMu.
func (s *IndexState) HasCrossFolds() bool { return len(s.crossFold.Parents()) > 0 }

// RemoveCrossFold drops every reference involving a disappeared machine after the hub re-indexed its dependents.
// Caller holds sessionsMu.
func (s *IndexState) RemoveCrossFold(mid string) { s.crossFold.RemoveMachine(mid) }

// ReindexCrossDependents refreshes the indexed machines whose rows fold under parentMid. reindex performs one
// machine's full kept-row pass. Its nested call back into this method is ignored while the outer reconciliation is
// running, preventing unbounded recursion. Caller holds sessionsMu.
func (s *IndexState) ReindexCrossDependents(parentMid string, reindex func(childMid string)) {
	if s.crossFold.Reindexing {
		return
	}
	mids := s.crossFold.Dependents(parentMid, s.Indexed)
	if len(mids) == 0 {
		return
	}
	s.crossFold.Reindexing = true
	defer func() { s.crossFold.Reindexing = false }()
	for _, childMid := range mids {
		reindex(childMid)
	}
}
