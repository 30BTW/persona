package historyadapt

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Count one retryable deferral. The program supplies the wake time.
// A first or absent estimate is not a decrease.
func countDeferral(st *history.HistoryState, remaining int64) bool {
	st.Retries++
	st.ZeroYieldRetries++
	st.RetryAt = time.Time{}
	if remaining > 0 && remaining < st.RetryLast {
		st.Stalls = 0
	} else {
		st.Stalls++
	}
	st.RetryLast = remaining
	return st.Stalls < 6 && st.ZeroYieldRetries < 8 && st.Retries < 256
}

func connectorScope(code string) string {
	switch code {
	case "gone", "not_found", "conversation_not_found":
		return history.HistoryUnreadable
	case "forbidden", "permission_denied", "no_permission", "not_member", "conversation_not_member", "query":
		return history.HistoryError
	}
	return history.HistoryPaused
}

func (r *stepRound) wait(ctx context.Context, p *issuedPage, wake, now time.Time) error {
	v := p.view
	if p.search != nil {
		if p.refused() || wake.IsZero() && !v.Stop && !v.failed() {
			return errStep
		}
		return r.pauseSource(ctx, p.search.source, nil, v, wake, now)
	}
	c := p.chat
	if err := r.authorized(ctx, c); err != nil {
		return err
	}
	// A structured chat failure keeps its scope even if the
	// connector also attached a delay to the error.
	scope := connectorScope(v.Reason)
	sourceWide := v.Stop || v.RetryAfterMS > 0
	if v.failed() {
		sourceWide = scope == history.HistoryPaused
	}
	if sourceWide {
		if wake.IsZero() && !v.Stop && !v.failed() {
			return errStep
		}
		return r.pauseSource(ctx, c.source, c, v, wake, now)
	}
	page := c.checkpoint()
	st := &page.Next
	st.RetryAt = time.Time{}
	switch {
	case !wake.IsZero():
		if v.Unreadable || v.failed() {
			return errStep
		}
		if v.Deferred {
			st.Deferred++
			if v.Retry && !countDeferral(st, v.Remaining) {
				return errStep
			}
		}
		st.State, st.RetryAt = history.HistoryPaused, wake
	case v.Unreadable || v.failed() && scope == history.HistoryUnreadable:
		clearStepRetry(st)
		st.State = history.HistoryUnreadable
		if p.cached && st.Deferred == 0 && c.complete() {
			c.keepSearchBodies(&page)
		}
	case v.failed():
		clearStepRetry(st)
		st.State, st.LastError = history.HistoryError, v.Reason
	case v.Deferred && (v.Retry || v.Direction != "around" || v.Reason != "history_around_incomplete"):
		code := cmp.Or(v.Reason, "deferred")
		if v.Retry && code != "visibility_excluded" {
			if countDeferral(st, v.Remaining) {
				return errStep
			}
			code = "stalled:" + code
		}
		st.Deferred++
		st.State, st.LastError = history.HistoryDeferred, code
		st.DeferredReason, st.DeferredFill = code, c.source.fill
	case v.Stuck:
		clearStepRetry(st)
		st.State, st.LastError = history.HistoryError, "cursor_stuck"
	case v.Position != nil:
		proof := p.inspectPositions()
		if proof.changed || proof.advance {
			return errStep
		}
		clearStepRetry(st)
		st.State, st.LastError = history.HistoryError, "history_cursor_unknown"
		if v.Direction == "around" {
			st.LastError = "history_around_incomplete"
		}
	default:
		return errStep
	}
	return r.publish(ctx, c, page, c.view.Before, now)
}

// Cached text is usable only with this unreadable response's permission.
// The search itself is never authority to fetch a replacement page.
func (c *boundChat) keepSearchBodies(page *assistantwire.KBHistoryCommit) {
	ps := page.Next.Positions
	if ps == nil {
		return
	}
	near := map[string]bool{}
	for _, a := range ps.Anchors {
		hit := c.hits[a.Pos]
		if hit.Message == nil || hit.At.Before(c.view.Cutoff) {
			continue
		}
		m := *hit.Message
		m.At, m.Position = hit.At, hit.Position
		m.Mine = m.Mine || hit.Mine
		if hit.Mention && !c.rules.Excluded(m) {
			m.Mentioned = true
		}
		if !a.Mine && !c.reacted(m) && !(c.view.Plan.Mentions && c.rules.Mention(m)) {
			continue
		}
		near[m.Position] = a.Mine && c.view.Plan.Mine
		page.Messages = append(page.Messages, m)
	}
	slices.SortStableFunc(page.Messages, func(a, b history.SourceMessage) int { return a.At.Compare(b.At) })
	page.Window.NearMine = func(m history.SourceMessage) bool { return near[m.Position] }
}
