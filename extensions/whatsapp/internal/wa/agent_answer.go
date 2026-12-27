package wa

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Keep the read budget separate from the send budget. A temporary transcript
// error must not exhaust reply retries or lose a pending answer.
type answerReadRetry struct {
	ItemID   string    `json:"item_id"`
	Attempts int       `json:"attempts"`
	Next     time.Time `json:"next"`
}

func (it *hubTurnItem) finalText() bool {
	return it.Role == "assistant" && it.Kind == "text" && !it.Narration && !it.Quiet &&
		!it.Withdrawn && !it.IsError && strings.TrimSpace(it.Text) != ""
}

// Only a standalone marker counts. A discussion of the message is legitimate text.
func nativeFailureText(text string) bool {
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(text), "⚠"), "\ufe0f"))
	return strings.EqualFold(strings.TrimSuffix(text, "."), "Agent execution terminated due to error")
}

// Progress after a background wake must not expose an earlier, stale answer.
func (tr *sweepTurnResult) selectAnswer(turn []hubTurnItem) {
	for i := len(turn) - 1; i >= 0; i-- {
		it := &turn[i]
		if it.Role != "assistant" || it.Kind != "text" || strings.TrimSpace(it.Text) == "" {
			continue
		}
		// A later user turn bounds this turn. Its explicit error is an outcome
		// of the original request, not missing text to merge into a follow-up.
		if tr.anchored && tr.hasNextUserTurn && !it.Narration && !it.Quiet && !it.Withdrawn &&
			it.FullSize == 0 && (it.Stored == nil || it.Stored.Complete) &&
			(it.IsError || nativeFailureText(it.Text)) {
			tr.closedFailure = true
		}
		if it.finalText() {
			tr.answer, tr.answerItem = it.Text, it
		}
		return
	}
}

// Remember the notice before posting. Even if the failure scrolls out of
// history while a lost response is retried, a successor cannot claim it.
func (a *agentRunner) postClosedFailure(ctx context.Context, r *AgentRun, observed sweepReplySnapshot, now time.Time) {
	a.mu.Lock()
	if !a.runActiveLocked(r) || !r.isOpen() || r.State != observed.state || r.Replies != observed.replies || r.PendingFallbackBody != "" {
		a.mu.Unlock()
		return
	}
	r.PendingFallbackBody, r.PendingFallbackError = agentFailedTurnNotice, agentFailedTurnNotice
	a.mu.Unlock()
	if a.saveChecked() != nil {
		a.mu.Lock()
		if a.runActiveLocked(r) && r.PendingFallbackBody == agentFailedTurnNotice && r.PendingFallbackError == agentFailedTurnNotice {
			r.PendingFallbackBody, r.PendingFallbackError = "", ""
		}
		a.mu.Unlock()
		return
	}
	a.postPendingFallback(ctx, r, now)
}

// A page only holds a preview. Verify that /full returned the same complete
// assistant item before allowing any of its text to reach a chat.
func (a *agentRunner) fetchFullItemText(ctx context.Context, r *AgentRun, item hubTurnItem) (string, bool) {
	if a.hub == nil || strings.TrimSpace(item.ID) == "" {
		return "", false
	}
	var full hubTurnItem
	path := fmt.Sprintf("/api/v1/sessions/%s/%s/items/%s/full", url.PathEscape(r.MachineID), url.PathEscape(r.SessionID), url.PathEscape(item.ID))
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := a.hub.call(cctx, http.MethodGet, path, nil, &full); err != nil || !full.finalText() ||
		full.ID != item.ID || full.FullSize != 0 || len(full.Text) != item.FullSize ||
		(item.Seq > 0 && full.Seq != item.Seq) ||
		(item.SourceFingerprint != "" && full.SourceFingerprint != item.SourceFingerprint) {
		return "", false
	}
	return full.Text, true
}

func (a *agentRunner) readSweepAnswer(ctx context.Context, r *AgentRun, item hubTurnItem, observed sweepReplySnapshot, now time.Time) (string, bool) {
	a.mu.Lock()
	prev := r.FullRead
	first := prev == nil || prev.ItemID != item.ID || prev.Attempts < 1
	waiting := !first && now.Before(prev.Next)
	a.mu.Unlock()
	if waiting {
		return "", false
	}
	if full, ok := a.fetchFullItemText(ctx, r, item); ok {
		return full, true
	}

	a.mu.Lock()
	if !a.runActiveLocked(r) || !r.isOpen() || r.State != observed.state || r.Replies != observed.replies || r.PendingFallbackBody != "" {
		a.mu.Unlock()
		return "", false
	}
	// A previous post may have succeeded. Never replace its durable identity
	// with a different body or send an additional failure notice.
	if len(r.PendingChunkIDs) > 0 {
		a.mu.Unlock()
		a.postFailed(ctx, r, fmt.Errorf("cannot reread the pending answer"), now)
		return "", false
	}
	prevFullRead := r.FullRead
	prevFallbackBody := r.PendingFallbackBody
	prevFallbackErr := r.PendingFallbackError
	attempts := 1
	if !first {
		attempts += min(prev.Attempts, agentPostTries)
	}
	failed := attempts >= agentPostTries
	if failed {
		r.FullRead = nil
		r.PendingFallbackBody, r.PendingFallbackError = agentIncompleteAnswer, agentIncompleteAnswer
	} else {
		delay := min(5*time.Second<<(attempts-1), time.Minute)
		r.FullRead = &answerReadRetry{ItemID: item.ID, Attempts: attempts, Next: now.Add(delay).UTC()}
	}
	a.mu.Unlock()
	if a.saveChecked() != nil {
		a.mu.Lock()
		if a.runActiveLocked(r) {
			r.FullRead = prevFullRead
			r.PendingFallbackBody = prevFallbackBody
			r.PendingFallbackError = prevFallbackErr
		}
		a.mu.Unlock()
		return "", false
	}
	if failed {
		a.postPendingFallback(ctx, r, now)
	} else if now.Sub(r.StartedAt) >= agentBusyFeedbackAfter {
		a.working(ctx, r, now, true)
	}
	return "", false
}
