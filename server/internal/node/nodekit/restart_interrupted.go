package nodekit

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// RestartBoundary returns the latest restart timestamp that could have taken a terminal pane down:
// the later of hostBoot (OS boot time) and hostStart (the pane's terminal-host start time, e.g. herdr's socket
// bind time). When neither host signal is available (for example in unit tests that only set nodeBoot, or on a
// platform/host without a start timestamp), it falls back to nodeBoot.
func RestartBoundary(nodeBoot, hostBoot, hostStart time.Time) time.Time {
	switch {
	case !hostBoot.IsZero() && !hostStart.IsZero():
		if hostStart.After(hostBoot) {
			return hostStart
		}
		return hostBoot
	case !hostStart.IsZero():
		return hostStart
	case !hostBoot.IsZero():
		return hostBoot
	default:
		return nodeBoot
	}
}

// ExplicitStopExemptsRestart reports whether cause is a deliberate, non-restart stop (task completion, normal
// exit, idle cleanup, user stop, or supervision timeout) that must never be reclassified as StatusInterrupted
// or overwritten with StopRestart.
func ExplicitStopExemptsRestart(cause proto.StopCause) bool {
	switch cause {
	case proto.StopTaskCompleted, proto.StopExit, proto.StopIdle, proto.StopUser, proto.StopTimeout:
		return true
	}
	return false
}

// LastSeen is when an Agent that started at startedAt, and was last seen running at ranAt (Unix seconds, 0 for never),
// is last known to have run.
func LastSeen(startedAt time.Time, ranAt int64) time.Time {
	if ran := time.Unix(ranAt, 0); ran.After(startedAt) && ranAt > 0 {
		return ran
	}
	return startedAt
}

// RanUntilRestart reports whether an Agent last seen running at ranAt (Unix seconds) was still alive within
// window of boundary.
func RanUntilRestart(ranAt int64, boundary time.Time, window time.Duration) bool {
	if ranAt <= 0 || boundary.IsZero() {
		return false
	}
	at := time.Unix(ranAt, 0)
	return !at.After(boundary) && boundary.Sub(at) <= window
}

// ClassifyRestartInterruption decides whether an offline session with a recorded pane was cut off by a real
// machine or terminal-host restart rather than a personad-only hot restart or an earlier clean stop.
//
// Candidate restart boundaries are hostBoot (OS boot) and hostStart (terminal host start); nodeBoot is used
// only when neither host boundary is available. Checking both hostBoot and hostStart ensures a session killed
// by an OS reboot remains classified as interrupted even if the terminal host (e.g. herdr) starts much later,
// while a personad-only update never produces a false positive.
//
// When ranAt is known (> 0), the session is interrupted only if it started before and was still running within
// window of a candidate restart boundary; this prevents long-finished sessions and stale historical StopRestart
// records written during earlier hot restarts from showing as errors.
func ClassifyRestartInterruption(startedAt time.Time, ranAt int64, cause proto.StopCause, stopCauseAt int64, nodeBoot, hostBoot, hostStart time.Time, window time.Duration) (interrupted, recordRestart bool, matched time.Time) {
	if startedAt.IsZero() || ExplicitStopExemptsRestart(cause) {
		return false, false, time.Time{}
	}
	var candidates [2]time.Time
	n := 0
	if !hostBoot.IsZero() {
		candidates[n] = hostBoot
		n++
	}
	if !hostStart.IsZero() {
		candidates[n] = hostStart
		n++
	}
	if n == 0 && !nodeBoot.IsZero() {
		candidates[0] = nodeBoot
		n = 1
	}
	if n == 0 {
		return false, false, time.Time{}
	}
	if ranAt > 0 {
		for _, b := range candidates[:n] {
			if startedAt.Before(b) && RanUntilRestart(ranAt, b, window) {
				if matched.IsZero() || b.After(matched) {
					matched = b
				}
			}
		}
		if matched.IsZero() {
			return false, false, time.Time{}
		}
		return true, cause == proto.StopUnknown, matched
	}
	latest := RestartBoundary(nodeBoot, hostBoot, hostStart)
	if !startedAt.Before(latest) {
		return false, false, time.Time{}
	}
	if cause == proto.StopRestart && stopCauseAt > 0 {
		at := time.Unix(0, stopCauseAt)
		for _, b := range candidates[:n] {
			if startedAt.Before(b) && !at.Before(b) {
				if matched.IsZero() || b.After(matched) {
					matched = b
				}
			}
		}
		if matched.IsZero() {
			return false, false, time.Time{}
		}
		return true, false, matched
	}
	return true, false, latest
}

// CanDetachReclaimedHerdrPane reports whether a verified post-close Herdr terminal reclaim may clear the
// session's saved Pane binding while preserving stop provenance and avoiding detachment of an unrelated
// pre-restart interruption.
//
// Detachment is allowed when:
//   - the pane was started or confirmed during this node run (startedAt > nodeBoot or paneRun == nodeBoot), OR
//   - the session belongs to the current uninterrupted host/herdr epoch (startedAt >= boundary or ranAt >= boundary),
//     allowing finished terminals to be cleanly detached even across personad hot restarts.
//
// Stop provenance (StopCause and StopCauseAt) is preserved untouched by the caller.
func CanDetachReclaimedHerdrPane(startedAt time.Time, ranAt int64, paneRun *time.Time, cause proto.StopCause, stopCauseAt int64, nodeBoot, boundary time.Time) bool {
	if nodeBoot.IsZero() {
		return false
	}
	thisRun := startedAt.After(nodeBoot) || (paneRun != nil && paneRun.Equal(nodeBoot))
	sameHostEpoch := !boundary.IsZero() &&
		((!startedAt.IsZero() && !startedAt.Before(boundary)) ||
			(ranAt > 0 && !time.Unix(ranAt, 0).Before(boundary)))
	if !thisRun && !sameHostEpoch {
		return false
	}
	if cause == proto.StopUnknown {
		return true
	}
	if !ExplicitStopExemptsRestart(cause) && !(cause == proto.StopRestart && sameHostEpoch) {
		return false
	}
	if stopCauseAt <= 0 {
		return false
	}
	if thisRun && stopCauseAt > nodeBoot.UnixNano() {
		return true
	}
	return sameHostEpoch && !time.Unix(0, stopCauseAt).Before(boundary)
}
