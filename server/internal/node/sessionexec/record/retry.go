package record

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RetryGroup is the set of independent fields a same-id restart must protect
// from being overwritten by the start row. It carries values, never a record.
type RetryGroup struct {
	tasks                                              []string
	taskID, workspaceID, workspaceHost, workspaceLabel string
	pendingSwitch                                      *proto.PendingSwitch
	pendingModel                                       *recordwire.QueuedModel
}

// NewRetryGroup captures the independent fields of a record row for the retry
// merge rule.
func NewRetryGroup(tasks []string, taskID, workspaceID, workspaceHost, workspaceLabel string,
	pendingSwitch *proto.PendingSwitch, pendingModel *recordwire.QueuedModel) RetryGroup {
	return RetryGroup{
		tasks: tasks, taskID: taskID, workspaceID: workspaceID, workspaceHost: workspaceHost,
		workspaceLabel: workspaceLabel, pendingSwitch: pendingSwitch, pendingModel: pendingModel,
	}
}

// RetryFieldSet binds the restart row's fields the rules write through.
type RetryFieldSet struct {
	tasks          *[]string
	taskID         *string
	workspaceID    *string
	workspaceHost  *string
	workspaceLabel *string
	pendingSwitch  **proto.PendingSwitch
	pendingModel   **recordwire.QueuedModel
}

// NewRetryFieldSet binds the fields of one restart row.
func NewRetryFieldSet(tasks *[]string, taskID, workspaceID, workspaceHost, workspaceLabel *string,
	pendingSwitch **proto.PendingSwitch, pendingModel **recordwire.QueuedModel) RetryFieldSet {
	return RetryFieldSet{
		tasks: tasks, taskID: taskID, workspaceID: workspaceID, workspaceHost: workspaceHost,
		workspaceLabel: workspaceLabel, pendingSwitch: pendingSwitch, pendingModel: pendingModel,
	}
}

// Keep copies into the start row the groups that changed on the current row
// since the clear snapshot. Unchanged groups keep the startup reset.
func (s RetryFieldSet) Keep(cur, before RetryGroup) {
	if !slices.Equal(cur.tasks, before.tasks) {
		*s.tasks = slices.Clone(cur.tasks)
	}
	if cur.taskID != before.taskID || cur.workspaceID != before.workspaceID ||
		cur.workspaceHost != before.workspaceHost || cur.workspaceLabel != before.workspaceLabel {
		*s.taskID, *s.workspaceID, *s.workspaceHost, *s.workspaceLabel =
			cur.taskID, cur.workspaceID, cur.workspaceHost, cur.workspaceLabel
	}
	if cur.pendingSwitch != before.pendingSwitch || cur.pendingModel != before.pendingModel {
		*s.pendingSwitch, *s.pendingModel = cur.pendingSwitch, cur.pendingModel
	}
}

// ResetUnchanged clears the groups still equal to the clear snapshot, i.e. the
// new conversation's reset the same-id success write now performs. Changed
// groups stay (including an explicit cancellation).
func (s RetryFieldSet) ResetUnchanged(cur, before RetryGroup) {
	if slices.Equal(cur.tasks, before.tasks) {
		*s.tasks = nil
	}
	if cur.pendingSwitch == before.pendingSwitch && cur.pendingModel == before.pendingModel {
		*s.pendingSwitch, *s.pendingModel = nil, nil
	}
}
