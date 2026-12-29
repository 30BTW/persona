package navprefs

import (
	"maps"
	"slices"
)

// The split drawer on older Android builds calls the personal page "todos".
// The other clients call it "personal-todos". Keep both spellings on the wire
// while the split is available. Start pages and phone pins have different
// history (a saved "todos" pin can mean Tasks) and never use these aliases.
const oldChecklist, checklist = "todos", "personal-todos"

func pairedKeys(keys []string) []string {
	old, current := slices.Contains(keys, oldChecklist), slices.Contains(keys, checklist)
	if old == current {
		return keys
	}
	if old {
		return append(slices.Clone(keys), checklist)
	}
	return append(slices.Clone(keys), oldChecklist)
}

// EditSplitSidebar handles one atomic PATCH. Removing just one spelling would
// make a hidden shortcut come back on the next read through its other spelling.
func EditSplitSidebar(keys []string, op, key string) ([]string, error) {
	edit := EditSidebarEnabled
	if op == "omit_page" || op == "restore_page" {
		edit = EditSidebarOmitted
	}
	next, err := edit(keys, op, key)
	if err != nil || (key != oldChecklist && key != checklist) {
		return next, err
	}
	if key == oldChecklist {
		return edit(next, op, checklist)
	}
	return edit(next, op, oldChecklist)
}

// SplitSidebar returns a detached read or edit projection. A placement is never
// an opt-in. Either omission masks both spellings until explicitly restored.
// A client editing one spelling normally preserves the unknown one verbatim.
func (r Record) SplitSidebar(previous *Pages) Record {
	r.SidebarEnabled = pairedKeys(r.SidebarEnabled)
	r.SidebarOmitted = pairedKeys(r.SidebarOmitted)
	if r.Pages == nil {
		return r
	}
	p := *r.Pages
	before := Pages{}
	if previous != nil {
		before = *previous
	}
	// Resolve placement and order independently: moving another page may change
	// the order without changing the checklist's group or More placement.
	from, to := checklist, oldChecklist
	old, current := p.checklistPlace(oldChecklist), p.checklistPlace(checklist)
	// A full replacement from a client that did not retain the other spelling
	// still carries a concrete choice. When both spellings arrived, prefer a
	// changed old placement over an unchanged current one.
	hasOld := old != (sidebarPlace{}) || slices.Contains(p.Order, oldChecklist)
	hasCurrent := current != (sidebarPlace{}) || slices.Contains(p.Order, checklist)
	if hasOld && (!hasCurrent || current == before.checklistPlace(checklist) && old != before.checklistPlace(oldChecklist)) {
		from, to = to, from
	}
	p.Shown = mirrorKey(p.Shown, from, to)
	p.Hidden = mirrorKey(p.Hidden, from, to)
	if group, ok := p.Assign[from]; ok {
		p.Assign = maps.Clone(p.Assign)
		p.Assign[to] = group
	} else if _, exists := p.Assign[to]; exists {
		p.Assign = maps.Clone(p.Assign)
		delete(p.Assign, to)
	}
	from, to = checklist, oldChecklist
	if !slices.Contains(p.Order, checklist) || (slices.Contains(p.Order, oldChecklist) &&
		slices.Index(p.Order, checklist) == slices.Index(before.Order, checklist) &&
		slices.Index(p.Order, oldChecklist) != slices.Index(before.Order, oldChecklist)) {
		from, to = to, from
	}
	p.Order = mirrorKey(p.Order, from, to)
	r.Pages = &p
	return r
}

// SplitView leaves an already full legacy record readable without evicting an
// unrelated page. Explicit edits must still pass Check after expansion.
func (r Record) SplitView() Record {
	if paired := r.SplitSidebar(nil); paired.Check() == nil {
		return paired
	}
	return r
}

type sidebarPlace struct {
	shown, more, assigned bool
	group                 string
}

func (p Pages) checklistPlace(key string) sidebarPlace {
	group, ok := p.Assign[key]
	return sidebarPlace{slices.Contains(p.Shown, key), slices.Contains(p.Hidden, key), ok, group}
}

// Keep the aliases adjacent so filtering either one leaves the same order.
func mirrorKey(keys []string, from, to string) []string {
	if !slices.Contains(keys, from) && !slices.Contains(keys, to) {
		return keys
	}
	out := make([]string, 0, len(keys)+1)
	added := false
	for _, key := range keys {
		if key == from && !added {
			out = append(out, checklist, oldChecklist)
			added = true
		} else if key != from && key != to {
			out = append(out, key)
		}
	}
	return out
}

func sidebarPageKey(key string) string {
	switch key {
	case "knowledge":
		return "kb"
	case "schedules":
		return "routines"
	}
	return key
}

func keepOmittedPlaces(stored, incoming Pages, omitted []string) *Pages {
	missing := make(map[string]bool, len(omitted))
	for _, key := range omitted {
		missing[key] = true
	}
	for _, list := range [][]string{incoming.Order, incoming.Shown, incoming.Hidden} {
		for _, key := range list {
			delete(missing, sidebarPageKey(key))
		}
	}
	for key := range incoming.Assign {
		delete(missing, sidebarPageKey(key))
	}
	if len(missing) == 0 {
		return &incoming
	}
	keep := func(previous, next []string) []string {
		out := slices.Clone(next)
		for index, key := range previous {
			if missing[sidebarPageKey(key)] {
				out = slices.Insert(out, min(index, len(out)), key)
			}
		}
		return out
	}
	incoming.Order = keep(stored.Order, incoming.Order)
	incoming.Shown = keep(stored.Shown, incoming.Shown)
	incoming.Hidden = keep(stored.Hidden, incoming.Hidden)
	incoming.Assign = maps.Clone(incoming.Assign)
	for key, group := range stored.Assign {
		if missing[sidebarPageKey(key)] {
			if incoming.Assign == nil {
				incoming.Assign = make(map[string]string)
			}
			incoming.Assign[key] = group
		}
	}
	return &incoming
}
