package desk

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

// seedCrossProject appends a predecessor outside the workbench project to the task list and
// seeds a project-owned node that references it. The fixture serves it as a planning row, so
// the snapshot keeps a satisfied cross-project prerequisite in planning.after.
func seedCrossProject(t *testing.T, d *Desk, f *fixture, id, prevID string, prevDone bool) {
	t.Helper()
	prev := ext.Todo{ID: prevID, Title: "外部前驱 " + prevID}
	if prevDone {
		done := f.now
		prev.DoneAt = &done
		prev.DoneBy = "review"
	}
	f.list = append(f.list, prev)
	node := ext.Todo{ID: id, Title: "测试验证节点", After: []string{prevID}}
	f.list = append(f.list, node)
	d.state.NodeProject[id] = "a"
}

func workspaceNode(t *testing.T, d *Desk, id string) map[string]any {
	t.Helper()
	var node map[string]any
	must(t, d.with(t.Context(), true, func(o *op) error {
		p, err := o.profile("a")
		if err != nil {
			return err
		}
		v, err := o.workspace(p, false, "")
		if err != nil {
			return err
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		var ws struct {
			Nodes []map[string]any `json:"nodes"`
		}
		if err := json.Unmarshal(raw, &ws); err != nil {
			return err
		}
		for _, n := range ws.Nodes {
			if n["id"] == id {
				node = n
				return nil
			}
		}
		return errors.New("node missing from workspace")
	}))
	if node == nil {
		t.Fatalf("node %s not present in workspace", id)
	}
	return node
}

func graphFind(ts []ext.Todo, id string) *ext.Todo {
	for i := range ts {
		if ts[i].ID == id {
			return &ts[i]
		}
	}
	return nil
}

// TestCrossProjectSatisfiedPredecessorReady covers bundle.go ready/progress: a completed
// predecessor outside the project still counts once found in the snapshot and accepted.
func TestCrossProjectSatisfiedPredecessorReady(t *testing.T) {
	d, f := setup(t)
	seedCrossProject(t, d, f, "child", "xp-done", true)

	node := workspaceNode(t, d, "child")
	if ready, _ := node["ready"].(bool); !ready {
		t.Fatalf("ready = %v, want true for satisfied cross-project predecessor", node["ready"])
	}
	if progress, _ := node["progress"].(float64); progress != 100 {
		t.Fatalf("progress = %v, want 100", node["progress"])
	}
}

// TestCrossProjectSatisfiedPredecessorManualLaunch covers nodes.go launch gating.
func TestCrossProjectSatisfiedPredecessorManualLaunch(t *testing.T) {
	d, f := setup(t)
	seedCrossProject(t, d, f, "child", "xp-done", true)

	must(t, d.with(t.Context(), true, func(o *op) error {
		p := project{o.state.For("a")}
		_, err := o.agent(p, "launch", args{"node": "child"}, false)
		return err
	}))
	if len(f.starts) != 1 {
		t.Fatalf("starts = %+v, want one manual launch", f.starts)
	}
}

// TestCrossProjectSatisfiedPredecessorFleetLaunch covers fleet.go auto dispatch.
func TestCrossProjectSatisfiedPredecessorFleetLaunch(t *testing.T) {
	d, f := setup(t)
	seedCrossProject(t, d, f, "child", "xp-done", true)

	report := legacyAdvance(t, d, false)
	if len(f.starts) != 1 {
		t.Fatalf("starts = %+v, want one auto launch: %s", f.starts, report)
	}
}

// TestCrossProjectSatisfiedPredecessorAdvances covers automation.go successor advancement.
func TestCrossProjectSatisfiedPredecessorAdvances(t *testing.T) {
	d, f := setup(t)
	seedCrossProject(t, d, f, "child", "xp-done", true)

	must(t, d.with(t.Context(), true, func(o *op) error {
		if err := o.load(); err != nil {
			return err
		}
		prev := graphFind(o.ts, "xp-done")
		if prev == nil {
			t.Fatal("external predecessor missing from snapshot")
		}
		p := project{o.state.For("a")}
		return o.advance(p, *prev)
	}))
	if len(f.starts) != 1 {
		t.Fatalf("starts = %+v, want advancement launch", f.starts)
	}
}

// TestCrossProjectOpenPredecessorBlocks keeps unmet cross-project predecessors blocking both
// manual launch and auto dispatch and shows the node not ready.
func TestCrossProjectOpenPredecessorBlocks(t *testing.T) {
	d, f := setup(t)
	seedCrossProject(t, d, f, "child", "xp-open", false)

	err := d.with(t.Context(), true, func(o *op) error {
		p := project{o.state.For("a")}
		_, e := o.agent(p, "launch", args{"node": "child"}, false)
		return e
	})
	if err == nil || !strings.Contains(err.Error(), "前驱尚未完成") {
		t.Fatalf("open cross-project predecessor must block launch, got %v", err)
	}
	if len(f.starts) != 0 {
		t.Fatalf("starts = %+v, want none", f.starts)
	}
	if report := legacyAdvance(t, d, false); strings.Contains(report, `"launched":[`) && !strings.Contains(report, `"launched":[]`) {
		t.Fatalf("fleet must not launch: %s", report)
	}
	node := workspaceNode(t, d, "child")
	if ready, _ := node["ready"].(bool); ready {
		t.Fatalf("ready = true, want false: %v", node)
	}
}

// TestMissingPredecessorBlocks verifies an id absent from the snapshot blocks start even when
// the server's dependencies_complete flag is true.
func TestMissingPredecessorBlocks(t *testing.T) {
	d, f := setup(t)
	f.list = append(f.list, ext.Todo{ID: "child2", Title: "缺前置", After: []string{"ghost-missing"}})
	d.state.NodeProject["child2"] = "a"

	err := d.with(t.Context(), true, func(o *op) error {
		p := project{o.state.For("a")}
		_, e := o.agent(p, "launch", args{"node": "child2"}, false)
		return e
	})
	if err == nil || !strings.Contains(err.Error(), "前驱尚未完成") {
		t.Fatalf("missing predecessor must block launch, got %v", err)
	}
	if report := legacyAdvance(t, d, false); strings.Contains(report, `"launched":[`) && !strings.Contains(report, `"launched":[]`) {
		t.Fatalf("fleet must not launch with missing predecessor: %s", report)
	}
	node := workspaceNode(t, d, "child2")
	if ready, _ := node["ready"].(bool); ready {
		t.Fatalf("ready = true, want false: %v", node)
	}
}

// TestDependencyEditKeepsSatisfiedPredecessor verifies the task route keeps completed
// prerequisites in after, so editing the set writes the full list back instead of dropping them.
func TestDependencyEditKeepsSatisfiedPredecessor(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "根节点"})
	do(t, d, "done", args{"node": root})
	id := do(t, d, "create", args{"title": "节点"})
	do(t, d, "patch", args{"node": id, "after": root})

	// The predecessor is satisfied but remains in the editable after set; rewrite it unchanged.
	do(t, d, "patch", args{"node": id, "after": root})
	var body map[string]any
	for _, raw := range f.patchBodies {
		var sent map[string]any
		if err := json.Unmarshal(raw, &sent); err != nil {
			t.Fatal(err)
		}
		if _, ok := sent["after"]; ok {
			body = sent
		}
	}
	if body == nil {
		t.Fatalf("no dependency patch sent: %v", f.patchBodies)
	}
	after, _ := body["after"].([]any)
	if len(after) != 1 || after[0] != root {
		t.Fatalf("PATCH after = %v, want satisfied predecessor retained", body["after"])
	}
	if got := graphFind(f.list, id); got == nil || len(got.After) != 1 || got.After[0] != root {
		t.Fatalf("server-side dependency lost: %+v", got)
	}
}

// TestRequireAcceptedAfterAppliesToCrossProjectPredecessor proves acceptance is evaluated
// against the predecessor itself regardless of project, and that blockers alone are not trusted.
func TestRequireAcceptedAfterAppliesToCrossProjectPredecessor(t *testing.T) {
	d, f := setup(t)
	seedCrossProject(t, d, f, "child", "xp-soft", true)
	for i := range f.list {
		switch f.list[i].ID {
		case "child":
			f.list[i].RequireAcceptedAfter = true
		case "xp-soft":
			f.list[i].DoneBy = "done" // completed but not review-accepted
		}
	}

	err := d.with(t.Context(), true, func(o *op) error {
		p := project{o.state.For("a")}
		_, e := o.agent(p, "launch", args{"node": "child"}, false)
		return e
	})
	if err == nil || !strings.Contains(err.Error(), "前驱尚未完成") {
		t.Fatalf("non-accepted external predecessor must block, got %v", err)
	}

	for i := range f.list {
		if f.list[i].ID == "xp-soft" {
			f.list[i].DoneBy = "review"
		}
	}
	must(t, d.with(t.Context(), true, func(o *op) error {
		p := project{o.state.For("a")}
		_, e := o.agent(p, "launch", args{"node": "child"}, false)
		return e
	}))
	if len(f.starts) != 1 {
		t.Fatalf("starts = %+v, want one launch after acceptance", f.starts)
	}
}
