package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// SettingKey is the only durable location for migration batches. Existing Postgres settings provide row locking;
	// no SQL migration and no node-side state file are needed.
	SettingKey = "assistant.migration_batches"

	stateVersion        = 1
	maxRetainedTerminal = 20
	maxRetainedBatches  = 32
	maxRequestIDBytes   = 128
	maxBatchIDBytes     = 128
)

var errStateCorrupt = errors.New("stored assistant migration state is invalid")

// ledger is the complete setting value. Its batches and steps stay unexported: this is an application persistence
// record, not another exported-field API model.
type ledger struct {
	Version int      `json:"version"`
	Batches []*batch `json:"batches"`
}

type conversationOperation struct {
	ConversationID string `json:"conversation_id"`
	OperationID    string `json:"operation_id,omitempty"`
	NativeBatchID  string `json:"native_batch_id,omitempty"`
	Status         string `json:"status"`
}

type batch struct {
	ID              string                                     `json:"id"`
	RequestID       string                                     `json:"request_id"`
	PlanDigest      string                                     `json:"plan_digest"`
	SourceMachineID string                                     `json:"source_machine_id"`
	TargetMachineID string                                     `json:"target_machine_id"`
	State           assistantwire.AssistantMigrationBatchState `json:"state"`
	Plan            assistantwire.AssistantMigrationPlan       `json:"plan"`
	Steps           []*step                                    `json:"steps"`
	CreatedAt       time.Time                                  `json:"created_at"`
	UpdatedAt       time.Time                                  `json:"updated_at"`
	CompletedAt     time.Time                                  `json:"completed_at,omitzero"`
	UndoneAt        time.Time                                  `json:"undone_at,omitzero"`
	UndoRequested   bool                                       `json:"undo_requested"`
	UndoReady       bool                                       `json:"undo_ready"`
	UndoRequestID   string                                     `json:"undo_request_id,omitempty"`
}

type step struct {
	ID            string                                     `json:"id"`
	Kind          assistantwire.AssistantMigrationItemKind   `json:"kind"`
	Resource      string                                     `json:"resource"`
	Resources     []string                                   `json:"resources,omitempty"`
	Title         string                                     `json:"title,omitempty"`
	Path          string                                     `json:"path,omitempty"`
	Selected      bool                                       `json:"selected"`
	Required      bool                                       `json:"required"`
	Status        assistantwire.AssistantMigrationItemStatus `json:"status"`
	ReasonCode    string                                     `json:"reason_code,omitempty"`
	Error         string                                     `json:"error,omitempty"`
	Retryable     bool                                       `json:"retryable"`
	Attempts      int                                        `json:"attempts"`
	NativeBatches []string                                   `json:"native_batches,omitempty"`
	Operations    []conversationOperation                    `json:"conversation_operations,omitempty"`
	AppliedIDs    []string                                   `json:"applied_conversation_ids,omitempty"`
	UndoBatches   []string                                   `json:"undo_native_batches,omitempty"`
	Before        json.RawMessage                            `json:"before,omitempty"`
	After         json.RawMessage                            `json:"after,omitempty"`
	UndoStatus    assistantwire.AssistantMigrationItemStatus `json:"undo_status,omitempty"`
	UndoError     string                                     `json:"undo_error,omitempty"`
	UndoAttempts  int                                        `json:"undo_attempts"`
	UndoDone      bool                                       `json:"undo_done"`
}

func emptyLedger() *ledger {
	return &ledger{Version: stateVersion, Batches: []*batch{}}
}

func decodeLedger(raw json.RawMessage) (*ledger, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return emptyLedger(), nil
	}
	var l ledger
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, fmt.Errorf("%w: %v", errStateCorrupt, err)
	}
	if l.Version != stateVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", errStateCorrupt, l.Version)
	}
	if l.Batches == nil {
		l.Batches = []*batch{}
	}
	seen := make(map[string]bool, len(l.Batches))
	for _, b := range l.Batches {
		if b == nil || b.ID == "" || seen[b.ID] {
			return nil, fmt.Errorf("%w: duplicate or empty batch id", errStateCorrupt)
		}
		seen[b.ID] = true
		for _, st := range b.Steps {
			if st == nil || st.ID == "" || st.Kind == "" {
				return nil, fmt.Errorf("%w: invalid step in batch %s", errStateCorrupt, b.ID)
			}
		}
	}
	return &l, nil
}

func (l *ledger) find(id string) (*batch, bool) {
	for _, b := range l.Batches {
		if b.ID == id {
			return b, true
		}
	}
	return nil, false
}

func (l *ledger) findRequest(requestID string) (*batch, bool) {
	for _, b := range l.Batches {
		if b.RequestID == requestID {
			return b, true
		}
	}
	return nil, false
}

func (l *ledger) marshal() (json.RawMessage, error) {
	raw, err := json.Marshal(l)
	if err != nil {
		return nil, fmt.Errorf("encode assistant migration state: %w", err)
	}
	return raw, nil
}

// prune retains every active batch and a bounded newest set of terminal batches. It is called inside the setting
// row lock, so concurrent creators cannot accidentally retain an unbounded history.
func (l *ledger) prune() {
	terminal := make([]*batch, 0, len(l.Batches))
	active := make([]*batch, 0, len(l.Batches))
	for _, b := range l.Batches {
		switch b.State {
		case assistantwire.AssistantMigrationBatchExecuting, assistantwire.AssistantMigrationBatchUndoing:
			active = append(active, b)
		default:
			terminal = append(terminal, b)
		}
	}
	sort.SliceStable(terminal, func(i, j int) bool {
		if terminal[i].UpdatedAt.Equal(terminal[j].UpdatedAt) {
			return terminal[i].ID > terminal[j].ID
		}
		return terminal[i].UpdatedAt.After(terminal[j].UpdatedAt)
	})
	if len(terminal) > maxRetainedTerminal {
		terminal = terminal[:maxRetainedTerminal]
	}
	kept := append(active, terminal...)
	if len(kept) > maxRetainedBatches {
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].UpdatedAt.After(kept[j].UpdatedAt) })
		kept = kept[:maxRetainedBatches]
	}
	l.Batches = kept
}

func (b *batch) wire() assistantwire.AssistantMigrationBatch {
	out := assistantwire.AssistantMigrationBatch{
		ID: assistantwire.AssistantMigrationBatchID(b.ID), RequestID: assistantwire.AssistantMigrationRequestID(b.RequestID),
		PlanDigest: b.PlanDigest, State: b.State, Plan: b.Plan,
		Steps: make([]assistantwire.AssistantMigrationItem, 0, len(b.Steps)), CreatedAt: b.CreatedAt,
		UpdatedAt: b.UpdatedAt, CompletedAt: b.CompletedAt, UndoneAt: b.UndoneAt,
		FilesPreserved: true,
	}
	mutable := 0
	for _, st := range b.Steps {
		item := st.wireItem()
		switch {
		case st.UndoDone:
			item.Status = assistantwire.AssistantMigrationUndone
			item.Retryable = false
		case st.UndoStatus != "":
			item.Status = st.UndoStatus
			item.Error = st.UndoError
			item.Attempts = st.UndoAttempts
			item.Retryable = st.Status == assistantwire.AssistantMigrationSucceeded
		}
		out.Steps = append(out.Steps, item)
		if stepHasApplied(st) && !st.UndoDone {
			mutable++
		}
		if (st.Status == assistantwire.AssistantMigrationFailed ||
			st.Status == assistantwire.AssistantMigrationInDoubt) && st.Retryable {
			out.CanRetry = true
		}
		if st.UndoStatus == assistantwire.AssistantMigrationRestoreFailed {
			out.CanRetry = true
		}
	}
	switch b.State {
	case assistantwire.AssistantMigrationBatchCompleted, assistantwire.AssistantMigrationBatchPartial,
		assistantwire.AssistantMigrationBatchFailed, assistantwire.AssistantMigrationBatchUndoPartial:
		out.CanUndo = mutable > 0
	}
	return out
}

func (st *step) wireItem() assistantwire.AssistantMigrationItem {
	return assistantwire.AssistantMigrationItem{
		ID: assistantwire.AssistantMigrationItemID(st.ID), Kind: st.Kind, Title: st.Title, Path: st.Path, Status: st.Status,
		ReasonCode: st.ReasonCode, Selected: st.Selected, Required: st.Required,
		Retryable: st.Retryable, Attempts: st.Attempts, BatchID: assistantwire.AssistantMigrationBatchID(first(st.NativeBatches)), Error: st.Error,
	}
}

func first(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func stepHasApplied(st *step) bool {
	if st.Kind == assistantwire.AssistantMigrationFile {
		return false
	}
	if st.Kind == assistantwire.AssistantMigrationConversation {
		return st.Status == assistantwire.AssistantMigrationSucceeded || len(st.AppliedIDs) > 0
	}
	return st.Status == assistantwire.AssistantMigrationSucceeded
}

func (b *batch) recomputeState(now time.Time) {
	b.UpdatedAt = now
	if b.UndoRequested && b.UndoReady {
		failed, pending := 0, 0
		for _, st := range b.Steps {
			if st.Status == assistantwire.AssistantMigrationInDoubt && !stepHasApplied(st) {
				// An uncommitted-looking forward call without a durable operation id cannot be proven absent or restored.
				// Finish the other compensations, but never report the whole batch as cleanly undone.
				failed++
				continue
			}
			if !stepHasApplied(st) {
				continue
			}
			switch {
			case st.UndoDone:
			case st.UndoStatus == assistantwire.AssistantMigrationRestoreFailed:
				failed++
			default:
				pending++
			}
		}
		switch {
		case failed > 0:
			b.State = assistantwire.AssistantMigrationBatchUndoPartial
		case pending > 0:
			b.State = assistantwire.AssistantMigrationBatchUndoing
		default:
			b.State = assistantwire.AssistantMigrationBatchUndone
			b.UndoneAt = now
		}
		return
	}
	failed, pending := 0, 0
	for _, st := range b.Steps {
		switch st.Status {
		case assistantwire.AssistantMigrationPending, assistantwire.AssistantMigrationRunning:
			pending++
		case assistantwire.AssistantMigrationFailed, assistantwire.AssistantMigrationInDoubt,
			assistantwire.AssistantMigrationBlocked:
			failed++
		}
	}
	if pending > 0 {
		b.State = assistantwire.AssistantMigrationBatchExecuting
		return
	}
	if failed > 0 {
		succeeded := false
		for _, st := range b.Steps {
			if st.Status == assistantwire.AssistantMigrationSucceeded || st.Status == assistantwire.AssistantMigrationSkippedExist {
				succeeded = true
			}
		}
		if succeeded {
			b.State = assistantwire.AssistantMigrationBatchPartial
		} else {
			b.State = assistantwire.AssistantMigrationBatchFailed
		}
		return
	}
	b.State = assistantwire.AssistantMigrationBatchCompleted
	b.CompletedAt = now
}
