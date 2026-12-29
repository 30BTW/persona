package sessioncache

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/wireids"
	"golang.org/x/sync/singleflight"
)

// ExactLookup belongs to one machine. Only the manager read is shared across callers.
type ExactLookup struct {
	reads singleflight.Group
	mu    sync.Mutex
	next  time.Time
}

type exactSource struct {
	Recent   *RecentStarts
	Archived func() (proto.Session, bool)
	Deleted  func() bool
	Hidden   func(proto.Session) bool
	Listed   func() bool
	Told     func(proto.Session) proto.Session
	Caller   buswire.Caller
	Notify   func(context.Context, string, string, any) error
}

// ExactSource supplies the current machine state and the caller's visibility rules.
type ExactSource = exactSource

const lookupTimeout = 3 * time.Second

// Resolve tries local rows first. An offline or older manager leaves a miss unchanged.
func (e *ExactLookup) Resolve(ctx context.Context, opts sessionlist.Options, mid, owner, sid string, src ExactSource) (any, bool) {
	if opts.Machine == "" || mid == "" || sid == "" || (opts.Manager != "" && opts.Manager != owner) {
		return nil, false
	}
	hidden := func(row proto.Session) bool { return src.Deleted() || src.Hidden(row) }
	if v, ok := src.Recent.ResolveExact(opts, mid, owner, sid, time.Now(), hidden, src.Listed, src.Told); ok {
		return v, true
	}
	if row, ok := src.Archived(); ok {
		if v, ok := resolveExactRow(opts, mid, owner, src.Told(row), true); ok {
			return v, true
		}
	}
	if owner == "" || ctx.Err() != nil || src.Deleted() {
		return nil, false
	}
	// Closing one request must not cancel the read for the other waiters.
	reply := e.reads.DoChan(sessionlist.ListID(owner, sid), func() (any, error) {
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), lookupTimeout)
		defer cancel()
		return buswire.Call(call, src.Caller, assistantwire.FleetSessionLookupMethod, assistantwire.FleetSessionLookupParams{
			MachineID: wireids.MachineID(mid), SessionID: wireids.SessionID(sid),
		})
	})
	select {
	case <-ctx.Done():
		return nil, false
	case result := <-reply:
		if result.Err != nil || ctx.Err() != nil {
			return nil, false
		}
		res := result.Val.(assistantwire.FleetSessionLookupResult)
		if !res.Found || res.Session == nil {
			return nil, false
		}
		row := *res.Session
		if row.SessionID != sid || (row.MachineID != "" && row.MachineID != mid) || row.IsDeleted() || hidden(row) {
			return nil, false
		}
		archived := res.Archived || (row.Archived && !row.Assistant)
		v, ok := resolveExactRow(opts, mid, owner, src.Told(row), archived)
		if ok && !archived && !src.Listed() {
			e.resync(mid, owner, src.Notify)
		}
		return v, ok
	}
}

func resolveExactRow(opts sessionlist.Options, mid, owner string, row proto.Session, archived bool) (any, bool) {
	if archived {
		return ResolveArchivedExact(opts, mid, owner, row.SessionID, row, true)
	}
	item, ok := ExactListItem(mid, owner, row)
	if !ok || !opts.MatchesExact(item, owner) {
		return nil, false
	}
	if opts.Summary {
		return item.Summary, true
	}
	return item.Full, true
}

func (e *ExactLookup) resync(mid, owner string, notify func(context.Context, string, string, any) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	if now.Before(e.next) {
		return
	}
	e.next = now.Add(5 * time.Second)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
		defer cancel()
		_ = notify(ctx, owner, assistantwire.EventFleetSessionsResync, assistantwire.FleetSessionsResync{MachineID: wireids.MachineID(mid)})
	}()
}
