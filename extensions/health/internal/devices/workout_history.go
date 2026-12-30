package devices

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

// WorkoutInterval omits notes, samples and device identities. Old receipts
// without a report retain only their original training date.
type WorkoutInterval struct {
	Day        string
	Start, End time.Time
	Strength   bool
}

func workoutInterval(receipt WorkoutReceipt) (*WorkoutInterval, error) {
	row := &WorkoutInterval{Day: receipt.TrainingDay.Date}
	if len(receipt.CompatRaw) == 0 {
		return row, nil
	}
	var report struct {
		ID, Activity string
		Start, End   time.Time
	}
	if err := json.Unmarshal(receipt.CompatRaw, &report); err != nil {
		return nil, err
	}
	if strings.EqualFold(receipt.WorkoutID, report.ID) && !report.Start.IsZero() {
		row.Start, row.End = report.Start, report.End
		row.Strength = report.End.After(report.Start) && strings.EqualFold(strings.TrimSpace(report.Activity), "Strength training")
	}
	return row, nil
}

func compareIntervals(a, b *WorkoutInterval) int {
	if a.Start.IsZero() && b.Start.IsZero() {
		return strings.Compare(a.Day, b.Day)
	}
	return a.Start.Compare(b.Start)
}

// Intervals reads saved reports only. Receipt keys and upload order do not
// identify the day a workout started. Index compact intervals, not raw reports.
func (w *Workouts) Intervals(ctx context.Context, from, until time.Time) ([]WorkoutInterval, error) {
	switch s := w.store.(type) {
	case *RecordStore:
		if err := s.available(); err != nil {
			return nil, err
		}
		s.historyMu.Lock()
		defer s.historyMu.Unlock()
		// Large reports may also need their stored parts.
		remaining := 128
		_, err := s.history.Refresh(ctx, &remaining, s.hub, recordCollectionWorkouts, func(r recordio.Record) (*WorkoutInterval, error) {
			receipt, err := s.decodeReceipt(ctx, r)
			if err != nil {
				return nil, err
			}
			return workoutInterval(receipt)
		}, compareIntervals)
		if err != nil {
			return nil, err
		}
		rows := s.history.Ordered
		end := sort.Search(len(rows), func(i int) bool { return !rows[i].Start.Before(until) })
		var out []WorkoutInterval
		for i := end - 1; i >= 0 && !rows[i].Start.Before(from); i-- {
			out = append(out, *rows[i])
		}
		// Date-only legacy receipts sort first, by their stored training day.
		first, last := from.Format(time.DateOnly), until.Format(time.DateOnly)
		begin := sort.Search(len(rows), func(i int) bool { return !rows[i].Start.IsZero() || rows[i].Day >= first })
		for _, row := range rows[begin:] {
			if !row.Start.IsZero() || row.Day >= last {
				break
			}
			out = append(out, *row)
		}
		return out, nil
	case *MemoryStore:
		s.mu.Lock()
		defer s.mu.Unlock()
		var out []WorkoutInterval
		for _, receipt := range s.workouts {
			row, err := workoutInterval(receipt)
			if err != nil {
				return nil, err
			}
			if !row.Start.Before(from) && row.Start.Before(until) || row.Start.IsZero() && row.Day >= from.Format(time.DateOnly) && row.Day < until.Format(time.DateOnly) {
				out = append(out, *row)
			}
		}
		return out, nil
	default:
		return nil, ErrUnavailable
	}
}
