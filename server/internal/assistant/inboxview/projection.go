package inboxview

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Item snapshots the source and historical pointers carried by an Inbox row.
type Item struct {
	path    []assistantwire.ExternalRef
	forward string
	agent   string
}

func NewItem(path []assistantwire.ExternalRef, forward, agent string) Item {
	return Item{path: path, forward: forward, agent: agent}
}

// Hints holds only rows that carry a source path or a historical task pointer.
type Hints map[string]Item

func (h *Hints) Capture(id string, item Item) {
	if len(item.path) == 0 && item.forward == "" && item.agent == "" {
		return
	}
	if *h == nil {
		*h = make(Hints)
	}
	(*h)[id] = item
}

type TodoLinkStore interface {
	InboxTodoLinks(context.Context, []string) ([]db.InboxTodoLink, error)
}

// Project resolves one batch of item links, one batch of external bindings, and one batch of task summaries.
func Project(ctx context.Context, lang i18n.Lang, ids []string, hints Hints,
	links func(context.Context, []string) ([]db.InboxTodoLink, error),
	bindings func(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error),
	summaries func(context.Context, map[string]bool, map[string]bool) (map[string]assistantwire.TaskSummary, map[string]assistantwire.InboxLinkedPersonalTodo, error),
) (map[string]assistantwire.InboxItemProjection, error) {
	if len(ids) == 0 || len(hints) == 0 && links == nil {
		return nil, nil
	}
	var rows []db.InboxTodoLink
	var err error
	if links != nil {
		rows, err = links(ctx, ids)
		if err != nil {
			return nil, err
		}
	}
	if len(rows) == 0 && len(hints) == 0 {
		return nil, nil
	}
	refs := make(map[assistantwire.ExternalRef]struct{})
	todoIDs := make(map[string]bool)
	for _, item := range hints {
		for _, ref := range item.path {
			refs[ref] = struct{}{}
		}
		for _, id := range [...]string{item.forward, item.agent} {
			if id != "" {
				todoIDs[id] = true
			}
		}
	}
	byInbox := make(map[string][]db.InboxTodoLink)
	backlinks := make(map[string]bool)
	for _, row := range rows {
		byInbox[row.InboxItem] = append(byInbox[row.InboxItem], row)
		if !row.Backlink && isRejectedLink(row) {
			continue
		}
		todoIDs[row.Todo] = true
		if row.Backlink {
			backlinks[row.Todo] = row.Captured
		}
	}
	byRef := make(map[assistantwire.ExternalRef][]assistantwire.ExternalBindingMatch)
	if bindings != nil && len(refs) > 0 {
		matches, err := bindings(ctx, slices.Collect(maps.Keys(refs)))
		if err != nil {
			return nil, err
		}
		for _, match := range matches {
			todoIDs[string(match.TargetID)] = true
			byRef[match.ExternalRef] = append(byRef[match.ExternalRef], match)
		}
	}
	var tasks map[string]assistantwire.TaskSummary
	var personal map[string]assistantwire.InboxLinkedPersonalTodo
	if len(todoIDs) > 0 {
		tasks, personal, err = summaries(ctx, todoIDs, backlinks)
		if err != nil {
			return nil, err
		}
	}
	result := make(map[string]assistantwire.InboxItemProjection)
	for id, item := range hints {
		projection := projectItem(lang, item, byInbox[id], byRef, tasks, personal)
		if !empty(projection) {
			result[id] = projection
		}
		delete(byInbox, id)
	}
	for id, links := range byInbox {
		projection := projectItem(lang, Item{}, links, byRef, tasks, personal)
		if !empty(projection) {
			result[id] = projection
		}
	}
	return result, nil
}

func isRejectedLink(row db.InboxTodoLink) bool {
	return opt.Fold(linksadapt.StateFromRaw(row.State), links.State.IsRejected, func() bool { return false })
}

func isConfirmedLink(row db.InboxTodoLink) bool {
	return opt.Fold(linksadapt.StateFromRaw(row.State), links.State.AllowsAutomation, func() bool { return false })
}

// ActiveLinkedInboxItems returns the set of inbox item IDs holding at least one confirmed task link
// or unsuppressed todos.inbox_item backlink. Rejected tombstones suppress backlinks for the same
// (inbox_item_id, todo_id) pair, and unconfirmed suggested links do not block noise age-out.
func ActiveLinkedInboxItems(rows []db.InboxTodoLink) map[string]bool {
	type pair struct{ inbox, todo string }
	var rejected map[pair]bool
	for _, row := range rows {
		if !row.Backlink && isRejectedLink(row) {
			if rejected == nil {
				rejected = make(map[pair]bool)
			}
			rejected[pair{row.InboxItem, row.Todo}] = true
		}
	}
	linked := make(map[string]bool)
	for _, row := range rows {
		if row.Backlink {
			if !rejected[pair{row.InboxItem, row.Todo}] {
				linked[row.InboxItem] = true
			}
			continue
		}
		if isConfirmedLink(row) && !rejected[pair{row.InboxItem, row.Todo}] {
			linked[row.InboxItem] = true
		}
	}
	return linked
}

func projectItem(lang i18n.Lang, item Item, links []db.InboxTodoLink,
	bindings map[assistantwire.ExternalRef][]assistantwire.ExternalBindingMatch,
	tasks map[string]assistantwire.TaskSummary, personal map[string]assistantwire.InboxLinkedPersonalTodo,
) assistantwire.InboxItemProjection {
	out := assistantwire.InboxItemProjection{ExternalEntities: entities(lang, item.path)}
	var rejected map[string]bool
	for _, link := range links {
		if !link.Backlink && isRejectedLink(link) {
			if rejected == nil {
				rejected = make(map[string]bool)
			}
			rejected[link.Todo] = true
		}
	}
	var seen map[string]bool
	add := func(id string, via assistantwire.InboxTaskVia, binding assistantwire.ExternalBindingID) {
		// Item-level rejected tombstones suppress item-level links, backlinks, and historical pointers;
		// live external entity bindings are managed independently via /external-bindings and stay visible.
		if rejected[id] && via != assistantwire.InboxTaskViaEntity {
			return
		}
		task, ok := tasks[id]
		if !ok || seen[id] || via == assistantwire.InboxTaskViaEntity &&
			(task.Phase == assistantwire.CoreTaskPhaseDone || task.Phase == assistantwire.CoreTaskPhaseCancelled) {
			return
		}
		if seen == nil {
			seen = make(map[string]bool)
		}
		seen[id] = true
		out.LinkedTasks = append(out.LinkedTasks, assistantwire.InboxLinkedTask{
			ID: task.ID, Title: task.Title, Phase: task.Phase, Via: via, BindingID: binding, Following: binding != "",
		})
	}
	// Prefer the most specific live binding, then a saved link, then the historical pointers.
	for _, ref := range item.path {
		for _, match := range bindings[ref] {
			add(string(match.TargetID), assistantwire.InboxTaskViaEntity, match.BindingID)
		}
	}
	for _, link := range links {
		if !link.Backlink && !isRejectedLink(link) {
			add(link.Todo, assistantwire.InboxTaskViaLink, "")
		}
	}
	add(item.forward, assistantwire.InboxTaskViaForward, "")
	add(item.agent, assistantwire.InboxTaskViaAgent, "")
	for _, link := range links {
		if link.Backlink {
			add(link.Todo, assistantwire.InboxTaskViaLink, "")
			if entry, ok := personal[link.Todo]; ok {
				out.LinkedPersonalTodos = append(out.LinkedPersonalTodos, entry)
			}
		}
	}
	slices.SortFunc(out.LinkedTasks, func(a, b assistantwire.InboxLinkedTask) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(out.LinkedPersonalTodos, func(a, b assistantwire.InboxLinkedPersonalTodo) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// AppendProjections attaches live projections to the listed JSON objects, leaving the memoized bytes alone.
func AppendProjections(raws [][]byte, ids []string, projections map[string]assistantwire.InboxItemProjection) {
	if len(projections) == 0 {
		return
	}
	for i, id := range ids {
		if projection, ok := projections[id]; ok && !empty(projection) {
			fields, _ := json.Marshal(projection) // Contains only strings, bools, and their records and slices.
			raw := raws[i]
			raws[i] = slices.Concat(raw[:len(raw)-1], []byte{','}, fields[1:])
		}
	}
}

func empty(projection assistantwire.InboxItemProjection) bool {
	return len(projection.LinkedTasks) == 0 && len(projection.LinkedPersonalTodos) == 0 && len(projection.ExternalEntities) == 0
}
