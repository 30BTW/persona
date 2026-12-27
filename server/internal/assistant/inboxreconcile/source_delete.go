package inboxreconcile

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/db"
)

// InboxStore is the durable Inbox, including completed items older than the
// manager's in-memory book. A store without this port keeps the Inbox in memory.
type InboxStore interface {
	PutInboxItem(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error
	// InboxItems hands each open or recently completed item to each callback.
	InboxItems(ctx context.Context, doneSince time.Time, each func(raw []byte) error) error
	StoredInboxSources(ctx context.Context) ([]string, error)
	StoredInboxSourceLabels(ctx context.Context) ([]db.InboxSourceLabel, error)
	DoneInboxItems(ctx context.Context, q db.InboxDoneQuery) ([]db.InboxRow, error)
	DoneInboxDays(ctx context.Context, zone string, connectors bool) ([]db.InboxDay, error)
	DoneInboxItemsByID(ctx context.Context, ids []string) ([][]byte, error)
	PurgeInboxItems(ctx context.Context, doneBefore time.Time) (int64, error)
	DeleteInboxSource(ctx context.Context, source string, ids []string) ([]string, error)
}

// ReadAllowed fails closed while the durable Inbox cleanup is unfinished.
func ReadAllowed(ctx context.Context, raw any) bool {
	st := memorypurge.StoreOf(raw)
	if st == nil {
		return true
	}
	l, err := memorypurge.Load(ctx, st)
	return err == nil && !memorypurge.InboxBlocked(l)
}

// EnsureLoaded publishes readiness only after the persisted rows and the
// extension-rule snapshot have both been read. A failed load can be retried.
func EnsureLoaded(loaded *atomic.Bool, mu *sync.Mutex, load func() bool, publish func()) bool {
	if loaded.Load() {
		return true
	}
	mu.Lock()
	defer mu.Unlock()
	if loaded.Load() {
		return true
	}
	if !load() {
		return false
	}
	loaded.Store(true)
	publish()
	return true
}

// DeleteSource persists deletion before the manager drops its in-memory rows.
// Count each removed ID once, including rows kept only in the database.
func DeleteSource(ctx context.Context, store InboxStore, source string, ids []string) (int, error) {
	gone := map[string]bool{}
	for _, id := range ids {
		gone[id] = true
	}
	if store != nil {
		deleted, err := store.DeleteInboxSource(ctx, source, ids)
		if err != nil {
			return 0, err
		}
		for _, id := range deleted {
			gone[id] = true
		}
	}
	return len(gone), nil
}
