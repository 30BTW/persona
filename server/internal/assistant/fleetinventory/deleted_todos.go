package fleetinventory

import (
	"context"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/db"
)

// DeletedTodos are what the ids of deleted to-dos still say, as the store keeps it (db.DeletedTodos): which were requests whose pieces
// wait for accepted results, and which the extensions are not to be told of. The zero value knows of none.
type DeletedTodos struct {
	mu   sync.RWMutex
	kept map[string]bool
}

// Load reads them from store; one that keeps none leaves them as they are.
func (t *DeletedTodos) Load(ctx context.Context, store any) error {
	keeps, ok := store.(interface {
		DeletedTodos(context.Context) (map[string]bool, error)
	})
	if !ok {
		return nil
	}
	kept, err := keeps.DeletedTodos(ctx)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.kept = kept
	return nil
}

// Deleted notes that to-do id was deleted, a request with pieces that wait for accepted results or not: as the store does, the
// extensions are not told of it until Told.
func (t *DeletedTodos) Deleted(id string, gate bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.kept == nil {
		t.kept = map[string]bool{}
	}
	t.kept[db.UntoldTodo(id)] = true
	if gate {
		t.kept[id] = true
	}
}

// Told has the extensions told of the deleted to-dos ids, which they were shown.
func (t *DeletedTodos) Told(ctx context.Context, store any, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if keeps, ok := store.(interface {
		TellDeletedTodos(context.Context, []string) error
	}); ok {
		if err := keeps.TellDeletedTodos(ctx, ids); err != nil {
			return err
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, id := range ids {
		delete(t.kept, db.UntoldTodo(id))
	}
	return nil
}

// Gate reports whether the deleted to-do id was a request with pieces that wait for accepted results.
func (t *DeletedTodos) Gate(id string) bool { return t.keeps(id) }

// Untold reports whether id is of a deleted to-do the extensions are not to be told of.
func (t *DeletedTodos) Untold(id string) bool { return t.keeps(db.UntoldTodo(id)) }

// Unnamed puts those the extensions are not to be told of into titles, the titles of to-dos by id, with none.
func (t *DeletedTodos) Unnamed(titles map[string]string) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for row := range t.kept {
		if id, untold := strings.CutPrefix(row, db.UntoldTodo("")); untold {
			if _, kept := titles[id]; !kept {
				titles[id] = ""
			}
		}
	}
}

func (t *DeletedTodos) keeps(row string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.kept[row]
}
