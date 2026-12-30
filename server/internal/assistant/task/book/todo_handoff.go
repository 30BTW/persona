package book

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type TaskHandoffReceipt = assistantwire.TaskHandoffReceipt

type TaskHandoffTarget struct {
	TodoID string `json:"todo_id"`
	Title  string `json:"title"`
	Check  string `json:"check"`
}

// TaskHandoff lives on the originating task's review ledger. Its ID is the
// client message ID of a node-confirmed send. The result, when present, moved
// that same review to pending_review in the same ledger write.
type TaskHandoff struct {
	ID           string            `json:"id"`
	Target       TaskHandoffTarget `json:"target"`
	Head         string            `json:"head,omitempty"`
	ArtifactRef  string            `json:"artifact_ref,omitempty"`
	Stage        string            `json:"stage,omitempty"`
	Summary      string            `json:"summary,omitempty"`
	Deliverables []string          `json:"deliverables,omitempty"`
	OpenRisks    []string          `json:"open_risks,omitempty"`
	Round        int               `json:"round"`
	Machine      string            `json:"machine"`
	Session      string            `json:"session"`
	Result       string            `json:"result,omitempty"`
	Detail       string            `json:"detail,omitempty"`
	ToldAt       time.Time         `json:"told_at,omitzero"`
}

// MatchesEvidence reports whether the receipt names the same evidence the handoff asked the receiver to verify.
// Every evidence the receipt names must match one the handoff recorded, and at least one is required. A head-only
// handoff therefore keeps matching on the head exactly as before; an artifact-only handoff matches on the artifact
// reference; a handoff that recorded both accepts either one.
func (h *TaskHandoff) MatchesEvidence(receipt TaskHandoffReceipt) bool {
	if receipt.Head != "" && (h.Head == "" || h.Head != receipt.Head) {
		return false
	}
	if receipt.ArtifactRef != "" && (h.ArtifactRef == "" || h.ArtifactRef != receipt.ArtifactRef) {
		return false
	}
	return receipt.Head != "" || receipt.ArtifactRef != ""
}

func (v *Supervision) HandoffResult() *TaskHandoff {
	if v == nil || v.State != ReviewPending || len(v.Reviews) == 0 {
		return nil
	}
	h := v.Reviews[len(v.Reviews)-1].Handoff
	if h != nil && h.Round == v.Round && h.Result != "" {
		return h
	}
	return nil
}
