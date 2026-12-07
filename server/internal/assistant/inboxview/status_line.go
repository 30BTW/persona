package inboxview

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	statusDetailMaxRunes = 80
	statusLeaderMaxRunes = 32
	statusLineMaxRunes   = 120
)

// FormatTaskStatusLine renders a concise single-line localized task progress summary.
// On non-terminal tasks it prefers Task Workspace rolling progress; when unavailable (Pure Core
// or no rolling progress row) or when the Core Task is terminal, it degrades to Core Task phase,
// wait, and idle state.
func FormatTaskStatusLine(
	lang i18n.Lang,
	task assistantwire.TaskSummary,
	ws db.TaskWorkspaceProgressRow,
	leaderName string,
) string {
	terminal := isTerminalTaskPhase(task.Phase)
	var status string
	if !terminal {
		if state := assistantwire.TaskProgressState(strings.TrimSpace(ws.ProgressState)); state.Valid() {
			status = formatWorkspaceStatus(lang, state, ws.ProgressSummary, ws.ProgressOn)
		}
	}
	if status == "" {
		status = formatCoreTaskStatus(lang, task)
	}
	if status == "" {
		return ""
	}
	if !terminal {
		if leader := textfmt.OneLine(leaderName); leader != "" {
			status = i18n.T(lang, "assistant-inbox.task_status_with_leader", i18n.Args{
				"leader": i18n.Verbatim(textfmt.Clip(leader, statusLeaderMaxRunes)),
				"status": i18n.Verbatim(status),
			})
		}
	}
	return textfmt.Clip(textfmt.OneLine(status), statusLineMaxRunes)
}

func isTerminalTaskPhase(phase assistantwire.CoreTaskPhase) bool {
	return phase == assistantwire.CoreTaskPhaseDone || phase == assistantwire.CoreTaskPhaseCancelled
}

func formatWorkspaceStatus(lang i18n.Lang, state assistantwire.TaskProgressState, summary, on string) string {
	label := progressStateLabel(lang, state)
	detail := textfmt.OneLine(summary)
	if detail == "" {
		detail = textfmt.OneLine(on)
	}
	if detail == "" {
		return label
	}
	return i18n.T(lang, "assistant-inbox.task_status_detail", i18n.Args{
		"state":  label,
		"detail": i18n.Verbatim(textfmt.Clip(detail, statusDetailMaxRunes)),
	})
}

func formatCoreTaskStatus(lang i18n.Lang, task assistantwire.TaskSummary) string {
	switch task.Phase {
	case assistantwire.CoreTaskPhaseDone:
		return i18n.T(lang, "assistant-inbox.task_phase_done")
	case assistantwire.CoreTaskPhaseCancelled:
		return i18n.T(lang, "assistant-inbox.task_phase_cancelled")
	case assistantwire.CoreTaskPhaseWorking:
		return i18n.T(lang, "assistant-inbox.task_phase_working")
	case assistantwire.CoreTaskPhasePendingReview:
		return i18n.T(lang, "assistant-inbox.task_phase_pending_review")
	case assistantwire.CoreTaskPhaseNeedsYou:
		label := i18n.T(lang, "assistant-inbox.task_phase_needs_you")
		return withWaitDetail(lang, label, task.Wait)
	case assistantwire.CoreTaskPhaseWaiting:
		label := i18n.T(lang, "assistant-inbox.task_phase_waiting")
		if task.Wait != nil && task.Wait.Kind.Valid() {
			label = waitKindLabel(lang, task.Wait.Kind)
		}
		return withWaitDetail(lang, label, task.Wait)
	case assistantwire.CoreTaskPhaseIdle:
		if task.Idle != nil && task.Idle.Reason.Valid() {
			return idleReasonLabel(lang, task.Idle.Reason)
		}
		return i18n.T(lang, "assistant-inbox.task_phase_idle")
	default:
		return ""
	}
}

func withWaitDetail(lang i18n.Lang, label string, wait *assistantwire.CoreTaskWait) string {
	if wait == nil {
		return label
	}
	detail := textfmt.OneLine(string(wait.Reason))
	if detail == "" {
		return label
	}
	return i18n.T(lang, "assistant-inbox.task_status_detail", i18n.Args{
		"state":  label,
		"detail": i18n.Verbatim(textfmt.Clip(detail, statusDetailMaxRunes)),
	})
}

func progressStateLabel(lang i18n.Lang, state assistantwire.TaskProgressState) string {
	switch state {
	case assistantwire.TaskProgressWorking:
		return i18n.T(lang, "assistant-inbox.task_progress_working")
	case assistantwire.TaskProgressWaitingOnYou:
		return i18n.T(lang, "assistant-inbox.task_progress_waiting_on_you")
	case assistantwire.TaskProgressDoneForReview:
		return i18n.T(lang, "assistant-inbox.task_progress_done_for_review")
	case assistantwire.TaskProgressStuck:
		return i18n.T(lang, "assistant-inbox.task_progress_stuck")
	default:
		return ""
	}
}

func idleReasonLabel(lang i18n.Lang, reason assistantwire.CoreTaskIdleReason) string {
	switch reason {
	case assistantwire.CoreTaskIdleReasonNotStarted:
		return i18n.T(lang, "assistant-inbox.task_idle_not_started")
	case assistantwire.CoreTaskIdleReasonQueued:
		return i18n.T(lang, "assistant-inbox.task_idle_queued")
	case assistantwire.CoreTaskIdleReasonStartFailed:
		return i18n.T(lang, "assistant-inbox.task_idle_start_failed")
	case assistantwire.CoreTaskIdleReasonFinished:
		return i18n.T(lang, "assistant-inbox.task_idle_finished")
	case assistantwire.CoreTaskIdleReasonStopped:
		return i18n.T(lang, "assistant-inbox.task_idle_stopped")
	case assistantwire.CoreTaskIdleReasonComputerOffline:
		return i18n.T(lang, "assistant-inbox.task_idle_computer_offline")
	default:
		return i18n.T(lang, "assistant-inbox.task_phase_idle")
	}
}

func waitKindLabel(lang i18n.Lang, kind assistantwire.TaskWaitKind) string {
	switch kind {
	case assistantwire.TaskWaitKindUser:
		return i18n.T(lang, "assistant-inbox.task_wait_user")
	case assistantwire.TaskWaitKindExternal:
		return i18n.T(lang, "assistant-inbox.task_wait_external")
	case assistantwire.TaskWaitKindDependency:
		return i18n.T(lang, "assistant-inbox.task_wait_dependency")
	case assistantwire.TaskWaitKindDate:
		return i18n.T(lang, "assistant-inbox.task_wait_date")
	case assistantwire.TaskWaitKindAgent:
		return i18n.T(lang, "assistant-inbox.task_wait_agent")
	case assistantwire.TaskWaitKindUsageLimit:
		return i18n.T(lang, "assistant-inbox.task_wait_usage_limit")
	case assistantwire.TaskWaitKindParked:
		return i18n.T(lang, "assistant-inbox.task_wait_parked")
	default:
		return i18n.T(lang, "assistant-inbox.task_phase_waiting")
	}
}
