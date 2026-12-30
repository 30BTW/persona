package records

import (
	"context"
	"strconv"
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

// todoStateSourceVersion exposes the committed monotonic todo_list_seq covering every table
// that ListTodoStateChanges reads (todos, todo_supervision, todo_repository_sets, and
// assistant.acceptance settings).
type todoStateSourceVersion interface {
	TodoListSourceVersion(ctx context.Context) (string, error)
}

var (
	_ todoStateChanges       = (*db.DB)(nil)
	_ todoStateSourceVersion = (*db.DB)(nil)
)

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

const (
	maxSeqAbsentTracked   = 8192
	maxSeqVolatileTracked = 256
)

type todoStateSeqTracker struct {
	mu            sync.RWMutex
	seq           string
	seqNum        int64
	valid         map[string]bool
	absent        map[string]bool
	volatile      map[string]db.TodoStateRow
	volatileBytes int
}

func parseSourceSeq(seq string) (int64, bool) {
	if seq == "" || seq == "0" {
		return 0, false
	}
	n, err := strconv.ParseInt(seq, 10, 64)
	return n, err == nil && n > 0
}

func (t *todoStateSeqTracker) tryFastRead(seq string, seqNum int64, ids []string, cache *historyCache[todoState]) (map[string]db.TodoStateRow, bool) {
	t.mu.RLock()
	if t.seq != seq {
		movedBack := seqNum < t.seqNum
		t.mu.RUnlock()
		if movedBack {
			t.mu.Lock()
			if seqNum < t.seqNum {
				t.seq = ""
				t.valid = nil
				t.absent = nil
				t.volatile = nil
				t.volatileBytes = 0
			}
			t.mu.Unlock()
		}
		return nil, false
	}
	needCached := make([]string, 0, len(ids))
	out := make(map[string]db.TodoStateRow, len(ids))
	for _, id := range ids {
		if t.valid[id] {
			needCached = append(needCached, id)
			continue
		}
		if row, ok := t.volatile[id]; ok {
			out[id] = row
			continue
		}
		if t.absent[id] {
			continue
		}
		t.mu.RUnlock()
		return nil, false
	}
	t.mu.RUnlock()

	if len(needCached) > 0 {
		kept, missing, _ := cache.take(needCached)
		if len(missing) > 0 {
			return nil, false
		}
		t.mu.RLock()
		stillSame := t.seq == seq
		t.mu.RUnlock()
		if !stillSame {
			return nil, false
		}
		for id, st := range kept {
			out[id] = st.row
		}
	}
	return out, true
}

func (t *todoStateSeqTracker) record(seq string, seqNum int64, ids []string, versions map[string]string, out map[string]db.TodoStateRow) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if seqNum < t.seqNum {
		// Invalidate prior generation on backward sequence movement (e.g., Postgres crash
		// losing async commits) and avoid binding this potentially older response so a later
		// return to the same sequence number cannot serve pre-crash rows or absent entries.
		t.seq = ""
		t.seqNum = seqNum
		t.valid = nil
		t.absent = nil
		t.volatile = nil
		t.volatileBytes = 0
		return
	}
	if seqNum > t.seqNum || t.seq != seq {
		t.seq = seq
		t.seqNum = seqNum
		t.valid = make(map[string]bool, len(versions))
		t.absent = nil
		t.volatile = nil
		t.volatileBytes = 0
	}
	for _, id := range ids {
		version, exists := versions[id]
		if !exists {
			if t.absent == nil {
				t.absent = make(map[string]bool)
			}
			if len(t.absent) < maxSeqAbsentTracked {
				t.absent[id] = true
			}
			continue
		}
		if version != "" {
			if t.valid == nil {
				t.valid = make(map[string]bool, len(versions))
			}
			t.valid[id] = true
			continue
		}
		row, ok := out[id]
		if !ok {
			continue
		}
		if t.volatile == nil {
			t.volatile = make(map[string]db.TodoStateRow)
		}
		if _, already := t.volatile[id]; !already {
			sz := (&todoState{row: row}).size()
			if len(t.volatile) < maxSeqVolatileTracked && t.volatileBytes+sz <= briefHistoryBytes {
				t.volatile[id] = row
				t.volatileBytes += sz
			}
		}
	}
}

// States are the states of ids, as st.ListTodoStates answers them: a to-do that is not there is left out. Every call asks
// the database, which compares the version of each to-do with the one kept in the book's history and sends the states
// that changed; so a change shows at once, whoever made it, and what is kept only saves reading the review ledgers of
// the rest again. When the store exposes TodoListSourceVersion (a single-row PK lookup maintained by deferred triggers
// across every table ListTodoStateChanges reads), an unchanged committed sequence serves fully-covered calls without
// rescanning the state tables. What does not fit is read each time. The map is the caller's; what its rows point to is
// shared and not to be changed.
func States[T any](ctx context.Context, mu *sync.RWMutex, history **TodoHistory[T], st TodoStateReader, ids []string) (map[string]db.TodoStateRow, error) {
	mu.RLock()
	h := *history
	mu.RUnlock()
	changes, ok := st.(todoStateChanges)
	if h == nil || !ok {
		return st.ListTodoStates(ctx, ids)
	}
	var seq string
	var seqNum int64
	var hasSeq bool
	if verStore, ok := st.(todoStateSourceVersion); ok {
		var err error
		seq, err = verStore.TodoListSourceVersion(ctx)
		if err != nil {
			return nil, err
		}
		seqNum, hasSeq = parseSourceSeq(seq)
		if hasSeq {
			if out, hit := h.statesSeq.tryFastRead(seq, seqNum, ids, &h.states); hit {
				return out, nil
			}
		}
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
	if hasSeq {
		h.statesSeq.record(seq, seqNum, ids, versions, out)
	}
	return out, nil
}
