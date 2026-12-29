package desk

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
)

// TestDependenciesCompleteFalseBlocksAutoStartAndEdges verifies a task whose dependency set was
// filtered by permissions is displayed but cannot be auto-dispatched or have its edges rewritten.
func TestDependenciesCompleteFalseBlocksAutoStartAndEdges(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根节点"})
	id := do(t, d, "create", args{"title": "受限任务"})
	f.depsIncomplete = map[string]bool{id: true}

	report := legacyAdvance(t, d, false)
	if strings.Contains(report, `"launched":[`) && !strings.Contains(report, `"launched":[]`) {
		t.Fatalf("incomplete dependencies must not launch: %s", report)
	}
	if len(f.starts) != 0 {
		t.Fatalf("starts = %+v, want none", f.starts)
	}

	fail(t, d, "patch", args{"node": id, "after": root})
	for _, body := range f.patchBodies {
		var sent map[string]any
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Fatal(err)
		}
		if _, ok := sent["after"]; ok {
			t.Fatalf("dependency patch must not be sent when incomplete: %s", body)
		}
	}
	err := d.with(t.Context(), true, func(o *op) error {
		_, e := o.agent(project{o.state.For("a")}, "launch", args{"node": id}, false)
		return e
	})
	if err == nil || !strings.Contains(err.Error(), "依赖未完整返回") {
		t.Fatalf("launch must report incomplete dependencies, got %v", err)
	}
}

// TestDependencyPatchConflictDoesNotOverwrite simulates a change after the snapshot: the fixture
// bumps the revision and answers 409; the desk must surface a refresh error and leave the server's
// dependency set untouched rather than replaying.
func TestDependencyPatchConflictDoesNotOverwrite(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根"})
	id := do(t, d, "create", args{"title": "节点", "after": root})
	before := graph.Find(f.list, id).After
	f.conflictOnce = map[string]bool{id: true}

	err := d.with(t.Context(), true, func(o *op) error {
		_, e := o.patch(id, ext.UpdateTodoRequest{After: &[]string{root, "other"}})
		return e
	})
	if err == nil || !strings.Contains(err.Error(), "刷新后重试") {
		t.Fatalf("want refresh conflict error, got %v", err)
	}
	after := graph.Find(f.list, id).After
	if len(after) != len(before) || (len(after) > 0 && after[0] != before[0]) {
		t.Fatalf("server dependency changed on conflict: before=%v after=%v", before, after)
	}
}

// TestConsecutiveDependencyPatchesUseReceiptRevision performs two patches to the same row in one
// operation; the receipt revision advances the local CAS value so the second write is accepted.
func TestConsecutiveDependencyPatchesUseReceiptRevision(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根"})
	id := do(t, d, "create", args{"title": "节点"})
	must(t, d.with(t.Context(), true, func(o *op) error {
		if err := o.load(); err != nil {
			return err
		}
		if _, err := o.patch(id, ext.UpdateTodoRequest{After: &[]string{root}}); err != nil {
			return err
		}
		// Second write to the same row in one operation must use the receipt revision.
		if _, err := o.patch(id, ext.UpdateTodoRequest{After: &[]string{root}}); err != nil {
			return err
		}
		return nil
	}))
	if got := graph.Find(f.list, id).After; len(got) != 1 {
		t.Fatalf("after = %v, want the same single edge", got)
	}
}

// TestVersionZeroIsSentExplicitly proves an omitted/zero revision still sends expected_version:0.
func TestVersionZeroIsSentExplicitly(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根"})
	id := do(t, d, "create", args{"title": "零版本"})
	f.setRevision(id, 0)
	do(t, d, "patch", args{"node": id, "after": root})

	var found map[string]any
	for _, raw := range f.patchBodies {
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body["after"]; ok {
			found = body
		}
	}
	if found == nil {
		t.Fatal("no dependency patch body")
	}
	if v, ok := found["expected_version"].(float64); !ok || v != 0 {
		t.Fatalf("expected_version = %v, want 0", found["expected_version"])
	}
}

// TestDoneReopenClearsLocalCompletion covers mergeConfirmed clearing DoneAt on a done=false receipt.
func TestDoneReopenClearsLocalCompletion(t *testing.T) {
	d, _ := setup(t)
	id := do(t, d, "create", args{"title": "完成重开"})
	must(t, d.with(t.Context(), true, func(o *op) error {
		if err := o.load(); err != nil {
			return err
		}
		done := true
		if _, err := o.patch(id, ext.UpdateTodoRequest{Done: &done}); err != nil {
			return err
		}
		if target := graph.Find(o.ts, id); target == nil || target.DoneAt == nil {
			t.Fatal("completion not merged")
		}
		reopen := false
		if _, err := o.patch(id, ext.UpdateTodoRequest{Done: &reopen}); err != nil {
			return err
		}
		target := graph.Find(o.ts, id)
		if target == nil || target.DoneAt != nil {
			t.Fatalf("reopen must clear DoneAt, got %+v", target)
		}
		return nil
	}))
}

// TestDependenciesCompleteControlLaunches is the positive control for the incomplete gate: a
// completed predecessor and complete dependency set allow launch.
func TestDependenciesCompleteControlLaunches(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根"})
	do(t, d, "done", args{"node": root})
	id := do(t, d, "create", args{"title": "节点", "after": root})
	_ = id
	do(t, d, "launch", args{"node": id})
	if len(f.starts) != 1 {
		t.Fatalf("starts = %+v, want one launch", f.starts)
	}
}

// TestDateOnlyDueConvertsToEndOfDayInHubZone verifies a calendar day is sent as the last second of
// that day in the hub timezone, never as midnight (which would appear overdue from 00:00).
func TestDateOnlyDueConvertsToEndOfDayInHubZone(t *testing.T) {
	d, f := setup(t)
	id := do(t, d, "create", args{"title": "截止日"})
	do(t, d, "patch", args{"node": id, "due": "2026-12-29"})

	node := graph.Find(f.list, id)
	if node == nil || node.DueAt == nil {
		t.Fatalf("due not stored: %+v", node)
	}
	want := time.Date(2026, 12, 29, 23, 59, 59, 0, time.UTC)
	if !node.DueAt.Equal(want) {
		t.Fatalf("due_at = %s, want %s", node.DueAt.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	var last map[string]any
	if len(f.patchBodies) == 0 {
		t.Fatal("missing patch body")
	}
	if err := json.Unmarshal(f.patchBodies[len(f.patchBodies)-1], &last); err != nil {
		t.Fatal(err)
	}
	if last["due_at"] != "2026-12-29T23:59:59Z" {
		t.Fatalf("due_at body = %v", last["due_at"])
	}
	if _, ok := last["due_date"]; ok {
		t.Fatalf("core task patch must not send due_date: %v", last)
	}
}

// TestNarrowReceiptDoesNotWipePlanning verifies a narrow TaskWritten receipt only merges the fields
// the patch changed and preserves the dependency/agent projection in memory.
func TestNarrowReceiptDoesNotWipePlanning(t *testing.T) {
	d, f := setup(t)
	f.list = append(f.list, ext.Todo{
		ID: "n1", Title: "节点", Project: "a", Notes: "说明", After: []string{"p1"},
		Agents: []ext.TodoAgent{{MachineID: "m", SessionID: "s"}},
	})
	must(t, d.with(t.Context(), true, func(o *op) error {
		if err := o.load(); err != nil {
			return err
		}
		title := "新标题"
		target, err := o.patch("n1", ext.UpdateTodoRequest{Title: &title})
		if err != nil {
			return err
		}
		if len(target.After) != 1 || target.After[0] != "p1" {
			t.Fatalf("After wiped by narrow receipt: %+v", target.After)
		}
		if target.Notes != "说明" || len(target.Agents) != 1 {
			t.Fatalf("planning fields wiped: notes=%q agents=%d", target.Notes, len(target.Agents))
		}
		return nil
	}))
}

// TestDependencyPatchReReadAndSendsVersion verifies the dependency mutation re-reads the row and
// sends expected_version from the detail revision.
func TestDependencyPatchReReadAndSendsVersion(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根"})
	id := do(t, d, "create", args{"title": "依赖节点"})
	do(t, d, "patch", args{"node": id, "after": root})

	var body map[string]any
	found := false
	for _, raw := range f.patchBodies {
		var sent map[string]any
		if err := json.Unmarshal(raw, &sent); err != nil {
			t.Fatal(err)
		}
		if _, ok := sent["after"]; ok {
			body = sent
			found = true
		}
	}
	if !found {
		t.Fatalf("no dependency patch body: %v", f.patchBodies)
	}
	if body["expected_version"] == nil {
		t.Fatalf("expected_version missing: %v", body)
	}
}

// TestLegacyRouteKeepsDayDateOnCreateAndUpdate verifies the old /todos route and personal items
// keep the original due_date instead of receiving the task-only due_at instant conversion.
func TestLegacyRouteKeepsDayDateOnCreateAndUpdate(t *testing.T) {
	d, f := setup(t)
	f.legacy = true
	id := do(t, d, "create", args{"title": "旧接口日期", "due": "2026-12-29"})
	do(t, d, "patch", args{"node": id, "due": "2026-12-30"})

	if len(f.postBodies) == 0 {
		t.Fatal("missing create body")
	}
	var created map[string]any
	if err := json.Unmarshal(f.postBodies[0], &created); err != nil {
		t.Fatal(err)
	}
	if created["due_date"] != "2026-12-29" || created["due_at"] != nil {
		t.Fatalf("legacy create must preserve due_date: %v", created)
	}
	var patched map[string]any
	if err := json.Unmarshal(f.patchBodies[len(f.patchBodies)-1], &patched); err != nil {
		t.Fatal(err)
	}
	if patched["due_date"] != "2026-12-30" {
		t.Fatalf("legacy patch must preserve due_date, got %v", patched)
	}
	if _, ok := patched["due_at"]; ok {
		t.Fatalf("legacy patch must not convert to due_at: %v", patched)
	}
}
