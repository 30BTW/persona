package historyadapt

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/extensions/knowledge-history"
)

func number(s string) *int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != s {
		return nil
	}
	return &n
}

func (c *boundChat) reacted(m history.SourceMessage) bool {
	return c.view.Plan.Mine && slices.ContainsFunc(m.Reactions, func(r history.SourceReaction) bool {
		return r.Mine && strings.TrimSpace(r.Key) != ""
	})
}

func (c *boundChat) message(m history.SourceMessage) stepMessage {
	return stepMessage{Ref: rand.Text(), Position: number(m.Position), At: m.At.UTC(), Mine: m.Mine, Mention: c.rules.Mention(m), Reacted: c.reacted(m)}
}

func (c *boundChat) query(op stepResponse) (history.HistoryQuery, error) {
	q := history.HistoryQuery{Chat: c.read.Chat.ID, Limit: op.Limit}
	if op.Position == nil {
		if op.Direction != "" || op.Before != c.view.Before {
			return q, errStep
		}
		q.Before = c.previous.Cursor
	} else {
		if op.Before != "" || len(c.view.Ring) > 0 || !allowsPosition(c.view, op.Direction, *op.Position) {
			return q, errStep
		}
		position := strconv.FormatInt(*op.Position, 10)
		switch op.Direction {
		case "before":
			q.Before = position
		case "after":
			q.After = position
		case "around":
			q.Around = position
		default:
			return q, errStep
		}
	}
	return q, q.Check()
}

func (p *issuedPage) pace(pace *history.Pace) {
	if pace == nil {
		return
	}
	p.view.Stop = pace.Stop
	p.view.RetryAfterMS = pace.RetryAfterMS
	p.view.Stuck = true
}

// A failed call has no message or cursor evidence. Only structured
// connector data may accompany its normalized code.
func (v *stepPage) failure(err error) {
	_, err = result(false, err)
	v.Reason = kbhistory.ErrCode(err)
	var wire interface {
		WireError() (string, json.RawMessage)
	}
	if errors.As(err, &wire) {
		_, data := wire.WireError()
		var pace history.Pace
		if json.Unmarshal(data, &pace) == nil && pace.RetryAfterMS > 0 {
			v.RetryAfterMS = pace.RetryAfterMS
		}
	}
}

func (v stepPage) failed() bool { return v.Reason != "" && !v.Deferred && !v.Unreadable }

func (r *stepRound) read(ctx context.Context, c *boundChat, op stepResponse) (*issuedPage, error) {
	if op.Limit < 0 || op.Limit > c.source.view.Limit {
		return nil, errStep
	}
	p := &issuedPage{chat: c, view: stepPage{Ref: rand.Text(), Op: op.Op, Chat: op.Chat}}
	src := c.read.Source
	v := &p.view

	q, err := c.query(op)
	if err != nil {
		return nil, err
	}
	if op.Position != nil {
		v.Direction, v.Position = op.Direction, new(*op.Position)
	}
	if err := r.beforeRead(c.source); err != nil {
		return nil, err
	}
	out, callErr := r.host.HistoryPage(ctx, src, q)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := r.authorized(ctx, c); err != nil {
		return nil, err
	}
	if err := c.source.checkGeneration(); err != nil {
		return nil, err
	}
	if callErr != nil {
		v.failure(callErr)
		return p, nil
	}
	if out.Deferred && out.Advances(q) {
		out.Deferred, out.DeferredReason = false, ""
	}
	if out.Fill != "" {
		c.source.fill = out.Fill
	}
	p.cached = out.CachedAnchorsAllowed
	p.body = out.Messages
	v.More, v.Unreadable, v.LocalOnly = out.More, out.Unreadable, out.LocalOnly
	v.Deferred, v.Retry, v.Remaining = out.Deferred, out.Retry, out.Remaining
	if out.Deferred {
		switch out.DeferredReason {
		case "history_around_incomplete", "history_cursor_unknown", "local_gap", "excluded", "visibility_excluded", "unavailable":
			v.Reason = out.DeferredReason
		}
	}
	switch v.Direction {
	case "before":
		v.End = len(out.Messages) == 0 && out.Older == "" || len(out.Messages) > 0 && !out.More
		if edge := number(out.Older); !v.End && edge != nil && *edge < *v.Position {
			v.Edge = edge
		}
	case "after":
		v.End = out.Newer == ""
		if edge := number(out.Newer); edge != nil && *edge > *v.Position {
			v.Edge = edge
		}
	case "around":
		v.ProvenLo, v.ProvenHi = out.ProvenLo, out.ProvenHi
	default:
		p.older = out.Older
		v.More = !out.AtStart()
		v.Stuck = v.More && (p.older == "" || p.older == q.Before)
		if v.More && !v.Stuck {
			v.Next = rand.Text()
		}
	}
	p.pace(out.Pace)
	for i, m := range out.Messages {
		if m.At.IsZero() || i > 0 && m.At.Before(out.Messages[i-1].At) {
			return nil, errStep
		}
		row := c.message(m)
		row.Excluded = c.read.Chat.Bot && c.view.Plan.IgnoreBotSenders || c.rules.Excluded(m)
		if row.Excluded {
			row.Mention = false
		} else if v.Position != nil && row.Position != nil && c.view.Plan.Mentions && !row.Mine && !row.Mention {
			// A missing flag cannot erase an accepted mention. A reaction
			// alone cannot supply mention context.
			row.Mention = c.view.Positions.kind(*row.Position) == "mention"
		}
		v.Messages = append(v.Messages, row)
	}
	return p, nil
}
