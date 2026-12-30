package traytell

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type uniquePlanMatch[P any] struct {
	plan      *P
	index     int
	ambiguous bool
}

// orOwn is the started plans' binding b, or the item's own unnamed task when they were read and none names the item.
func (b uniquePlanMatch[P]) orOwn(own uniquePlanMatch[P]) uniquePlanMatch[P] {
	if b.plan == nil && !b.ambiguous && own.plan != nil {
		return own
	}
	return b
}

// UniqueStartedBinding returns the unique started plan and task index binding targetID across plans.
// Returns (nil, -1, false) when absent, and (nil, -1, true) when ambiguous (matched more than once within or across started plans).
func UniqueStartedBinding[P any](plans []*P, targetID string, isStarted func(*P) bool, eachTask func(*P, func(int, string))) (*P, int, bool) {
	var found *P
	foundAt := -1
	ambiguous := false
	for _, p := range plans {
		if p == nil || !isStarted(p) {
			continue
		}
		eachTask(p, func(i int, todoID string) {
			if todoID != targetID {
				return
			}
			if found != nil {
				ambiguous = true
				return
			}
			found, foundAt = p, i
		})
		if ambiguous {
			return nil, -1, true
		}
	}
	return found, foundAt, false
}

// GroupStartedByTodo groups started plans by every requested todoID they reference.
// A plan appears at most once per todoID even when multiple of its tasks reference that todoID.
func GroupStartedByTodo[P any](requested []string, plans []*P, isStarted func(*P) bool, eachTask func(*P, func(int, string))) map[string][]*P {
	out := make(map[string][]*P, len(requested))
	want := make(map[string]bool, len(requested))
	for _, id := range requested {
		want[id] = true
		out[id] = nil
	}
	for _, p := range plans {
		if p == nil || !isStarted(p) {
			continue
		}
		added := map[string]bool{}
		eachTask(p, func(_ int, todoID string) {
			if want[todoID] && !added[todoID] {
				added[todoID] = true
				out[todoID] = append(out[todoID], p)
			}
		})
	}
	return out
}

// NonEmptyIDs collects non-empty keys from items without duplicating caller loops.
func NonEmptyIDs[Item any](items []Item, key func(Item) string) []string {
	var ids []string
	for _, item := range items {
		if id := key(item); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// StartedBindings loads and caches started-plan bindings for todoIDs by process write generation.
// When store is non-nil it uses StartedForTodos; otherwise it uses fallback (in-memory storeless plans).
func StartedBindings[P any](
	ctx context.Context,
	owner any,
	store any,
	todoIDs []string,
	decode func(db.TaskPlanRow) *P,
	fallback func(context.Context) ([]*P, error),
	isStarted func(*P) bool,
	eachTask func(*P, func(int, string)),
) (map[string][]*P, error) {
	return Bindings(ctx, owner, todoIDs, func(ctx context.Context, missing []string) (map[string][]*P, error) {
		var plans []*P
		if store != nil {
			rows, err := StartedForTodos(ctx, store, missing)
			if err != nil {
				return nil, err
			}
			plans = make([]*P, len(rows))
			for i, row := range rows {
				plans[i] = decode(row)
			}
		} else {
			var err error
			if plans, err = fallback(ctx); err != nil {
				return nil, err
			}
		}
		return GroupStartedByTodo(missing, plans, isStarted, eachTask), nil
	})
}

// Both lookups below ask directMatch what an item's own plan (its plan id) says: settled with an index, that task is its
// assignment; settled with -1, the plan names it twice and it has none; not settled with an index, that is a legacy task
// that names nobody, used only when the started plans were read and none names the item.

// FindAssignment resolves one item's current plan assignment, reusing cached direct plans when a shared history
// closure is passed and falling back to exact started-plan bindings for cold or truncated history without
// repeating the direct plan lookup. Returns (nil, -1, nil) when absent and (nil, 0, ambiguousErr) when ambiguous.
func FindAssignment[P any](
	ctx context.Context,
	todoID, planID string,
	cold bool,
	directMatch func(*P) (index int, settled bool),
	loadDirect func(context.Context, string, bool) (*P, error),
	history func(context.Context) ([]*P, error),
	historyLimit int,
	exactCandidates func(context.Context, string) ([]*P, error),
	isStarted func(*P) bool,
	eachTask func(*P, func(int, string)),
	ambiguousErr error,
	view ...func(*P) *Route,
) (*P, int, error) {
	shared := history != nil
	var own uniquePlanMatch[P]
	if planID != "" {
		p, err := loadDirect(ctx, planID, shared)
		if err != nil {
			return nil, 0, err
		}
		switch index, settled := directMatch(p); {
		case settled && index < 0:
			return nil, 0, ambiguousErr
		case settled:
			return p, index, nil
		case index >= 0:
			own = uniquePlanMatch[P]{plan: p, index: index}
		}
	}
	if !shared {
		history = func(ctx context.Context) ([]*P, error) { return exactCandidates(ctx, todoID) }
	}
	plans, err := history(ctx)
	if err != nil {
		return nil, 0, err
	}
	found, foundAt, ambiguous := UniqueStartedBinding(plans, todoID, isStarted, eachTask)
	if ambiguous {
		return nil, 0, ambiguousErr
	}
	exact := len(plans) >= historyLimit || cold || incomplete(plans, view)
	if shared && !exact && found != nil && len(view) > 0 {
		if route := view[0](found); route != nil {
			full, err := loadDirect(ctx, route.PlanID(), true)
			if err != nil {
				return nil, 0, err
			}
			matched, idx, duplicate := UniqueStartedBinding([]*P{full}, todoID, isStarted, eachTask)
			if duplicate {
				return nil, 0, ambiguousErr
			}
			if matched != nil {
				return matched, idx, nil
			}
			exact = true
		}
	}
	if shared && exact {
		if plans, err = exactCandidates(ctx, todoID); err != nil {
			return nil, 0, err
		}
		found, foundAt, ambiguous = UniqueStartedBinding(plans, todoID, isStarted, eachTask)
		if ambiguous {
			return nil, 0, ambiguousErr
		}
	}
	b := uniquePlanMatch[P]{plan: found, index: foundAt}.orOwn(own)
	return b.plan, b.index, nil
}

// ResolveAssignments resolves current plan assignments for items in batched, generation-cached queries:
// one direct TaskPlansByID batch, one shared hot history read, and one StartedTaskPlansForTodos batch for
// cold or truncated unresolved items. Calls visit(itemIndex, plan, taskIndex) for each uniquely resolved item
// and returns the first non-nil load error encountered.
func ResolveAssignments[Item, P any](
	ctx context.Context,
	items []Item,
	planID func(Item) string,
	itemID func(Item) string,
	cold func(Item) bool,
	directMatch func(Item, *P) (index int, settled bool),
	loadPlans func(context.Context, []string) (map[string]*P, error),
	history func(context.Context) ([]*P, error),
	historyLimit int,
	loadBindings func(context.Context, []string) (map[string][]*P, error),
	isStarted func(*P) bool,
	eachTask func(*P, func(int, string)),
	visit func(int, *P, int),
	view ...func(*P) *Route,
) error {
	if len(items) == 0 {
		return nil
	}
	directIDs := NonEmptyIDs(items, planID)
	var (
		directPlans map[string]*P
		directErr   error
		firstErr    error
	)
	if len(directIDs) > 0 {
		directPlans, directErr = loadPlans(ctx, directIDs)
		if directErr != nil {
			firstErr = directErr
		}
	}
	unresolved := make([]int, 0)
	own := map[int]uniquePlanMatch[P]{} // the unresolved items' own unnamed tasks
	settle := func(i int, b uniquePlanMatch[P]) {
		if b = b.orOwn(own[i]); b.plan != nil && !b.ambiguous {
			visit(i, b.plan, b.index)
		}
	}
	for i, item := range items {
		if pid := planID(item); pid != "" {
			if directErr != nil {
				continue
			}
			if p := directPlans[pid]; p != nil {
				switch index, settled := directMatch(item, p); {
				case settled:
					if index >= 0 {
						visit(i, p, index)
					}
					continue
				case index >= 0:
					own[i] = uniquePlanMatch[P]{plan: p, index: index}
				}
			}
		}
		unresolved = append(unresolved, i)
	}
	if len(unresolved) == 0 {
		return firstErr
	}
	plans, histErr := history(ctx)
	if histErr != nil {
		if firstErr == nil {
			firstErr = histErr
		}
		return firstErr
	}
	truncated := len(plans) >= historyLimit || incomplete(plans, view)
	var (
		hotIndex    map[string]uniquePlanMatch[P]
		coldIndices []int
		coldIDs     []string
	)
	if !truncated {
		hotIndex = make(map[string]uniquePlanMatch[P], len(plans))
		for _, p := range plans {
			if p == nil || !isStarted(p) {
				continue
			}
			eachTask(p, func(idx int, todoID string) {
				if todoID == "" {
					return
				}
				cur := hotIndex[todoID]
				if cur.plan != nil || cur.ambiguous {
					hotIndex[todoID] = uniquePlanMatch[P]{ambiguous: true}
					return
				}
				hotIndex[todoID] = uniquePlanMatch[P]{plan: p, index: idx}
			})
		}
	}
	for _, i := range unresolved {
		item := items[i]
		match := hotIndex[itemID(item)]
		if truncated || cold(item) || match.plan != nil && len(view) > 0 && view[0](match.plan) != nil {
			coldIndices = append(coldIndices, i)
			coldIDs = append(coldIDs, itemID(item))
			continue
		}
		settle(i, hotIndex[itemID(item)])
	}
	if len(coldIndices) == 0 {
		return firstErr
	}
	bindings, bindErr := loadBindings(ctx, coldIDs)
	if bindErr != nil {
		if firstErr == nil {
			firstErr = bindErr
		}
		return firstErr
	}
	for _, i := range coldIndices {
		id := itemID(items[i])
		p, idx, ambiguous := UniqueStartedBinding(bindings[id], id, isStarted, eachTask)
		settle(i, uniquePlanMatch[P]{plan: p, index: idx, ambiguous: ambiguous})
	}
	return firstErr
}

// PickBestWorkspace selects the winning dedicated-workspace item matching (effMachine, cwd), preferring active
// items over inactive ones and newer UpdatedAt within each tier.
func PickBestWorkspace[Item, P any](
	items []Item,
	effMachine, cwd string,
	dirKey func(string) string,
	resolveDirKey func() func(string) string,
	workspaceOf func(*P, int) (machine, dir string, dedicated bool),
	activeOf func(Item) bool,
	updatedAtOf func(Item) time.Time,
	scan func(func(int, *P, int)) error,
) (Item, bool, error) {
	var best Item
	wantCwd, emptyWant, bestFound, bestActive := "", false, false, false
	queryErr := scan(func(todoIdx int, p *P, idx int) {
		if emptyWant {
			return
		}
		machine, wsDir, dedicated := workspaceOf(p, idx)
		if !dedicated || machine != effMachine {
			return
		}
		if dirKey == nil {
			dirKey = resolveDirKey()
		}
		if wantCwd == "" {
			if wantCwd = dirKey(cwd); wantCwd == "" {
				emptyWant = true
				return
			}
		}
		if dirKey(wsDir) != wantCwd {
			return
		}
		t := items[todoIdx]
		active := activeOf(t)
		if !bestFound || (active && !bestActive) || (active == bestActive && updatedAtOf(t).After(updatedAtOf(best))) {
			best, bestFound, bestActive = t, true, active
		}
	})
	if emptyWant {
		var zero Item
		return zero, false, nil
	}
	if bestFound {
		return best, true, nil
	}
	return best, false, queryErr
}
