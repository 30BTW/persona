package weeklyreview

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The module's records, kept through the port (WeeklyReviewPort.Load and Save): an index of the reviews, newest
// first; each review whole under its own key; the week the schedule last prepared one for; the week the owner was last
// pushed about; and what the meeting's clock did about the newest booked meeting (call.go).
const (
	scheduleKey = "schedule"
	pushedKey   = "pushed"
	meetingKey  = "meeting"
	// keptReviews is how many reviews the index keeps; an older one's record is cleared when it leaves.
	keptReviews = 26
	// recordTimeout bounds the writes that finish after an admitted review or meeting step is cancelled.
	recordTimeout = 10 * time.Second
)

// records reads and writes the module's records. Callers that change the index hold the service's lock.
type records struct{ port modapi.WeeklyReviewPort }

// review is the review id names, false when there is none.
func (s records) review(ctx context.Context, id assistantwire.WeeklyReviewID) (assistantwire.WeeklyReview, bool, error) {
	return modapi.ReadWeeklyReview(ctx, s.port.Load, id)
}

// list is the index, newest first.
func (s records) list(ctx context.Context) (assistantwire.WeeklyReviewList, error) {
	return modapi.ReadWeeklyReviewList(ctx, s.port.Load)
}

// put saves r and its line in the index (replacing the same id's), and clears the record of a review that leaves the
// index.
func (s records) put(ctx context.Context, r assistantwire.WeeklyReview) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// A switch may cancel preparation, but once saved the review and its index entry must agree.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := s.port.Save(ctx, modapi.WeeklyReviewRecordKey(r.ID), raw); err != nil {
		return err
	}
	idx, err := s.list(ctx)
	if err != nil {
		return err
	}
	idx.Reviews = slices.DeleteFunc(idx.Reviews, func(x assistantwire.WeeklyReviewSummary) bool { return x.ID == r.ID })
	idx.Reviews = append(idx.Reviews, summaryOf(r))
	slices.SortFunc(idx.Reviews, func(a, b assistantwire.WeeklyReviewSummary) int {
		return strings.Compare(string(b.ID), string(a.ID)) // ids sort by week
	})
	var gone []assistantwire.WeeklyReviewSummary
	if len(idx.Reviews) > keptReviews {
		gone = idx.Reviews[keptReviews:]
		idx.Reviews = idx.Reviews[:keptReviews]
	}
	raw, err = json.Marshal(idx)
	if err != nil {
		return err
	}
	if err := s.port.Save(ctx, modapi.WeeklyReviewIndexKey, raw); err != nil {
		return err
	}
	for _, g := range gone {
		if err := s.port.Save(ctx, modapi.WeeklyReviewRecordKey(g.ID), json.RawMessage("null")); err != nil {
			return err
		}
	}
	return nil
}

// scheduled is the week the schedule last prepared a review for ("" for none).
func (s records) scheduled(ctx context.Context) (assistantwire.WeeklyReviewID, error) {
	return s.week(ctx, scheduleKey)
}

func (s records) markScheduled(ctx context.Context, id assistantwire.WeeklyReviewID) error {
	return s.markWeek(ctx, scheduleKey, id)
}

// pushed is the week whose ready review the owner was last pushed about (announce), so it is pushed once.
func (s records) pushed(ctx context.Context) (assistantwire.WeeklyReviewID, error) {
	return s.week(ctx, pushedKey)
}

func (s records) markPushed(ctx context.Context, id assistantwire.WeeklyReviewID) error {
	return s.markWeek(ctx, pushedKey, id)
}

func (s records) week(ctx context.Context, key string) (assistantwire.WeeklyReviewID, error) {
	var v struct {
		Week assistantwire.WeeklyReviewID `json:"week"`
	}
	raw, err := s.port.Load(ctx, key)
	raw = bytes.TrimSpace(raw)
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return "", err
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	return v.Week, nil
}

func (s records) markWeek(ctx context.Context, key string, id assistantwire.WeeklyReviewID) error {
	raw, _ := json.Marshal(struct {
		Week assistantwire.WeeklyReviewID `json:"week"`
	}{id})
	return s.port.Save(ctx, key, raw)
}

// meeting is what the meeting's clock last did (a zero record when it never did anything).
func (s records) meeting(ctx context.Context) (meetingRecord, error) {
	var rec meetingRecord
	raw, err := s.port.Load(ctx, meetingKey)
	raw = bytes.TrimSpace(raw)
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return rec, err
	}
	return rec, json.Unmarshal(raw, &rec)
}

func (s records) putMeeting(ctx context.Context, rec meetingRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.port.Save(ctx, meetingKey, raw)
}

func summaryOf(r assistantwire.WeeklyReview) assistantwire.WeeklyReviewSummary {
	return assistantwire.WeeklyReviewSummary{
		ID: r.ID, State: r.State, From: r.From, To: r.To, Version: r.Version, Title: r.Title, UpdatedAt: r.UpdatedAt,
	}
}
