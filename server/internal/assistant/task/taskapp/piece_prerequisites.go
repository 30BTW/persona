package taskapp

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/db"
)

// SavedPrerequisites are what pieces of requests are saved to wait for, by piece. The nil map has none read.
type SavedPrerequisites map[string][]db.TodoBlockerRow

// ReadPrerequisites reads the saved prerequisites of the pieces among n to-dos in one statement; at names each to-do and
// says whether it is one. After a failed read none is read: Of then reads each piece's, and answers its failure, alone.
func ReadPrerequisites(ctx context.Context, st interface {
	ListTodoReadinessBlockers(ctx context.Context, todoIDs []string) ([]db.TodoBlockerRow, error)
}, n int, at func(i int) (id string, piece bool)) SavedPrerequisites {
	var pieces []string
	for i := range n {
		if id, piece := at(i); piece {
			pieces = append(pieces, id)
		}
	}
	if st == nil || len(pieces) == 0 {
		return nil
	}
	rows, err := st.ListTodoReadinessBlockers(ctx, pieces)
	if err != nil {
		return nil
	}
	saved := make(SavedPrerequisites, len(pieces))
	for _, id := range pieces {
		saved[id] = nil // it may wait for nothing
	}
	for _, row := range rows {
		saved[row.TodoID] = append(saved[row.TodoID], row)
	}
	return saved
}

// Of is what piece is saved to wait for, in any state, oldest first; it is read from st when it was not read before.
func (p SavedPrerequisites) Of(ctx context.Context, st interface {
	ListTodoBlockersByTodo(ctx context.Context, todoID string) ([]db.TodoBlockerRow, error)
}, piece string) ([]db.TodoBlockerRow, error) {
	if rows, read := p[piece]; read {
		return rows, nil
	}
	return st.ListTodoBlockersByTodo(ctx, piece)
}

func inAfter(edge db.TodoBlockerRow) bool {
	return edge.LegacyAfter && edge.State != db.TodoBlockerStateCancelled
}

// IndexPrerequisites keeps active waits for display and the prerequisites PATCH
// replaces in database order. Satisfied prerequisites remain editable.
func IndexPrerequisites(rows []db.TodoBlockerRow) (active map[string][]db.TodoBlockerRow, after map[string][]string) {
	active = make(map[string][]db.TodoBlockerRow)
	after = make(map[string][]string)
	for _, edge := range rows {
		if edge.State == db.TodoBlockerStateActive {
			active[edge.TodoID] = append(active[edge.TodoID], edge)
		}
		if inAfter(edge) {
			after[edge.TodoID] = append(after[edge.TodoID], edge.TargetRef)
		}
	}
	return active, after
}

// ReviewedPrerequisites are the to-dos that rows say to wait for in the older way (after), but for the cancelled ones. A
// saved approval still requires the prerequisites that were reviewed with it (after): changed has the first of them that
// rows no longer name, nil for none. Edits invalidate that approval without rebuilding a row from the plan.
func ReviewedPrerequisites(after []string, rows []db.TodoBlockerRow) (ids, changed []string) {
	for _, edge := range rows {
		if inAfter(edge) {
			ids = append(ids, edge.TargetRef)
		}
	}
	if i := slices.IndexFunc(after, func(id string) bool { return !slices.Contains(ids, id) }); i >= 0 {
		return ids, []string{after[i]}
	}
	return ids, nil
}
