package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// TodoHandoffBudget is the estimated token budget and the number of observed
// transcript items omitted or shortened in a compact to-do handoff.
type TodoHandoffBudget struct {
	LimitTokens    int `json:"limit_tokens"`
	ReservedTokens int `json:"reserved_tokens"`
	KeptTokens     int `json:"kept_tokens"`
	OmittedItems   int `json:"omitted_items"`
}

// HandoffSourceRange anchors a transcript contribution to exact sequence numbers.
type HandoffSourceRange struct {
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	Agent     string            `json:"agent,omitempty"`
	FromSeq   int               `json:"from_seq"`
	ToSeq     int               `json:"to_seq"`
	ItemCount int               `json:"item_count"`
	Truncated bool              `json:"truncated,omitempty"`
	History   string            `json:"history,omitempty"`
	Omitted   bool              `json:"omitted,omitempty"`
}

// TodoHandoffMetadata carries compact handoff provenance and estimated usage.
type TodoHandoffMetadata struct {
	SourceModel string             `json:"source_model,omitempty"`
	SourceTier  string             `json:"source_tier,omitempty"`
	TargetModel string             `json:"target_model,omitempty"`
	TargetTier  string             `json:"target_tier,omitempty"`
	Budget      *TodoHandoffBudget `json:"budget,omitempty"`
}

// HandoffDiffRef records the exact Git workspace snapshot base at handoff time.
type HandoffDiffRef struct {
	Scope     string `json:"scope"`
	BaseHash  string `json:"base_hash,omitempty"`
	BaseShort string `json:"base_short,omitempty"`
	BaseRef   string `json:"base_ref,omitempty"`
	HeadHash  string `json:"head_hash,omitempty"`
	HeadShort string `json:"head_short,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Root      string `json:"root,omitempty"`
	FileCount int    `json:"file_count"`
	Truncated bool   `json:"truncated,omitempty"`
}

// HandoffGap labels a missing, unreadable, or truncated source in a handoff artifact.
type HandoffGap struct {
	Source string `json:"source"`
	Reason string `json:"reason"`
}

// TodoHandoffID identifies a persisted handoff artifact.
type TodoHandoffID string

// TodoHandoffOperationID identifies an idempotent handoff attempt within a to-do.
type TodoHandoffOperationID string

// TodoContextHandoff is an auditable handoff record persisted for a to-do continuation.
type TodoContextHandoff struct {
	TodoHandoffMetadata
	ID             TodoHandoffID          `json:"id"`
	OperationID    TodoHandoffOperationID `json:"operation_id"`
	TodoID         wireids.TodoID         `json:"todo_id"`
	SourceMachine  wireids.MachineID      `json:"source_machine,omitempty"`
	SourceSession  wireids.SessionID      `json:"source_session,omitempty"`
	SourceLauncher string                 `json:"source_launcher,omitempty"`
	SourceAgent    string                 `json:"source_agent,omitempty"`
	TargetMachine  wireids.MachineID      `json:"target_machine,omitempty"`
	TargetSession  wireids.SessionID      `json:"target_session,omitempty"`
	TargetLauncher string                 `json:"target_launcher,omitempty"`
	TargetAgent    string                 `json:"target_agent,omitempty"`
	SourceRanges   []HandoffSourceRange   `json:"source_ranges"`
	BriefRevision  string                 `json:"brief_revision,omitempty"`
	DiffRef        *HandoffDiffRef        `json:"diff_ref,omitempty"`
	Strategy       string                 `json:"strategy"`
	Generator      string                 `json:"generator"`
	Summary        string                 `json:"summary"`
	MissingSources []HandoffGap           `json:"missing_sources"`
	SupersedesID   TodoHandoffID          `json:"supersedes_id,omitempty"`
	DeliveryStatus string                 `json:"delivery_status"`
	DeliveryError  string                 `json:"delivery_error,omitempty"`
	CreatedAt      time.Time              `json:"created_at"`
	UpdatedAt      time.Time              `json:"updated_at"`
	DeliveredAt    *time.Time             `json:"delivered_at,omitempty"`
}
