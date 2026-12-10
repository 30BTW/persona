// Package fleetinventory reads and projects the logical conversation index and computes session folds for the fleet.
//
//persona:layer application
package fleetinventory

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const readTimeout = 2 * time.Second

// MaxStale bridges brief database outages across several fleet ticks while bounding
// how long a list can reflect an old logical-to-physical mapping.
const MaxStale = time.Minute

// Index is the serialized read cache for one fleet's logical conversation index.
// Its zero value is ready for use. Returned rows and indexes are read-only snapshots.
type Index struct {
	mu          sync.Mutex
	at          time.Time // last successful read, even when invalidated
	invalidated bool
	soft        bool // revision/list activity only: a coalesced reader may use the TTL snapshot
	readFailed  bool
	rows        []db.LogicalConversation
	index       map[[2]string]*db.LogicalConversation
	timeout     time.Duration // a read's bound (zero: readTimeout); SetReadTimeout
}

// SetReadTimeout bounds the reads from now on by d instead of readTimeout, for a test whose foreground pool is held
// and whose subject is not how long this read waits for it.
func (b *Index) SetReadTimeout(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.timeout = d
}

// Read uses the fresh cache or loads from the store. Display callers can use the
// last successful read on error before MaxStale. Other callers get the load error.
func (b *Index) Read(useLastGood bool, load func(context.Context) ([]db.LogicalConversation, error), logf func(string, ...any)) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return b.read(useLastGood, true, load, logf)
}

// ReadCoalesced is Read for high-frequency list/activity notifications. A soft invalidation may keep using the
// snapshot until its normal one-second TTL; a structural invalidation always forces a load, so routing, deletion,
// space and segment-switch decisions never wait behind the coalescing window.
func (b *Index) ReadCoalesced(useLastGood bool, load func(context.Context) ([]db.LogicalConversation, error), logf func(string, ...any)) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return b.read(useLastGood, false, load, logf)
}

func (b *Index) read(useLastGood, flushSoft bool, load func(context.Context) ([]db.LogicalConversation, error), logf func(string, ...any)) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.index != nil && time.Since(b.at) < time.Second && (!b.invalidated || !flushSoft && b.soft) {
		return b.rows, b.index, nil
	}
	// With no pool role on its context, this read borrows from the foreground pool.
	ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(b.timeout, readTimeout))
	defer cancel()
	started := time.Now()
	rows, err := load(ctx)
	if err != nil {
		finished := time.Now()
		deadlineExceeded := ctx.Err() == context.DeadlineExceeded
		age := finished.Sub(b.at)
		showLastGood := useLastGood && b.index != nil && age < MaxStale
		if !b.readFailed {
			b.readFailed = true
			if logf != nil {
				fallback := "no index to show"
				if showLastGood {
					fallback = "showing the last index read " + age.Round(time.Millisecond).String() + " ago"
				}
				logf("logical conversation index read failed after %s (deadline: %t): %v; %s",
					finished.Sub(started).Round(time.Millisecond), deadlineExceeded, err, fallback)
			}
		}
		if showLastGood {
			return b.rows, b.index, nil
		}
		return nil, nil, err
	}
	if b.readFailed {
		b.readFailed = false
		if logf != nil {
			logf("logical conversation index reads recovered")
		}
	}
	index := map[[2]string]*db.LogicalConversation{}
	for i := range rows {
		c := &rows[i]
		index[[2]string{c.MachineID, c.SessionID}] = c
		for _, seg := range c.Segments {
			index[[2]string{seg.MachineID, seg.SessionID}] = c
		}
	}
	b.rows, b.index, b.at = rows, index, time.Now()
	b.invalidated, b.soft = false, false
	return rows, index, nil
}

// Invalidate forces the next ordinary Read to reload. Structural changes use it.
func (b *Index) Invalidate() {
	b.mu.Lock()
	b.invalidated, b.soft = true, false
	b.mu.Unlock()
}

// InvalidateCoalesced marks a high-frequency revision/list notification. Coalesced readers keep using a fresh
// snapshot until the TTL, while ordinary readers and any later structural invalidation retain their freshness
// guarantees.
func (b *Index) InvalidateCoalesced() {
	b.mu.Lock()
	if !b.invalidated {
		b.invalidated, b.soft = true, true
	}
	b.mu.Unlock()
}

// ApplyRevisions folds observed revision numbers into the current snapshot without invalidating its structure.
// roots is keyed by logical machine and session and carries the authoritative post-observe root revision; physical
// is keyed by session on physicalMachine and carries source-segment revisions. The update is copy-on-write: snapshots
// already returned to readers stay immutable. Unknown roots or segments are left for the next full read.
func (b *Index) ApplyRevisions(physicalMachine string, physical map[string]int64, roots map[string]map[string]int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.index == nil || len(b.rows) == 0 {
		return
	}
	rowAt := make(map[[2]string]int, len(b.rows))
	for i := range b.rows {
		rowAt[[2]string{b.rows[i].MachineID, b.rows[i].SessionID}] = i
	}
	rows := slices.Clone(b.rows)
	cloned := map[int]bool{}
	ensure := func(rootKey [2]string) *db.LogicalConversation {
		i, ok := rowAt[rootKey]
		if !ok {
			return nil
		}
		if !cloned[i] {
			rows[i].Segments = slices.Clone(rows[i].Segments)
			cloned[i] = true
		}
		return &rows[i]
	}
	changed := false
	for rootMachine, sessions := range roots {
		for rootSession, revision := range sessions {
			if c := ensure([2]string{rootMachine, rootSession}); c != nil && revision > c.Revision {
				c.Revision = revision
				changed = true
			}
		}
	}
	for session, revision := range physical {
		old := b.index[[2]string{physicalMachine, session}]
		if old == nil {
			continue
		}
		c := ensure([2]string{old.MachineID, old.SessionID})
		if c == nil {
			continue
		}
		for i := range c.Segments {
			seg := &c.Segments[i]
			if seg.MachineID == physicalMachine && seg.SessionID == session && revision > seg.SourceRevision {
				seg.SourceRevision = revision
				changed = true
			}
		}
	}
	if !changed {
		return
	}
	index := map[[2]string]*db.LogicalConversation{}
	for i := range rows {
		c := &rows[i]
		index[[2]string{c.MachineID, c.SessionID}] = c
		for _, seg := range c.Segments {
			index[[2]string{seg.MachineID, seg.SessionID}] = c
		}
	}
	b.rows, b.index = rows, index
}

// Cached returns the last successful snapshot without I/O or an age check.
func (b *Index) Cached() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rows, b.index
}
