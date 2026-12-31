package tododir

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// ListQuery holds normalized local filters, including parsed bounds in the caller’s local time.
type ListQuery struct {
	depth, view, status, kind, conversation, project, query string
	waitingKind                                             assistantwire.TodoJourneyWaitingKind
	before, after                                           time.Time
	limit                                                   int
	overdue                                                 bool
	withAgents                                              *assistantwire.OptionalBool
}

func (q ListQuery) View() string         { return q.view }
func (q ListQuery) Depth() string        { return q.depth }
func (q ListQuery) Limit() int           { return q.limit }
func (q ListQuery) Project() string      { return q.project }
func (q ListQuery) Conversation() string { return q.conversation }

func (q ListQuery) MatchesRow(depth, waitingKind string, done, failedStart, concern bool) bool {
	return (q.depth == "" || q.depth == depth) &&
		!(q.status == "open" && done && !failedStart || q.status == "done" && !done) &&
		(q.waitingKind == "" || string(q.waitingKind) == waitingKind) &&
		(q.kind == "" || (q.kind == db.KindConcern) == concern)
}

func (q ListQuery) MatchesDue(by time.Time, hasDue bool) bool {
	if !hasDue {
		return q.before.IsZero() && q.after.IsZero()
	}
	return (q.before.IsZero() || !by.After(q.before)) && (q.after.IsZero() || !by.Before(q.after))
}

func (q ListQuery) OverdueOnly() bool { return q.overdue }

func (q ListQuery) AgentFilter() (bool, bool) {
	if q.withAgents == nil {
		return false, false
	}
	return bool(*q.withAgents), true
}

func (q ListQuery) MatchesText(title, notes string) bool {
	return q.query == "" || strings.Contains(strings.ToLower(title+"\n"+notes), q.query)
}

func ParseListQuery(args json.RawMessage, self string, now time.Time, loc *time.Location, parse func(string, time.Time, *time.Location) (time.Time, bool, error)) (ListQuery, error) {
	var a struct {
		Depth string `json:"depth"`
		View  string `json:"view"`

		Status         string                      `json:"status"`
		DueBefore      string                      `json:"due_before"`
		DueAfter       string                      `json:"due_after"`
		Overdue        bool                        `json:"overdue"`
		WithAgents     *assistantwire.OptionalBool `json:"with_agents"`
		Query          string                      `json:"query"`
		Project        string                      `json:"project"`
		Kind           string                      `json:"kind"`
		ConversationID string                      `json:"conversation_id"`
		WaitingKind    string                      `json:"waiting_kind"`
		Limit          int                         `json:"limit"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return ListQuery{}, fmt.Errorf("arguments: %w", err)
	}
	status := cmp.Or(strings.ToLower(strings.TrimSpace(a.Status)), "open")
	if status != "open" && status != "done" && status != "all" {
		return ListQuery{}, fmt.Errorf("status must be open, done or all, not %q", a.Status)
	}
	if a.Limit <= 0 {
		a.Limit = 50
	}
	a.Limit = min(a.Limit, 200)

	var before, after time.Time
	if a.DueBefore != "" {
		at, day, err := parse(a.DueBefore, now, loc)
		if err != nil {
			return ListQuery{}, fmt.Errorf("due_before: %w", err)
		}
		before = at
		if day {
			before = at.AddDate(0, 0, 1).Add(-time.Second) // through that day
		}
	}
	if a.DueAfter != "" {
		at, _, err := parse(a.DueAfter, now, loc)
		if err != nil {
			return ListQuery{}, fmt.Errorf("due_after: %w", err)
		}
		after = at
	}
	kind := strings.ToLower(strings.TrimSpace(a.Kind))
	if kind != "" && kind != "todo" && kind != db.KindConcern {
		return ListQuery{}, fmt.Errorf("kind must be todo or concern, not %q", a.Kind)
	}
	convID, err := ResolveToolConversationID(a.ConversationID, self)
	if err != nil {
		return ListQuery{}, err
	}
	waitingKind, err := WaitingKind(a.WaitingKind)
	if err != nil {
		return ListQuery{}, err
	}
	a.Query = strings.ToLower(strings.TrimSpace(a.Query))
	if err := assistantwire.ValidateDepth(a.Depth); err != nil {
		return ListQuery{}, err
	}
	if a.View != "" {
		if a.View != "digest" && a.View != "decisions" {
			return ListQuery{}, fmt.Errorf("view must be digest or decisions")
		}
		if status != "open" || a.Query != "" || a.Project != "" || kind != "" || a.WithAgents != nil || a.Overdue || a.DueBefore != "" || a.DueAfter != "" || convID != "" || waitingKind != "" {
			return ListQuery{}, fmt.Errorf("only depth and limit apply to this view")
		}
	}
	return ListQuery{
		depth: a.Depth, view: a.View, limit: a.Limit, project: strings.TrimSpace(a.Project),
		status: status, kind: kind, waitingKind: assistantwire.TodoJourneyWaitingKind(waitingKind), conversation: convID,
		before: before, after: after, overdue: a.Overdue, withAgents: a.WithAgents, query: a.Query,
	}, nil
}
