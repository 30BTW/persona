package fleetinventory

import "testing"

func TestMergeLegacyKeepsTheRecordedParent(t *testing.T) {
	var x SubagentIndex
	x.Put("mac", "child", "hub", "parent", "a2a-1", "a2a")
	x.MergeLegacy("mac", "child", "box", "old-parent", "", "dispatch")
	if pm, ps, task, origin, _, _ := x.Get("mac", "child"); pm != "hub" || ps != "parent" || task != "a2a-1" || origin != "a2a" {
		t.Fatalf("legacy record replaced the link: %s/%s task %q origin %q", pm, ps, task, origin)
	}
	x.MarkIntroduced("mac", "started")
	x.MergeLegacy("mac", "started", "box", "lead", "", "dispatch")
	if _, ps, _, _, _, _ := x.Get("mac", "started"); ps != "lead" {
		t.Fatalf("a session without a parent must take the legacy one, got %q", ps)
	}
}
