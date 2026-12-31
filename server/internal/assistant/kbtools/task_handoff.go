package kbtools

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// One preparation attempt, independent of any later dispatch retries.
type handoffTrace struct {
	started  time.Time
	counts   workerRecallCounts
	selected int
	outcome  string
	logged   bool
}

// BeginWorkerHandoff also accounts for dispatches excluded before shared recall.
func BeginWorkerHandoff() *handoffTrace {
	return &handoffTrace{started: time.Now(), outcome: "ineligible"}
}

// Log reports preparation, never delivery. Neither prompts nor provider errors belong here.
func (t *handoffTrace) Log(task string, logf func(string, ...any)) {
	t.logged = true
	c := t.counts
	logf("worker handoff task=%q outcome=%s merged=%d project_denied=%d verified=%d selected=%d elapsed=%s",
		task, t.outcome, c.merged, c.projectDenied, c.verified, t.selected, time.Since(t.started))
}

func (t *handoffTrace) emptyReason() string {
	c := t.counts
	switch {
	case c.merged == 0:
		return "empty"
	case c.verified == 0:
		return "unverified"
	default:
		return "empty_opening"
	}
}

func taskHandoffQuery(title, goal string) (string, string) {
	title = strings.TrimSpace(title)
	if strings.ContainsAny(title, "\r\n") || !memoryQueryAllowed(title) {
		return "", "title_denied"
	}
	goal = strings.TrimSpace(goal)
	query := title
	if goal != "" && goal != title {
		query = goal + "\n" + title
	}
	if !memoryQueryAllowed(query) || strings.HasPrefix(query, ">") {
		return "", "query_denied"
	}
	return query, ""
}

// PrepareTaskHandoff searches with the brief and title.
func (c *Component) PrepareTaskHandoff(ctx context.Context, trace *handoffTrace, local []proto.AssistantEntry, title, goal, project, lang string, authorize func(context.Context) bool) ([]proto.AssistantEntry, func(context.Context) bool) {
	query, reason := taskHandoffQuery(title, goal)
	if reason != "" {
		trace.outcome = reason
		return memoryapp.MergeHandoff(local), nil
	}
	shared, check := c.prepareHandoff(ctx, query, project, lang, authorize, trace)
	return memoryapp.MergeHandoff(local, shared), check
}

// Deny never changes a completed preparation trace during send-time checks.
func (t *handoffTrace) Deny(reason string) bool {
	if !t.logged {
		t.outcome = reason
	}
	return false
}

func (t *handoffTrace) Access(origin, inbox string, enabled, destination bool, visitor string) bool {
	switch {
	case origin == "":
		return t.Deny("missing_origin")
	case inbox != "":
		return t.Deny("inbox")
	case !enabled:
		return t.Deny("disabled")
	case !destination:
		return t.Deny("destination_denied")
	case visitor != "":
		return t.Deny("visitor")
	default:
		return true
	}
}

func (t *handoffTrace) Personal(allowed bool) bool {
	return allowed || t.Deny("personal_denied")
}

func (t *handoffTrace) Source(allowed bool) bool {
	return allowed || t.Deny("source_denied")
}

func (t *handoffTrace) Owner(denied, known bool) bool {
	return known && !denied || t.Deny("owner_denied")
}

func (t *handoffTrace) Space(space string, known bool) bool {
	return known && space == "" || t.Deny("space_denied")
}

func (t *handoffTrace) Role(allowed bool) bool {
	return allowed || t.Deny("role_denied")
}
