package records

import (
	"context"
	"sync"
	"time"
	"unsafe"

	"github.com/nwverse/persona/server/internal/db"
)

// TodoStateReader reads to-dos' states; the database does.
type TodoStateReader interface {
	ListTodoStates(ctx context.Context, ids []string) (map[string]db.TodoStateRow, error)
}

// todoStateChanges also tells which kept states still stand.
type todoStateChanges interface {
	ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (changed map[string]db.TodoStateRow, versions map[string]string, err error)
}

var _ todoStateChanges = (*db.DB)(nil)

// todoState is a state as it was read at version.
type todoState struct {
	version string
	row     db.TodoStateRow
}

// size is about how much memory the kept state takes: its fields, the times they point to and its texts.
func (s *todoState) size() int {
	r, l := &s.row.State, &s.row.Legacy
	n := int(unsafe.Sizeof(*s) + unsafe.Sizeof(keptRecord[todoState]{}) + 5*unsafe.Sizeof(time.Time{}))
	for _, text := range []string{s.version, s.row.SupervisionState, r.Lifecycle, r.CloseReason, r.ExecutionState, r.AskID,
		r.WaitActor, r.WaitSource, r.WaitReference, r.Wake, l.DoneBy, l.DoneReason, l.StartError} {
		n += len(text)
	}
	return n + len(s.row.SupervisionReview) + len(s.row.SupervisionWait) + len(s.row.LegacyAsk)
}

// States are the states of ids, as st.ListTodoStates answers them: a to-do that is not there is left out. Every call asks
// the database, which compares the version of each to-do with the one kept in the book's history and sends the states
// that changed; so a change shows at once, whoever made it, and what is kept only saves reading the review ledgers of
// the rest again. What does not fit is read each time. The map is the caller's; what its rows point to is shared and
// not to be changed.
func States[T any](ctx context.Context, mu *sync.RWMutex, history **TodoHistory[T], st TodoStateReader, ids []string) (map[string]db.TodoStateRow, error) {
	mu.RLock()
	h := *history
	mu.RUnlock()
	changes, ok := st.(todoStateChanges)
	if h == nil || !ok {
		return st.ListTodoStates(ctx, ids)
	}
	kept, _, read := h.states.take(ids)
	known := make(map[string]string, len(kept))
	for id, state := range kept {
		known[id] = state.version
	}
	changed, versions, err := changes.ListTodoStateChanges(ctx, ids, known)
	if err != nil {
		return nil, err
	}
	out := make(map[string]db.TodoStateRow, len(versions))
	keep, sizes := map[string]*todoState{}, map[string]int{}
	for id, version := range versions {
		row, isNew := changed[id]
		if !isNew {
			out[id] = kept[id].row
			continue
		}
		out[id] = row
		h.states.drop(id)
		if version != "" {
			keep[id] = &todoState{version, row}
			sizes[id] = keep[id].size()
		}
	}
	for id := range kept {
		if _, there := versions[id]; !there {
			h.states.drop(id)
		}
	}
	h.states.admit(keep, sizes, read)
	return out, nil
}
