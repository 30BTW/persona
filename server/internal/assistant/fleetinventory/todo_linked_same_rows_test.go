package fleetinventory

import (
	"fmt"
	"maps"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// todoLinkedRowsCase is one bounded cross-machine parent/child configuration.
type todoLinkedRowsCase struct {
	state   string
	hasTodo bool
	origin  int // 0: no origin entry, 1: origin is the parent conversation, 2: origin is another conversation
}

func todoLinkedRowsMachines(c todoLinkedRowsCase) (map[string][]Entry, map[string]string) {
	parent := proto.Session{SessionID: "conv", State: proto.StateIdle}
	child := proto.Session{
		SessionID: "worker", State: c.state, ParentSessionID: "conv",
		Hierarchy: &proto.SessionHierarchy{ParentMachineID: "machine-a"},
	}
	origins := map[string]string{}
	if c.hasTodo {
		child.Todo = &proto.TodoRef{ID: "todo-1"}
		switch c.origin {
		case 1:
			origins["todo-1"] = "conv"
		case 2:
			origins["todo-1"] = "other-conv"
		}
	}
	machines := map[string][]Entry{
		"machine-a": EntriesWithTodos([]proto.Session{parent}, nil, origins),
		"machine-b": EntriesWithTodos([]proto.Session{child}, nil, origins),
	}
	return machines, origins
}

// TestRapidSameRowsReflectsTodoLinked asserts the republish predicate tracks the
// todo-linked deduction: across randomized cross-machine folds, SameRows differs exactly
// when the todo-linked rollup differs, while placement and child rollups stay identical.
// A deterministic witness and a hit counter fail closed if no generated case reaches
// a todo-linked change, so the property cannot pass by never exercising the branch.
func TestRapidSameRowsReflectsTodoLinked(t *testing.T) {
	changes := 0
	check := func(c todoLinkedRowsCase) error {
		withoutMachines, _ := todoLinkedRowsMachines(todoLinkedRowsCase{
			state: c.state, hasTodo: c.hasTodo, origin: 0,
		})
		withMachines, origins := todoLinkedRowsMachines(c)
		without := FoldFleetEntries(withoutMachines)
		with := FoldFleetEntries(withMachines)

		for m, next := range with {
			prev, ok := without[m]
			if !ok {
				return fmt.Errorf("machine %s missing from the no-origin fold", m)
			}
			wantSameRows := maps.Equal(prev.todoLinked, next.todoLinked)
			if got := SameRows(prev, next); got != wantSameRows {
				return fmt.Errorf("machine %s SameRows=%v, todoLinked equal=%v (origins=%v)", m, got, wantSameRows, origins)
			}
			if !SamePlacement(prev, next) {
				return fmt.Errorf("machine %s placement changed across todo-origin-only input", m)
			}
		}
		if !maps.Equal(without["machine-a"].todoLinked, with["machine-a"].todoLinked) {
			changes++
		}
		return nil
	}

	// Deterministic witness: a working cross-machine child whose todo belongs to the
	// parent conversation adds a deduction and must be detected.
	if err := check(todoLinkedRowsCase{state: proto.StateWorking, hasTodo: true, origin: 1}); err != nil {
		t.Fatal(err)
	}
	if changes == 0 {
		t.Fatal("deterministic witness did not produce a todo-linked change")
	}

	rapid.Check(t, func(rt *rapid.T) {
		c := todoLinkedRowsCase{
			state: []string{
				proto.StateWorking, proto.StateNeedsYou, proto.StateIdle, proto.StateUnread,
			}[rapid.IntRange(0, 3).Draw(rt, "state")],
			hasTodo: rapid.Bool().Draw(rt, "hasTodo"),
			origin:  rapid.IntRange(0, 2).Draw(rt, "origin"),
		}
		if err := check(c); err != nil {
			rt.Fatal(err)
		}
	})

	if changes == 0 {
		t.Fatal("no generated case changed todoLinked; the property ran vacuously")
	}
}
