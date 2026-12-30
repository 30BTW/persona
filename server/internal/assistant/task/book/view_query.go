package book

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
)

// PartOfParents returns id -> PartOf for hierarchy construction.
func PartOfParents(rows map[string]*Todo) map[string]string {
	out := make(map[string]string, len(rows))
	for id, row := range rows {
		if row != nil {
			out[id] = row.PartOf
		}
	}
	return out
}

// RunsOn reports whether any active binding uses machine.
func RunsOn(active map[[2]string]string, machine string) bool {
	for key := range active {
		if key[0] == machine {
			return true
		}
	}
	return false
}

// AroundIDs expands view heads through child/parent graph.
func AroundIDs(rows map[string]*Todo, children map[string]map[string]struct{}, heads map[string]bool) map[string]bool {
	return projection.RecheckRows(heads, children, func(id string) string {
		row := rows[id]
		if row != nil && row.PartOf != "" && rows[row.PartOf] != nil {
			return row.PartOf
		}
		return ""
	})
}

// AffectedByMachines expands the active run heads on machines through child/parent graph.
func AffectedByMachines(rows map[string]*Todo, children map[string]map[string]struct{}, active map[[2]string]string, machines map[string]bool) map[string]bool {
	heads := map[string]bool{}
	for key, id := range active {
		if machines[key[0]] {
			heads[id] = true
		}
	}
	return AroundIDs(rows, children, heads)
}

// DetailNeighborhood returns subtree/parent ids and copied rows for the tree projection.
func DetailNeighborhood(rows map[string]*Todo, children map[string]map[string]struct{}, id string, directions bool) (map[string]bool, []Todo) {
	row := rows[id]
	if row == nil {
		return nil, nil
	}
	ids := projection.StepSubtree(map[string]bool{id: true}, children)
	if row.PartOf != "" && rows[row.PartOf] != nil {
		ids[row.PartOf] = true
	}
	if !directions {
		return ids, nil
	}
	out := make([]Todo, 0, len(ids))
	for member := range ids {
		if memberRow := rows[member]; memberRow != nil {
			out = append(out, CopyTodo(memberRow))
		}
	}
	if !row.DirectionStored && row.DirectionID == "" {
		for sibling := range children[row.PartOf] {
			if !ids[sibling] {
				if siblingRow := rows[sibling]; siblingRow != nil {
					out = append(out, CopyTodo(siblingRow))
				}
			}
		}
	}
	return ids, out
}

// OpenTodoLike returns an open row with this title, kind, project and due date, at the same due time or both without one.
func OpenTodoLike(rows map[string]*Todo, title, kind, dueDate, project string, dueAt *time.Time) (Todo, bool) {
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Kind != kind || strings.TrimSpace(row.Title) != title ||
			row.DueDate != dueDate || row.Project != project ||
			(row.DueAt == nil) != (dueAt == nil) || row.DueAt != nil && !row.DueAt.Equal(*dueAt) {
			continue
		}
		return CopyTodo(row), true
	}
	return Todo{}, false
}

// ImageData returns copied image bytes and metadata from the bookless store.
func ImageData(rows map[string]*Todo, todoID, imageID string) (name, mime string, data []byte, ok bool) {
	row := rows[todoID]
	if row == nil {
		return "", "", nil, false
	}
	data = slices.Clone(row.ImageData[imageID])
	for _, image := range row.Images {
		if image.ID == imageID {
			name, mime = image.Name, image.Mime
			break
		}
	}
	return name, mime, data, true
}
