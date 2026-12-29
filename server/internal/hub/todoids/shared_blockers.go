package todoids

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// MergeSharedBlockers merges per-manager shared_blockers arrays into one sorted JSON array.
func MergeSharedBlockers(all []json.RawMessage) (json.RawMessage, bool) {
	if len(all) == 0 {
		return nil, false
	}
	var valid [][]assistantwire.TodoSharedBlocker
	var first json.RawMessage
	for _, raw := range all {
		var list []assistantwire.TodoSharedBlocker
		if json.Unmarshal(raw, &list) != nil || len(list) == 0 {
			continue
		}
		if first == nil {
			first = raw
		}
		valid = append(valid, list)
	}
	switch len(valid) {
	case 0:
		return nil, false
	case 1:
		return first, true
	}
	type group struct {
		entry assistantwire.TodoSharedBlocker
		todos map[wireids.TodoID]bool
	}
	groups := map[string]*group{}
	for _, list := range valid {
		for _, item := range list {
			if item.Key == "" {
				continue
			}
			g := groups[item.Key]
			if g == nil {
				g = &group{entry: item, todos: map[wireids.TodoID]bool{}}
				groups[item.Key] = g
			} else if compareSharedBlockerMeta(item, g.entry) < 0 {
				g.entry = item
			}
			for _, id := range item.TodoIds {
				if id != "" {
					g.todos[id] = true
				}
			}
		}
	}
	var merged []assistantwire.TodoSharedBlocker
	for _, g := range groups {
		if len(g.todos) < 2 {
			continue
		}
		ids := make([]wireids.TodoID, 0, len(g.todos))
		for id := range g.todos {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		g.entry.TodoIds = ids
		g.entry.Count = len(ids)
		merged = append(merged, g.entry)
	}
	if len(merged) == 0 {
		return nil, false
	}
	slices.SortFunc(merged, func(a, b assistantwire.TodoSharedBlocker) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Key, b.Key))
	})
	b, err := json.Marshal(merged)
	return b, err == nil
}

// compareSharedBlockerMeta defines a deterministic total order over blocker
// metadata so MergeSharedBlockers selects one coherent entry regardless of
// manager iteration order. Resolved targets (TargetTodoID != "") win first,
// then populated/lexicographically smaller Label, TargetTodoID, TargetStatus,
// Kind, and URL.
func compareSharedBlockerMeta(a, b assistantwire.TodoSharedBlocker) int {
	return cmp.Or(
		comparePresent(a.TargetTodoID != "", b.TargetTodoID != ""),
		compareNonEmpty(a.Label, b.Label),
		compareNonEmpty(string(a.TargetTodoID), string(b.TargetTodoID)),
		compareNonEmpty(string(a.TargetStatus), string(b.TargetStatus)),
		compareNonEmpty(string(a.Kind), string(b.Kind)),
		compareNonEmpty(a.URL, b.URL),
	)
}

func comparePresent(a, b bool) int {
	switch {
	case a && !b:
		return -1
	case !a && b:
		return 1
	default:
		return 0
	}
}

func compareNonEmpty(a, b string) int {
	if p := comparePresent(a != "", b != ""); p != 0 {
		return p
	}
	return cmp.Compare(a, b)
}
