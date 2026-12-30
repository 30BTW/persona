package fleetinventory_test

// Tests that lived in the assistant root package although they test only this package's API (#7891).

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHiddenDirectoryFoldDoesNotCountChildren(t *testing.T) {
	list := []proto.Session{
		{SessionID: "parent", State: proto.StateIdle},
		{SessionID: "hidden-child", ParentSessionID: "parent", IsSubagent: true, State: proto.StateNeedsYou, Hierarchy: &proto.SessionHierarchy{HiddenByDirectory: true}},
		{SessionID: "visible-child", ParentSessionID: "parent", IsSubagent: true, State: proto.StateWorking},
	}
	fleetinventory.FoldSessions(list, nil).Apply(list)
	if got := list[0].Children(); got.Total != 1 || got.Working != 1 || got.NeedsYou != 0 {
		t.Fatalf("hidden child's state leaked into parent: %+v", got)
	}
	if list[1].FoldedUnder() != "" {
		t.Fatal("hidden child still folded")
	}
}

func TestSessionHiddenFoldIsolation(t *testing.T) {
	t.Run("hidden child does not fold into or count under visible parent", func(t *testing.T) {
		list := []proto.Session{
			{SessionID: "parent", State: proto.StateIdle},
			{SessionID: "hidden-child", ParentSessionID: "parent", IsSubagent: true, State: proto.StateNeedsYou, Hierarchy: &proto.SessionHierarchy{SessionHidden: true}},
			{SessionID: "visible-child", ParentSessionID: "parent", IsSubagent: true, State: proto.StateWorking},
		}
		fleetinventory.FoldSessions(list, nil).Apply(list)
		if got := list[0].Children(); got.Total != 1 || got.Working != 1 || got.NeedsYou != 0 {
			t.Fatalf("session_hidden child leaked into parent counts: %+v", got)
		}
		if list[1].FoldedUnder() != "" {
			t.Fatalf("session_hidden child folded under %q, want empty", list[1].FoldedUnder())
		}
	})

	t.Run("hidden parent does not absorb visible child", func(t *testing.T) {
		list := []proto.Session{
			{SessionID: "hidden-parent", State: proto.StateIdle, Hierarchy: &proto.SessionHierarchy{SessionHidden: true}},
			{SessionID: "visible-child", ParentSessionID: "hidden-parent", IsSubagent: true, State: proto.StateWorking},
		}
		fleetinventory.FoldSessions(list, nil).Apply(list)
		if list[1].FoldedUnder() != "" {
			t.Fatalf("visible child folded under session_hidden parent %q, want empty", list[1].FoldedUnder())
		}
		if got := list[0].Children(); got.Total != 0 {
			t.Fatalf("session_hidden parent absorbed children: %+v", got)
		}
	})

	t.Run("cross-machine entries exclude session_hidden rows from folding", func(t *testing.T) {
		machines := map[string][]fleetinventory.Entry{
			"mac-a": fleetinventory.Entries([]proto.Session{
				{MachineID: "mac-a", SessionID: "hidden-parent", State: proto.StateIdle, Hierarchy: &proto.SessionHierarchy{SessionHidden: true}},
				{MachineID: "mac-a", SessionID: "visible-parent", State: proto.StateIdle},
			}, nil),
			"mac-b": fleetinventory.Entries([]proto.Session{
				{MachineID: "mac-b", SessionID: "child-of-hidden", IsSubagent: true, ParentSessionID: "hidden-parent", State: proto.StateWorking, Hierarchy: &proto.SessionHierarchy{ParentMachineID: "mac-a"}},
				{MachineID: "mac-b", SessionID: "hidden-child-of-visible", IsSubagent: true, ParentSessionID: "visible-parent", State: proto.StateNeedsYou, Hierarchy: &proto.SessionHierarchy{ParentMachineID: "mac-a", SessionHidden: true}},
			}, nil),
		}
		folds := fleetinventory.FoldFleetEntries(machines)
		bRows := []proto.Session{
			{MachineID: "mac-b", SessionID: "child-of-hidden", IsSubagent: true, ParentSessionID: "hidden-parent", State: proto.StateWorking, Hierarchy: &proto.SessionHierarchy{ParentMachineID: "mac-a"}},
			{MachineID: "mac-b", SessionID: "hidden-child-of-visible", IsSubagent: true, ParentSessionID: "visible-parent", State: proto.StateNeedsYou, Hierarchy: &proto.SessionHierarchy{ParentMachineID: "mac-a", SessionHidden: true}},
		}
		aRows := []proto.Session{
			{MachineID: "mac-a", SessionID: "hidden-parent", State: proto.StateIdle, Hierarchy: &proto.SessionHierarchy{SessionHidden: true}},
			{MachineID: "mac-a", SessionID: "visible-parent", State: proto.StateIdle},
		}
		folds["mac-a"].Apply(aRows)
		folds["mac-b"].Apply(bRows)
		if bRows[0].FoldedUnder() != "" {
			t.Fatalf("cross-machine visible child folded under session_hidden parent: %q", bRows[0].FoldedUnder())
		}
		if bRows[1].FoldedUnder() != "" {
			t.Fatalf("cross-machine session_hidden child folded under visible parent: %q", bRows[1].FoldedUnder())
		}
		if got := aRows[1].Children(); got.Total != 0 {
			t.Fatalf("visible parent counted cross-machine session_hidden child: %+v", got)
		}
	})
}
