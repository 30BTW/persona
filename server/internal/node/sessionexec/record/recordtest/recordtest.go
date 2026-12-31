// Package recordtest gives a test's node the session records the hub has stored for it, and reads back what the node
// would store. It writes through the load a node starts with, as the hub's copy arrives, so a test makes no record that
// production could not have been sent.
//
//persona:layer testkit
package recordtest

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Row is a record as the hub stores it: the fields of the stored format and nothing a node knows by itself.
// TestRowIsTheStoredFormat in the record package holds it to that.
type Row struct {
	ModelSource              modelhttp.Source                `json:"model_source,omitzero"`
	CodexGoalPause           *recordwire.GoalPause           `json:"codex_goal_pause,omitempty"`
	VisitorProcess           string                          `json:"visitor_process,omitempty"`
	SegmentRetired           bool                            `json:"segment_retired,omitempty"`
	RetiredAtEpoch           int64                           `json:"retired_at_epoch,omitempty"`
	MinSegmentEpoch          int64                           `json:"min_segment_epoch,omitempty"`
	SegmentOperation         string                          `json:"segment_operation,omitempty"`
	SegmentInputs            []string                        `json:"segment_inputs,omitempty"`
	TaskInstructions         string                          `json:"task_instructions,omitempty"`
	TaskInstructionFile      string                          `json:"task_instruction_file,omitempty"`
	TaskInstructionChannel   string                          `json:"task_instruction_channel,omitempty"`
	CreationID               string                          `json:"creation_id,omitempty"`
	Incarnation              string                          `json:"incarnation,omitempty"`
	TodoCreationID           string                          `json:"todo_creation_id,omitempty"`
	Pane                     string                          `json:"pane,omitempty"`
	ReclaimedHerdr           bool                            `json:"reclaimed_herdr,omitempty"`
	PersonaTab               bool                            `json:"persona_tab,omitempty"`
	Launcher                 string                          `json:"launcher"`
	Model                    string                          `json:"model,omitempty"`
	ModelFingerprint         string                          `json:"model_fingerprint,omitempty"`
	ModelEffort              string                          `json:"model_effort,omitempty"`
	CodexStartTier           string                          `json:"codex_start_tier,omitempty"`
	ModelFromRecovery        bool                            `json:"model_from_recovery,omitempty"`
	TaskExecution            bool                            `json:"task_execution"`
	RuntimeAssistant         bool                            `json:"runtime_assistant,omitempty"`
	Origin                   string                          `json:"origin,omitempty"`
	OriginKnown              bool                            `json:"origin_known,omitempty"`
	Visitor                  bool                            `json:"visitor,omitempty"`
	ConfigDir                string                          `json:"config_dir,omitempty"`
	Cwd                      string                          `json:"cwd"`
	MCPPolicy                *recordwire.MCPPolicy           `json:"mcp_policy,omitempty"`
	TaskID                   string                          `json:"task_id,omitempty"`
	WorkspaceID              string                          `json:"workspace_id,omitempty"`
	WorkspaceHost            string                          `json:"workspace_host,omitempty"`
	WorkspaceLabel           string                          `json:"workspace_label,omitempty"`
	IsMain                   bool                            `json:"is_main"`
	IsLeader                 bool                            `json:"is_leader,omitempty"`
	SupervisionInstructions  string                          `json:"supervision_instructions,omitempty"`
	SupervisionRole          assistantwire.SupervisionRole   `json:"supervision_role,omitempty"`
	StyleInstructions        string                          `json:"style_instructions,omitempty"`
	SessionProfile           string                          `json:"session_profile,omitempty"`
	SystemPrompt             string                          `json:"system_prompt,omitempty"`
	Opening                  *record.OpeningRecord           `json:"opening_freeze,omitempty"`
	RouterPreassignedID      string                          `json:"router_preassigned_id,omitempty"`
	StartedAt                time.Time                       `json:"started_at"`
	ExternalResume           bool                            `json:"external_resume,omitempty"`
	LaunchTranscript         string                          `json:"launch_transcript,omitempty"`
	StopCause                proto.StopCause                 `json:"stop_cause,omitempty"`
	StopCauseAt              int64                           `json:"stop_cause_at,omitempty"`
	OrcaTerminal             *recordwire.OrcaTerminal        `json:"orca_terminal,omitempty"`
	RanAt                    int64                           `json:"ran_at,omitempty"`
	SideOf                   string                          `json:"side_of,omitempty"`
	SidePromoted             bool                            `json:"side_promoted,omitempty"`
	IsSubagent               bool                            `json:"is_subagent,omitempty"`
	ParentSessionID          string                          `json:"parent_session_id,omitempty"`
	ParentMachineID          string                          `json:"parent_machine_id,omitempty"`
	SubagentOrigin           string                          `json:"subagent_origin,omitempty"`
	AwaitingFirstMessage     bool                            `json:"awaiting_first_message,omitempty"`
	FreshFork                bool                            `json:"fresh_fork,omitempty"`
	MainCompactWindow        int                             `json:"main_compact_window,omitempty"`
	PlanThen                 string                          `json:"plan_then"`
	PlanSelfEntered          bool                            `json:"plan_self_entered,omitempty"`
	DispatchReadonly         bool                            `json:"dispatch_readonly,omitempty"`
	SkipLiveReplies          bool                            `json:"skip_live_replies,omitempty"`
	EnforceReadonlyRuntime   string                          `json:"enforce_readonly_runtime,omitempty"`
	EnforceReadonlyOSSandbox bool                            `json:"enforce_readonly_os_sandbox,omitempty"`
	AppMode                  string                          `json:"app_mode,omitempty"`
	AppModeExplicit          bool                            `json:"app_mode_explicit,omitempty"`
	AppModeAt                int64                           `json:"app_mode_at,omitempty"`
	AutoDegraded             bool                            `json:"auto_degraded,omitempty"`
	AppEffort                string                          `json:"app_effort,omitempty"`
	DesktopImportPlan        bool                            `json:"desktop_import_plan"`
	DesktopPendingModel      string                          `json:"desktop_pending_model,omitempty"`
	DesktopPendingEffort     string                          `json:"desktop_pending_effort,omitempty"`
	DesktopSeedRetry         *bool                           `json:"desktop_seed_retry,omitempty"`
	Tasks                    []string                        `json:"tasks,omitempty"`
	Compaction               *proto.Compaction               `json:"compaction,omitempty"`
	AutomaticCompacts        []recordwire.AutomaticCompact   `json:"automatic_compacts"`
	RecoveryPending          string                          `json:"recovery_pending,omitempty"`
	RecoveryHookPending      bool                            `json:"recovery_hook_pending,omitempty"`
	DiscussionLedger         string                          `json:"discussion_ledger,omitempty"`
	CompactProfile           compaction.CompactionProfile    `json:"compact_profile,omitzero"`
	CompactInstructions      string                          `json:"compact_instructions,omitempty"`
	IdleCompaction           *recordwire.IdleCompactionState `json:"idle_compaction,omitempty"`
	AgyIdleUncompactable     *recordwire.AgyIdleMarker       `json:"agy_idle_uncompactable,omitempty"`
	AgyIdleCompacted         *recordwire.AgyIdleMarker       `json:"agy_idle_compacted,omitempty"`
	Guest                    []string                        `json:"guest"`
	GuestKind                string                          `json:"guest_kind,omitempty"`
	GuestWebRead             *bool                           `json:"guest_web_read,omitempty"`
	GuestRoomID              string                          `json:"guest_room_id,omitempty"`
	RevokedGuestRoomID       string                          `json:"revoked_guest_room_id,omitempty"`
	Ultracode                *recordwire.Ultracode           `json:"ultracode_process,omitempty"`
	PendingSwitch            *proto.PendingSwitch            `json:"pending_switch,omitempty"`
	PendingModel             *recordwire.QueuedModel         `json:"pending_model,omitempty"`
	ModelRecovery            *proto.ModelRecovery            `json:"model_recovery,omitempty"`
	FollowsSetting           bool                            `json:"follows_setting,omitempty"`
	EngineHistory            []proto.EngineLeg               `json:"engine_history,omitempty"`
	PendingHandoff           *recordwire.Handoff             `json:"pending_handoff,omitempty"`
	EngineRuntime            string                          `json:"engine_runtime,omitempty"`
	RemoteAgent              bool                            `json:"remote_agent,omitempty"`
	RoundForkOf              string                          `json:"round_fork_of,omitempty"`
	StartOpID                string                          `json:"start_op_id,omitempty"`
	StartTitle               string                          `json:"start_title,omitempty"`
	InheritedTitle           string                          `json:"inherited_title,omitempty"`
	PendingRewindAnchor      string                          `json:"pending_rewind_anchor,omitempty"`
	PendingRewindCutUUID     string                          `json:"pending_rewind_cut_uuid,omitempty"`
	PendingRewindReset       bool                            `json:"pending_rewind_reset,omitempty"`
	PendingRewindCut         *assistantwire.RewindCut        `json:"pending_rewind_cut,omitempty"`
	RewindCuts               []assistantwire.RewindCut       `json:"rewind_cuts,omitempty"`
	RewindHeld               []assistantwire.RewindHeld      `json:"rewind_held,omitempty"`
	ContentTaint             *proto.ContentTaint             `json:"content_taint,omitzero"`
	BoundaryConstraints      *proto.BoundaryConstraints      `json:"boundary_constraints,omitempty"`
}

// New is a store with records that neither waits for a Codex nor follows a Cursor pane.
func New(records map[string]Row) *record.Store {
	s := record.New(func(string) bool { return false }, func(string) bool { return false })
	Load(s, records)
	return s
}

// HoldWrites keeps every write of s waiting until release, as one whose save is under way does.
func HoldWrites(s *record.Store) (release func()) {
	held, let, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		s.ClearStoppedTasks(func() []recordwire.AssistantLaunch {
			close(held)
			<-let
			return nil
		})
	}()
	<-held
	return sync.OnceFunc(func() { close(let); <-done })
}

// Load gives s the hub's copy of records. As with every load, one that s has already keeps what s says of it.
func Load(s *record.Store, rows map[string]Row) {
	var batch record.StateBatch
	remarshal(rows, &batch)
	s.Reconcile(batch, nil, nil, nil)
}

// Put writes v as session id's record and saves it, as a start does: what a record that is there already restricts, and
// what else a start keeps of it, stays.
func Put(s *record.Store, id string, v Row) {
	before, ok := New(map[string]Row{id: v}).Snapshot(id)
	if !ok {
		panic(notKept(id))
	}
	s.UndoEngineSwitch(before, true, nil)
}

func notKept(id string) string { return "recordtest: no store keeps the record given for " + id }

// Set makes v session id's record and saves nothing. One that is there is dropped first; a guest's cannot be, as its
// revocation stays.
func Set(s *record.Store, id string, v Row) {
	if old, ok := Get(s, id); ok {
		if old.isGuest() {
			panic("recordtest.Set: " + id + " has a guest's record, which only the store's own operations change")
		}
		s.AbandonStart(id)
	}
	if Load(s, map[string]Row{id: v}); !slices.Contains(s.SessionIDs(), id) {
		panic(notKept(id))
	}
}

func (v *Row) isGuest() bool { return v.Guest != nil || v.GuestKind != "" || v.GuestRoomID != "" }

// Edit makes session id's record what change makes of it and saves it, unless change says it is to stay. It does nothing
// for a session without one. A guest's is only written over, as Put does.
func Edit(s *record.Store, id string, change func(v *Row) bool) {
	v, ok := Get(s, id)
	guest := v.isGuest()
	if !ok || !change(&v) {
		return
	}
	if !guest {
		Set(s, id, v)
	}
	Put(s, id, v)
}

// All are the records of s as it would store them.
func All(s *record.Store) map[string]Row {
	raw, _, err := s.Retained()
	if err != nil {
		panic(err)
	}
	rows := make(map[string]Row, len(raw))
	remarshal(raw, &rows)
	return rows
}

// Get is session id's record as s would store it.
func Get(s *record.Store, id string) (Row, bool) {
	raw, _, err := s.Retained()
	if err != nil {
		panic(err)
	}
	var v Row
	stored, ok := raw[id]
	if ok {
		remarshal(stored, &v)
	}
	return v, ok
}

// Of is Get for a test that knows there is a record, or wants the zero one.
func Of(s *record.Store, id string) Row {
	v, _ := Get(s, id)
	return v
}

// Decode reads a record on its way to the hub.
func Decode(v record.Saved) Row {
	var row Row
	remarshal(v, &row)
	return row
}

// OnSave has s hand every record it writes to save, in place of a hub.
func OnSave(s *record.Store, save func(id string, v Row)) {
	s.Connect(func(id string, v record.Saved) { save(id, Decode(v)) }, nil)
}

// Saved is v on its way to the hub as session id's record.
func Saved(id string, v Row) (saved record.Saved) {
	s := New(map[string]Row{id: v})
	s.Connect(func(_ string, w record.Saved) { saved = w }, nil)
	before, ok := s.Snapshot(id)
	if !ok {
		panic(notKept(id))
	}
	s.UndoEngineSwitch(before, true, nil) // writes what the record is already
	if saved.ID() == "" {                 // a revoked guest's is not written again
		panic(notKept(id))
	}
	return saved
}

// Saves collects the records s writes for session id, oldest first, in place of a hub.
func Saves(s *record.Store, id string) func() []Row {
	var mu sync.Mutex
	var saved []Row
	OnSave(s, func(of string, v Row) {
		mu.Lock()
		defer mu.Unlock()
		if of == id {
			saved = append(saved, v)
		}
	})
	return func() []Row {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(saved)
	}
}

// View is v as the node reads session id's record.
func View(t testing.TB, id string, v Row) record.View {
	t.Helper()
	view, ok := New(map[string]Row{id: v}).Get(id)
	if !ok {
		t.Fatalf("the store does not take %+v", v)
	}
	return view
}

func remarshal(from, to any) {
	raw, err := json.Marshal(from)
	if err == nil {
		err = json.Unmarshal(raw, to)
	}
	if err != nil {
		panic(err)
	}
}
