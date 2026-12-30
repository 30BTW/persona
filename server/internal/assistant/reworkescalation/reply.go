package reworkescalation

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const retryPrefix = "rework:"

// RetryKey keeps acceptance fingerprints out of the rework path. An expired
// retry must still reach validation even when the caller also supplied a note.
func RetryKey(verdict, key string) string {
	key = strings.TrimSpace(key)
	if verdict == "rework" && strings.HasPrefix(key, retryPrefix) {
		return key
	}
	return ""
}

func DeliveryKey(attempt string) string { return retryPrefix + attempt }

func StaleRetry(lang i18n.Lang, retry string, cause error) error {
	if retry == "" {
		return cause
	}
	return fmt.Errorf("%s: %w", i18n.T(lang, "assistant-tasks.rework_delivery_stale", nil), cause)
}

// DeliveryError distinguishes a refused send from a missing receipt after recording a round.
func DeliveryError(lang i18n.Lang, round int, err error, unknown bool, retryKey string) error {
	args := i18n.Args{"round": round, "reason": err.Error()}
	if unknown {
		return errors.New(i18n.T(lang, "assistant-tasks.rework_delivery_unknown", args))
	}
	if retryKey != "" {
		args["key"] = DeliveryKey(retryKey)
		return errors.New(i18n.T(lang, "assistant-tasks.rework_delivery_retry", args))
	}
	return errors.New(i18n.T(lang, "assistant-tasks.rework_delivery_failed", args))
}

// ReviewAgainNote ends every rework reply: the supervisor is told where its next look comes from. It is moved out of
// the assistant root package so the root's OnlyShrinks line budget stays neutral while the ladder wiring lands.
// i18n-ignore: Preserve the supervision message label in the model-facing reply contract.
const ReviewAgainNote = "When the agent stops again you get a 督办 message to review it again."

// SentNote describes the escalation action in the rework tool receipt so TopOwner handoffs are preserved
// authoritatively in the transcript rather than disguised as an internal model switch (R9-03).
func SentNote(action string) string {
	if action == TopOwner {
		return "handed to the owner (waits for the user)"
	}
	return "started on the next model candidate"
}

// Reply renders the supervisor's tool result after a rework round was delivered (or escalated). It is a pure move of
// the root's former inline formatting so the exact words stay stable.
func Reply(round, cap, maxTotal int, sent, kind string, stalled int, modelLed bool) string {
	if modelLed {
		roiNote := ""
		if round >= cap {
			roiNote = fmt.Sprintf(" Note: this task is now on rework round %d/%d; evaluate ROI before requesting another rework.", round, maxTotal)
		}
		return fmt.Sprintf("Rework round %d of %d is %s. ", round, maxTotal, sent) + ReviewAgainNote + roiNote
	}
	if IsStalledKind(kind) && round == stalled {
		return fmt.Sprintf("Rework round %d of %d is %s. ", round, cap, sent) + ReviewAgainNote
	}
	if kind != "" {
		return fmt.Sprintf("Rework round %d of %d (%s; stalled/low-ROI %d of %d) is %s. ", round,
			maxTotal, kind, stalled, cap, sent) + ReviewAgainNote
	}
	return fmt.Sprintf("Rework round %d of %d (stalled/low-ROI %d of %d) is %s. ", round,
		maxTotal, stalled, cap, sent) + ReviewAgainNote
}

// IsStalledKind mirrors taskapp.IsStalledReworkKind without importing the root-facing task package: external input
// and substantive new requirements do not count as stalled churn.
func IsStalledKind(kind string) bool {
	return kind != "external_input" && kind != "substantive_new"
}

// ManualReply selects the receipt for the caller who recorded the review.
func ManualReply(leader bool) func(int, int, int, string, string, int, bool) string {
	if leader {
		return LeaderReply
	}
	return Reply
}

// LeaderReply renders the task-leader agent's tool result after sending a worker rework. Moved from the root
// task_leader.go to keep the root OnlyShrinks line budget neutral.
func LeaderReply(round, cap, maxTotal int, sent, kind string, stalled int, modelLed bool) string {
	if modelLed && round > cap {
		return fmt.Sprintf("Rework round %d of %d: %s. Its next stop comes back to you as a supervision message.", round, maxTotal, sent)
	}
	if IsStalledKind(kind) && round == stalled {
		return fmt.Sprintf("Rework round %d of %d: %s. Its next stop comes back to you as a supervision message.", round, cap, sent)
	}
	if kind != "" {
		return fmt.Sprintf("Rework round %d of %d (%s; stalled/low-ROI %d of %d): %s. Its next stop comes back to you as a supervision message.",
			round, maxTotal, kind, stalled, cap, sent)
	}
	return fmt.Sprintf("Rework round %d of %d (stalled/low-ROI %d of %d): %s. Its next stop comes back to you as a supervision message.",
		round, maxTotal, stalled, cap, sent)
}

// ReworkReceipt reports delivery separately from review accounting. Only
// the latest open, definitively unsent review can offer a retry.
func ReworkReceipt(lang i18n.Lang, round int, d assistantwire.ManualRework, retry, warningOnly bool) string {
	if d.State == "" || warningOnly && d.State != assistantwire.ReworkUnknown {
		return ""
	}
	args := i18n.Args{"round": round}
	if warningOnly {
		return " " + i18n.T(lang, "assistant-tasks.rework_delivery_warning", args)
	}
	receipt := fmt.Sprintf("rework_delivery: %s (round %d)", d.State, round)
	if d.State == assistantwire.ReworkUnknown {
		receipt += " " + i18n.T(lang, "assistant-tasks.rework_delivery_warning", args)
	}
	if d.Session != "" {
		receipt += fmt.Sprintf(" %s/%s", d.Machine, d.Session)
	}
	if d.Reason != "" {
		receipt += fmt.Sprintf(" %q", d.Reason)
	}
	if retry && d.State == assistantwire.ReworkNotSent {
		receipt += " delivery_review_key=" + DeliveryKey(d.Attempt)
	}
	return receipt + "\n"
}
