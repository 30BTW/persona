package project

import (
	"slices"
	"time"
)

type WorkDay struct {
	Date string      `json:"date"`
	Used int         `json:"minutes_used"`
	Work []WorkBlock `json:"work"`
}

type WorkBlock struct {
	Block
	GoalID string `json:"goal_id"`
}

func (r *Workload) arrange(owners map[string]*GoalForecast, order, blocked []*node, days []string, budget int, alternative bool) WorkloadEstimate {
	var s Schedule
	s.arrange(order, blocked, days, budget)
	result := WorkloadEstimate{DailyMinutes: budget, Unscheduled: s.Summary.Unscheduled, Complete: s.Summary.Complete,
		Finish: s.Summary.Finish, LateTasks: s.Summary.LateTasks}
	windows := map[string]*GoalWindow{}
	for i := range r.Goals {
		goal := &r.Goals[i]
		window := &goal.Primary
		if alternative {
			goal.Alternative = &GoalWindow{}
			window = goal.Alternative
		}
		window.Complete = true
		windows[goal.GoalID] = window
	}
	for i, row := range s.Tasks {
		g := owners[row.ID]
		w := windows[g.GoalID]
		if w.Start == "" && row.Start != "" {
			w.Start = row.Start
		}
		if row.Late {
			w.LateTasks++
		}
		if row.Finish == "" {
			w.Complete = false
			w.Unscheduled++
		} else if row.Finish > w.Finish {
			w.Finish = row.Finish
		}
		if alternative {
			continue
		}
		// A combined forecast cannot be used to write an individual
		// goal's deadlines, even when the proposed dates happen to match.
		row.CanFill = false
		entry := WorkTask{Task: row, GoalID: g.GoalID, WaitingCount: len(row.WaitingFor)}
		if i < len(order) {
			entry.Deadline = order[i].deadline
		}
		for _, id := range row.WaitingFor {
			if owners[id] != g {
				entry.Across = append(entry.Across, id)
			}
		}
		entry.CrossCount = len(entry.Across)
		g.CrossLinks += entry.CrossCount
		r.CrossLinks += entry.CrossCount
		r.Tasks = append(r.Tasks, entry)
	}
	for _, g := range r.Goals {
		w := windows[g.GoalID]
		if !w.Complete {
			w.Finish = ""
		}
		w.Late = g.Due != "" && w.Finish > g.Due
		if w.Late {
			result.LateGoals++
		}
	}
	if !alternative {
		for _, day := range s.Days {
			entry := WorkDay{Date: day.Date, Used: day.Used}
			for _, part := range day.Work {
				entry.Work = append(entry.Work, WorkBlock{Block: part, GoalID: owners[part.TaskID].GoalID})
			}
			r.Days = append(r.Days, entry)
		}
	}
	return result
}

type DeadlineDemand struct {
	Dated        int  `json:"dated_tasks"`
	Undated      int  `json:"undated_tasks"`
	Blocked      int  `json:"excluded_tasks"`
	Beyond       int  `json:"deadlines_beyond_window"`
	NoWorkday    int  `json:"deadlines_without_workdays"`
	Minimum      int  `json:"minimum_daily_minutes,omitempty"`
	ExceedsLimit bool `json:"above_daily_limit,omitempty"`
}

type DeadlineLoad struct {
	Due     string `json:"due"`
	Tasks   int    `json:"tasks_through_due"`
	Minutes int    `json:"minutes_through_due"`
	Beyond  bool   `json:"beyond_window,omitempty"`
	*DeadlineCapacity
}

// A date outside the modeled calendar has no measured capacity.
// In particular, a missing shortfall is different from zero shortfall.
type DeadlineCapacity struct {
	Workdays             int  `json:"working_days"`
	Capacity             int  `json:"available_minutes"`
	Shortfall            int  `json:"shortfall_minutes"`
	AlternativeShortfall *int `json:"alternative_shortfall_minutes,omitempty"`
	Minimum              int  `json:"minimum_daily_minutes,omitempty"`
}

// The earliest deadline travels to every prerequisite. A record belongs
// to exactly one deadline bucket, even when several goals depend on it.
// Cumulative minutes divided by available workdays is the daily budget
// required through each date. The tightest date can precede the last one.
func (r *Workload) pressure(order []*node, blocked int, days []string) {
	demand := &r.Demand
	demand.Blocked = blocked
	buckets := map[string]DeadlineLoad{}
	var dates []string
	for _, n := range order {
		if n.deadline == "" {
			demand.Undated++
			continue
		}
		demand.Dated++
		row, ok := buckets[n.deadline]
		if !ok {
			dates = append(dates, n.deadline)
			row.Due = n.deadline
		}
		row.Tasks++
		row.Minutes += n.Minutes
		buckets[n.deadline] = row
	}
	slices.Sort(dates)
	first, _ := time.Parse(time.DateOnly, r.Calendar.Start)
	last := first.AddDate(0, 0, Horizon-1).Format(time.DateOnly)
	count, minutes, minimum := 0, 0, 0
	for _, date := range dates {
		row := buckets[date]
		count += row.Tasks
		minutes += row.Minutes
		row.Tasks, row.Minutes = count, minutes
		if date > last {
			row.Beyond = true
			demand.Beyond++
			r.Deadlines = append(r.Deadlines, row)
			continue
		}
		n, included := slices.BinarySearch(days, date)
		if included {
			n++
		}
		row.DeadlineCapacity = &DeadlineCapacity{Workdays: n, Capacity: n * r.Calendar.DailyMinutes}
		row.Shortfall = max(0, minutes-row.Capacity)
		if row.Shortfall > 0 && r.Summary.FirstShortfall == "" {
			r.Summary.FirstShortfall = date
		}
		if r.Alternative != nil {
			gap := max(0, minutes-n*r.Alternative.DailyMinutes)
			row.AlternativeShortfall = &gap
			if gap > 0 && r.Alternative.FirstShortfall == "" {
				r.Alternative.FirstShortfall = date
			}
		}
		if n == 0 {
			demand.NoWorkday++
		} else {
			row.Minimum = (minutes + n - 1) / n
			minimum = max(minimum, row.Minimum)
		}
		r.Deadlines = append(r.Deadlines, row)
	}
	if blocked == 0 && demand.NoWorkday == 0 && demand.Beyond == 0 && demand.Dated > 0 {
		demand.Minimum = minimum
		demand.ExceedsLimit = minimum > MaxMinutes
	}
}
