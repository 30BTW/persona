package book

import (
	"slices"
	"strings"
)

// MergeTrainRows returns open rows with PR observations.
func MergeTrainRows(rows map[string]*Todo) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && !row.Cancelled() &&
			(row.PRStatus != nil || len(row.OtherPRs) > 0) {
			out = append(out, CopyTodo(row))
		}
	}
	return out
}

// JourneyNeighbors returns graph neighbors referenced by or pointing to row.
func JourneyNeighbors(rows map[string]*Todo, current Todo) []Todo {
	ids := map[string]bool{}
	for _, id := range append(slices.Clone(current.After), current.PartOf, current.SplitFrom, current.MergedInto) {
		if id != "" {
			ids[id] = true
		}
	}
	for id, other := range rows {
		if other == nil || id == current.ID {
			continue
		}
		if other.PartOf == current.ID || other.SplitFrom == current.ID ||
			other.MergedInto == current.ID || slices.Contains(other.After, current.ID) {
			ids[id] = true
		}
	}
	out := make([]Todo, 0, len(ids))
	for id := range ids {
		if neighbor := rows[id]; neighbor != nil {
			out = append(out, CopyTodo(neighbor))
		}
	}
	slices.SortFunc(out, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
	return out
}
