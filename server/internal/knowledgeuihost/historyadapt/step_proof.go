package historyadapt

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A receipt exists only for the outstanding response. Body, cursor and
// checkpoint never cross the process boundary.
type issuedPage struct {
	cached bool
	chat   *boundChat
	view   stepPage
	body   []history.SourceMessage
	older  string
	search *issuedSearch
}

type boundChat struct {
	source   *boundSource
	read     history.KBHistoryRead
	id       string
	previous history.HistoryState
	view     stepChat
	rules    history.KBHistoryAnchors
	hits     map[int64]history.HistoryAnchor
}

func (c *boundChat) state() history.HistoryState {
	next := c.previous
	next.Source, next.SourceID, next.Connector = cmp.Or(c.read.Chat.Source, c.read.Source), history.HistoryChatID(c.read.Chat.ID), c.read.Source
	plan := c.view.Plan
	next.Plan = &plan
	next.Positions = c.view.Positions.saved()
	next.Mode = history.HistoryAnchorMode
	if plan.Whole {
		next.Mode = history.HistoryFull
	}
	if next.State == "" {
		next.State = history.HistoryRunning
	}
	return next
}

// Only a chat result acknowledges a release. A shared search may update
// positions in many chats before any of those chats has been read.
func (c *boundChat) checkpoint() assistantwire.KBHistoryCommit {
	next := c.state()
	if c.view.ModeChanged || c.view.Requeue {
		clearStepRetry(&next)
		next.DeferredFill, next.DeferredReason = "", ""
	}
	next.State = history.HistoryRunning
	return assistantwire.KBHistoryCommit{Read: c.read, Previous: c.previous, Next: next}
}

func clearStepRetry(next *history.HistoryState) {
	next.Retries, next.RetryLast, next.Stalls, next.ZeroYieldRetries = 0, 0, 0, 0
	next.RetryAt, next.LastError = time.Time{}, ""
}

func (p *issuedPage) prove(op stepResponse) (assistantwire.KBHistoryCommit, error) {
	c := p.chat
	page := c.checkpoint()
	v := p.view
	if op.Partial || op.Page == "" || op.Page != v.Ref || v.failed() || v.Stop || v.RetryAfterMS > 0 || v.Stuck || v.Unreadable || v.Retry {
		return page, errStep
	}
	clearStepRetry(&page.Next)
	if !op.Finish && len(v.Messages) == 0 && !c.view.ModeChanged && !c.view.Requeue {
		page.Next.ZeroYieldRetries = c.previous.ZeroYieldRetries
	}
	groups := [][]string{op.Keep, op.Context, op.Buffer, op.Drop}
	class := make(map[string]int)
	for group, refs := range groups {
		for _, ref := range refs {
			if ref == "" || class[ref] != 0 {
				return page, errStep
			}
			class[ref] = group + 1
		}
	}
	if len(class) != len(v.Messages)+len(c.view.Ring) {
		return page, errStep
	}
	terminal := !v.More || len(v.Messages) > 0 && v.Messages[0].At.Before(c.view.Cutoff)
	positional := v.Position != nil
	if positional {
		if op.Finish || len(c.view.Ring) > 0 || len(op.Buffer) != 0 {
			return page, errStep
		}
		ps, ok := p.covered(op.Cover)
		if !ok {
			return page, errStep
		}
		page.Next.Positions = ps
	} else {
		if v.Deferred || op.Cover != nil || op.Finish != terminal || !terminal && (p.older == "" || p.older == c.previous.Cursor) {
			return page, errStep
		}
		page.Next.Cursor = p.older
	}
	if op.Finish {
		page.Next.State = history.HistoryDone
	}
	for _, row := range v.Messages {
		if !positional || row.Position != nil && !containsRange(c.view.Positions.Have, *row.Position, *row.Position) {
			page.Next.Read++
		}
	}
	rows := slices.Clone(v.Messages)
	body := slices.Clone(p.body)
	for i := len(c.view.Ring) - 1; i >= 0; i-- {
		rows = append(rows, c.view.Ring[i])
		body = append(body, c.previous.Filter.Ring[i])
	}
	plan := c.view.Plan
	var filter history.AnchorFilterState
	if c.previous.Filter != nil {
		filter = *c.previous.Filter
		filter.Ring = nil
		filter.Older = max(0, c.view.Older-len(v.Messages))
		filter.OlderMention = max(0, c.view.OlderMention-len(v.Messages))
	}
	type messageKey struct {
		id, position string
		at           time.Time
	}
	key := func(m history.SourceMessage) messageKey { return messageKey{m.ID, m.Position, m.At} }
	mine, mention := map[messageKey]bool{}, map[messageKey]bool{}
	verified := c.view
	verified.Positions = c.projectPositions(page.Next.Positions)
	// Resolve the older side last so an open gap carries into
	// the next backward page with its oldest omitted timestamp.
	gaps := !positional && !plan.Whole
	closeGap := func(mark bool) {
		if filter.Omitted > 0 && mark {
			page.Messages = append(page.Messages, history.OmissionLine(filter.OmittedAt, filter.Omitted))
		}
		filter.Omitted, filter.OmittedAt = 0, time.Time{}
	}
	for i := len(rows) - 1; i >= 0; i-- {
		m := rows[i]
		group := class[m.Ref]
		delete(class, m.Ref)
		if group == 0 {
			return page, errStep
		}
		direct := plan.Whole || plan.Mine && m.Mine || plan.Mentions && m.Mention
		nearMine, nearMention := false, false
		unresolved := false
		if positional {
			if m.Position == nil {
				return page, errStep
			}
			nearMine, nearMention = windowAt(verified, *m.Position)
			direct = direct && (nearMine || nearMention)
		} else if !plan.Whole {
			// Membership is a bound on distance to an actual hit, including
			// the unconsumed side of a hit on the previous page.
			distance := len(v.Messages) - i
			nearMine = distance > 0 && distance <= c.view.Older
			nearMention = distance > 0 && distance <= c.view.OlderMention
			width := max(plan.Context, plan.MentionContext)
			unresolved = !terminal && i < width
			for j := max(0, i-width); j < min(len(rows), i+width+1); j++ {
				a := rows[j]
				if a.At.Before(c.view.Cutoff) {
					continue
				}
				d := max(i-j, j-i)
				nearMine = nearMine || plan.Mine && a.Mine && d <= plan.Context
				nearMention = nearMention || plan.Mentions && a.Mention && d <= plan.MentionContext
			}
			if plan.Mine && m.Mine {
				filter.Older = max(filter.Older, plan.Context-i)
			}
			if plan.Mentions && m.Mention {
				filter.OlderMention = max(filter.OlderMention, plan.MentionContext-i)
			}
		}
		// A reaction keeps this row alone, even outside a positional
		// window. It never contributes to either context distance.
		direct = direct || c.reacted(body[i])
		if m.At.Before(c.view.Cutoff) {
			direct, nearMine, nearMention, unresolved = false, false, false, false
		}
		switch group {
		case 1, 2:
			if (group == 1) != direct || !direct && !nearMine && !nearMention {
				return page, errStep
			}
			if gaps {
				// A newer buffered row can still extend this gap. Keep the
				// remaining suffix in order until that row leaves the window.
				if len(filter.Ring) > 0 {
					filter.Ring = append(filter.Ring, body[i])
					continue
				}
				closeGap(true)
				filter.Kept++
			}
			page.Messages = append(page.Messages, body[i])
			k := key(body[i])
			mine[k], mention[k] = nearMine, nearMention
		case 3:
			if !unresolved || direct || nearMine || nearMention {
				return page, errStep
			}
			filter.Ring = append(filter.Ring, body[i])
		case 4:
			if direct || nearMine || nearMention || unresolved {
				return page, errStep
			}
			if gaps && !m.At.Before(c.view.Cutoff) {
				filter.Omitted++
				filter.OmittedAt = m.At
				filter.Dropped++
			}
		}
	}
	if len(class) != 0 {
		return page, errStep
	}
	page.Window.NearMine = func(m history.SourceMessage) bool { return mine[key(m)] }
	page.Window.NearMention = func(m history.SourceMessage) bool { return mention[key(m)] }
	if gaps {
		if terminal {
			closeGap(filter.Kept > 0 || filter.Windows > 0)
		}
		filter.Read += len(v.Messages)
		page.Next.Filter = &filter
	}
	slices.Reverse(page.Messages)
	return page, nil
}
