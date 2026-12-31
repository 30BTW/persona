package record

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// lineageFields is the task the session works on and the sessions it comes from. Only this file changes a field of it.
type lineageFields struct {
	taskID                 string
	workspaceID            string
	workspaceHost          string
	workspaceLabel         string
	taskInstructions       string
	taskInstructionFile    string
	taskInstructionChannel string
	sideOf                 string
	sidePromoted           bool
	isSubagent             bool
	parentSessionID        string
	parentMachineID        string
	subagentOrigin         string
	freshFork              bool
	roundForkOf            string
}

func decodeLineage(w wireRow) lineageFields {
	return lineageFields{
		taskID:                 w.TaskID,
		workspaceID:            w.WorkspaceID,
		workspaceHost:          w.WorkspaceHost,
		workspaceLabel:         w.WorkspaceLabel,
		taskInstructions:       w.TaskInstructions,
		taskInstructionFile:    w.TaskInstructionFile,
		taskInstructionChannel: w.TaskInstructionChannel,
		sideOf:                 w.SideOf,
		sidePromoted:           w.SidePromoted,
		isSubagent:             w.IsSubagent,
		parentSessionID:        w.ParentSessionID,
		parentMachineID:        w.ParentMachineID,
		subagentOrigin:         w.SubagentOrigin,
		freshFork:              w.FreshFork,
		roundForkOf:            w.RoundForkOf,
	}
}

func (f lineageFields) encode(w *wireRow) {
	w.TaskID = f.taskID
	w.WorkspaceID = f.workspaceID
	w.WorkspaceHost = f.workspaceHost
	w.WorkspaceLabel = f.workspaceLabel
	w.TaskInstructions = f.taskInstructions
	w.TaskInstructionFile = f.taskInstructionFile
	w.TaskInstructionChannel = f.taskInstructionChannel
	w.SideOf = f.sideOf
	w.SidePromoted = f.sidePromoted
	w.IsSubagent = f.isSubagent
	w.ParentSessionID = f.parentSessionID
	w.ParentMachineID = f.parentMachineID
	w.SubagentOrigin = f.subagentOrigin
	w.FreshFork = f.freshFork
	w.RoundForkOf = f.roundForkOf
}

func reservedTask(r recordwire.Reservation) lineageFields {
	return lineageFields{taskID: string(r.TaskID), workspaceHost: r.WorkspaceHost, workspaceID: string(r.WorkspaceID), workspaceLabel: r.WorkspaceLabel}
}

func instructed(instructions, file, channel string) lineageFields {
	return lineageFields{taskInstructions: instructions, taskInstructionFile: file, taskInstructionChannel: channel}
}

func sideOf(parent string) lineageFields { return lineageFields{sideOf: parent} }

func roundOf(base string) lineageFields { return lineageFields{roundForkOf: base} }

// place records the task a start works on and the workspace its tab opened in.
func (f *lineageFields) place(task recordwire.StartTask, taskHost string, prev lineageFields, had bool) {
	f.taskID, f.workspaceHost = string(task.ID), taskHost
	same := had && prev.workspaceHost == f.workspaceHost && prev.taskID == f.taskID
	f.workspaceID, f.workspaceLabel = TaskPlace(task.Workspace(), task.Label, prev.workspaceID, prev.workspaceLabel, task.Adopted, same)
}

// instruct records the task instructions an accepted start took.
func (f *lineageFields) instruct(instructions, channel string) bool {
	return cmp.Or(setIf(&f.taskInstructions, instructions, instructions != ""), setIf(&f.taskInstructionChannel, channel, true))
}

func (f *lineageFields) samePlace(o lineageFields) bool {
	return f.taskID == o.taskID && f.workspaceID == o.workspaceID && f.workspaceHost == o.workspaceHost && f.workspaceLabel == o.workspaceLabel
}

func (f *lineageFields) takePlace(from lineageFields) {
	f.taskID, f.workspaceID, f.workspaceHost, f.workspaceLabel = from.taskID, from.workspaceID, from.workspaceHost, from.workspaceLabel
}

// keepDuringRetry keeps a task placement written since before was read.
func (f *lineageFields) keepDuringRetry(cur, before lineageFields) {
	if !cur.samePlace(before) {
		f.takePlace(cur)
	}
}

// inheritCleared keeps where the conversation Clear Context replaces belongs.
func (f *lineageFields) inheritCleared(old lineageFields) {
	f.takePlace(old)
	f.sideOf, f.isSubagent = old.sideOf, old.isSubagent
	f.parentSessionID, f.parentMachineID, f.subagentOrigin = old.parentSessionID, old.parentMachineID, old.subagentOrigin
}

// keepExisting keeps a subagent one, with the parent it has unless the new record names another.
func (f *lineageFields) keepExisting(old lineageFields) {
	if old.isSubagent && !f.isSubagent {
		f.isSubagent = true
		f.parentSessionID = cmp.Or(f.parentSessionID, old.parentSessionID)
		f.parentMachineID = cmp.Or(f.parentMachineID, old.parentMachineID)
		f.subagentOrigin = cmp.Or(f.subagentOrigin, old.subagentOrigin)
	}
}

// keepLoaded completes the side-chat link with the hub's copy; a promotion on either side ends it.
func (f *lineageFields) keepLoaded(stored lineageFields) {
	f.sidePromoted = f.sidePromoted || stored.sidePromoted
	if f.sidePromoted {
		f.sideOf = ""
	} else {
		f.sideOf = cmp.Or(f.sideOf, stored.sideOf)
	}
}

// resumeFrom: a branch stays one until it has actually run (forkStarted); a failed start counts as not run.
func (f *lineageFields) resumeFrom(prev lineageFields) { f.freshFork = prev.freshFork }

// ran ends the not-yet-started mark of a branch.
func (f *lineageFields) ran() bool { return setIf(&f.freshFork, false, true) }

// ClearTaskInstructionChannel marks formerly dedicated task instructions as folded into conversation history.
func (s *Store) ClearTaskInstructionChannel(id string) {
	s.update(id, func(v *row) bool { return setIf(&v.lineage.taskInstructionChannel, "", true) })
}

// AttachParent records the Agent a session was started for.
func (s *Store) AttachParent(started *proto.Session, current func(string) string, parent, machine, origin string) {
	panes.WriteCurrent(started.SessionID, current, func(id string) {
		s.updateOrCreate(id, startedRow(started), func(v *row) bool {
			f := &v.lineage
			return cmp.Or(setIf(&f.isSubagent, true, true), setIf(&f.parentSessionID, parent, true),
				setIf(&f.parentMachineID, machine, true), setIf(&f.subagentOrigin, origin, true))
		})
	})
}

// MarkFreshFork marks an existing branch row as not yet started; it never creates a record.
func (s *Store) MarkFreshFork(id string) {
	s.update(id, func(v *row) bool {
		v.lineage.freshFork = true
		return true
	})
}

// StartFreshFork clears a branch's not-yet-started mark once its first run began; a missing row writes nothing.
func (s *Store) StartFreshFork(id string) {
	s.update(id, func(v *row) bool { return v.lineage.ran() })
}

// LinkSide records that id is a side chat of parent, creating the row only when it is missing. Existing side link,
// dispatch-readonly and boundary restrictions are combined only when they add something.
func (s *Store) LinkSide(id, parent, cwd string, ro bool, bc *proto.BoundaryConstraints, at time.Time) {
	s.updateOrCreate(id, row{launch: launchedAt("", cwd, at), access: limited(ro, bc)}, func(v *row) bool {
		if v.lineage.sideOf == parent && v.access.holds(ro, bc) {
			return false
		}
		v.lineage.sideOf = parent
		v.access.limit(ro, bc)
		return true
	})
}

// PromoteSide commits a side-chat promotion in one write: detach the parent and mark promoted; an assistant side also
// becomes a user-origin conversation. It never creates a missing row.
func (s *Store) PromoteSide(id string, assistant bool) {
	s.update(id, func(v *row) bool {
		v.lineage.sideOf, v.lineage.sidePromoted = "", true
		if assistant {
			v.send.comeFrom("user", true)
		}
		return true
	})
}
