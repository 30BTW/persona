package modapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TaskWorkspacePath is the module's manager-local route prefix.
const TaskWorkspacePath = assistantwire.TaskWorkspacePath

// WorkspaceTenureID identifies one uninterrupted term of a direction.
type WorkspaceTenureID string

type WorkspaceDirectionID = wireids.ConversationID
type WorkspaceRepositoryID = assistantwire.TodoRepositoryID

// WorkspaceBoardQuery selects the matching tasks and the board's child presentation.
// The repository filter matches the union of Repository and Repositories.
type WorkspaceBoardQuery struct {
	Direction           WorkspaceDirectionID
	Repository          WorkspaceRepositoryID
	Repositories        []WorkspaceRepositoryID
	StaleAfter          time.Duration
	IncludeOpenChildren bool
}

// WorkspaceBoard uses the same wire contract as the board in the legacy to-do list.
type WorkspaceBoard = assistantwire.TodoBoardProjection

type WorkspaceManagerID = assistantwire.ManagerID
type WorkspaceSessionID = wireids.SessionID

type WorkspaceTaskID = assistantwire.TaskID
type WorkspaceHierarchyLink = assistantwire.WorkspaceHierarchyLink
type WorkspaceHierarchy = assistantwire.WorkspaceHierarchy
type WorkspaceSplitRequest = assistantwire.WorkspaceSplitRequest
type WorkspaceSplitResult = assistantwire.WorkspaceSplitResult
type WorkspaceMergeRequest = assistantwire.WorkspaceMergeRequest
type WorkspaceMergeResult = assistantwire.WorkspaceMergeResult
type WorkspaceWriteConflicts = assistantwire.WorkspaceWriteConflicts
type WorkspaceMergeTrain = assistantwire.MergeTrainSnapshot

type WorkspaceDecisionGroups = assistantwire.WorkspaceDecisionGroups
type WorkspaceDecisionAnswer = assistantwire.WorkspaceDecisionAnswer
type WorkspaceDecisionBatch = assistantwire.WorkspaceDecisionBatch
type WorkspaceDecisionResult = assistantwire.WorkspaceDecisionResult
type WorkspaceDecisionReceipt = assistantwire.WorkspaceDecisionReceipt
type WorkspaceReorganizeRequest = assistantwire.WorkspaceReorganizeRequest
type WorkspaceReorganizeResult = assistantwire.WorkspaceReorganizeResult
type WorkspaceRetitleResult = assistantwire.WorkspaceRetitleResult
type WorkspaceTaskTimeline = assistantwire.TaskTimeline
type WorkspaceTaskEvent = assistantwire.TaskLifecycleEvent
type WorkspaceTaskCauseRef = assistantwire.TaskCauseRef
type WorkspaceTaskCauseID = assistantwire.TaskCauseID
type WorkspaceTaskTrace = assistantwire.WorkspaceTaskTrace
type WorkspaceTraceNode = assistantwire.WorkspaceTraceNode
type WorkspaceTraceEdge = assistantwire.WorkspaceTraceEdge

const WorkspaceDecisionBatchLimit = 50
const WorkspaceTaskCauseTask = assistantwire.TaskCauseTask

var ErrWorkspaceDecisionBatchSize = errors.New("invalid decision batch size")
var ErrWorkspaceTraceTaskNotFound = errors.New("task not found")

// WorkspaceGovernancePort serves individual decisions and maintenance commands over the shared task ledger.
type WorkspaceGovernancePort interface {
	WriteError(http.ResponseWriter, error)

	DecisionGroups(context.Context) (WorkspaceDecisionGroups, error)
	AnswerDecision(context.Context, WorkspaceDecisionAnswer) WorkspaceDecisionResult
	Reorganize(context.Context, WorkspaceReorganizeRequest) (WorkspaceReorganizeResult, error)
	Retitle(ctx context.Context, dryRun bool) (WorkspaceRetitleResult, error)
	// TaskTimeline reads an owner's Core lifecycle events. Found is false for an unknown task.
	TaskTimeline(context.Context, WorkspaceTaskID) (timeline WorkspaceTaskTimeline, found bool, err error)
	// ConfirmWrite shows the tool's exact typed request through the manager's owner confirmation flow.
	ConfirmWrite(ctx context.Context, call ToolCall, tool string) error
}

// WorkspaceOrchestrationPort exposes commands over the shared task ledger and projections over saved task facts.
type WorkspaceOrchestrationPort interface {
	WriteError(http.ResponseWriter, error)

	Hierarchy(context.Context, WorkspaceTaskID) (WorkspaceHierarchy, error)
	// SetParent moves a task in the hierarchy. An empty parent detaches it.
	SetParent(context.Context, WorkspaceTaskID, WorkspaceTaskID) (WorkspaceHierarchyLink, error)
	// SplitTask and MergeTasks each commit one topology transaction.
	SplitTask(context.Context, WorkspaceTaskID, WorkspaceSplitRequest) (WorkspaceSplitResult, error)
	MergeTasks(context.Context, WorkspaceTaskID, WorkspaceMergeRequest) (WorkspaceMergeResult, error)
	// WriteConflicts uses current plan assignments. An empty task ID returns all conflicts.
	WriteConflicts(context.Context, WorkspaceTaskID) (WorkspaceWriteConflicts, error)
	MergeTrain(context.Context) (WorkspaceMergeTrain, error)
}

var ErrWorkspaceParentRequired = errors.New("part_of must name a parent task")

// WorkspaceConfigPort edits the selected manager's workspace configuration through its existing owners.
type WorkspaceConfigPort interface {
	Manager() WorkspaceManagerID
	CheckTarget(http.ResponseWriter, *http.Request) bool
	WriteError(http.ResponseWriter, error)

	Directions(context.Context) ([]WorkspaceDirection, error)
	Direction(context.Context, WorkspaceDirectionID) (WorkspaceDirection, error)
	CreateDirection(context.Context, WorkspaceDirectionCreate) (WorkspaceDirection, error)
	RenameDirection(context.Context, WorkspaceDirectionID, string) (string, error)
	EditDirectionNotes(context.Context, WorkspaceDirectionID, WorkspaceDirectionNotes) (WorkspaceDirectionNotes, error)
	EndDirection(context.Context, WorkspaceDirectionID) (bool, error)

	Profile(context.Context) (WorkspaceProfile, error)
	EditProfile(context.Context, WorkspaceProfileEdit) (WorkspaceProfile, error)
	AttentionPrefs(context.Context) (WorkspaceAttentionPrefs, error)
	SaveAttentionPrefs(context.Context, int) (WorkspaceAttentionPrefs, error)

	// Tool writes use the Manager's owner confirmation flow.
	ProposeDirectionNotes(context.Context, ToolCall, string, WorkspaceDirectionID, string) (string, error)
	ProposeProfile(context.Context, ToolCall, string, WorkspaceProfileEdit) (string, error)
	ProposeAttentionPrefs(context.Context, ToolCall, string, int) (string, error)
}

var ErrWorkspaceConfigInvalid = errors.New("invalid workspace configuration")

// ErrWorkspaceLeadUnauthorized means an assistant tool call did not come from the direction's
// current live lead seat, or carried a tenure that is not authoritative for that seat. The module
// maps it to a forbidden write; the manager never accepts a client-supplied tenure as proof of seat.
var ErrWorkspaceLeadUnauthorized = errors.New("the calling session is not the current lead of the direction")

// WorkspaceLeadAuthority verifies live lead-seat calls without changing the frozen WorkspaceConfigPort
// method set. The manager implements it on its workspace port; modules discover it by interface.
type WorkspaceLeadAuthority interface {
	// AuthorizeDirectionLead returns the current tenure of direction after confirming call is the
	// live lead seat. A direction unknown to this manager, an ended seat, a missing seat, a different
	// session or an empty session fails with ErrWorkspaceLeadUnauthorized (or the lookup error).
	AuthorizeDirectionLead(ctx context.Context, call ToolCall, direction WorkspaceDirectionID) (WorkspaceTenureID, error)
}

// WorkspaceWriteConfirmer is the owner-approval seam for a mutating assistant tool call. It has the
// same contract as WorkspaceGovernancePort.ConfirmWrite and keeps the owner-approval class separate
// from the lead-seat and machine-collection authorities.
type WorkspaceWriteConfirmer interface {
	ConfirmWrite(ctx context.Context, call ToolCall, tool string) error
}

// WorkspaceBoardRevisioner supplies a lightweight revision token for a board query without
// hydrating or projecting the board. Modules discover it by interface on TodoPort to short-circuit
// matching conditional GETs with 304 Not Modified before building the board. Returning ("", nil)
// indicates the query cannot be validated lightly and must fall through to WorkspaceBoard.
type WorkspaceBoardRevisioner interface {
	WorkspaceBoardRevision(ctx context.Context, query WorkspaceBoardQuery) (string, error)
}

// Board phase and lookup outcome names shared across the module boundary for tracing.
const (
	BoardPhaseRevision = "list.revision"
	BoardPhaseBuild    = "list.build"
	BoardPhaseEncode   = "list.encode"
	BoardPhaseLock     = "list.lock"

	BoardLookupHit       = "hit"
	BoardLookupBuilt     = "built"
	BoardLookupCancelled = "cancelled"
)

// WorkspaceBoardTracer records phase, cache-lookup, and lock-wait spans for board reads without
// exposing telemetry internals to the module or changing the frozen TodoPort method set.
// Modules discover it by interface on TodoPort.
type WorkspaceBoardTracer interface {
	TraceBoardPhase(ctx context.Context, phase string) (context.Context, func(rows int))
	TraceBoardLookup(ctx context.Context) (context.Context, func(outcome string))
	TraceBoardLock(ctx context.Context, target string) func()
}

type WorkspaceDirectionCreate struct {
	Name      string             `json:"name"`
	Project   string             `json:"project"`
	MachineID wireids.MachineID  `json:"machine_id,omitempty"`
	SessionID WorkspaceSessionID `json:"session_id,omitempty"`
}

// WorkspaceNotesRevision is the last save time supplied with a notes edit, or null before any notes are set.
type WorkspaceNotesRevision struct{ time.Time }

type WorkspaceDirectionNotes struct {
	Notes   string                  `json:"notes"`
	NotesAt *WorkspaceNotesRevision `json:"notes_at"`
}

type WorkspaceDirection struct {
	WorkspaceDirectionNotes
	// TenureID is manager-scoped and changes when the same conversation returns to office.
	// Empty means there is no authoritative seat. It is never accepted from client JSON.
	TenureID  WorkspaceTenureID    `json:"-"`
	ID        WorkspaceDirectionID `json:"id"`
	Name      string               `json:"name"`
	Title     string               `json:"title"`
	Project   string               `json:"project"`
	At        time.Time            `json:"at"`
	EndedAt   time.Time            `json:"ended_at,omitzero"`
	External  bool                 `json:"external,omitempty"`
	MachineID wireids.MachineID    `json:"machine_id,omitempty"`
	SessionID WorkspaceSessionID   `json:"session_id,omitempty"`
}

// WorkspaceMergeProof is a persisted delivery observation. It never grants
// permission to run a task or to assign credit.
type WorkspaceMergeProof = repositorywire.WorkspaceMergeProof

// WorkspaceMergeLineage is one authoritative direction/tenure candidate for a
// confirmed delivery. The manager resolves it from authenticated work lineage;
// the module requires exactly one candidate before touching the scheduler.
type WorkspaceMergeLineage struct {
	Direction WorkspaceDirectionID
	Tenure    WorkspaceTenureID
}

// WorkspaceMergeDelivery is the manager-confirmed terminal merge fact with the
// direction lineage it belongs to. It is typed evidence only: it grants no
// execution permission and no personal contribution.
type WorkspaceMergeDelivery struct {
	TodoID  WorkspaceTaskID
	Proof   WorkspaceMergeProof
	Lineage []WorkspaceMergeLineage
}

type WorkspaceRules = repositorywire.WorkspaceRules
type WorkspacePreference string

// WorkspaceRulesPatch carries the existing naming patch, with null clearing a rule and omission keeping it.
// workspacenaming.Patch validates the JSON and applies it to the current rules under the settings lock.
type WorkspaceRulesPatch []byte

func (p *WorkspaceRulesPatch) UnmarshalJSON(raw []byte) error {
	*p = bytes.Clone(raw)
	return nil
}

func (p WorkspaceRulesPatch) MarshalJSON() ([]byte, error) {
	return json.RawMessage(p).MarshalJSON()
}

type WorkspaceProfileEdit struct {
	Rules      WorkspaceRulesPatch  `json:"workspace_rules,omitzero"`
	Preference *WorkspacePreference `json:"task_workspace_preference,omitempty"`
}

type WorkspaceProfile struct {
	Manager        WorkspaceManagerID  `json:"manager"`
	Rules          WorkspaceRules      `json:"workspace_rules"`
	EffectiveRules WorkspaceRules      `json:"effective_workspace_rules"`
	SystemDefaults WorkspaceRules      `json:"system_defaults"`
	NamingVersion  string              `json:"workspace_naming_version"`
	Preference     WorkspacePreference `json:"task_workspace_preference"`
}

type WorkspaceAttentionPrefs struct {
	Manager             WorkspaceManagerID `json:"manager"`
	DigestWindowMinutes int                `json:"digest_window_minutes"`
}
