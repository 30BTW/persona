package livesnapshot

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// Scoping leaves the cached lists as they were (other messages render them at the same time), filters the tasks
// waiting for the user's nod too, and lists in a scoped index only the open tasks its details do not show.
func TestScopeSnapshotFiltersEveryTaskListAndCopies(t *testing.T) {
	mine, theirs := prompts.SnapshotOwner{Origin: "side"}, prompts.SnapshotOwner{Origin: "other"}
	snap := prompts.Snapshot{
		Tasks:          []prompts.SnapshotTask{{ID: "a", Owner: theirs}, {ID: "b", Owner: mine}},
		OpenTodos:      []prompts.SnapshotOpenTodo{{ID: "a", Owner: theirs}, {ID: "b", Owner: mine}, {ID: "c", Owner: mine}, {ID: "p"}},
		OpenTodosTotal: 4,
		Approvals:      []prompts.SnapshotApproval{{ID: "a", Owner: theirs}, {ID: "b", Owner: mine}},
		Unaccepted:     []prompts.SnapshotAccept{{Title: "a", Owner: theirs}, {Title: "b", Owner: mine}}, UnacceptedTotal: 2,
	}
	got := Scope(snap, "side")
	if !got.Scoped || len(got.Tasks) != 1 || got.Tasks[0].ID != "b" || len(got.Approvals) != 1 || got.Approvals[0].ID != "b" ||
		len(got.Unaccepted) != 1 || got.UnacceptedTotal != 1 || len(got.OpenTodos) != 1 || got.OpenTodos[0].ID != "c" ||
		got.OpenTodosTotal != 4 {
		t.Fatalf("scoped snapshot = %+v", got)
	}
	if snap.Tasks[0].ID != "a" || snap.OpenTodos[0].ID != "a" || snap.Approvals[0].ID != "a" || snap.Unaccepted[0].Title != "a" {
		t.Fatalf("scoping changed the cached lists: %+v", snap)
	}
	if all := Scope(snap, ""); all.Scoped || len(all.Tasks) != 2 || len(all.OpenTodos) != 4 || all.UnacceptedTotal != 2 {
		t.Fatalf("unscoped snapshot = %+v", all)
	}
}

func TestScopeSnapshotCountsUnstartedWhenActiveTasksFillThePreview(t *testing.T) {
	own := prompts.SnapshotOwner{Origin: "side"}
	var snap prompts.Snapshot
	for i := range TaskLimit + 1 {
		id := fmt.Sprintf("todo_active_%02d", i)
		snap.Tasks = append(snap.Tasks, prompts.SnapshotTask{ID: id, Owner: own})
		snap.OpenTodos = append(snap.OpenTodos, prompts.SnapshotOpenTodo{ID: id, Owner: own})
	}
	snap.Tasks = append(snap.Tasks, prompts.SnapshotTask{ID: "todo_unstarted", Owner: own, Unstarted: true})
	snap.OpenTodos = append(snap.OpenTodos, prompts.SnapshotOpenTodo{ID: "todo_unstarted", Owner: own})
	snap.OpenTodosTotal = len(snap.OpenTodos)
	scoped := Scope(snap, "side")
	if scoped.UnstartedHidden != 1 || len(scoped.Tasks) != 12 || scoped.OpenTodosTotal != 14 {
		t.Fatalf("scoped task details/hidden/total = %d/%d/%d, want 12/1/14", len(scoped.Tasks), scoped.UnstartedHidden, scoped.OpenTodosTotal)
	}
	if len(scoped.OpenTodos) != 1 || scoped.OpenTodos[0].ID != "todo_active_12" {
		t.Fatalf("the index should carry the remaining active task: %+v", scoped.OpenTodos)
	}
}
