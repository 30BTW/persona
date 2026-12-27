package wa

import (
	"context"
	"time"
)

const agentUnconfirmedAnswer = "还无法确认这条请求的执行结果。请核对原任务的进展，避免重复执行。"

// Zero is absent. A heartbeat may refresh an ID without erasing its launch.
type taskOrigin uint8

const (
	taskObserved taskOrigin = iota + 1
	taskLaunched
)

func hasLaunchedTask(tasks map[string]taskOrigin) bool {
	for _, origin := range tasks {
		if origin == taskLaunched {
			return true
		}
	}
	return false
}

// A weak match, a quote or a repeated ID cannot own a long receipt wait.
// The caller has already excluded a later user turn and a session error.
func exactBackgroundInput(items []hubTurnItem, clientID string) bool {
	if clientID == "" {
		return false
	}
	seen := false
	for i := range items {
		it := &items[i]
		if seen && isSweepUserPrompt(*it) && it.Kind != "image" {
			return false
		}
		if isSweepUserPrompt(*it) && it.ClientMsgID == clientID {
			if seen || it.Kind != "text" || it.ID == "" || it.Seq <= 0 || it.Wake || it.Withdrawn || it.IsError {
				return false
			}
			seen = true
		}
		if seen && (it.Kind == "error" || it.Role == "assistant" && it.IsError) {
			return false
		}
	}
	return seen
}

// A daemon with a usable answer retains the five-minute limit. With no
// answer, don't convert our own unfinished job into an empty result. The
// receipt deadline is absolute, even across restarts and repeated heartbeats.
func (a *agentRunner) waitBackground(ctx context.Context, r *AgentRun, observed sweepReplySnapshot, tr sweepTurnResult, items []hubTurnItem, now time.Time) bool {
	exact := tr.anchored && tr.namedLaunch && tr.answer == "" && exactBackgroundInput(items, r.ClientMsgID)
	a.mu.Lock()
	if !a.runActiveLocked(r) || r.State != observed.state || r.Replies != observed.replies {
		a.mu.Unlock()
		return true
	}
	prevBGWait := r.BackgroundWaitSince
	prevEmptySince := r.EmptySince
	prevFallbackBody := r.PendingFallbackBody
	prevFallbackErr := r.PendingFallbackError
	first := r.BackgroundWaitSince == nil
	if first {
		t := now.UTC()
		r.BackgroundWaitSince = &t
	}
	waited := now.Sub(*r.BackgroundWaitSince)
	track := exact && r.State == "running" && r.MatchedPrefix != "" &&
		!r.StartedAt.IsZero() && r.Replies == 0 && !r.DeliveryPending && r.PendingFallbackBody == "" &&
		len(r.PendingChunkIDs) == 0 && !a.supersededByNewerRunLocked(r)
	changed := first
	if track && r.EmptySince != nil {
		r.EmptySince = nil
		changed = true
	}
	age := now.Sub(r.StartedAt)
	expired := track && age >= agentReceiptWindow
	if expired {
		r.PendingFallbackBody, r.PendingFallbackError = agentUnconfirmedAnswer, "background result unconfirmed"
		changed = true
	}
	notify := track && !r.Working && age >= agentBusyFeedbackAfter
	a.mu.Unlock()
	if changed && a.saveChecked() != nil {
		a.mu.Lock()
		if a.runActiveLocked(r) {
			r.BackgroundWaitSince = prevBGWait
			r.EmptySince = prevEmptySince
			r.PendingFallbackBody = prevFallbackBody
			r.PendingFallbackError = prevFallbackErr
		}
		a.mu.Unlock()
		return true
	}
	if expired {
		a.postPendingFallback(ctx, r, now)
	} else if notify {
		a.working(ctx, r, now, true)
	}
	return track || first || waited < agentBackgroundWaitGrace
}
