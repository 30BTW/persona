package settings

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// PutLabsSeen saves a receipt-only patch and reports a change without running behavior-change hooks.
func PutLabsSeen(ctx context.Context, h labsHost, ids []string) error {
	if len(ids) == 0 {
		return h.EnsureSettingsReadable(ctx)
	}
	seen, added, err := h.AcknowledgeLabs(ctx, ids)
	if err == nil && added {
		PublishLabsSeen(ctx, h, seen)
	}
	return err
}

// PublishLabsSeen reports the committed receipt set to connected clients.
func PublishLabsSeen(ctx context.Context, h labsHost, ids []string) {
	h.BroadcastLabsSeen(context.WithoutCancel(ctx), assistantwire.LabsSeenEvent{
		Type: assistantwire.LabsSeenEventType, LabsSeen: ids,
	})
}

// AcceptGraduatedLabs preserves the write contract for clients that still offer
// the not-yet-retired Task Kernel Labs toggle. The todos, integrations and
// settings v2 shells were retired with the protocol 2 floor.
func AcceptGraduatedLabs(w http.ResponseWriter, tasksKernel, expectedTasksKernel *bool) bool {
	switch {
	case tasksKernel != nil && !*tasksKernel:
		apierr.WriteCode(w, http.StatusConflict, "tasks_kernel_graduated", i18n.Err("assistant-profile.tasks_kernel_graduated"))
		return false
	}
	if tasksKernel != nil && expectedTasksKernel != nil && !*expectedTasksKernel {
		apierr.WriteCode(w, http.StatusConflict, "configuration_conflict", i18n.Err("extension-status.settings_moved"))
		return false
	}
	return true
}

// OnlyLabsSeen routes compatibility-only patches through the receipt path.
func (fields ProfileFields) OnlyLabsSeen(seen bool) bool {
	count := len(fields)
	return count == 0 || count == 1 && seen
}
