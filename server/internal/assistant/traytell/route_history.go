package traytell

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const historyBudget = 8 << 20

// Route is a read-only candidate for assignment. Permissions, execution and
// workspace details must always come from a complete matching plan.
type Route struct {
	id, state string
	activity  time.Time
	tasks     []routeTask
	partial   bool
}

type routeTask struct {
	TodoID string `json:"todo_id"`
	Title  string `json:"title"`
}

func DecodeRoute(row db.TaskPlanRow) *Route {
	r := &Route{id: row.ID, state: row.State, activity: row.CreatedAt}
	if row.UpdatedAt.After(r.activity) {
		r.activity = row.UpdatedAt
	}
	_ = json.Unmarshal(row.Tasks, &r.tasks)
	return r
}

func (r *Route) PlanID() string         { return r.id }
func (r *Route) Started() bool          { return r.state == "started" }
func (r *Route) TaskTitle(i int) string { return r.tasks[i].Title }
func (r *Route) Each(fn func(int, string)) {
	for i, t := range r.tasks {
		fn(i, t.TodoID)
	}
}

func (r *Route) cost() int {
	// Include slice capacity, the entry pointer and allocation slack.
	n := 128 + len(r.id) + len(r.state) + cap(r.tasks)*32
	for _, t := range r.tasks {
		n += len(t.TodoID) + len(t.Title)
	}
	return n
}

// A partial window cannot prove absence or uniqueness. Keep that fact even
// after an edit removes the last retained plan. It expires with the owner.
func partialRoute() *Route {
	return &Route{partial: true, activity: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)}
}

func boundRoutes(routes []*Route, limit, budget int) []*Route {
	partial := len(routes) >= limit
	if n := len(routes); n > 0 && routes[n-1].partial {
		partial = true
		routes = routes[:n-1]
	}
	start := len(routes)
	remaining := budget - 128
	for start > 0 && len(routes)-start < limit-1 {
		remaining -= routes[start-1].cost()
		if remaining < 0 {
			break
		}
		start--
	}
	if !partial && start == 0 {
		return routes
	}
	out := make([]*Route, len(routes)-start+1)
	copy(out, routes[start:])
	out[len(out)-1] = partialRoute()
	return out
}

// InvalidatePlan fences outstanding loads across all owners. A changed plan
// may bind previously absent to-dos, so reverse lookups must be refreshed too.
func InvalidatePlan(id string) {
	cache.Lock()
	defer cache.Unlock()
	rev := generation.Add(1)
	for _, e := range cache.owners {
		if e.rev != rev-1 {
			continue
		}
		e.rev = rev
		delete(e.plans, id)
		e.planFlights, e.bindingFlights, e.historyFlights = nil, nil, nil
		e.bindings = nil
		h := &e.history
		routes, ok := h.values.([]*Route)
		if !ok {
			*h = historyEntry{}
			continue
		}
		if h.dirty == nil {
			h.dirty = make(map[string]bool)
		}
		if !h.dirty[id] {
			h.dirty[id] = true
			h.bytes += 64 + len(id)
			if h.bytes > historyBudget {
				// Leave room for a burst of writes without discarding the whole index.
				dirtyBytes := h.bytes - routeBytes(routes)
				if dirtyBytes+128 > historyBudget {
					*h = historyEntry{}
					continue
				}
				routes = boundRoutes(routes, h.limit, max(128, historyBudget-dirtyBytes-(64<<10)))
				h.values, h.bytes = routes, dirtyBytes+routeBytes(routes)
			}
		}
	}
	trimHistoriesLocked()
}

// Share one process budget across managers, dropping least recently used
// windows first. Each individual window already shed its oldest rows.
func trimHistoriesLocked() {
	total := 0
	for _, e := range cache.owners {
		total += e.history.bytes
	}
	for total > historyBudget {
		var oldest *ownerEntry
		for _, e := range cache.owners {
			if e.history.bytes > 0 && (oldest == nil || e.used < oldest.used) {
				oldest = e
			}
		}
		total -= oldest.history.bytes
		oldest.history = historyEntry{}
	}
}

func routeBytes(routes []*Route) int {
	n := 0
	for _, r := range routes {
		n += r.cost()
	}
	return n
}

func (e *ownerEntry) rememberHistory(limit int, since time.Time, values any) {
	h := historyEntry{valid: true, limit: limit, since: since, values: values}
	if routes, ok := values.([]*Route); ok {
		h.bytes = routeBytes(routes)
	}
	e.history = h
	trimHistoriesLocked()
}

// RouteHistory reuses the same pool-isolated flights as History. A refresh
// reads just the changed IDs and shares the unchanged projections.
func RouteHistory(ctx context.Context, owner any, since time.Time, limit int,
	window func(context.Context, time.Time, int) ([]db.TaskPlanRow, error),
	byID func(context.Context, []string) ([]db.TaskPlanRow, error), decode func(db.TaskPlanRow) *Route,
) ([]*Route, error) {
	activity := func(r *Route) time.Time { return r.activity }
	id := func(r *Route) string { return r.id }
	return History(ctx, owner, since, limit, func(ctx context.Context, cut time.Time) ([]*Route, error) {
		var old []*Route
		var dirty map[string]bool
		cache.Lock()
		if e := cache.owners[owner]; e != nil && e.rev == generation.Load() {
			h := e.history
			if h.valid && h.limit == limit && !h.since.After(cut) && len(h.dirty) > 0 {
				old, _ = h.values.([]*Route)
				dirty = maps.Clone(h.dirty)
			}
		}
		cache.Unlock()
		var rows []db.TaskPlanRow
		var err error
		if len(dirty) > 0 {
			rows, err = byID(ctx, slices.Collect(maps.Keys(dirty)))
		} else {
			rows, err = window(ctx, cut, limit)
		}
		if err != nil {
			return nil, err
		}
		routes := make([]*Route, 0, len(old)+len(rows))
		for _, r := range old {
			if r.partial || !dirty[r.id] {
				routes = append(routes, r)
			}
		}
		for _, row := range rows {
			if row.State == "started" || row.State == "dismissed" {
				routes = append(routes, decode(row))
			}
		}
		routes = normalizeHistory(routes, cut, limit, activity, id)
		return boundRoutes(routes, limit, historyBudget), nil
	}, activity, id)
}

// OnceRoutes keeps the sweep's snapshot private so remedies can replace
// individual candidates with complete up-to-date plans.
func OnceRoutes[P any](load func(context.Context) ([]*Route, error), wrap func(*Route) *P) func(context.Context) ([]*P, error) {
	var plans []*P
	var err error
	return func(ctx context.Context) ([]*P, error) {
		if load != nil {
			var routes []*Route
			routes, err = load(ctx)
			load = nil
			plans = make([]*P, len(routes))
			for i, r := range routes {
				plans[i] = wrap(r)
			}
		}
		return plans, err
	}
}

func incomplete[P any](plans []*P, view []func(*P) *Route) bool {
	if len(view) > 0 {
		for _, p := range plans {
			if p != nil {
				if r := view[0](p); r != nil && r.partial {
					return true
				}
			}
		}
	}
	return false
}
