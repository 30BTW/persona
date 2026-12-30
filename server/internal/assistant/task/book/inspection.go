package book

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

// The rules here pick the to-dos a periodic check looks at, and the values it reads of them. They run while the root
// owner holds the book's lock, and no result keeps a row.

func (t *Todo) prsStillFollowed(now time.Time) bool {
	return prfacts.StillFollowed(t.DoneAt, t.Cancelled(), now)
}

// FollowsLinkedPRs says the delivery PRs in t's repository links are still added to its stage.
func (t *Todo) FollowsLinkedPRs(now time.Time) bool {
	return t.prsStillFollowed(now) && (t.Supervision != nil || t.IsConcern()) && !askround.IsAskTodo(t.ID)
}

// PollsPRs says the status sweep reads t's pull requests: an open to-do's, one its park waits on included, and a closed
// one's while they are still followed.
func (t *Todo) PollsPRs(now time.Time) bool {
	if askround.IsAskTodo(t.ID) {
		return false
	}
	named := t.PRURL != "" || len(t.PRs) > 0
	if t.DoneAt == nil {
		return named || ExternalParkPRURL(TodoParking(*t)) != ""
	}
	return named && t.prsStillFollowed(now)
}

// FollowsTopic says t is open in a Lark thread that can be read for follow-ups.
func (t *Todo) FollowsTopic() bool {
	return t.DoneAt == nil && !t.Cancelled() && t.Thread != nil && t.Thread.Channel == "feishu" &&
		schedule.LarkReplyID(t.Thread.ChatID) && schedule.LarkReplyID(t.Thread.ThreadID)
}

// MergeRecords are the observed states of every to-do's pull requests, for counting merges.
func MergeRecords(rows map[string]*Todo) []prfacts.MergedRecord {
	var out []prfacts.MergedRecord
	for _, t := range rows {
		if t == nil {
			continue
		}
		if f := t.PRStatus; f != nil {
			out = append(out, prfacts.NewMergedRecord(f.URL, f.State, OwnCopy(f.MergedAt)))
		}
		for _, f := range t.OtherPRs {
			out = append(out, prfacts.NewMergedRecord(f.URL, f.State, OwnCopy(f.MergedAt)))
		}
	}
	return out
}

// StalledSince says t is open with a review that waits, is parked or needs the owner, and since when: when the ledger
// last changed, else when the to-do did, else when it was made.
func (t *Todo) StalledSince() (since time.Time, stalled bool) {
	if t.DoneAt != nil || t.CancelledAt != nil || t.SomedayUntil != nil || t.IsConcern() || t.Supervision == nil {
		return since, false
	}
	switch t.Supervision.State {
	case ReviewParked, ReviewNeedsUser, ReviewPending:
	default:
		return since, false
	}
	since = t.Supervision.UpdatedAt
	if since.IsZero() {
		since = t.UpdatedAt
	}
	if since.IsZero() {
		since = t.CreatedAt
	}
	return since, true
}

// ReviewsEndedIn are how the independent reviews that ended within [since, until) ended, a concern's left out: only
// their state, error and end are filled in.
func ReviewsEndedIn(rows map[string]*Todo, since, until time.Time) []AutoReview {
	var out []AutoReview
	for _, t := range rows {
		if t == nil || t.IsConcern() || t.Supervision == nil || t.Supervision.AutoReview == nil {
			continue
		}
		a := t.Supervision.AutoReview
		if a.EndedAt != nil && !a.EndedAt.Before(since) && a.EndedAt.Before(until) {
			out = append(out, AutoReview{State: a.State, Error: a.Error, EndedAt: OwnCopy(a.EndedAt)})
		}
	}
	return out
}

// urgentWithin is how soon a due to-do is urgent on the Agents page.
const urgentWithin = 24 * time.Hour

// Urgent says t has a high priority, or is due within a day or already.
func (t *Todo) Urgent(now time.Time) bool {
	if strings.EqualFold(t.Priority, "high") || strings.EqualFold(t.Priority, "urgent") {
		return true
	}
	soon := now.Add(urgentWithin)
	if t.DueAt != nil && !t.DueAt.IsZero() && !t.DueAt.After(soon) {
		return true
	}
	day, err := time.Parse(DayLayout, t.DueDate)
	return err == nil && !day.Add(24*time.Hour-time.Second).After(soon)
}

// IsProbe says every Agent of t that has a directory works in a test probe's.
func (t *Todo) IsProbe() bool {
	some := false
	for _, a := range t.Agents {
		if cwd := strings.TrimSpace(a.Cwd); cwd != "" {
			if !northstar.ProbeDir(cwd) {
				return false
			}
			some = true
		}
	}
	return some
}
