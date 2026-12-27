package fleetinventory_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// crossMachineTodoLinkedFolds builds the same parent/child cross-machine fold twice:
// once with no todo origin for the child and once with its todo origin equal to the
// parent conversation. Placement and the child rollup stay identical; only the
// todo-linked deduction changes.
func crossMachineTodoLinkedFolds(t *testing.T, origins map[string]string) fleetinventory.Fold {
	t.Helper()
	parent := proto.Session{SessionID: "conv", State: proto.StateIdle}
	child := proto.Session{
		SessionID: "worker", State: proto.StateWorking, ParentSessionID: "conv",
		Todo:      &proto.TodoRef{ID: "todo-1"},
		Hierarchy: &proto.SessionHierarchy{ParentMachineID: "machine-a"},
	}
	machines := map[string][]fleetinventory.Entry{
		"machine-a": fleetinventory.EntriesWithTodos([]proto.Session{parent}, nil, origins),
		"machine-b": fleetinventory.EntriesWithTodos([]proto.Session{child}, nil, origins),
	}
	return fleetinventory.FoldFleetEntries(machines)["machine-a"]
}

// TestSameRowsDetectsTodoLinkedChange guards the republish predicate used when another
// machine's fold is recomputed: a change in the todo-linked deduction changes the parent
// conversation's Work counts, so SameRows must report the rows differ and trigger a republish.
func TestSameRowsDetectsTodoLinkedChange(t *testing.T) {
	before := crossMachineTodoLinkedFolds(t, nil)
	after := crossMachineTodoLinkedFolds(t, map[string]string{"todo-1": "conv"})

	if got := before.TodoLinked(); len(got) != 0 {
		t.Fatalf("before todoLinked = %+v, want none", got)
	}
	if got := after.TodoLinked()["conv"].Working; got != 1 {
		t.Fatalf("after todoLinked working = %d, want 1", got)
	}
	if !fleetinventory.SamePlacement(before, after) {
		t.Fatal("fold placement changed; the test precondition (only todoLinked differs) failed")
	}
	if fleetinventory.SameRows(before, after) {
		t.Fatal("SameRows reported identical rows though todoLinked changed; the parent machine would not republish and its Work counts would double-count the child")
	}
}

func TestFoldFleetCountsCrossMachineTodoLinkedChildOnce(t *testing.T) {
	origins := map[string]string{"todo-1": "conv"}
	parent := proto.Session{SessionID: "conv", State: proto.StateIdle}
	child := proto.Session{
		SessionID: "worker", State: proto.StateWorking, ParentSessionID: "conv",
		Todo:      &proto.TodoRef{ID: "todo-1"},
		Hierarchy: &proto.SessionHierarchy{ParentMachineID: "machine-a"},
	}
	machines := map[string][]fleetinventory.Entry{
		"machine-a": fleetinventory.EntriesWithTodos([]proto.Session{parent}, nil, origins),
		"machine-b": fleetinventory.EntriesWithTodos([]proto.Session{child}, nil, origins),
	}
	folds := fleetinventory.FoldFleetEntries(machines)
	fold := folds["machine-a"]
	if got := fold.TodoLinked()["conv"].Working; got != 1 {
		t.Fatalf("cross-machine todo-linked = %+v, want one working", fold.TodoLinked())
	}
	rows := []proto.Session{parent}
	fold.Apply(rows)
	if rows[0].Children().Working != 1 {
		t.Fatalf("folded children = %+v, want the cross-machine child", rows[0].Children())
	}
}

func TestFoldSessionsDoesNotDeductANonListedChild(t *testing.T) {
	origins := map[string]string{"todo-1": "conv"}
	parent := proto.Session{SessionID: "conv"}
	child := proto.Session{
		SessionID: "worker", State: proto.StateWorking, ParentSessionID: "conv", Archived: true,
		Todo: &proto.TodoRef{ID: "todo-1"},
	}
	fold := fleetinventory.FoldSessionsWithTodos([]proto.Session{parent, child}, nil, origins)
	if len(fold.TodoLinked()) != 0 {
		t.Fatalf("archived child produced a deduction: %+v", fold.TodoLinked())
	}
}
