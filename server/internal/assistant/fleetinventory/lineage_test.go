package fleetinventory_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseSpawnFrom(t *testing.T) {
	for _, tc := range []struct {
		raw, todo, machine, session string
		ok                          bool
	}{
		{"todo_1@mac/lead", "todo_1", "mac", "lead", true},
		{" todo_1 @ mac / lead ", "todo_1", "mac", "lead", true},
		{"", "", "", "", false},
		{"no-separator", "", "", "", false},
		{"@mac/lead", "", "", "", false},
		{"todo_1@mac", "", "", "", false},
		{"todo_1@/lead", "", "", "", false},
		{"todo_1@mac/", "", "", "", false},
		{"todo_1@mac/a/b", "", "", "", false},
	} {
		todo, machine, session, ok := fleetinventory.ParseSpawnFrom(tc.raw)
		if ok != tc.ok || todo != tc.todo || machine != tc.machine || session != tc.session {
			t.Errorf("ParseSpawnFrom(%q) = (%q,%q,%q,%v), want (%q,%q,%q,%v)",
				tc.raw, todo, machine, session, ok, tc.todo, tc.machine, tc.session, tc.ok)
		}
	}
}

func TestBackfillSpawnParents(t *testing.T) {
	same := func(a, b string) bool {
		if a == b && a != "" {
			return true
		}
		return (a == "mac" && b == "mac-old") || (a == "mac-old" && b == "mac")
	}
	canon := func(m string) string {
		if m == "box-alias" {
			return "box"
		}
		if m == "mac-old" {
			return "mac"
		}
		return m
	}

	asking := proto.Session{SessionID: "blocked-child", SpawnFrom: "todo_1@box/lead"}
	asking.SetAskingParentSessionID("runtime-parent")

	existingCross := proto.Session{SessionID: "keep-sub", ParentSessionID: "sub-parent", SpawnFrom: "todo_1@other/wrong"}
	existingCross.SetParentMachineID("hub")

	list := []proto.Session{
		{SessionID: "same-host", SpawnFrom: "todo_1@mac/lead"},
		{SessionID: "same-alias", SpawnFrom: "todo_1@mac-old/lead"},
		{SessionID: "cross-host", SpawnFrom: "todo_1@box-alias/lead"},
		{SessionID: "self-same", SpawnFrom: "todo_1@mac/self-same"},
		{SessionID: "self-alias", SpawnFrom: "todo_1@mac-old/self-alias"},
		{SessionID: "keep-node", ParentSessionID: "node-parent", SpawnFrom: "todo_1@box/lead"},
		existingCross,
		asking,
		{SessionID: "malformed", SpawnFrom: "todo_1@mac/"},
		{SessionID: "empty"},
	}

	fleetinventory.BackfillSpawnParents("mac", list, same, canon)

	want := map[string]struct {
		parent  string
		machine string
		nilHier bool
	}{
		"same-host":     {parent: "lead", machine: "", nilHier: true},
		"same-alias":    {parent: "lead", machine: "", nilHier: true},
		"cross-host":    {parent: "lead", machine: "box"},
		"self-same":     {parent: "", machine: "", nilHier: true},
		"self-alias":    {parent: "", machine: "", nilHier: true},
		"keep-node":     {parent: "node-parent", machine: "", nilHier: true},
		"keep-sub":      {parent: "sub-parent", machine: "hub"},
		"blocked-child": {parent: "", machine: ""},
		"malformed":     {parent: "", machine: "", nilHier: true},
		"empty":         {parent: "", machine: "", nilHier: true},
	}

	for _, r := range list {
		w := want[r.SessionID]
		if r.ParentSessionID != w.parent || r.ParentMachineID() != w.machine {
			t.Errorf("%s: got parent=(%q, %q), want (%q, %q)", r.SessionID, r.ParentSessionID, r.ParentMachineID(), w.parent, w.machine)
		}
		if w.nilHier && r.Hierarchy != nil {
			t.Errorf("%s: allocated Hierarchy unnecessarily: %+v", r.SessionID, r.Hierarchy)
		}
	}
	if list[7].AskingParentSessionID() != "runtime-parent" {
		t.Fatalf("blocked-child lost AskingParentSessionID: %q", list[7].AskingParentSessionID())
	}
}

func TestBackfillSpawnParentEmptyMachineFallsBackToRowMachine(t *testing.T) {
	self := proto.Session{MachineID: "mac", SessionID: "s1", SpawnFrom: "todo_1@mac/s1"}
	fleetinventory.BackfillSpawnParent("", &self, nil, nil)
	if self.ParentSessionID != "" || self.ParentMachineID() != "" {
		t.Fatalf("self-reference with empty machine arg was backfilled: %+v", self)
	}
	cross := proto.Session{MachineID: "mac", SessionID: "s2", SpawnFrom: "todo_1@box/lead"}
	fleetinventory.BackfillSpawnParent("", &cross, nil, nil)
	if cross.ParentSessionID != "lead" || cross.ParentMachineID() != "box" {
		t.Fatalf("cross-machine with empty machine arg = (%q, %q), want (lead, box)", cross.ParentSessionID, cross.ParentMachineID())
	}
}

func TestRestoreSavedAsideParent(t *testing.T) {
	for _, tc := range []struct {
		name, origin, ref, existing, want string
		assistant                         bool
	}{
		{"saved side", "aside", "parent", "", "parent", true},
		{"promoted side", "user", "", "", "", true},
		{"ordinary conversation", "user", "parent", "", "", true},
		{"self link", "aside", "side", "", "", true},
		{"existing parent", "aside", "parent", "known", "known", true},
		{"agent", "aside", "parent", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := proto.Session{SessionID: "side", Assistant: tc.assistant, Origin: tc.origin, OriginRef: tc.ref}
			row.SetParentAgentID(tc.existing)
			fleetinventory.RestoreAsideParent(&row)
			if got := row.ParentAgentID(); got != tc.want {
				t.Fatalf("parent=%q, want %q", got, tc.want)
			}
		})
	}
}
