package record

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func sameID(id string) string { return id }

// A resumed Claude start takes what later writers own from the record as it is when the start is written, and fails only
// the very pick it was made for.
func TestResumedStartKeepsCurrentFieldsAndFailsOnlyItsPick(t *testing.T) {
	base := time.Unix(100, 0).UTC()
	pick := func(at time.Duration) *recordwire.QueuedModel {
		return &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: "opus", At: base.Add(at)}}
	}
	yes, no := func(string) bool { return true }, func(string) bool { return false }
	captured, newer := pick(time.Second), pick(2*time.Second)
	waits := &proto.PendingSwitch{Launcher: "work"}
	for _, tc := range []struct {
		name   string
		stored *recordwire.QueuedModel // the record's as the start is written
		waits  *proto.PendingSwitch
		pick   func(read PickClaim) *ResumePick
		failed bool
		want   *recordwire.QueuedModel // unless failed
	}{
		{"a stored pick still current", captured, nil, func(read PickClaim) *ResumePick { p, _ := read.Resume("gone"); return p }, true, nil},
		{"a newer pick of the same model", newer, nil, func(PickClaim) *ResumePick { p, _ := PickClaim{captured}.Resume("gone"); return p }, false, newer},
		{"a cancelled pick", nil, nil, func(PickClaim) *ResumePick { p, _ := PickClaim{captured}.Resume("gone"); return p }, false, nil},
		{"a pick the book still holds", nil, nil, func(PickClaim) *ResumePick { return MemoryPick(captured, yes, "gone") }, true, nil},
		{"a pick the book replaced", nil, nil, func(PickClaim) *ResumePick { return MemoryPick(captured, no, "gone") }, false, nil},
		{"a pick of the book and a switch since", nil, waits, func(PickClaim) *ResumePick { return MemoryPick(captured, yes, "gone") }, false, nil},
		{"a pick of the book and a newer one stored", newer, nil, func(PickClaim) *ResumePick { return MemoryPick(captured, yes, "gone") }, false, newer},
		{"no pick at all", nil, nil, func(PickClaim) *ResumePick { return MemoryPick(nil, nil, "gone") }, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handoff, legs := &recordwire.Handoff{Text: "later"}, []proto.EngineLeg{{SessionID: "other"}}
			seen := &recordwire.Ultracode{LostDismissed: true}
			s := testStore(map[string]wireRow{"s": {Launcher: "cl", Cwd: "/w", StartedAt: base.Add(-time.Hour), PendingModel: tc.stored, PendingSwitch: tc.waits,
				PendingHandoff: handoff, EngineHistory: legs, FreshFork: true, Ultracode: seen}})
			_, read, _ := s.ResumeRead("s")
			p := tc.pick(read)
			clear := s.StartClaude("s", sameID, NewStartPlace(recordwire.StartHost{Pane: "p"}, nil, nil), "cl", "/w", recordwire.TerminalExecution{}, modelhttp.Source{}, recordwire.ClaudeStart{}, p)
			got, _ := s.stored("s")
			if !got.StartedAt.Equal(base.Add(-time.Hour)) || got.PendingSwitch != tc.waits || got.PendingHandoff != handoff || !reflect.DeepEqual(got.EngineHistory, legs) || !got.FreshFork || got.Ultracode != seen {
				t.Errorf("a later writer's field was lost: %+v", got)
			}
			if clear != tc.failed {
				t.Errorf("clear = %v, want %v", clear, tc.failed)
			}
			if tc.failed {
				if got.PendingModel == nil || got.PendingModel == captured || got.PendingModel.Error != "gone" || captured.Error != "" {
					t.Errorf("the pick was not replaced by a failed one: %+v", got.PendingModel)
				}
			} else if got.PendingModel != tc.want {
				t.Errorf("pending model = %p, want %p", got.PendingModel, tc.want)
			}
		})
	}
	book := MemoryPick(captured, yes, "gone")
	if !book.Settles(nil) || !book.Settles(captured) || book.Settles(newer) || MemoryPick(nil, nil, "").Settles(nil) {
		t.Error("a pick settles its own slot or an empty one, and no other")
	}
	if !book.MadeAt(captured.At) || book.MadeAt(newer.At) {
		t.Error("a retry belongs to the pick made at its time")
	}
}

func TestUndoLaunchSwitchMergesTheCredential(t *testing.T) {
	started := time.Unix(100, 0).UTC()
	policy := &recordwire.MCPPolicy{Mode: "x"}
	restore := viewOf("s", wireRow{Launcher: "claude", Cwd: "/r", StartedAt: started, Model: "model", ModelFingerprint: "fp", ModelEffort: "effort", PlanThen: "plan",
		EngineRuntime: "runtime", MCPPolicy: policy, DispatchReadonly: true, BoundaryConstraints: &proto.BoundaryConstraints{NoOutwardSend: true},
		EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}).LaunchRestore()
	now := wireRow{Launcher: "current", Cwd: "/c", StartedAt: time.Unix(1, 0).UTC(), Model: "old", ModelFingerprint: "ofp", ModelEffort: "oe", EngineRuntime: "ort",
		MCPPolicy: &recordwire.MCPPolicy{Mode: "old"}, BoundaryConstraints: &proto.BoundaryConstraints{NoGitPushMerge: true}, PendingSwitch: &proto.PendingSwitch{Launcher: "work"}}

	s := testStore(map[string]wireRow{"s": now})
	policy.Mode = "mutated" // the credential is its own
	s.UndoLaunchSwitch("s", restore, true, "other")
	got, _ := s.stored("s")
	if got.Launcher != "claude" || got.Cwd != "/r" || !got.StartedAt.Equal(started) || got.Model != "model" || got.ModelFingerprint != "fp" || got.ModelEffort != "effort" ||
		got.PlanThen != "plan" || got.EngineRuntime != "runtime" || got.MCPPolicy.Mode != "x" {
		t.Errorf("restored %+v", got)
	}
	if !got.DispatchReadonly || !got.BoundaryConstraints.NoOutwardSend || !got.BoundaryConstraints.NoGitPushMerge || got.EnforceReadonlyRuntime != "r1" || !got.EnforceReadonlyOSSandbox {
		t.Errorf("a restriction was not merged: %+v", got)
	}
	if got.PendingSwitch != nil {
		t.Error("the failed switch survived its rollback")
	}

	s = testStore(map[string]wireRow{"s": now})
	s.UndoLaunchSwitch("s", View{}.LaunchRestore(), true, "other")
	if got, _ = s.stored("s"); got.Launcher != "current" || got.Cwd != "/c" || !got.StartedAt.Equal(now.StartedAt) || got.MCPPolicy.Mode != "old" {
		t.Errorf("an empty credential field replaced the record's: %+v", got)
	}

	s = testStore(map[string]wireRow{"s": now})
	s.UndoLaunchSwitch("s", restore, false, "back")
	if got, _ = s.stored("s"); got.Launcher != "back" || got.Model != "" || got.ModelFingerprint != "" || got.ModelEffort != "" || got.PendingSwitch != nil || got.Cwd != "/c" {
		t.Errorf("reset to %+v", got)
	}
}

func TestAdoptSwitchTakesOnlyWhatTheSwitchOwns(t *testing.T) {
	policy := &recordwire.MCPPolicy{Mode: "in"}
	incoming := wireRow{Launcher: "work", Model: "gpt", Cwd: "/in", StartedAt: time.Unix(1, 0).UTC(), EngineRuntime: "engine", MCPPolicy: policy, DispatchReadonly: true,
		BoundaryConstraints: &proto.BoundaryConstraints{NoOutwardSend: true}, EnforceReadonlyRuntime: "r1", RemoteAgent: true, Origin: "theirs",
		ContentTaint: &proto.ContentTaint{SourceClass: proto.TaintSourceInbox, Origin: "in", Hops: 1}}
	s := testStore(map[string]wireRow{"s": {Launcher: "claude", Model: "opus", Cwd: "/cur", EngineRuntime: "old", MCPPolicy: &recordwire.MCPPolicy{Mode: "cur"},
		BoundaryConstraints: &proto.BoundaryConstraints{NoGitPushMerge: true}, EnforceReadonlyRuntime: "r2", EnforceReadonlyOSSandbox: true, Visitor: true, Origin: "ours"}})
	s.SetContentTaint("s", nil, true)
	s.AdoptSwitch(savedOf("s", incoming))
	got := sampleOf(s.rows["s"])
	if got.Launcher != "work" || got.Model != "gpt" || got.Cwd != "/in" || got.EngineRuntime != "engine" || got.MCPPolicy.Mode != "in" || got.MCPPolicy == policy {
		t.Errorf("a field the switch owns was not taken: %+v", got)
	}
	if got.Origin != "ours" {
		t.Errorf("a field the switch does not own was taken: origin %q", got.Origin)
	}
	if !got.DispatchReadonly || !got.BoundaryConstraints.NoGitPushMerge || !got.BoundaryConstraints.NoOutwardSend || got.EnforceReadonlyRuntime != "r2" || !got.EnforceReadonlyOSSandbox || !got.RemoteAgent || !got.Visitor {
		t.Errorf("a restriction was lost: %+v", got)
	}
	if got.contentTaintCleared || !got.ContentTaint.Active() {
		t.Error("the new taint did not end the clear")
	}
	// A record nobody read is no session's.
	s.AdoptSwitch(Saved{})
	if len(s.rows) != 1 {
		t.Errorf("an empty handoff made a record: %v", s.SessionIDs())
	}
}

func TestEngineSwitchLeavesAndArrives(t *testing.T) {
	legs, waits := []proto.EngineLeg{{SessionID: "a"}}, &proto.PendingSwitch{Launcher: "x"}
	s, writes := testStore(map[string]wireRow{"s": {EngineHistory: legs, PendingSwitch: waits, Pane: "p", PendingHandoff: &recordwire.Handoff{Text: "h"}}}), 0
	s.Connect(func(string, Saved) { writes++ }, nil)
	s.ReleaseEngineSession("s", "another")
	if got, _ := s.stored("s"); got.EngineHistory != nil || got.PendingSwitch != nil || got.PendingHandoff != nil || got.Pane != "p" {
		t.Errorf("released to %+v", got)
	}
	if s.ReleaseEngineSession("s", "p"); s.rows["s"].pane.pane != "" {
		t.Error("the switch's pane stayed with the session it left")
	}
	writes = 0
	if s.UndoEngineSwitch(&Snapshot{of: "s"}, false, nil); writes != 0 {
		t.Error("an undo with nothing to clear was sent")
	}
	if s.TransferEngineHistory("s", nil); writes != 0 {
		t.Error("the same history was sent again")
	}
	if s.TransferEngineHistory("s", legs); writes != 1 || !reflect.DeepEqual(s.rows["s"].model.engineHistory, legs) {
		t.Errorf("history = %v after %d writes", s.rows["s"].model.engineHistory, writes)
	}
	// A target that names a model keeps it; one that names none takes the switch's.
	for _, own := range []string{"", "own"} {
		s := testStore(map[string]wireRow{"t": {Model: own, ModelEffort: own}})
		s.SettleEngineSwitchTarget("t", recordwire.SwitchTarget{Legs: legs, DispatchReadonly: true, Model: "carried", Effort: "high"})
		want := map[string][2]string{"": {"carried", "high"}, "own": {"own", "own"}}[own]
		if got, _ := s.stored("t"); got.Model != want[0] || got.ModelEffort != want[1] || !got.DispatchReadonly || len(got.EngineHistory) != 1 {
			t.Errorf("a target with model %q settled as %+v", own, got)
		}
	}
	if s.SettleEngineSwitchTarget("nobody", recordwire.SwitchTarget{}) {
		t.Error("settled a session without a record")
	}
}

func TestHandoffClaimTakesOnlyItsInstance(t *testing.T) {
	s := testStore(map[string]wireRow{"s": {}})
	s.HoldHandoff("s", recordwire.Handoff{Text: "h"})
	_, claim, _ := s.PendingHandoff("s")
	s.HoldHandoff("s", recordwire.Handoff{Text: "h"})
	s.ConsumeHandoff("s", &claim)
	if _, newer, ok := s.PendingHandoff("s"); !ok || newer == claim {
		t.Fatal("a late receipt took the newer handoff of the same text")
	}
	s.ConsumeHandoff("s", nil)
	if _, _, ok := s.PendingHandoff("s"); ok {
		t.Fatal("nil takes whichever is held")
	}
}

// A same-id clear start keeps what was written since the clear was planned, and only that; its success then drops the
// rest, and its failure puts the conversation back.
// What a cleared conversation had goes with it, unless another instance was written since the snapshot. The record is as
// the snapshot found it, with no start in between that could have emptied it.
func TestClearContextDropsOnlyWhatTheSnapshotHeld(t *testing.T) {
	on := func() *recordwire.Ultracode {
		return &recordwire.Ultracode{Value: new(recordwire.UltracodeSwitch(true))}
	}
	was := wireRow{Launcher: "cl", Cwd: "/w", Tasks: []string{"old"}, PendingSwitch: &proto.PendingSwitch{Launcher: "work"}, Ultracode: on(),
		Compaction: &proto.Compaction{State: proto.CompactionDone}, IdleCompaction: &recordwire.IdleCompactionState{Tokens: 1}}
	held := func(w wireRow) [4]bool {
		return [4]bool{w.Tasks != nil, w.PendingSwitch != nil, w.PendingModel != nil, w.Ultracode != nil}
	}
	for name, tc := range map[string]struct {
		since func(s *Store)
		want  [4]bool // tasks, switch, pick, ultracode
	}{
		"nothing since":           {func(*Store) {}, [4]bool{}},
		"other tasks":             {func(s *Store) { s.SetAssistantTasks(recordwire.AssistantLaunch{ID: "s"}, []string{"new"}) }, [4]bool{true, false, false, false}},
		"the same switch again":   {func(s *Store) { s.QueueLauncher("s", &proto.PendingSwitch{Launcher: "work"}) }, [4]bool{false, true, false, false}},
		"a pick":                  {func(s *Store) { s.QueueModel("s", &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: "m"}}) }, [4]bool{false, false, true, false}},
		"the same ultracode seen": {func(s *Store) { s.SetUltracode("s", *on()) }, [4]bool{false, false, false, true}},
	} {
		s := testStore(map[string]wireRow{"s": was})
		read, _ := s.Snapshot("s")
		tc.since(s)
		s.ClearContext(read)
		if got, _ := s.stored("s"); held(got) != tc.want || got.Compaction != nil || got.IdleCompaction != nil || got.Launcher != "cl" || got.Cwd != "/w" {
			t.Errorf("%s: kept %v, want %v: %+v", name, held(got), tc.want, got)
		}
	}
}

func TestSameIDClearKeepsLaterWrites(t *testing.T) {
	before := wireRow{Launcher: "cl", Cwd: "/w", Tasks: []string{"old"}, TaskID: "t", WorkspaceID: "w", PendingModel: &recordwire.QueuedModel{Model: "old"},
		Ultracode: &recordwire.Ultracode{Value: new(recordwire.UltracodeSwitch(true))}, Compaction: &proto.Compaction{State: proto.CompactionDone}, IdleCompaction: &recordwire.IdleCompactionState{Tokens: 1}}
	for _, changed := range []bool{false, true} {
		s := testStore(map[string]wireRow{"s": before})
		read, _ := s.Snapshot("s")
		if changed {
			s.SetAssistantTasks(recordwire.AssistantLaunch{ID: "s"}, []string{"new"})
			s.QueueLauncher("s", &proto.PendingSwitch{Launcher: "new"})
			s.SetUltracode("s", recordwire.Ultracode{Value: new(recordwire.UltracodeSwitch(true))}) // the same words, another observation
		}
		s.StartClaude("s", sameID, NewStartPlace(recordwire.StartHost{Pane: "p"}, read.Clear("title"), read.Retry()), "cl", "/w", recordwire.TerminalExecution{}, modelhttp.Source{}, recordwire.ClaudeStart{}, nil)
		s.ClearContext(read)
		got, _ := s.stored("s")
		if got.Compaction != nil || got.IdleCompaction != nil || got.InheritedTitle != "title" || got.TaskID != "t" {
			t.Errorf("changed %v: cleared to %+v", changed, got)
		}
		if kept := slices.Equal(got.Tasks, []string{"new"}) && got.PendingSwitch != nil && got.PendingModel == nil && got.Ultracode != nil; kept != changed {
			t.Errorf("changed %v: tasks %v, switch %+v, ultracode %+v", changed, got.Tasks, got.PendingSwitch, got.Ultracode)
		}
		if !changed && (got.Tasks != nil || got.PendingModel != nil || got.Ultracode != nil) {
			t.Errorf("the old conversation's state stayed: %+v", got)
		}
	}
	// The restored start's own failed pick goes with it.
	s := testStore(map[string]wireRow{"s": before})
	read, _ := s.Snapshot("s")
	retry := read.Retry()
	claim, _ := PickClaim{before.PendingModel}.Resume("gone")
	s.StartClaude("s", sameID, NewStartPlace(recordwire.StartHost{Pane: "p"}, nil, retry), "cl", "/w", recordwire.TerminalExecution{}, modelhttp.Source{}, recordwire.ClaudeStart{}, claim)
	if got, _ := s.stored("s"); got.PendingModel == nil || got.PendingModel.Error != "gone" {
		t.Fatalf("the pick was not failed: %+v", got.PendingModel)
	}
	s.UndoEngineSwitch(read, true, retry)
	if got, _ := s.stored("s"); got.PendingModel == nil || got.PendingModel.Error != "" {
		t.Errorf("put back with pick %+v", got.PendingModel)
	}
}
