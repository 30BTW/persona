package migrate

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Store is the assistant's existing Postgres-backed setting store. UpdateSetting runs edit under the setting row
// lock, including the first write; returning nil raw bytes leaves the stored value unchanged.
type Store interface {
	Setting(context.Context, string, any) (bool, error)
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// SettingsPort reads and conditionally changes the assistant default computer.
type SettingsPort interface {
	DefaultMachine(context.Context) (effective, raw string, err error)
	CompareSwapDefaultMachine(ctx context.Context, expectedCurrent, target string) error
}

// TargetPort checks the destination and reports independent Spaces without changing them.
type TargetPort interface {
	InspectTarget(context.Context, string) (assistantwire.AssistantMigrationTarget, error)
	InspectSpaces(ctx context.Context, source, target string) ([]assistantwire.AssistantMigrationItem, error)
}

// ConversationPort uses the production bulk-switch engine and its native restore-batch mechanism.
type ConversationPort interface {
	InspectConversations(ctx context.Context, source, target, launcher string, includeOther bool,
		selected []string, selectionSpecified bool) ([]assistantwire.AssistantMigrationItem, error)
	StartConversations(ctx context.Context, source, target, launcher string, ids []string) (
		nativeBatchIDs []string, results []assistantwire.AssistantMigrationItem, err error)
	RestoreConversations(ctx context.Context, source string, nativeBatchIDs []string) (
		reverseBatchIDs []string, results []assistantwire.AssistantMigrationItem, err error)
	ConversationStatus(ctx context.Context, nativeBatchID string) (
		assistantwire.AssistantMigrationItemStatus, string, []assistantwire.AssistantMigrationItem, error)
}

// SchedulePort rebinds enabled tasks together with their ModelRecord and restores both only when the current values
// still match the migration's outcome. Before and after are opaque adapter-owned snapshots.
type SchedulePort interface {
	InspectTasks(ctx context.Context, source string, conversationIDs []string) ([]assistantwire.AssistantMigrationItem, error)
	CaptureTask(ctx context.Context, taskID string) (json.RawMessage, error)
	RebindTask(ctx context.Context, taskID, target string, before json.RawMessage) (json.RawMessage, error)
	RestoreTask(ctx context.Context, taskID string, before, after json.RawMessage) error
}

// InboxTwinPort coordinates the Inbox AI twin execution setting through its existing lock, validation and cache.
type InboxTwinPort interface {
	InspectInboxTwin(ctx context.Context, source string) (assistantwire.AssistantMigrationItem, error)
	CaptureInboxTwin(context.Context) (json.RawMessage, error)
	RebindInboxTwin(ctx context.Context, target string, before json.RawMessage) (json.RawMessage, error)
	RestoreInboxTwin(ctx context.Context, before, after json.RawMessage) error
}

// FilePort lists one directory and stats or transfers one exact relative path. Implementations must confine every
// path to the machine's assistant directory and reject symbolic links. The orchestrator performs recursive bounded
// traversal and never asks for a whole-directory copy.
type FilePort interface {
	ListAssistantFiles(ctx context.Context, machine, directory string) (
		entries []assistantwire.AssistantMigrationItem, truncated bool, err error)
	StatAssistantFile(ctx context.Context, machine, path string) (exists, directory bool, err error)
	CopyAssistantFile(ctx context.Context, source, target, path string) error
}

// Ports are the five existing assistant primitives plus target capability inspection. Each implementation belongs
// in the composition adapter, not in the hub or the assistant root package.
type Ports interface {
	SettingsPort
	TargetPort
	ConversationPort
	SchedulePort
	InboxTwinPort
	FilePort
}
