// Package boardtest asserts HTTP todo board projections shared by the
// assistant root test fixtures.
//
//persona:layer testkit
package boardtest

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// AssertGoalBoardShape checks the folded-goal projection outside the
// needs-you section: the todo group counts one goal, the direction keeps all
// three rows, and the sidebar lists the goal plus the surfaced child.
func AssertGoalBoardShape(t testing.TB, board *assistantwire.TodoBoardProjection) {
	t.Helper()
	var todoGroup *assistantwire.TodoBoardStatusGroup
	for i := range board.StatusGroups {
		if board.StatusGroups[i].Key == assistantwire.TodoBoardSectionKeyTodo {
			todoGroup = &board.StatusGroups[i]
			break
		}
	}
	if todoGroup == nil || todoGroup.TotalCount != 1 || todoGroup.VisibleCount != 0 {
		t.Fatalf("todo group = %+v, want total=1 visible=0", todoGroup)
	}
	if len(board.DirectionGroups) != 1 || board.DirectionGroups[0].DirectionID != "dir_alpha" || board.DirectionGroups[0].Counts.Total != 3 {
		t.Fatalf("direction_groups = %+v, want [dir_alpha(total=3)]", board.DirectionGroups)
	}
	if len(board.SidebarTree) != 2 {
		t.Fatalf("sidebar_tree = %+v, want 2 visible open nodes", board.SidebarTree)
	}
}

// AssertNeedsYouBoard checks the board's immediate-alert counts follow the
// main-task quiet switch while the needs-you section keeps the goal target and
// expands the goal and its blocking child as two rows.
func AssertNeedsYouBoard(t testing.TB, board *assistantwire.TodoBoardProjection, list assistantwire.TodoCounts, quiet bool, goal, childQuiet, childBlocked wireids.TodoID) {
	t.Helper()
	wantAttention := map[bool]int{true: 0, false: 1}[quiet]
	if board.Counts.OpenTotal != 1 || board.Counts.NeedsYou != wantAttention ||
		board.Counts.OpenTotal != list.Open || board.Counts.NeedsYou != list.NeedsYou ||
		list.Sections.NeedsYou != 1 {
		t.Fatalf("board.counts=%+v list.counts=%+v quiet=%v: want open=1 needs_you=%d and one section target", board.Counts, list, quiet, wantAttention)
	}
	if len(board.StatusGroups) == 0 || board.StatusGroups[0].Key != assistantwire.TodoBoardSectionKeyNeedsYou {
		t.Fatalf("first status group = %+v, want %q", board.StatusGroups, assistantwire.TodoBoardSectionKeyNeedsYou)
	}
	group := &board.StatusGroups[0]
	if group.TotalCount != 2 || group.VisibleCount != 2 {
		t.Fatalf("needs_you group = %+v, want total=2 visible=2", group)
	}
	var goalEntry *assistantwire.TodoBoardEntry
	var sawBlocked bool
	for i := range group.Entries {
		switch group.Entries[i].TodoID {
		case goal:
			goalEntry = &group.Entries[i]
		case childBlocked:
			sawBlocked = true
		}
	}
	if !sawBlocked || goalEntry == nil {
		t.Fatalf("needs_you entries = %+v, want both %s and %s", group.Entries, goal, childBlocked)
	}
	if goalEntry.FoldedCount != 1 ||
		!reflect.DeepEqual(goalEntry.FoldedChildIds, []wireids.TodoID{childQuiet}) ||
		!reflect.DeepEqual(goalEntry.SurfacedChildIds, []wireids.TodoID{childBlocked}) {
		t.Fatalf("goal entry = %+v, want folded %s and surfaced %s", goalEntry, childQuiet, childBlocked)
	}
}
