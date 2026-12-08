// Package fleetinventory reads and projects the logical conversation index and computes session folds for the fleet.
//
//persona:layer application
package fleetinventory

import (
	"cmp"
	"context"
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
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.index != nil && !b.invalidated && time.Since(b.at) < time.Second {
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
	b.invalidated = false
	return rows, index, nil
}

// Invalidate forces a new read while preserving the age of the last successful snapshot.
func (b *Index) Invalidate() {
	b.mu.Lock()
	b.invalidated = true
	b.mu.Unlock()
}

// Cached returns the last successful snapshot without I/O or an age check.
func (b *Index) Cached() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rows, b.index
}
