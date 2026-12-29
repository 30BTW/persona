package todolist

import (
	"context"
	"sort"
	"time"
)

// OrderAgents filters dismissed agents and orders active agents by LinkedAt descending
// followed by released agents by ReleasedAt descending.
func OrderAgents[A any](agents []A, dismissed func(A) bool, linkedAt func(A) time.Time, releasedAt func(A) *time.Time) []A {
	out, _ := OrderAgentsWithDismissed(agents, dismissed, linkedAt, releasedAt)
	return out
}

// OrderAgentsWithDismissed behaves like OrderAgents and also reports whether any
// dismissed agent row was filtered out.
func OrderAgentsWithDismissed[A any](agents []A, dismissed func(A) bool, linkedAt func(A) time.Time, releasedAt func(A) *time.Time) ([]A, bool) {
	out := make([]A, 0, len(agents))
	if len(agents) == 0 {
		return out, false
	}
	var curr, past []A
	hadDismissed := false
	for _, a := range agents {
		if dismissed(a) {
			hadDismissed = true
			continue
		}
		if releasedAt(a) == nil {
			curr = append(curr, a)
		} else {
			past = append(past, a)
		}
	}
	if len(curr) > 1 {
		sort.Slice(curr, func(i, j int) bool {
			return linkedAt(curr[i]).After(linkedAt(curr[j]))
		})
	}
	if len(past) > 1 {
		sort.Slice(past, func(i, j int) bool {
			ri, rj := releasedAt(past[i]), releasedAt(past[j])
			if ri != nil && rj != nil {
				return ri.After(*rj)
			}
			return false
		})
	}
	out = append(out, curr...)
	out = append(out, past...)
	return out, hadDismissed
}

// LookupDismissedAgents reports, for each row in rows, whether its backing record has
// any dismissed agent row. Only rows that need fallback history (needRow returns true)
// invoke lookup, so completed rows and rows with active agents incur zero extra work.
func LookupDismissedAgents[R any](rows []R, idOf func(R) string, hasFlag, needRow func(R) bool, lookup func(id string) bool) []bool {
	out := make([]bool, len(rows))
	for i, r := range rows {
		if hasFlag(r) || (needRow == nil || needRow(r)) && lookup(idOf(r)) {
			out[i] = true
		}
	}
	return out
}

// StartTodoWork records work resuming on id, preferring agent-bound membership verification
// when the store supports StartTodoWorkForAgent and a source machine/session is known.
func StartTodoWork(ctx context.Context, store any, id, machineID, sessionID string, canonical func(string) string) error {
	if machineID != "" && sessionID != "" {
		if canonical != nil {
			machineID = canonical(machineID)
		}
		if st, ok := store.(interface {
			StartTodoWorkForAgent(context.Context, string, string, string) error
		}); ok {
			return st.StartTodoWorkForAgent(ctx, id, machineID, sessionID)
		}
	}
	if st, ok := store.(interface {
		StartTodoWork(context.Context, string) error
	}); ok {
		return st.StartTodoWork(ctx, id)
	}
	return nil
}
