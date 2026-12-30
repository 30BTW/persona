package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type resumeRow struct {
	startedAt      time.Time
	cwd            string
	pendingSwitch  *proto.PendingSwitch
	pendingHandoff *recordwire.Handoff
	engineHistory  []proto.EngineLeg
	freshFork      bool
	pendingModel   *recordwire.QueuedModel
}

func resumeFieldSet(r *resumeRow) ResumeFieldSet {
	return NewResumeFieldSet(&r.startedAt, &r.cwd, &r.pendingSwitch, &r.pendingHandoff,
		&r.engineHistory, &r.freshFork, &r.pendingModel)
}

func newResumeRow(model *recordwire.QueuedModel) *resumeRow {
	return &resumeRow{startedAt: time.Unix(100, 0).UTC(), cwd: "/w", pendingModel: model}
}

func TestResumeInheritKeepsCurrentFieldsAndFailsOnlySameInstance(t *testing.T) {
	base := time.Unix(100, 0).UTC()
	pick := func(at time.Duration, model string) *recordwire.QueuedModel {
		return &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: model, At: base.Add(at)}}
	}
	gone := "gone"

	t.Run("stored pick still current is failed", func(t *testing.T) {
		a := pick(time.Second, "opus")
		v, prev := newResumeRow(a), newResumeRow(a)
		failed := ResumeInherit(resumeFieldSet(v), resumeFieldSet(prev), a, false, false, gone)
		if failed == nil || failed.Error != gone {
			t.Fatalf("captured pick not failed: %+v", failed)
		}
		if v.pendingModel == a {
			t.Fatal("the stored pointer was reused instead of the failed marker")
		}
	})

	t.Run("newer same-name instance survives", func(t *testing.T) {
		a := pick(time.Second, "opus")
		b := pick(2*time.Second, "opus")
		v, prev := newResumeRow(nil), newResumeRow(b)
		if failed := ResumeInherit(resumeFieldSet(v), resumeFieldSet(prev), a, false, false, gone); failed != nil {
			t.Fatalf("a newer instance was failed: %+v", failed)
		}
		if v.pendingModel != b {
			t.Fatalf("pending model = %p, want %p", v.pendingModel, b)
		}
	})

	t.Run("cancellation leaves no pick", func(t *testing.T) {
		a := pick(time.Second, "opus")
		v, prev := newResumeRow(nil), newResumeRow(nil)
		if failed := ResumeInherit(resumeFieldSet(v), resumeFieldSet(prev), a, false, false, gone); failed != nil || v.pendingModel != nil {
			t.Fatalf("cancellation not inherited: failed=%+v model=%+v", failed, v.pendingModel)
		}
	})

	t.Run("memory pick current in book is failed", func(t *testing.T) {
		a := pick(time.Second, "opus")
		v, prev := newResumeRow(nil), newResumeRow(nil)
		if failed := ResumeInherit(resumeFieldSet(v), resumeFieldSet(prev), a, true, true, gone); failed == nil || failed.Error != gone {
			t.Fatalf("memory pick not failed: %+v", failed)
		}
	})

	t.Run("memory pick replaced or switched survives", func(t *testing.T) {
		a := pick(time.Second, "opus")
		v, prev := newResumeRow(nil), newResumeRow(nil)
		prev.pendingSwitch = &proto.PendingSwitch{Launcher: "work"}
		if failed := ResumeInherit(resumeFieldSet(v), resumeFieldSet(prev), a, true, false, gone); failed != nil {
			t.Fatalf("a stale memory pick was failed: %+v", failed)
		}
		if v.pendingSwitch == nil || v.pendingSwitch.Launcher != "work" {
			t.Fatal("the pending switch was dropped")
		}
	})

	t.Run("later-writer fields are inherited", func(t *testing.T) {
		started := base.Add(-time.Hour)
		sw := &proto.PendingSwitch{Launcher: "work"}
		handoff := &recordwire.Handoff{Text: "later"}
		legs := []proto.EngineLeg{{SessionID: "other"}}
		fresh := true
		captured := pick(time.Second, "opus")
		newer := pick(2*time.Second, "opus")
		v := newResumeRow(nil)
		v.startedAt = base
		v.cwd = "/w"
		prev := &resumeRow{startedAt: started, cwd: "/w", pendingSwitch: sw,
			pendingHandoff: handoff, engineHistory: legs, freshFork: fresh, pendingModel: newer}
		if failed := ResumeInherit(resumeFieldSet(v), resumeFieldSet(prev), captured, false, false, gone); failed != nil {
			t.Fatalf("newer pick failed unexpectedly: %+v", failed)
		}
		if v.pendingModel != newer {
			t.Fatalf("pending model = %p, want the current %p", v.pendingModel, newer)
		}
		if !v.startedAt.Equal(started) || v.cwd != "/w" || v.pendingSwitch != sw ||
			v.pendingHandoff != handoff || !reflect.DeepEqual(v.engineHistory, legs) || !v.freshFork {
			t.Fatalf("inheritance lost a later-writer field: %+v", v)
		}
	})
}

func ptr[T any](v T) *T { return &v }

func TestRestoreLaunchFields(t *testing.T) {
	started := time.Unix(100, 0).UTC()
	policy := &recordwire.MCPPolicy{Mode: "x"}
	boundaries := &proto.BoundaryConstraints{NoOutwardSend: true}
	restore := NewLaunchRestore("claude", "/r", started, "model", "fp", "effort", modelhttp.Source{},
		"plan", "runtime", policy, true, boundaries, "r1", true)

	t.Run("had row merges and copies credentials", func(t *testing.T) {
		launcher, cwd := "current", "/c"
		startedAt := time.Unix(1, 0).UTC()
		model, fingerprint, effort, planThen, engineRuntime := "old", "ofp", "oe", "plan", "ort"
		havePolicy := &recordwire.MCPPolicy{Mode: "old"}
		readonly := false
		haveBoundaries := &proto.BoundaryConstraints{NoGitPushMerge: true}
		runtime, sandbox := "", false
		pending := &proto.PendingSwitch{Launcher: "work"}
		RestoreLaunchFields(restore, true, "claude",
			&launcher, &cwd, &startedAt, &model, &fingerprint, &effort, &planThen, &engineRuntime,
			&havePolicy, &readonly, &haveBoundaries, &runtime, &sandbox, &pending)
		if launcher != "claude" || cwd != "/r" || !startedAt.Equal(started) ||
			model != "model" || fingerprint != "fp" || effort != "effort" ||
			planThen != "plan" || engineRuntime != "runtime" {
			t.Fatalf("restored fields: %q %q %v %q %q %q %q %q", launcher, cwd, startedAt, model, fingerprint, effort, planThen, engineRuntime)
		}
		if havePolicy.Mode != "x" || havePolicy == policy {
			t.Fatalf("MCP policy not copied: %+v", havePolicy)
		}
		if !readonly {
			t.Fatal("dispatch readonly not merged")
		}
		if !haveBoundaries.NoOutwardSend || !haveBoundaries.NoGitPushMerge {
			t.Fatalf("boundaries not merged: %+v", haveBoundaries)
		}
		if runtime != "r1" || !sandbox {
			t.Fatalf("readonly binding not merged: %q %v", runtime, sandbox)
		}
		if pending != nil {
			t.Fatal("pending switch survived rollback")
		}
		// Mutating the captured credential after restore must not reach the row.
		policy.Mode = "mutated"
		if havePolicy.Mode != "x" {
			t.Fatal("the row aliases the captured MCP policy")
		}
	})

	t.Run("missing credential fields keep the row", func(t *testing.T) {
		empty := NewLaunchRestore("", "", time.Time{}, "", "", "", modelhttp.Source{}, "", "", nil, false, nil, "", false)
		launcher, cwd := "current", "/c"
		startedAt := time.Unix(2, 0).UTC()
		model, fingerprint, effort, planThen, engineRuntime := "m", "f", "e", "p", "rt"
		readonly := true
		boundaries := &proto.BoundaryConstraints{}
		runtime, sandbox := "r2", true
		pending := &proto.PendingSwitch{}
		RestoreLaunchFields(empty, true, "claude",
			&launcher, &cwd, &startedAt, &model, &fingerprint, &effort, &planThen, &engineRuntime,
			ptr(&recordwire.MCPPolicy{}), &readonly, &boundaries, &runtime, &sandbox, &pending)
		if launcher != "current" || cwd != "/c" || !startedAt.Equal(time.Unix(2, 0).UTC()) {
			t.Fatalf("non-empty row fields were clobbered: %q %q %v", launcher, cwd, startedAt)
		}
	})

	t.Run("no row resets launcher family", func(t *testing.T) {
		launcher, cwd, model, fingerprint, effort := "work", "/c", "m", "f", "e"
		planThen, engineRuntime, readonlyRuntime := "", "", ""
		var pending *proto.PendingSwitch
		RestoreLaunchFields(restore, false, "back",
			&launcher, &cwd, ptr(time.Time{}), &model, &fingerprint, &effort,
			&planThen, &engineRuntime, ptr(&recordwire.MCPPolicy{}), ptr(false), ptr(&proto.BoundaryConstraints{}),
			&readonlyRuntime, ptr(false), &pending)
		if launcher != "back" || model != "" || fingerprint != "" || effort != "" || pending != nil {
			t.Fatalf("reset: %q %q %q %q %v", launcher, model, fingerprint, effort, pending)
		}
	})
}

func TestMergeSwitchFieldsOwnership(t *testing.T) {
	incoming := func() *SwitchFieldSet {
		launcher, model, effort, cwd := "work", "gpt", "high", "/in"
		started := time.Unix(1, 0).UTC()
		sw := &proto.PendingSwitch{Launcher: "work"}
		history := []proto.EngineLeg{{SessionID: "old"}}
		policy := &recordwire.MCPPolicy{Mode: "in"}
		readonly := true
		boundaries := &proto.BoundaryConstraints{NoOutwardSend: true}
		runtime, sandbox := "r1", false
		pendingModel := &recordwire.QueuedModel{Model: "gpt"}
		handoff := &recordwire.Handoff{Text: "h"}
		engineRuntime := "engine"
		remote, visitor := true, false
		taint := &proto.ContentTaint{SourceClass: proto.TaintSourceInbox, Origin: "in", Hops: 1}
		clear := false
		return NewSwitchFieldSet(
			ptr(modelhttp.Source{}), &launcher, &model, ptr("fp"), &effort, &cwd, ptr("plan"), ptr("pane"),
			&engineRuntime, &started, &sw, &readonly, &boundaries, &runtime, &sandbox, &pendingModel,
			&history, &handoff, &policy, &remote, &visitor, &taint, &clear)
	}
	current := func() *SwitchFieldSet {
		launcher, model, effort, cwd := "claude", "opus", "low", "/cur"
		started := time.Unix(0, 0).UTC()
		sw := (*proto.PendingSwitch)(nil)
		var history []proto.EngineLeg
		var pendingModel *recordwire.QueuedModel
		var handoff *recordwire.Handoff
		policy := &recordwire.MCPPolicy{Mode: "cur"}
		readonly := false
		boundaries := &proto.BoundaryConstraints{NoGitPushMerge: true}
		runtime, sandbox := "r2", true
		engineRuntime := "old"
		remote, visitor := false, true
		taint := &proto.ContentTaint{SourceClass: proto.TaintSourceWeb, Origin: "cur", Hops: 2}
		clear := true
		return NewSwitchFieldSet(
			ptr(modelhttp.Source{}), &launcher, &model, ptr("fp"), &effort, &cwd, ptr("plan"), ptr("pane"),
			&engineRuntime, &started, &sw, &readonly, &boundaries, &runtime, &sandbox, &pendingModel,
			&history, &handoff, &policy, &remote, &visitor, &taint, &clear)
	}
	cur, in := current(), incoming()
	MergeSwitchFields(cur, in)
	if *cur.launcher != "work" || *cur.model != "gpt" || *cur.cwd != "/in" || *cur.engineRuntime != "engine" {
		t.Fatalf("switch fields not adopted: %+v", cur)
	}
	if !*cur.dispatchReadonly || !(*cur.boundaries).NoGitPushMerge || !(*cur.boundaries).NoOutwardSend {
		t.Fatal("read-only evidence not merged")
	}
	if *cur.readonlyRuntime != "r2" || !*cur.readonlySandbox {
		t.Fatalf("readonly binding not kept/merged: %q %v", *cur.readonlyRuntime, *cur.readonlySandbox)
	}
	if *cur.mcpPolicy == nil || (*cur.mcpPolicy).Mode != "in" || cur.mcpPolicy == in.mcpPolicy {
		t.Fatalf("MCP policy not copied: %+v", cur.mcpPolicy)
	}
	if *cur.remoteAgent != true || *cur.visitor != true || *cur.contentTaintCleared {
		t.Fatal("boolean/taint merge wrong")
	}
}

func TestEngineSwitchSmallPatches(t *testing.T) {
	history := []proto.EngineLeg{{SessionID: "a"}}
	sw := &proto.PendingSwitch{Launcher: "x"}
	if ClearEngineSwitchHistory(&history, &sw) != true || history != nil || sw != nil {
		t.Fatal("history/switch not cleared")
	}
	if ClearEngineSwitchHistory(&history, &sw) != false {
		t.Fatal("empty patch reported a change")
	}

	handoff := &recordwire.Handoff{Text: "h"}
	pane := "w1:p1"
	ReleaseEngineSession(&history, &sw, &handoff, &pane, "w1:p1")
	if history != nil || sw != nil || handoff != nil || pane != "" {
		t.Fatal("release did not clear")
	}

	claim := &recordwire.Handoff{Text: "other"}
	current := &recordwire.Handoff{Text: "h"}
	if ConsumeHandoff(&current, claim) {
		t.Fatal("a different instance was consumed")
	}
	if !ConsumeHandoff(&current, nil) || current != nil {
		t.Fatal("nil claim should consume current")
	}
	if SetEngineHistory(&history, nil) {
		t.Fatal("nil-to-nil history changed")
	}
	if !ResumePickIsCurrent(nil, &recordwire.QueuedModel{}) {
		t.Fatal("empty slot should count as current")
	}
}
