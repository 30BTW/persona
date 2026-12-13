package briefingadapt

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

type factRows[Row any] struct {
	rows  []Row
	total int
}

func first[Row any](rows []Row, limit int) []Row {
	return rows[:min(len(rows), limit)]
}

func (selected *factRows[Row]) rank(row Row, limit int, compare func(Row, Row) int) {
	selected.total++
	index, _ := slices.BinarySearchFunc(selected.rows, row, compare)
	if index < limit {
		selected.rows = slices.Insert(first(selected.rows, limit-1), index, row)
	}
}

func boardSections(rows []modapi.BriefBoardRow, unknown bool) (waiting, accept []modapi.BriefBoardRow, reviewing map[string]bool) {
	reviewing = make(map[string]bool)
	for _, row := range rows {
		if !row.Blocking {
			accept = append(accept, row)
			reviewing[row.ID] = true
		} else if !unknown {
			waiting = append(waiting, row)
		}
	}
	return waiting, accept, reviewing
}

func listed[Row any](rows []Row, reported int, exclude func(Row) bool) (shown []Row, total int) {
	total = max(reported, len(rows))
	for _, row := range rows {
		if exclude != nil && exclude(row) {
			total--
		} else if len(shown) < RowsMax {
			shown = append(shown, row)
		}
	}
	return shown, total
}

func progress(rows []modapi.BriefTodoProgress, skip map[string]bool) ([]modapi.BriefTaskProgress, int) {
	var active factRows[modapi.BriefTodoProgress]
	for _, row := range rows {
		if row.Active && !skip[row.ID] {
			active.rank(row, ProgressMax, func(left, right modapi.BriefTodoProgress) int {
				if order := left.CreatedAt.Compare(right.CreatedAt); order != 0 {
					return order
				}
				return strings.Compare(left.ID, right.ID)
			})
		}
	}
	var shown []modapi.BriefTaskProgress
	for _, row := range active.rows {
		shown = append(shown, modapi.BriefTaskProgress{ID: row.ID, Title: row.Title, Stage: row.Stage, StageKind: row.StageKind})
	}
	return shown, active.total
}

func (r *Runner) Following(items []modapi.BriefInboxSignal, now time.Time, loc *time.Location) (waiting, due []modapi.BriefFollow) {
	return Following(items, now, loc)
}

func Following(items []modapi.BriefInboxSignal, now time.Time, loc *time.Location) (waiting, due []modapi.BriefFollow) {
	waitingRows, dueRows := following(items, now, loc)
	return waitingRows.rows, dueRows.rows
}

func following(items []modapi.BriefInboxSignal, now time.Time, loc *time.Location) (factRows[modapi.BriefFollow], factRows[modapi.BriefFollow]) {
	if loc == nil {
		loc = time.UTC
	}
	year, month, date := now.In(loc).Date()
	day := dateStart(year, month, date, loc)
	nextDay := dateStart(year, month, date+1, loc)
	waitedBefore := now.Add(-24 * time.Hour)
	var waiting, due factRows[modapi.BriefInboxSignal]
	for _, item := range items {
		if !item.Open {
			continue
		}
		if item.Now == inboxNowWaiting && item.WaitingSince != nil && item.WaitingSince.Before(waitedBefore) {
			waiting.rank(item, FollowingMax, func(left, right modapi.BriefInboxSignal) int {
				if order := left.WaitingSince.Compare(*right.WaitingSince); order != 0 {
					return order
				}
				return strings.Compare(left.ID, right.ID)
			})
		}
		checkToday := item.Now == inboxNowWaiting && item.CheckAt != nil && !item.CheckAt.Before(day) && item.CheckAt.Before(nextDay)
		if checkToday || item.Now == inboxNowCheckDue || item.Now == inboxNowFollowUpAsk {
			due.rank(item, FollowingMax, byCheckTime)
		}
	}
	return followRows(waiting), followRows(due)
}

func byCheckTime(left, right modapi.BriefInboxSignal) int {
	switch {
	case left.CheckAt == nil && right.CheckAt != nil:
		return 1
	case left.CheckAt != nil && right.CheckAt == nil:
		return -1
	case left.CheckAt != nil:
		if order := left.CheckAt.Compare(*right.CheckAt); order != 0 {
			return order
		}
	}
	return strings.Compare(left.ID, right.ID)
}

func followRows(items factRows[modapi.BriefInboxSignal]) factRows[modapi.BriefFollow] {
	result := factRows[modapi.BriefFollow]{total: items.total}
	for _, item := range items.rows {
		result.rows = append(result.rows, modapi.BriefFollow{
			Title: clip(oneLine(item.Title), 60), Who: clip(oneLine(item.Who), 80), Next: clip(oneLine(item.Next), 80),
		})
	}
	return result
}
