package reworkescalation

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type qualityReworkCountKey struct{}

// WithQualityReworkCount carries the current cycle's quality-failure round count to
// the receipt renderer. The ladder owns its own de-duplicated ids; this count only
// feeds the supervisor's design-review reminder.
func WithQualityReworkCount(ctx context.Context, count int) context.Context {
	return context.WithValue(ctx, qualityReworkCountKey{}, count)
}

// QualityReworkCountFromContext reads the count attached by ReworkEscalate.
func QualityReworkCountFromContext(ctx context.Context) int {
	n, _ := ctx.Value(qualityReworkCountKey{}).(int)
	return n
}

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

// DeliveryError distinguishes a refused send from a missing receipt after recording a round. The round is already
// accounted for, so the same quality reminder the delivered receipt carries is appended from the context count; the
// retry key is unchanged.
func DeliveryError(ctx context.Context, lang i18n.Lang, round int, err error, unknown bool, retryKey string) error {
	args := i18n.Args{"round": round, "reason": err.Error()}
	var text string
	if unknown {
		text = i18n.T(lang, "assistant-tasks.rework_delivery_unknown", args)
	} else if retryKey != "" {
		args["key"] = DeliveryKey(retryKey)
		text = i18n.T(lang, "assistant-tasks.rework_delivery_retry", args)
	} else {
		text = i18n.T(lang, "assistant-tasks.rework_delivery_failed", args)
	}
	if reminder := QualityReminder(QualityReworkCountFromContext(ctx)); reminder != "" {
		text += reminder
	}
	return errors.New(text)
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

// DesignReviewNote is appended once the current acceptance cycle has two or more
// quality-attributed reworks (this one included). It nudges the supervisor to revisit
// the overall design instead of assigning another single-point fix; it never blocks.
func DesignReviewNote(qualityCount int) string {
	if qualityCount < 2 {
		return ""
	}
	return fmt.Sprintf(" Quality review note: this is quality failure %d in this acceptance cycle; re-check the overall design and look for the same class of issue before requesting another single-point fix.", qualityCount)
}

// QualityReminder returns the design-review nudge only at two or more quality rounds.
func QualityReminder(qualityCount int) string {
	return DesignReviewNote(qualityCount)
}

// Reply renders the supervisor's tool result after a rework round was delivered (or escalated). It is a pure move of
// the root's former inline formatting so the exact words stay stable.
func Reply(round, cap, maxTotal int, sent, kind string, stalled int, modelLed bool, qualityCount int) string {
	reminder := QualityReminder(qualityCount)
	if modelLed {
		roiNote := ""
		if round >= cap {
			roiNote = fmt.Sprintf(" Note: this task is now on rework round %d/%d; evaluate ROI before requesting another rework.", round, maxTotal)
		}
		return fmt.Sprintf("Rework round %d of %d is %s. ", round, maxTotal, sent) + ReviewAgainNote + roiNote + reminder
	}
	if IsStalledKind(kind) && round == stalled {
		return fmt.Sprintf("Rework round %d of %d is %s. ", round, cap, sent) + ReviewAgainNote + reminder
	}
	if kind != "" {
		return fmt.Sprintf("Rework round %d of %d (%s; stalled/low-ROI %d of %d) is %s. ", round,
			maxTotal, kind, stalled, cap, sent) + ReviewAgainNote + reminder
	}
	return fmt.Sprintf("Rework round %d of %d (stalled/low-ROI %d of %d) is %s. ", round,
		maxTotal, stalled, cap, sent) + ReviewAgainNote + reminder
}

// IsStalledKind mirrors taskapp.IsStalledReworkKind without importing the root-facing task package: external input
// and substantive new requirements do not count as stalled churn.
func IsStalledKind(kind string) bool {
	return kind != "external_input" && kind != "substantive_new"
}

// ManualReply selects the receipt for the caller who recorded the review.
func ManualReply(leader bool) func(int, int, int, string, string, int, bool, int) string {
	if leader {
		return LeaderReply
	}
	return Reply
}

// LeaderReply renders the task-leader agent's tool result after sending a worker rework. Moved from the root
// task_leader.go to keep the root OnlyShrinks line budget neutral.
func LeaderReply(round, cap, maxTotal int, sent, kind string, stalled int, modelLed bool, qualityCount int) string {
	reminder := QualityReminder(qualityCount)
	if modelLed && round > cap {
		return fmt.Sprintf("Rework round %d of %d: %s. Its next stop comes back to you as a supervision message.", round, maxTotal, sent) + reminder
	}
	if IsStalledKind(kind) && round == stalled {
		return fmt.Sprintf("Rework round %d of %d: %s. Its next stop comes back to you as a supervision message.", round, cap, sent) + reminder
	}
	if kind != "" {
		return fmt.Sprintf("Rework round %d of %d (%s; stalled/low-ROI %d of %d): %s. Its next stop comes back to you as a supervision message.",
			round, maxTotal, kind, stalled, cap, sent) + reminder
	}
	return fmt.Sprintf("Rework round %d of %d (stalled/low-ROI %d of %d): %s. Its next stop comes back to you as a supervision message.",
		round, maxTotal, stalled, cap, sent) + reminder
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
