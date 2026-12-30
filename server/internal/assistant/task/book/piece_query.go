package book

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
)

// ErrPieceTargetUntold means an extension verdict is not known yet.
var ErrPieceTargetUntold = errors.New("piece target verdict untold")

// CheckPiecesNow validates an edit of id's part_of and after (nil leaves that part as it is) against current rows and
// returns the change to write. A row deleted since the caller read it is db.ErrTodoNotFound.
func CheckPiecesNow(rows map[string]*Todo, id string, partOfEdit *string, afterEdit *[]string, extVerdicts map[string]uint8) (db.TodoEdit, error) {
	var out db.TodoEdit
	var current Todo
	if id != "" {
		row, ok := rows[id]
		if !ok {
			return out, db.ErrTodoNotFound
		}
		current = *row
	}
	partOf := current.PartOf
	if partOfEdit != nil {
		partOf = strings.TrimSpace(*partOfEdit)
	}
	after, afterGiven := current.After, afterEdit != nil
	if afterGiven {
		after = cleanIDs(*afterEdit)
	}

	extHidden := func(ref string) bool {
		if extVerdicts == nil {
			return false
		}
		verdict, ok := extVerdicts[ref]
		return !ok || verdict != 0
	}
	extUntold := func(ref string) bool {
		return extVerdicts != nil && extVerdicts[ref] == 1
	}

	if partOfEdit != nil && partOf != "" {
		root, ok := rows[partOf]
		if partOf != id && extUntold(partOf) {
			return out, ErrPieceTargetUntold
		}
		if partOf != id && extHidden(partOf) {
			ok = false
		}
		switch {
		case partOf == id:
			return out, errors.New("part_of can't name the to-do itself")
		case !ok:
			return out, fmt.Errorf("part_of: no to-do %q (todo_list has their ids)", partOf)
		case root.PartOf != "":
			if extHidden(root.PartOf) {
				return out, fmt.Errorf("part_of: %q is itself a piece", partOf)
			}
			return out, fmt.Errorf("part_of: %q is itself a piece of %q; name the request's own to-do, %q", partOf, root.PartOf, root.PartOf)
		}
		if id != "" {
			hasChild := false
			for _, row := range rows {
				if row != nil && row.PartOf == id {
					if !extHidden(row.ID) {
						return out, fmt.Errorf("part_of: this to-do is a request with pieces (%q among them), so it can't be a piece itself", row.ID)
					}
					hasChild = true
				}
			}
			if hasChild {
				return out, errors.New("part_of: this to-do is a request with pieces, so it can't be a piece itself")
			}
		}
	}
	if afterGiven && len(after) > 0 {
		for _, ref := range after {
			_, ok := rows[ref]
			if ref != id && extUntold(ref) {
				return out, ErrPieceTargetUntold
			}
			if ref != id && extHidden(ref) {
				ok = false
			}
			switch {
			case ref == id:
				return out, errors.New("after can't name the to-do itself")
			case !ok:
				return out, fmt.Errorf("after: no to-do %q (todo_list has their ids)", ref)
			case ref == partOf:
				return out, fmt.Errorf("after: %q is the request this to-do is part of, which is done only once its pieces are", ref)
			}
		}
		if id != "" {
			if loop := afterCycle(rows, id, after); loop != "" {
				return out, fmt.Errorf("after: %q already waits for this to-do, so waiting for it would never end", loop)
			}
		}
	}
	if partOfEdit != nil {
		out.PartOf = &partOf
	}
	if afterGiven {
		out.After = &after
	}
	return out, nil
}

// afterCycle is the prerequisite in after from which the after links lead back to id ("" when none does): id waiting
// for it would close a cycle.
func afterCycle(rows map[string]*Todo, id string, after []string) string {
	for _, start := range after {
		seen := map[string]bool{}
		next := []string{start}
		for len(next) > 0 {
			at := next[len(next)-1]
			next = next[:len(next)-1]
			if at == id {
				return start
			}
			if seen[at] {
				continue
			}
			seen[at] = true
			if row, ok := rows[at]; ok {
				next = append(next, row.After...)
			}
		}
	}
	return ""
}
