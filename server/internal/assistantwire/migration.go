package assistantwire

import "time"

// Routes for coordinated assistant-computer migration. The hub relays these patterns; the assistant manager owns
// preflight, durable progress, retries and rollback.
const (
	RouteAssistantMigrationBatches = "/api/v1/assistant/migration-batches"
	RouteAssistantMigrationBatch   = "/api/v1/assistant/migration-batches/{id}"
	RouteAssistantMigrationRetry   = "/api/v1/assistant/migration-batches/{id}/retry"
	RouteAssistantMigrationUndo    = "/api/v1/assistant/migration-batches/{id}/undo"
)

func init() {
	Routes = append(Routes,
		"POST "+RouteAssistantMigrationBatches,
		"GET "+RouteAssistantMigrationBatches,
		"GET "+RouteAssistantMigrationBatch,
		"POST "+RouteAssistantMigrationRetry,
		"POST "+RouteAssistantMigrationUndo,
	)
}

// AssistantMigrationItemStatus is both a preflight disposition and a durable step disposition.
type AssistantMigrationItemStatus string

const (
	AssistantMigrationReady         AssistantMigrationItemStatus = "ready"
	AssistantMigrationBusy          AssistantMigrationItemStatus = "busy"
	AssistantMigrationBlocked       AssistantMigrationItemStatus = "blocked"
	AssistantMigrationUnsupported   AssistantMigrationItemStatus = "unsupported"
	AssistantMigrationUnknown       AssistantMigrationItemStatus = "unknown"
	AssistantMigrationSkipped       AssistantMigrationItemStatus = "skipped"
	AssistantMigrationPending       AssistantMigrationItemStatus = "pending"
	AssistantMigrationRunning       AssistantMigrationItemStatus = "running"
	AssistantMigrationSucceeded     AssistantMigrationItemStatus = "succeeded"
	AssistantMigrationFailed        AssistantMigrationItemStatus = "failed"
	AssistantMigrationInDoubt       AssistantMigrationItemStatus = "in_doubt"
	AssistantMigrationSkippedExist  AssistantMigrationItemStatus = "skipped_exists"
	AssistantMigrationUndone        AssistantMigrationItemStatus = "undone"
	AssistantMigrationRestoreFailed AssistantMigrationItemStatus = "restore_failed"
)

// AssistantMigrationItemKind identifies the existing assistant primitive represented by an item.
type AssistantMigrationItemKind string

const (
	AssistantMigrationDefaultMachine AssistantMigrationItemKind = "default_machine"
	AssistantMigrationConversation   AssistantMigrationItemKind = "conversation"
	AssistantMigrationTask           AssistantMigrationItemKind = "task"
	AssistantMigrationInboxTwin      AssistantMigrationItemKind = "inbox_twin"
	AssistantMigrationFile           AssistantMigrationItemKind = "file"
	AssistantMigrationSpace          AssistantMigrationItemKind = "space"
)

// AssistantMigrationBatchState is the server-computed lifecycle of one confirmed migration or undo.
type AssistantMigrationBatchState string

const (
	AssistantMigrationBatchExecuting   AssistantMigrationBatchState = "executing"
	AssistantMigrationBatchCompleted   AssistantMigrationBatchState = "completed"
	AssistantMigrationBatchPartial     AssistantMigrationBatchState = "partial"
	AssistantMigrationBatchFailed      AssistantMigrationBatchState = "failed"
	AssistantMigrationBatchUndoing     AssistantMigrationBatchState = "undoing"
	AssistantMigrationBatchUndone      AssistantMigrationBatchState = "undone"
	AssistantMigrationBatchUndoPartial AssistantMigrationBatchState = "undo_partial"
)

// AssistantMigrationRequestID is a client-chosen idempotency key for confirmation or rollback.
type AssistantMigrationRequestID string

// AssistantMigrationBatchID identifies one durable migration batch.
type AssistantMigrationBatchID string

// AssistantMigrationItemID identifies a conversation, task, setting, file or Space within a migration plan.
type AssistantMigrationItemID string

// AssistantMigrationOperationID identifies one native conversation-switch operation for reconciliation.
type AssistantMigrationOperationID string

// AssistantMigrationMachineID identifies a source or target computer.
type AssistantMigrationMachineID string

// AssistantMigrationCreateRequest starts a read-only preview or confirms a previously previewed plan.
// RequestID makes confirmation idempotent. PlanDigest binds confirmation to the exact inspected scope.
type AssistantMigrationCreateRequest struct {
	Preview                   bool                        `json:"preview"`
	RequestID                 AssistantMigrationRequestID `json:"request_id"`
	PlanDigest                string                      `json:"plan_digest"`
	TargetMachineID           AssistantMigrationMachineID `json:"target_machine_id"`
	IncludeFiles              bool                        `json:"include_files"`
	IncludeOtherConversations bool                        `json:"include_other_conversations"`
	ConversationIDs           *[]AssistantMigrationItemID `json:"conversation_ids,omitempty"`
	MoveInboxTwin             *bool                       `json:"move_inbox_twin,omitempty"`
}

// AssistantMigrationActionRequest identifies a retry or undo operation for duplicate suppression.
type AssistantMigrationActionRequest struct {
	RequestID AssistantMigrationRequestID `json:"request_id,omitempty"`
}

// AssistantMigrationTarget summarizes connectivity and launcher compatibility without guessing unknown capability.
type AssistantMigrationTarget struct {
	MachineID     AssistantMigrationMachineID `json:"machine_id"`
	Online        bool                        `json:"online"`
	LauncherState string                      `json:"launcher_state"`
	LauncherName  string                      `json:"launcher_name,omitempty"`
	MappingState  string                      `json:"mapping_state"`
	ReasonCode    string                      `json:"reason_code,omitempty"`
}

// AssistantMigrationItem is one conversation, task, setting, file, or separate Space. ReasonCode is localized by
// clients; Path and BatchID are operational details shown only in the advanced failure area.
type AssistantMigrationItem struct {
	ID          AssistantMigrationItemID      `json:"id"`
	Kind        AssistantMigrationItemKind    `json:"kind"`
	Title       string                        `json:"title,omitempty"`
	Path        string                        `json:"path,omitempty"`
	Status      AssistantMigrationItemStatus  `json:"status"`
	ReasonCode  string                        `json:"reason_code,omitempty"`
	Selected    bool                          `json:"selected"`
	Required    bool                          `json:"required"`
	Directory   bool                          `json:"directory,omitempty"`
	Retryable   bool                          `json:"retryable"`
	Attempts    int                           `json:"attempts"`
	Bytes       int64                         `json:"bytes,omitempty"`
	BatchID     AssistantMigrationBatchID     `json:"batch_id,omitempty"`
	OperationID AssistantMigrationOperationID `json:"operation_id,omitempty"`
	Error       string                        `json:"error,omitempty"`
}

// AssistantMigrationCount is a server-computed count for one kind and disposition.
type AssistantMigrationCount struct {
	Kind   AssistantMigrationItemKind   `json:"kind"`
	Status AssistantMigrationItemStatus `json:"status"`
	Count  int                          `json:"count"`
}

// AssistantMigrationPlan is a strictly read-only inventory and the exact scope bound by PlanDigest.
type AssistantMigrationPlan struct {
	PlanDigest                string                      `json:"plan_digest"`
	SnapshotDigest            string                      `json:"snapshot_digest"`
	SourceMachineID           AssistantMigrationMachineID `json:"source_machine_id"`
	Target                    AssistantMigrationTarget    `json:"target"`
	DefaultMachine            AssistantMigrationItem      `json:"default_machine"`
	Conversations             []AssistantMigrationItem    `json:"conversations"`
	Tasks                     []AssistantMigrationItem    `json:"tasks"`
	InboxTwin                 AssistantMigrationItem      `json:"inbox_twin"`
	Files                     []AssistantMigrationItem    `json:"files"`
	Spaces                    []AssistantMigrationItem    `json:"spaces"`
	Blockers                  []string                    `json:"blockers"`
	Notices                   []string                    `json:"notices"`
	Counts                    []AssistantMigrationCount   `json:"counts"`
	CanExecute                bool                        `json:"can_execute"`
	IncludeFiles              bool                        `json:"include_files"`
	IncludeOtherConversations bool                        `json:"include_other_conversations"`
	MoveInboxTwin             bool                        `json:"move_inbox_twin"`
	FilesPreservedOnUndo      bool                        `json:"files_preserved_on_undo"`
}

// AssistantMigrationBatch is durable progress. Snapshot data stays on the server and is never returned to clients.
type AssistantMigrationBatch struct {
	ID             AssistantMigrationBatchID    `json:"id"`
	RequestID      AssistantMigrationRequestID  `json:"request_id"`
	PlanDigest     string                       `json:"plan_digest"`
	State          AssistantMigrationBatchState `json:"state"`
	Plan           AssistantMigrationPlan       `json:"plan"`
	Steps          []AssistantMigrationItem     `json:"steps"`
	CreatedAt      time.Time                    `json:"created_at"`
	UpdatedAt      time.Time                    `json:"updated_at"`
	CompletedAt    time.Time                    `json:"completed_at,omitzero"`
	UndoneAt       time.Time                    `json:"undone_at,omitzero"`
	CanRetry       bool                         `json:"can_retry"`
	CanUndo        bool                         `json:"can_undo"`
	FilesPreserved bool                         `json:"files_preserved"`
}

// AssistantMigrationReply returns the plan for preview and the current durable batch for confirmed operations.
type AssistantMigrationReply struct {
	Plan      *AssistantMigrationPlan  `json:"plan,omitempty"`
	Batch     *AssistantMigrationBatch `json:"batch,omitempty"`
	Duplicate bool                     `json:"duplicate"`
}

// AssistantMigrationListReply supports refresh recovery without inventing a client-side batch store.
type AssistantMigrationListReply struct {
	Batches []AssistantMigrationBatch `json:"batches"`
}
