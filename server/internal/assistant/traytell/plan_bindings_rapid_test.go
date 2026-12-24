package traytell

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

type bindingPlan struct {
	id      string
	started bool
	foreign bool // of another conversation than its items: it may name an item, but is no item's own plan
	recent  bool // in the history both lookups share
	todos   []string
}

type bindingItem struct {
	id, planID string
	cold       bool
}

var errBindingAmbiguous = errors.New("ambiguous")

func bindingStarted(p *bindingPlan) bool { return p.started }

func bindingTasks(p *bindingPlan, fn func(int, string)) {
	for i, id := range p.todos {
		fn(i, id)
	}
}

// bindingOwn is the directMatch of an item: what its own plan says about it.
func bindingOwn(it bindingItem, p *bindingPlan) (index int, settled bool) {
	if p == nil || !p.started || p.foreign {
		return -1, false
	}
	at, n := -1, 0
	bindingTasks(p, func(i int, id string) {
		if id == it.id {
			at, n = i, n+1
		}
	})
	switch {
	case n == 1:
		return at, true
	case n > 1:
		return -1, true
	case len(p.todos) == 1 && p.todos[0] == "":
		return 0, false
	}
	return -1, false
}

type bindingWorld struct {
	plans    []*bindingPlan
	limit    int   // of the shared history
	planErr  error // the read of the items' own plans fails
	startErr error // the reads of the started plans fail
}

func (w *bindingWorld) plan(id string) *bindingPlan {
	for _, p := range w.plans {
		if p.id == id {
			return p
		}
	}
	return nil
}

func (w *bindingWorld) history(context.Context) ([]*bindingPlan, error) {
	var recent []*bindingPlan
	for _, p := range w.plans {
		if p.recent {
			recent = append(recent, p)
		}
	}
	return recent, w.startErr
}

func (w *bindingWorld) naming(_ context.Context, id string) ([]*bindingPlan, error) {
	return GroupStartedByTodo([]string{id}, w.plans, bindingStarted, bindingTasks)[id], w.startErr
}

// want is the rule itself: the one task of the item's own started plan that names it; else the one task of all started
// plans that names it; else, when none does, the only task of its own started plan if that names nobody. "" is none.
func (w *bindingWorld) want(it bindingItem) string {
	var own, all []string
	for _, p := range w.plans {
		for i, id := range p.todos {
			if p.started && id == it.id {
				all = append(all, fmt.Sprint(p.id, "@", i))
				if p.id == it.planID && !p.foreign {
					own = append(own, fmt.Sprint(p.id, "@", i))
				}
			}
		}
	}
	p := w.plan(it.planID)
	switch {
	case len(own) == 1:
		return own[0]
	case len(all) == 1:
		return all[0]
	case len(all) == 0 && p != nil && p.started && !p.foreign && len(p.todos) == 1 && p.todos[0] == "":
		return p.id + "@0"
	}
	return ""
}

func (w *bindingWorld) single(ctx context.Context, it bindingItem, shared bool) (string, error) {
	var history func(context.Context) ([]*bindingPlan, error)
	if shared {
		history = w.history
	}
	p, at, err := FindAssignment(ctx, it.id, it.planID, it.cold,
		func(p *bindingPlan) (int, bool) { return bindingOwn(it, p) },
		func(_ context.Context, id string, _ bool) (*bindingPlan, error) { return w.plan(id), w.planErr },
		history, w.limit, w.naming, bindingStarted, bindingTasks, errBindingAmbiguous)
	if p == nil {
		return "", err
	}
	return fmt.Sprint(p.id, "@", at), err
}

// batched is the assignment of each item; an item visited twice shows both.
func (w *bindingWorld) batched(ctx context.Context, items []bindingItem) (map[string]string, error) {
	got := map[string]string{}
	err := ResolveAssignments(ctx, items, func(it bindingItem) string { return it.planID }, func(it bindingItem) string { return it.id },
		func(it bindingItem) bool { return it.cold }, bindingOwn,
		func(_ context.Context, ids []string) (map[string]*bindingPlan, error) {
			out := map[string]*bindingPlan{}
			for _, id := range ids {
				if p := w.plan(id); p != nil {
					out[id] = p
				}
			}
			return out, w.planErr
		}, w.history, w.limit,
		func(_ context.Context, ids []string) (map[string][]*bindingPlan, error) {
			return GroupStartedByTodo(ids, w.plans, bindingStarted, bindingTasks), w.startErr
		}, bindingStarted, bindingTasks,
		func(i int, p *bindingPlan, at int) { got[items[i].id] += fmt.Sprint(p.id, "@", at) })
	return got, err
}

// drawBindingWorld draws few plans and items, mostly started plans and often legacy ones, so that they meet.
func drawBindingWorld(t *rapid.T) (*bindingWorld, []bindingItem) {
	tasks := rapid.OneOf(rapid.Just([]string{""}), rapid.SliceOfN(rapid.SampledFrom([]string{"", "t0", "t1"}), 0, 3))
	w := &bindingWorld{limit: rapid.SampledFrom([]int{1, 1000}).Draw(t, "limit")} // 1: the history was cut short
	for i := range rapid.IntRange(0, 4).Draw(t, "plans") {
		w.plans = append(w.plans, &bindingPlan{
			id:      fmt.Sprint("p", i),
			started: rapid.SampledFrom([]bool{true, true, true, false}).Draw(t, "started"),
			foreign: rapid.SampledFrom([]bool{false, false, false, true}).Draw(t, "foreign"),
			recent:  rapid.Bool().Draw(t, "recent"),
			todos:   tasks.Draw(t, "todos"),
		})
	}
	var items []bindingItem
	for i := range 2 {
		it := bindingItem{id: fmt.Sprint("t", i), cold: rapid.Bool().Draw(t, "cold"),
			planID: rapid.SampledFrom([]string{"p0", "p1", "p2", "", "gone"}).Draw(t, "planID")}
		// As in the product, an item that is not cold has every plan that names it in the recent history.
		for _, p := range w.plans {
			for _, id := range p.todos {
				p.recent = p.recent || !it.cold && id == it.id
			}
		}
		items = append(items, it)
	}
	return w, items
}

// Both lookups give every item the assignment the rule gives it, whatever the plans, the history and their order.
func TestRapidPlanLookupsFollowTheRule(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w, items := drawBindingWorld(t)
		got, err := w.batched(context.Background(), items)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			want := w.want(it)
			if got[it.id] != want {
				t.Fatalf("batched %+v = %q, want %q", it, got[it.id], want)
			}
			for _, shared := range []bool{false, true} {
				one, err := w.single(context.Background(), it, shared)
				if one != want || err != nil && !errors.Is(err, errBindingAmbiguous) {
					t.Fatalf("single %+v (shared history %v) = %q, %v; want %q", it, shared, one, err, want)
				}
			}
		}
	})
}

// A failed read never gives an item an assignment it would not have had: only the task its own plan names, which needs
// no other read, is still found, and never when its own plan could not be read. The error is reported.
func TestRapidPlanLookupsFailClosed(t *testing.T) {
	failed := errors.New("read failed")
	rapid.Check(t, func(t *rapid.T) {
		w, items := drawBindingWorld(t)
		if rapid.Bool().Draw(t, "own plans fail") {
			w.planErr = failed
		} else {
			w.startErr = failed
		}
		got, _ := w.batched(context.Background(), items)
		for _, it := range items {
			want := ""
			if index, settled := bindingOwn(it, w.plan(it.planID)); settled && index >= 0 && w.planErr == nil {
				want = fmt.Sprint(it.planID, "@", index)
			} else if it.planID == "" && w.startErr == nil {
				want = w.want(it) // no plan of its own to read
			}
			if got[it.id] != want {
				t.Fatalf("batched %+v = %q, want %q", it, got[it.id], want)
			}
			for _, shared := range []bool{false, true} {
				if one, err := w.single(context.Background(), it, shared); one != want || want == "" && err == nil && (it.planID != "" || w.startErr != nil) {
					t.Fatalf("single %+v (shared history %v) = %q, %v; want %q", it, shared, one, err, want)
				}
			}
		}
	})
}

// The smallest examples the properties above find when a rule is broken.
func TestPlanLookupRegressions(t *testing.T) {
	mine := bindingItem{id: "t0", planID: "p0"}
	for _, tc := range []struct {
		name  string
		plans []*bindingPlan
		want  string
	}{
		{"a started plan that names it beats its own legacy plan", []*bindingPlan{
			{id: "p0", started: true, recent: true, todos: []string{""}}, {id: "p1", started: true, recent: true, todos: []string{"t0"}}}, "p1@0"},
		{"its own legacy plan when none names it", []*bindingPlan{{id: "p0", started: true, recent: true, todos: []string{""}}}, "p0@0"},
		{"two started plans name it", []*bindingPlan{{id: "p0", started: true, recent: true, todos: []string{""}},
			{id: "p1", started: true, recent: true, todos: []string{"t0"}}, {id: "p2", started: true, recent: true, todos: []string{"t0"}}}, ""},
		{"its own plan names it twice", []*bindingPlan{{id: "p0", started: true, recent: true, todos: []string{"t0", "t0"}}}, ""},
		{"its plan is another conversation's and names nobody", []*bindingPlan{{id: "p0", started: true, foreign: true, recent: true, todos: []string{""}}}, ""},
		{"its own plan was not started", []*bindingPlan{{id: "p0", recent: true, todos: []string{"t0"}}}, ""},
	} {
		for _, cold := range []bool{false, true} {
			w, it := &bindingWorld{plans: tc.plans, limit: 1000}, mine
			it.cold = cold
			got, err := w.batched(t.Context(), []bindingItem{it})
			if err != nil || got["t0"] != tc.want {
				t.Errorf("%s (cold %v): batched = %q, %v; want %q", tc.name, cold, got["t0"], err, tc.want)
			}
			for _, shared := range []bool{false, true} {
				if one, err := w.single(t.Context(), it, shared); one != tc.want {
					t.Errorf("%s (cold %v, shared %v): single = %q, %v; want %q", tc.name, cold, shared, one, err, tc.want)
				}
			}
		}
	}
}
