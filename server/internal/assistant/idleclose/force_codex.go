package idleclose

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// ForceCancellableCodexQuestion reports whether ix is a native async Codex question (cxq_ / request_user_input_async)
// that force-archive may cancel or withdraw without answering or approving anything. Ordinary questions (including
// AskUserQuestion and synchronous request_user_input overlays), terminal-only desktop questions, and non-skippable open
// questions without delivery blockage stay refused.
func ForceCancellableCodexQuestion(ix proto.Interaction) bool {
	if !ix.IsNativeCodexQuestion() || !strings.HasPrefix(ix.ID, "cxq_") || ix.TerminalOnly {
		return false
	}
	if ix.CanCancel || ix.QuestionSourceUnavailable {
		return true
	}
	switch ix.AnswerState.Code() {
	case screen.InputDraft, screen.DialogOpen, proto.AnswerUnconfirmed, proto.CodexAnswerGone:
		return true
	case proto.AnswerQueued:
		switch ix.AnswerWaitReason {
		case "draft", "native_unavailable", "transcript_unavailable":
			return true
		}
	}
	return false
}

// CollectForceTargets classifies pending interactions for (machineID, sid) during force-archive precheck.
// Confirmations (permission, plan, screen) and force-cancellable native Codex questions are collected into ixIDs;
// hasCodexQuestion reports whether at least one force-cancellable native Codex question was captured. Any other
// pending interaction (such as an ordinary question waiting for a user reply) sets hasBlockingQuestion.
func CollectForceTargets(pending []proto.Interaction, machineID, sid string) (ixIDs []string, hasCodexQuestion, hasBlockingQuestion bool) {
	for _, ix := range pending {
		if ix.MachineID != machineID || ix.SessionID != sid {
			continue
		}
		switch ix.Kind {
		case proto.IxPermission, proto.IxPlan, proto.IxScreen:
			if ix.ID != "" {
				ixIDs = append(ixIDs, ix.ID)
			}
		case proto.IxQuestion:
			if !ForceCancellableCodexQuestion(ix) {
				return nil, false, true
			}
			hasCodexQuestion = true
			ixIDs = append(ixIDs, ix.ID)
		default:
			return nil, false, true
		}
	}
	return ixIDs, hasCodexQuestion, false
}

// CancelResolutionFor returns the non-approving cancellation resolution for one captured force-archive interaction.
// It never sets Allow=true, Approve=true, Always, Mode, Answers, Option, or Keys.
func CancelResolutionFor(ix proto.Interaction) (proto.Resolution, bool) {
	if r, ok := CancelResolution(ix.Kind); ok {
		return r, true
	}
	if ForceCancellableCodexQuestion(ix) {
		if ix.CanCancel {
			return proto.Resolution{Cancel: true}, true
		}
		return proto.Resolution{Dismiss: true}, true
	}
	return proto.Resolution{}, false
}

// ForceArchiveRefusalKey returns the hub-agent_archives.* i18n suffix when row does not qualify for force archive.
// An idle session gets force_not_blocked rather than a busy-state refusal.
func ForceArchiveRefusalKey(row proto.Session) string {
	if !archiveread.CloseBusy(row) {
		return "force_not_blocked"
	}
	return archiveread.BusyRefusalKey(row, true)
}

// EvaluateForceArchivePrecheck decides whether force-archive may proceed on target row and live node snapshot raw
// given pending interactions. On refusal it returns nil IDs and the hub-agent_archives.* i18n key suffix.
func EvaluateForceArchivePrecheck(row, raw proto.Session, listed bool, sid string, pending []proto.Interaction) (ixIDs []string, refusalKey string) {
	ixIDs, hasCodexQuestion, hasBlockingQuestion := CollectForceTargets(pending, row.MachineID, sid)
	codexQuestionPath := hasCodexQuestion && !hasBlockingQuestion

	rowSafe := archiveread.ConfirmationArchiveSafe(row) || codexQuestionPath && archiveread.CodexQuestionArchiveSafe(row)
	if !rowSafe {
		return nil, ForceArchiveRefusalKey(row)
	}
	if !listed {
		return nil, "force_unverified"
	}
	rawSafe := archiveread.ConfirmationArchiveSafe(raw) || codexQuestionPath && archiveread.CodexQuestionArchiveSafe(raw)
	if !rawSafe {
		// The decorated target is blocked even if the raw row no longer is.
		// Do not suggest plain archive from that less restrictive snapshot.
		if archiveread.ArchiveBusy(raw) {
			return nil, archiveread.BusyRefusalKey(raw, false)
		}
		return nil, "force_unverified"
	}
	if hasBlockingQuestion {
		return nil, "force_question"
	}
	if len(ixIDs) == 0 && IsAntigravityDesktop(row, raw, sid) {
		return nil, "force_unverified"
	}
	return ixIDs, ""
}
