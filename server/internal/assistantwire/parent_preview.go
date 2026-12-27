package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

type ParentEvidenceKind string

const (
	ParentEvidenceSourceTask        ParentEvidenceKind = "source_task"
	ParentEvidenceRepositoryLink    ParentEvidenceKind = "repository_link"
	ParentEvidencePossibleDuplicate ParentEvidenceKind = "possible_duplicate"
)

func (k ParentEvidenceKind) Valid() bool {
	switch k {
	case ParentEvidenceSourceTask, ParentEvidenceRepositoryLink, ParentEvidencePossibleDuplicate:
		return true
	}
	return false
}

type ParentEvidence struct {
	Kind   ParentEvidenceKind `json:"kind"`
	Detail string             `json:"detail"`
}

type ParentCandidate struct {
	TodoID          wireids.TodoID   `json:"todo_id"`
	Title           string           `json:"title"`
	SuggestedPartOf wireids.TodoID   `json:"suggested_part_of"`
	Evidence        []ParentEvidence `json:"evidence"`
}

// RecentWorkerCandidate is an advisory, still-idle live worker from a recently accepted to-do in the caller's scope
// and matching workspace. Keeping it separate from ParentCandidate lets the planner decide task hierarchy (part_of)
// independently from whether to place a new separately accepted follow-up on this session via agent_send(task).
type RecentWorkerCandidate struct {
	TodoID         wireids.TodoID    `json:"todo_id"`
	TodoTitle      string            `json:"todo_title"`
	MachineID      wireids.MachineID `json:"machine_id"`
	SessionID      wireids.SessionID `json:"session_id"`
	Agent          string            `json:"agent,omitempty"`
	Launcher       string            `json:"launcher,omitempty"`
	Model          string            `json:"model,omitempty"`
	Cwd            string            `json:"cwd,omitempty"`
	PermissionMode string            `json:"permission_mode,omitempty"`
	AcceptedAt     time.Time         `json:"accepted_at,omitempty"`
}

type ParentPreview struct {
	TaskNumber       int                     `json:"task_number"`
	PartOf           wireids.TodoID          `json:"part_of,omitempty"`
	ConfirmParent    bool                    `json:"confirm_parent"`
	ParentCandidates []ParentCandidate       `json:"parent_candidates,omitempty"`
	RecentWorkers    []RecentWorkerCandidate `json:"recent_workers,omitempty"`
}
