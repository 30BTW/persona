package livesnapshot

import (
	"fmt"
	"strings"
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

func TestScopeSnapshotLeavesOutPersonalTodos(t *testing.T) {
	index := prompts.Snapshot{OpenTodos: []prompts.SnapshotOpenTodo{{ID: "todo_personal"}}, OpenTodosTotal: 1, OpenTodosLoaded: true}
	if got := Scope(index, "side"); len(got.OpenTodos) != 0 {
		t.Fatalf("a side conversation's index keeps a personal to-do: %+v", got.OpenTodos)
	} else if text := prompts.RenderSnapshot(got); strings.Contains(text, "todo_personal") || strings.Contains(text, "其他开放任务") {
		t.Fatalf("a side conversation's rendered index shows a personal to-do:\n%s", text)
	}
	personal := prompts.Snapshot{
		Tasks:          []prompts.SnapshotTask{{ID: "todo_personal"}},
		OpenTodos:      []prompts.SnapshotOpenTodo{{ID: "todo_personal"}},
		OpenTodosTotal: 1,
		Approvals:      []prompts.SnapshotApproval{{ID: "todo_personal"}},
		Unaccepted:     []prompts.SnapshotAccept{{Title: "todo_personal"}}, UnacceptedTotal: 1,
	}
	got := Scope(personal, "side")
	if len(got.Tasks) != 0 || len(got.OpenTodos) != 0 || len(got.Approvals) != 0 || len(got.Unaccepted) != 0 ||
		got.UnacceptedTotal != 0 || got.OpenTodosTotal != 1 {
		t.Fatalf("a side conversation's snapshot keeps a personal to-do: %+v", got)
	}

}

func TestVisibleRechecksPrivateSpaceWithoutChangingCache(t *testing.T) {
	owner := prompts.SnapshotOwner{Supervisor: "lead"}
	cached := prompts.Snapshot{Tasks: []prompts.SnapshotTask{{Owner: owner}, {Title: "public"}}, OpenTodos: []prompts.SnapshotOpenTodo{{Owner: owner}}, Approvals: []prompts.SnapshotApproval{{Owner: owner}}, Unaccepted: []prompts.SnapshotAccept{{Owner: owner}}, Asked: []prompts.SnapshotAsked{{Asker: "lead"}}, Plans: []prompts.SnapshotPlan{{Supervisors: []string{"lead"}}}, Needs: []prompts.SnapshotAgent{{Space: "space-alpha"}}}
	out := Visible(cached, map[string]bool{"lead": true}, func(space string) bool { return space == "space-alpha" })
	if len(out.Tasks) != 1 || out.Tasks[0].Title != "public" || len(out.OpenTodos)+len(out.Approvals)+len(out.Unaccepted)+len(out.Asked)+len(out.Plans)+len(out.Needs) != 0 {
		t.Fatal(out)
	}
	if got := Visible(cached, nil, nil); len(got.Tasks) != 2 || got.Tasks[0].Owner != owner || len(got.Needs) != 1 {
		t.Fatal("privacy filter changed cached rows")
	}
}

func TestVisiblePrivateAgentWithoutSupervisor(t *testing.T) {
	cached := prompts.Snapshot{Needs: []prompts.SnapshotAgent{{Space: "private"}, {Space: "public"}}, Working: []prompts.SnapshotAgent{{Space: "private"}}}
	got := Visible(cached, nil, func(slug string) bool { return slug == "private" })
	if len(got.Needs) != 1 || got.Needs[0].Space != "public" || len(got.Working) != 0 || len(cached.Needs) != 2 {
		t.Fatal(got)
	}
}
