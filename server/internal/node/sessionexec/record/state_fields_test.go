package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// recordFieldRules says whose value each field has after an operation made one record of two: "own" is the record this
// node has, "in" the one that comes to it (the hub's copy, the start's, the switch's, the one from before the switch).
// testkit.FieldRule lists the rules. Each field is in one line, tried with nothing else set but a launcher, a directory
// and a start time; what depends on another field is in recordFieldCases. put also covers UndoEngineSwitch's
// put-back path.
var recordFieldRules = []struct{ load, put, adopt, restore, fields string }{
	// Restrictions: no operation drops one.
	{"both", "both", "both", "both", "BoundaryConstraints"},
	{"own|in", "own|in", "own|in", "own|in", "DispatchReadonly EnforceReadonlyRuntime"},
	{"own", "in", "own", "own", "EnforceReadonlyOSSandbox"},
	{"own|in", "own|in", "own|in", "own", "RemoteAgent Visitor"},
	{"own|in", "own|in", "own", "own", "Guest GuestKind GuestRoomID RevokedGuestRoomID"},
	{"both", "both", "both", "own", "ContentTaint"},
	{"own", "own|in", "own", "own", "contentTaintCleared GuestWebRead"},
	// What a start and a switch decide.
	{"own|in", "in|own", "in|own", "in|own", "Launcher Cwd StartedAt MCPPolicy"},
	{"own", "in", "in", "in", "Model ModelFingerprint ModelEffort PlanThen EngineRuntime"},
	{"own", "in", "in", "own", "ModelSource Pane PendingModel EngineHistory PendingHandoff"},
	{"own", "in", "in", "none", "PendingSwitch"},
	{"none", "none", "none", "none", "paneRun"},
	// What a start hands on when it says nothing of it.
	{"own|in", "in|own", "own", "own", "CompactProfile VisitorProcess InheritedTitle SystemPrompt RouterPreassignedID StartOpID"},
	{"in", "own", "own", "own", "CompactInstructions"}, // goes with CompactProfile
	{"in|own", "own|in", "own", "own", "SessionProfile"},
	{"both", "both", "own", "own", "Opening"},
	// What later writers own: a start's older copy does not replace it.
	{"in+own", "own|in", "own+in", "own", "SegmentInputs"},
	{"own|in", "own|in", "own", "own", "SegmentOperation LaunchTranscript TodoCreationID RuntimeAssistant"},
	{"own", "own|in", "own", "own", "CreationID IsSubagent orcaBackendWorkspace"},
	{"max", "max", "own", "own", "RetiredAtEpoch MinSegmentEpoch"},
	{"own", "max", "own", "own", "StopCauseAt"},
	{"own", "in|own", "own", "own", "RanAt OrcaTerminal"},
	{"own|in", "own", "own", "own", "CodexGoalPause"},
	{"in|own", "own", "own", "own", "DiscussionLedger"}, // two readable ledgers: compaction/discussion
	{"own", "own", "own", "own", "SegmentRetired ExternalResume Compaction AutomaticCompacts IdleCompaction AgyIdleUncompactable AgyIdleCompacted"},
	// The rest is the record's own, and a start writes it anew.
	{"own|in", "in", "own", "own", "SideOf SidePromoted"},
	{"own", "in", "own", "own", `Incarnation StopCause ParentSessionID ParentMachineID SubagentOrigin
		TaskInstructions TaskInstructionFile TaskInstructionChannel ReclaimedHerdr PersonaTab CodexStartTier ModelFromRecovery
		TaskExecution Origin OriginKnown ConfigDir TaskID WorkspaceID WorkspaceHost WorkspaceLabel IsMain IsLeader
		SupervisionInstructions SupervisionRole StyleInstructions AwaitingFirstMessage FreshFork MainCompactWindow
		PlanSelfEntered AppMode AppModeExplicit AppModeAt AutoDegraded AppEffort DesktopImportPlan DesktopPendingModel
		DesktopPendingEffort DesktopSeedRetry Tasks RecoveryPending RecoveryHookPending Ultracode ModelRecovery
		FollowsSetting RoundForkOf StartTitle PendingRewindAnchor PendingRewindCutUUID PendingRewindReset
		PendingRewindCut RewindCuts RewindHeld SkipLiveReplies`},
}

// combinedFields are this node's value, the other record's and what the two make, for the "both" fields and for a type
// FieldSample cannot fill.
var combinedFields = map[string][3]any{
	"BoundaryConstraints": {&proto.BoundaryConstraints{NoOutwardSend: true, DeniedTools: []string{"bash"}}, &proto.BoundaryConstraints{NoGitPushMerge: true, DeniedTools: []string{"edit"}},
		&proto.BoundaryConstraints{NoOutwardSend: true, NoGitPushMerge: true, DeniedTools: []string{"bash", "edit"}}},
	"ContentTaint": {&proto.ContentTaint{SourceClass: proto.TaintSourceWeb, Origin: "own", Hops: 3}, &proto.ContentTaint{SourceClass: proto.TaintSourceInbox, Hops: 1},
		&proto.ContentTaint{SourceClass: proto.TaintSourceInbox, Origin: "own", Hops: 3}},
	"CompactProfile": {compaction.Delivery(), compaction.Discussion()},
	"Opening":        {testOpening(1, "own", false), testOpening(2, "in", false), testOpening(2, "in", false)},
}

func testOpening(revision int, text string, refresh bool) *OpeningRecord {
	r := new(OpeningRecord)
	if err := json.Unmarshal(fmt.Appendf(nil, `{"version":1,"revision":%d,"fixed_instructions":%q,"needs_refresh":%v}`, revision, text, refresh), r); err != nil {
		panic(err)
	}
	return r
}

const recordFieldID = "00000000-0000-4000-8000-000000000003"

var recordOperations = map[string]func(s *Store, in row){
	"load":     func(s *Store, in row) { s.merge(map[string]row{recordFieldID: in}) },
	"put":      func(s *Store, in row) { s.put(recordFieldID, in) },
	"put back": func(s *Store, in row) { s.UndoEngineSwitch(&Snapshot{of: recordFieldID, was: in}, true, nil) },
	"adopt":    func(s *Store, in row) { s.AdoptSwitch(Saved{session: recordFieldID, saved: in}) },
	"restore": func(s *Store, in row) {
		s.UndoLaunchSwitch(recordFieldID, View{row: in}.LaunchRestore(), true, "other")
	},
}

func requireRecord(t *testing.T, s *Store, want sampleRow) {
	t.Helper()
	requireSample(t, sampleOf(s.rows[recordFieldID]), want)
}

// Every field of a record, through every operation that makes one of two, with both, one and neither of them having it.
func TestStateFieldPrecedence(t *testing.T) {
	ruled := map[string]int{}
	for _, line := range recordFieldRules {
		for _, name := range strings.Fields(line.fields) {
			ruled[name]++
			var zero sampleRow
			typ := testkit.Field(&zero, name).Type()
			own, in, both := testkit.FieldSample(typ, "own"), testkit.FieldSample(typ, "in"), reflect.Value{}
			if c, ok := combinedFields[name]; ok {
				own, in, both = reflect.ValueOf(c[0]), reflect.ValueOf(c[1]), reflect.ValueOf(c[2])
			}
			if own.IsZero() || in.IsZero() {
				t.Fatalf("give combinedFields a value for %s (%s)", name, typ)
			}
			none := reflect.Zero(typ)
			for op, rule := range map[string]string{"load": line.load, "put": line.put, "put back": line.put, "adopt": line.adopt, "restore": line.restore} {
				for has, v := range map[string][2]reflect.Value{"both": {own, in}, "both, exchanged": {in, own}, "own": {own, none}, "in": {none, in}, "neither": {none, none}} {
					t.Run(name+"/"+op+"/"+has, func(t *testing.T) {
						base := sampleRow{wireRow: wireRow{Launcher: "launcher", Cwd: "/w", StartedAt: time.Unix(9, 0).UTC()}}
						ours, theirs, want := base, base, base
						testkit.Field(&ours, name).Set(v[0])
						testkit.Field(&theirs, name).Set(v[1])
						testkit.Field(&want, name).Set(testkit.FieldRule(rule, v[0], v[1], both))
						s, sent := testStore(), []row(nil)
						s.Connect(func(_ string, v Saved) { sent = append(sent, v.saved) }, nil)
						s.rows[recordFieldID] = ours.row()
						recordOperations[op](s, theirs.row())
						requireRecord(t, s, want)
						if op == "load" && len(sent) != 0 || op != "load" && (len(sent) != 1 || !reflect.DeepEqual(sent[0], s.rows[recordFieldID])) {
							t.Errorf("sent the hub %+v", sent)
						}
					})
				}
			}
		}
	}
	names := slices.Clone(localFields)
	for f := range reflect.TypeFor[wireRow]().Fields() {
		names = append(names, f.Name)
	}
	for _, name := range names {
		if ruled[name] != 1 {
			t.Errorf("%s is in %d lines of recordFieldRules, want one: say whose value each operation keeps", name, ruled[name])
		}
	}
}

// recordFieldCases are the fields whose value depends on another one's, for each of the operations in ops.
var recordFieldCases = []struct {
	name, ops     string
	own, in, want sampleRow
}{
	// An empty guest list is a revoked guest, not a list nobody filled in.
	{"a revoked guest from the hub", "load", sampleRow{wireRow: wireRow{Guest: []string{"a"}, GuestKind: GuestMeeting, GuestRoomID: "room"}}, sampleRow{wireRow: wireRow{Guest: []string{}}},
		sampleRow{wireRow: wireRow{Guest: []string{}, GuestKind: GuestMeeting, RevokedGuestRoomID: "room"}}},
	{"a revoked guest over an ordinary record", "load", sampleRow{}, sampleRow{wireRow: wireRow{Guest: []string{}}}, sampleRow{wireRow: wireRow{Guest: []string{}, GuestKind: "revoked"}}},
	{"a revoked guest over an ordinary record", "put", sampleRow{}, sampleRow{wireRow: wireRow{Guest: []string{}}}, sampleRow{wireRow: wireRow{Guest: []string{}}}},
	{"a revoked guest over an ordinary record", "adopt,restore", sampleRow{}, sampleRow{wireRow: wireRow{Guest: []string{}}}, sampleRow{}},
	{"a revoked guest stays one", "load,put,adopt,restore", sampleRow{wireRow: wireRow{Guest: []string{}}}, sampleRow{wireRow: wireRow{Guest: []string{"a"}}}, sampleRow{wireRow: wireRow{Guest: []string{}}}},
	{"a named kind over revoked", "load,put", sampleRow{wireRow: wireRow{GuestKind: "revoked"}}, sampleRow{wireRow: wireRow{GuestKind: GuestMeeting}}, sampleRow{wireRow: wireRow{GuestKind: GuestMeeting}}},
	// The first runtime a readonly session is bound to stays, with the weaker of its own sandbox evidence.
	{"readonly, same runtime", "load,put,adopt,restore", sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}}, sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1"}}, sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1"}}},
	{"readonly, no upgrade", "load,put,adopt,restore", sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1"}}, sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}}, sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1"}}},
	{"readonly, other runtime", "load,put,adopt,restore", sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}}, sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r2"}},
		sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}}},
	{"readonly, first runtime", "load,put,adopt,restore", sampleRow{}, sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}}, sampleRow{wireRow: wireRow{EnforceReadonlyRuntime: "r1", EnforceReadonlyOSSandbox: true}}},
	// A cleared taint stays cleared until something taints the session again.
	{"a cleared taint", "load", sampleRow{contentTaintCleared: true}, sampleRow{wireRow: wireRow{ContentTaint: combinedTaint}}, sampleRow{contentTaintCleared: true}},
	{"a cleared taint", "put,adopt", sampleRow{contentTaintCleared: true}, sampleRow{wireRow: wireRow{ContentTaint: combinedTaint}}, sampleRow{wireRow: wireRow{ContentTaint: combinedTaint}}},
	{"clearing a taint", "put", sampleRow{wireRow: wireRow{ContentTaint: combinedTaint}}, sampleRow{contentTaintCleared: true}, sampleRow{contentTaintCleared: true}},
	// The later stop's cause goes with its time.
	{"an older stop", "put", sampleRow{wireRow: wireRow{StopCause: proto.StopUser, StopCauseAt: 5}}, sampleRow{wireRow: wireRow{StopCause: proto.StopExit, StopCauseAt: 4}}, sampleRow{wireRow: wireRow{StopCause: proto.StopUser, StopCauseAt: 5}}},
	{"a stop at the same time", "put", sampleRow{wireRow: wireRow{StopCause: proto.StopUser, StopCauseAt: 5}}, sampleRow{wireRow: wireRow{StopCause: proto.StopExit, StopCauseAt: 5}}, sampleRow{wireRow: wireRow{StopCause: proto.StopExit, StopCauseAt: 5}}},
	{"a stop from elsewhere", "load,adopt,restore", sampleRow{wireRow: wireRow{StopCause: proto.StopUser, StopCauseAt: 5}}, sampleRow{wireRow: wireRow{StopCause: proto.StopExit, StopCauseAt: 6}}, sampleRow{wireRow: wireRow{StopCause: proto.StopUser, StopCauseAt: 5}}},
	// Receipts: each once, the older record's first; a start's own only when there are none.
	{"the same receipts", "load", sampleRow{wireRow: wireRow{SegmentInputs: []string{"x", "b"}}}, sampleRow{wireRow: wireRow{SegmentInputs: []string{"a", "x"}}}, sampleRow{wireRow: wireRow{SegmentInputs: []string{"a", "x", "b"}}}},
	{"the same receipts", "adopt", sampleRow{wireRow: wireRow{SegmentInputs: []string{"x", "b"}}}, sampleRow{wireRow: wireRow{SegmentInputs: []string{"a", "x"}}}, sampleRow{wireRow: wireRow{SegmentInputs: []string{"x", "b", "a"}}}},
	{"the same receipts", "put", sampleRow{}, sampleRow{wireRow: wireRow{SegmentInputs: []string{"a", "a"}}}, sampleRow{wireRow: wireRow{SegmentInputs: []string{"a"}}}},
	// An opening of the same revision that is to be refreshed wins; a visitor has none.
	{"an opening to refresh", "load,put", sampleRow{wireRow: wireRow{Opening: testOpening(1, "own", true)}}, sampleRow{wireRow: wireRow{Opening: testOpening(1, "in", false)}}, sampleRow{wireRow: wireRow{Opening: testOpening(1, "own", true)}}},
	{"an opening to refresh", "load,put", sampleRow{wireRow: wireRow{Opening: testOpening(1, "own", false)}}, sampleRow{wireRow: wireRow{Opening: testOpening(1, "in", true)}}, sampleRow{wireRow: wireRow{Opening: testOpening(1, "in", true)}}},
	{"a visitor's opening", "load,put", sampleRow{wireRow: wireRow{Visitor: true}}, sampleRow{wireRow: wireRow{Opening: testOpening(1, "in", false)}}, sampleRow{wireRow: wireRow{Visitor: true}}},
	// Fields that go together.
	{"a compaction profile", "load", sampleRow{wireRow: wireRow{CompactProfile: compaction.Delivery()}}, sampleRow{wireRow: wireRow{CompactProfile: compaction.Discussion(), CompactInstructions: "in"}}, sampleRow{wireRow: wireRow{CompactProfile: compaction.Delivery()}}},
	{"a compaction profile", "put", sampleRow{wireRow: wireRow{CompactProfile: compaction.Discussion(), CompactInstructions: "own"}}, sampleRow{wireRow: wireRow{CompactProfile: compaction.Delivery()}}, sampleRow{wireRow: wireRow{CompactProfile: compaction.Delivery()}}},
	{"a creation", "put", sampleRow{wireRow: wireRow{CreationID: "own"}}, sampleRow{wireRow: wireRow{CreationID: "in", Incarnation: "in"}}, sampleRow{wireRow: wireRow{CreationID: "own"}}},
	{"a subagent's parent", "put", sampleRow{wireRow: wireRow{IsSubagent: true, ParentSessionID: "own", ParentMachineID: "own", SubagentOrigin: "own"}}, sampleRow{wireRow: wireRow{ParentSessionID: "in"}},
		sampleRow{wireRow: wireRow{IsSubagent: true, ParentSessionID: "in", ParentMachineID: "own", SubagentOrigin: "own"}}},
	{"a promoted side chat", "load", sampleRow{wireRow: wireRow{SideOf: "own"}}, sampleRow{wireRow: wireRow{SidePromoted: true}}, sampleRow{wireRow: wireRow{SidePromoted: true}}},
	{"a side chat promoted here", "load", sampleRow{wireRow: wireRow{SidePromoted: true}}, sampleRow{wireRow: wireRow{SideOf: "in"}}, sampleRow{wireRow: wireRow{SidePromoted: true}}},
	// Fields that go with the pane.
	{"a terminal took the runtime assistant's place", "load", sampleRow{wireRow: wireRow{Pane: "p"}}, sampleRow{wireRow: wireRow{RuntimeAssistant: true}}, sampleRow{wireRow: wireRow{Pane: "p"}}},
	{"a terminal took the runtime assistant's place", "put", sampleRow{wireRow: wireRow{RuntimeAssistant: true}}, sampleRow{wireRow: wireRow{Pane: "p"}}, sampleRow{wireRow: wireRow{Pane: "p"}}},
	{"another pane", "put", sampleRow{wireRow: wireRow{Pane: "p", OrcaTerminal: &recordwire.OrcaTerminal{Pane: "p"}}, orcaBackendWorkspace: true, paneRun: new(time.Time)}, sampleRow{wireRow: wireRow{Pane: "q"}}, sampleRow{wireRow: wireRow{Pane: "q"}}},
	{"the same pane and start", "put,adopt", sampleRow{wireRow: wireRow{Pane: "p"}, paneRun: new(time.Time)}, sampleRow{wireRow: wireRow{Pane: "p"}}, sampleRow{wireRow: wireRow{Pane: "p"}, paneRun: new(time.Time)}},
	{"the same pane, started again", "put,adopt", sampleRow{wireRow: wireRow{Pane: "p"}, paneRun: new(time.Time)}, sampleRow{wireRow: wireRow{Pane: "p", StartedAt: time.Unix(9, 0)}}, sampleRow{wireRow: wireRow{Pane: "p", StartedAt: time.Unix(9, 0)}}},
}

var combinedTaint = combinedFields["ContentTaint"][2].(*proto.ContentTaint)

func TestStateFieldsThatDependOnOthers(t *testing.T) {
	for _, tc := range recordFieldCases {
		for op := range strings.SplitSeq(strings.Replace(tc.ops, "put", "put,put back", 1), ",") {
			t.Run(tc.name+"/"+op, func(t *testing.T) {
				s := testStore()
				s.rows[recordFieldID] = tc.own.row()
				recordOperations[op](s, tc.in.row())
				requireRecord(t, s, tc.want)
				if _, revoked := s.RevokedGuestKind(recordFieldID); revoked != (op == "load" && tc.in.Guest != nil && len(tc.in.Guest) == 0) {
					t.Errorf("revoked = %v", revoked)
				}
			})
		}
	}
}

// With no record here, or none before the start, an operation takes the whole other record or makes none.
func TestStateFieldsWithOneRecord(t *testing.T) {
	full := sampleRow{contentTaintCleared: true, orcaBackendWorkspace: true}
	for f := range reflect.TypeFor[wireRow]().Fields() {
		if c, ok := combinedFields[f.Name]; ok {
			testkit.Field(&full, f.Name).Set(reflect.ValueOf(c[1]))
		} else {
			testkit.Field(&full, f.Name).Set(testkit.FieldSample(f.Type, "in"))
		}
	}
	for op, write := range recordOperations {
		s := testStore()
		write(s, full.row())
		if _, ok := s.rows[recordFieldID]; ok == (op == "restore") {
			t.Errorf("%s: a record %v", op, ok)
		} else if ok {
			requireRecord(t, s, full)
		}
	}
	s, want := testStore(), full
	s.UndoLaunchSwitch(recordFieldID, &LaunchRestore{}, false, "back")
	if len(s.rows) != 0 {
		t.Error("restore made a record without an existing row")
	}
	none := &Snapshot{of: recordFieldID}
	s.UndoEngineSwitch(none, false, nil)
	if len(s.rows) != 0 {
		t.Error("put back made a record")
	}
	s.rows[recordFieldID] = full.row()
	s.UndoEngineSwitch(none, false, nil)
	want.EngineHistory, want.PendingSwitch = nil, nil
	requireRecord(t, s, want)
	// A pending switch and a queued model take each other's place; a queue that failed leaves the switch.
	waits := &proto.PendingSwitch{Launcher: "x"}
	s = testStore(map[string]wireRow{recordFieldID: {PendingModel: &recordwire.QueuedModel{}}})
	s.QueueLauncher(recordFieldID, waits)
	requireRecord(t, s, sampleRow{wireRow: wireRow{PendingSwitch: waits}})
	s.QueueModel(recordFieldID, &recordwire.QueuedModel{Error: "failed"})
	requireRecord(t, s, sampleRow{wireRow: wireRow{PendingSwitch: waits, PendingModel: &recordwire.QueuedModel{Error: "failed"}}})
	s.QueueModel(recordFieldID, &recordwire.QueuedModel{})
	requireRecord(t, s, sampleRow{wireRow: wireRow{PendingModel: &recordwire.QueuedModel{}}})
}

// Which records each query answers from, and that nothing done to an answer reaches them.
func TestRecordQueriesReturnCopies(t *testing.T) {
	const a, b, c, d = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b", "00000000-0000-4000-8000-00000000000c", "00000000-0000-4000-8000-00000000000d"
	records := func() map[string]wireRow {
		orca := wireRow{Cwd: "/a", IsMain: true, RuntimeAssistant: true, Pane: "p", WorkspaceHost: host.Orca, WorkspaceID: "w", TaskID: "t", OrcaTerminal: &recordwire.OrcaTerminal{Pane: "p", Workspace: "w", TaskID: "t"}}
		first, guest := orca, orca
		first.ConfigDir, first.SegmentOperation, first.Tasks, first.PendingModel, first.ModelRecovery = "/c", "op", []string{"x", "y"}, &recordwire.QueuedModel{}, &proto.ModelRecovery{To: "m"}
		guest.ConfigDir, guest.Cwd, guest.Guest, guest.Pane, guest.Compaction = "/c", "/g", []string{}, "q", &proto.Compaction{State: proto.CompactionRunning}
		return map[string]wireRow{a: first, c: guest, // c's terminal is another pane's
			b:      {ConfigDir: "default", IsMain: true, RuntimeAssistant: true, Origin: OriginInbox, WorkspaceID: "w", TaskID: "t", SegmentOperation: "op", Compaction: &proto.Compaction{State: proto.CompactionDone}},
			d:      {IsMain: true, WorkspaceHost: host.Orca, WorkspaceID: "other", TaskID: "t", RewindHeld: []assistantwire.RewindHeld{{Text: "held"}}},
			"../x": {Cwd: "/x", IsMain: true, RuntimeAssistant: true, SegmentRetired: true}}
	}
	s := testStore(records())
	check := func(name string, got, want any) {
		t.Helper()
		if ids, ok := got.([]string); ok {
			slices.Sort(ids)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
	check("sessionIDs", s.SessionIDs(), []string{"../x", a, b, c, d})
	check("queuedModelIDs", s.QueuedModelIDs(), []string{a})
	check("compactingIDs", s.CompactingIDs(), []string{c})
	check("configDirs", s.ConfigDirs(), []string{"/c", "/c"})
	check("mainRuntimeCwds", s.MainRuntimeCwds(), map[string]string{a: "/a"})
	check("codexAssistantCwds", s.CodexAssistantCwds(), map[string]string{a: "/a", c: "/g", d: ""})
	check("ownsTaskSpace", []bool{s.OwnsTaskSpace("t", "w"), s.OwnsTaskSpace("t", "other"), s.OwnsTaskSpace("u", "w")}, []bool{true, false, false})
	id, ok := s.BySegmentOperation("op")
	_, other := s.BySegmentOperation("another")
	check("bySegmentOperation", []any{id, ok, other}, []any{a, true, false})

	members, targets := s.HostedTaskSpace("orca", "t", "w")
	check("orcaTaskSpace's panes", members, map[string]bool{"p": true, "q": true})
	check("orcaTaskSpace's terminals", targets, map[string]View{a: viewOf(a, records()[a])})
	lost, held := s.InterruptedWork()
	check("interruptedWork's tasks", lost, map[string]recordwire.LostTasks{a: {Cwd: "/a", Tasks: []string{"x", "y"}}})
	check("interruptedWork's held", held, []string{d})
	models := s.ModelSessions()
	recovery := models[a].Recovery
	check("modelSessions", []any{len(models), models[a].Launcher, recovery, models[b].Recovery}, []any{5, "", &proto.ModelRecovery{To: "m"}, (*proto.ModelRecovery)(nil)})
	heldMessages := s.HeldMessages(d)
	if len(heldMessages) != 1 {
		t.Fatalf("HeldMessages(d) = %d, want 1", len(heldMessages))
	}
	heldMessages[0].Images = append(heldMessages[0].Images, proto.Image{Mime: "image/png"})
	if stored := s.rows[d].rewind.rewindHeld; len(stored) != 1 || len(stored[0].Images) != 0 {
		t.Fatalf("HeldMessages leaked its Images slice: %+v", stored)
	}
	kept, loading, err := s.Retained()
	if err != nil {
		t.Fatal(err)
	}
	keptRows := map[string]wireRow{}
	for id, raw := range kept {
		var row wireRow
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		keptRows[id] = row
	}
	check("retained", []any{keptRows, loading}, []any{records(), false})
	s.BeginLoad()
	if _, loading, err = s.Retained(); err != nil || !loading {
		t.Error("retained does not say that the records are loading")
	}

	// What an update inventory digests is each record as the hub would be sent it.
	for id, w := range records() {
		if want, _ := json.Marshal(savedOf(id, w)); !bytes.Equal(kept[id], want) {
			t.Errorf("retained %s = %s, want %s", id, kept[id], want)
		}
	}

	targets[a].OrcaTerminal().Handle, lost[a].Tasks[0], recovery.To = "changed", "changed", "changed"
	view, _ := s.Get(a)
	view.OrcaTerminal().Handle = "changed"
	view.Tasks()[0] = "changed"
	view.PendingModel().Model = "changed"
	view.ModelRecovery().To = "changed"
	kept[a][2] = 'x'
	delete(kept, b)
	for id, w := range records() {
		if got, _ := s.stored(id); !reflect.DeepEqual(got, w) {
			t.Errorf("the record of %s = %+v, want %+v", id, got, w)
		}
	}
}

// Every answer a view gives of something it points to is the view's own: changing it changes no record, no other view
// and nothing the hub is sent.
func TestViewsShareNothing(t *testing.T) {
	var full wireRow
	for f := range reflect.TypeFor[wireRow]().Fields() {
		if c, ok := combinedFields[f.Name]; ok {
			testkit.Field(&full, f.Name).Set(reflect.ValueOf(c[0]))
		} else {
			testkit.Field(&full, f.Name).Set(testkit.FieldSample(f.Type, "own"))
		}
	}
	s := testStore(map[string]wireRow{recordFieldID: full})
	before, _ := json.Marshal(savedOf(recordFieldID, full))
	other, _ := s.Get(recordFieldID)
	for i, method := range slices.Collect(reflect.TypeFor[View]().Methods()) {
		if method.Type.NumIn() != 1 || method.Name == "LaunchRestore" {
			continue
		}
		view, _ := s.Get(recordFieldID)
		answer := reflect.ValueOf(view).Method(i).Call(nil)[0]
		switch answer.Kind() {
		case reflect.Pointer:
			answer.Elem().SetZero()
		case reflect.Slice:
			answer.Index(0).SetZero()
		}
		for name, v := range map[string]row{"the record": s.rows[recordFieldID], "another view": other.row} {
			if got, _ := json.Marshal(v); !bytes.Equal(got, before) {
				t.Fatalf("changing what %s answered changed %s:\n%s\nwas %s", method.Name, name, got, before)
			}
		}
	}
}
