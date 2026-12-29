package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only the scheduler needs these observations. They are not a claim about
// what tools a runtime has installed or a reason to retry a completed turn.
type toolRecovery struct {
	ChecksMissing bool `json:"checks_missing,omitempty"`
	ShellOnly     bool `json:"shell_only,omitempty"`
	Replaced      bool `json:"replaced,omitempty"`
}

// Only count a verified, single-input turn consisting entirely of local
// commands. A truncated opening, a delegated task or any other tool abstains.
func shellOnlyTurn(run ScheduleRun, items []proto.Item) bool {
	if run.Conversation != "resumed" || !run.StateClaim.Bound || run.StateClaim.Base == 0 || run.ID == "" || runInput(items) != run.ID {
		return false
	}
	used := false
	for _, item := range items {
		if item.Kind != proto.KindToolUse {
			continue
		}
		switch item.ToolName {
		case "Bash", "shell", "exec_command", "PowerShell":
			used = true
		default:
			return false
		}
	}
	return used
}

// Require consecutive completed occurrences on the same task and chat.
// The newest state writes are positive evidence: a read-only task has
// no established cursor to stall, regardless of how many shells it runs.
func stalledToolRun(t Task, runs []ScheduleRun, due time.Time) string {
	var last string
	var missing bool
	const minDryTurns = 3
	var sawSave bool
	rev := t.StateNote.Rev()
	n := 0
	for i := len(runs) - 1; i >= 0; i-- {
		r := &runs[i]
		if r.RefID != t.ID {
			continue
		}
		if r.MachineID != t.RunMachineID || r.SessionID != t.RunSessionID || r.Manual || r.Retried || r.Briefing || r.DeliveryUnknown ||
			r.ID == "" || r.Due.IsZero() || !r.Due.Before(due) {
			return ""
		}
		if n == 0 {
			last, missing = r.ID, r.ToolRecovery.ChecksMissing
		}
		due = r.Due
		n++
		switch {
		case missing:
			if r.Phase != assistantwire.ScheduleFailed || !r.ToolRecovery.ChecksMissing || r.QuestionChecks == (checkBatch{}) || r.StateClaim.Saved != 0 || r.Conversation != "resumed" {
				return ""
			}
			if n == 2 {
				if replacementPending(t, runs[:i]) {
					return ""
				}
				return last
			}
		case r.Phase != assistantwire.ScheduleSucceeded || !r.StateClaim.Bound || rev == 0 || t.StateNote.Text == "":
			return ""
		case r.StateClaim.Saved == 0:
			if sawSave || !r.ToolRecovery.ShellOnly || r.Quiet || r.StateClaim.Base != rev || r.Conversation != "resumed" {
				return ""
			}
		default:
			if n <= minDryTurns || r.StateClaim.Saved != rev || r.StateClaim.Base >= rev {
				return ""
			}
			if sawSave {
				return last
			}
			sawSave = true
			rev = r.StateClaim.Base
		}
	}
	return ""
}

// A successor must confirm a check before another pair of missing
// reports can replace it. Quiet intervening work is not confirmation.
func replacementPending(t Task, runs []ScheduleRun) bool {
	for i := len(runs) - 1; i >= 0; i-- {
		r := &runs[i]
		if r.RefID != t.ID {
			continue
		}
		if r.MachineID != t.RunMachineID || r.SessionID != t.RunSessionID || r.Phase == assistantwire.ScheduleSucceeded && r.QuestionChecks != (checkBatch{}) {
			break
		}
		if r.ToolRecovery.Replaced {
			return true
		}
	}
	return false
}

// Use the next regular dispatch, after its ordinary busy check. A later
// interactive message or pending owner input vetoes the replacement.
func (c *Component) replaceStalledConversation(ctx context.Context, t Task, run ScheduleRun) bool {
	if run.Manual || run.Retried || run.transientAttempt != 0 || run.Briefing || t.StartGrant != nil || t.TodoID != "" || t.WorkoutID != "" || !t.CanCheckQuestions(t.RunMachineID, t.RunSessionID) {
		return false
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	var last string
	if i := sc.IndexLocked(t.ID); i >= 0 && sc.Tasks[i].CanCheckQuestions(t.RunMachineID, t.RunSessionID) && sc.Tasks[i].StateNote.Rev() == t.StateNote.Rev() {
		last = stalledToolRun(t, sc.Runs, run.Due)
	}
	sc.Mu.Unlock()
	if last == "" || !c.host.TaskOwnOrigin(ctx, t) {
		return false
	}
	items, ok := c.host.LastTurnItems(ctx, t.RunMachineID, t.RunSessionID)
	if !ok || runInput(items) != last {
		return false
	}
	s, ok := c.host.Session(ctx, t.RunMachineID, t.RunSessionID)
	return ok && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) && !logicalrow.HasPendingInput(&s) && closedRun(s, items)
}
