package parkwatch

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/db"
)

// WatchCanRenew reports whether a successful read-only watch can carry the same wait into another round.
func WatchCanRenew(cfg watchstall.Settings, watch, next *db.ParkWatchCondition, observation *db.ParkWatchObservation,
	stopped bool, at, until, now time.Time) bool {
	if stopped || watch == nil || next == nil || watch.Risk != "low" || next.Risk != "low" ||
		watch.Machine != next.Machine || watch.Command != next.Command || observation == nil ||
		observation.CheckedAt.IsZero() || observation.Failure != nil || observation.FailureTerminal {
		return false
	}
	_, stallAfter := watchstall.Bounds(cfg, *watch)
	if !watchstall.GuardOn(cfg) || stallAfter == 0 {
		// Each round starts with a fresh observation. Require a change within that round
		// to reset the repeated-reading budget when there is no unchanged-reading bound.
		if watch.Trigger == "changed" {
			return observation.Hit || !observation.HitAt.IsZero()
		}
		hash := observation.Result.OutputHash
		return hash != "" && observation.Baseline != "" && hash != observation.Baseline
	}
	// At a deadline, judge the round through its deadline. Evaluate without the wake cutoff because this is
	// an admission decision. The maximum wait still wakes the supervisor even when the probe is healthy.
	if !until.IsZero() && until.Before(now) {
		now = until
	}
	stall, ok := watchstall.Evaluate(cfg, at, time.Time{}, *watch, observation, now)
	return !ok || stall.Cause != watchstall.CauseUnchanged
}

// HealthText renders the owner-facing snapshot health line of a parked task. The wording matches the assistant's
// Chinese snapshot style; untilText is the caller-formatted local deadline.
func HealthText(waitingOn, untilText, reason string, coveredBy bool) string {
	if coveredBy {
		return "由另一个在跑的任务承接，等它结束后回看" // i18n-ignore: the snapshot is the assistant's prompt
	}
	label := map[string]string{
		"owner_priority": "等用户定优先级", "someone_else": "等别人", "external_event": "等外部的事", // i18n-ignore: the snapshot is the assistant's prompt
		"date": "等到时间", "todo_handoff": "等另一条待办回传结果", // i18n-ignore: the snapshot is the assistant's prompt
	}[waitingOn]
	return fmt.Sprintf("已搁置到 %s（%s）：%s", untilText, label, reason) // i18n-ignore: the snapshot is the assistant's prompt
}
