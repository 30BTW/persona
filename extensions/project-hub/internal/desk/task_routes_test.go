package desk

import (
	"strings"
	"testing"
)

// TestTaskRoutesOnlyOnCurrentHub verifies the workbench list, create, edit and agent links use
// the /api/v1/tasks domain on a current hub, with no legacy /api/v1/todos request.
func TestTaskRoutesOnlyOnCurrentHub(t *testing.T) {
	d, f := setup(t)

	id := do(t, d, "create", args{"title": "节点"})
	do(t, d, "patch", args{"node": id, "title": "新标题"})
	do(t, d, "attach", args{"node": id, "machine": "lab", "session": "sess-1"})
	do(t, d, "detach", args{"node": id, "machine": "lab", "session": "sess-1"})

	var sawList, sawCreate, sawPatch, sawAttach bool
	for _, call := range f.calls {
		fields := strings.Fields(call)
		if len(fields) >= 2 && (fields[1] == "todos" || strings.HasPrefix(fields[1], "todos/")) {
			t.Fatalf("capable hub must not call legacy routes: %v", f.calls)
		}
		switch {
		case call == "GET tasks":
			sawList = true
		case call == "POST tasks":
			sawCreate = true
		case strings.HasPrefix(call, "PATCH tasks/"):
			sawPatch = true
		case strings.HasPrefix(call, "PUT tasks/"):
			sawAttach = true
		}
	}
	if !sawList || !sawCreate || !sawPatch || !sawAttach {
		t.Fatalf("missing expected task routes: list=%v create=%v patch=%v attach=%v calls=%v",
			sawList, sawCreate, sawPatch, sawAttach, f.calls)
	}
}
