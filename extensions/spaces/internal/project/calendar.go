package project

import (
	"slices"
	"time"
)

func workdays(now time.Time, o Options) (Options, []string, error) {
	if o.Start == "" {
		o.Start = now.Format(time.DateOnly)
	}
	if o.DailyMinutes == 0 {
		o.DailyMinutes = 240
	}
	if len(o.Weekdays) == 0 {
		o.Weekdays = []int{1, 2, 3, 4, 5}
	}
	first, err := time.Parse(time.DateOnly, o.Start)
	if err != nil || o.Start < now.Format(time.DateOnly) || first.AddDate(0, 0, Horizon-1).Year() > 9999 ||
		o.DailyMinutes < 1 || o.DailyMinutes > MaxMinutes || o.CompareMinutes < 0 || o.CompareMinutes > MaxMinutes ||
		o.CompareMinutes == o.DailyMinutes || len(o.Weekdays) > 7 || len(o.DaysOff) > MaxDaysOff {
		return Options{}, nil, ErrCalendar
	}
	o.Weekdays = slices.Clone(o.Weekdays)
	slices.Sort(o.Weekdays)
	for i, day := range o.Weekdays {
		if day < 1 || day > 7 || i > 0 && day == o.Weekdays[i-1] {
			return Options{}, nil, ErrCalendar
		}
	}
	o.DaysOff = slices.Clone(o.DaysOff)
	slices.Sort(o.DaysOff)
	for i, label := range o.DaysOff {
		day, err := time.Parse(time.DateOnly, label)
		if err != nil || day.Before(first) || !day.Before(first.AddDate(0, 0, Horizon)) || i > 0 && label == o.DaysOff[i-1] {
			return Options{}, nil, ErrCalendar
		}
	}
	var days []string
	for i := range Horizon {
		d := first.AddDate(0, 0, i)
		weekday := (int(d.Weekday())+6)%7 + 1
		if !slices.Contains(o.Weekdays, weekday) {
			continue
		}
		label := d.Format(time.DateOnly)
		if !slices.Contains(o.DaysOff, label) {
			days = append(days, label)
		}
	}
	return o, days, nil
}

func (s *Schedule) arrange(order, blocked []*node, dates []string, budget int) {
	s.Summary.DailyMinutes = budget
	s.Summary.Complete = len(blocked) == 0
	s.Summary.Unscheduled = len(blocked)
	day, used := 0, 0
	for _, n := range order {
		row := n.Task
		left := row.Minutes
		for left > 0 && day < len(dates) {
			if used == 0 {
				s.Days = append(s.Days, Day{Date: dates[day]})
			}
			if row.Start == "" {
				row.Start = dates[day]
			}
			take := min(budget-used, left)
			entry := &s.Days[day]
			entry.Work = append(entry.Work, Block{row.ID, take})
			entry.Used += take
			used += take
			left -= take
			if left == 0 {
				row.Finish = entry.Date
			}
			if used == budget {
				day++
				used = 0
			}
		}
		if row.Finish == "" {
			s.Summary.Complete = false
			s.Summary.Unscheduled++
			row.Issue = "past_horizon"
		}
		if row.Finish != "" && row.Due == "" {
			row.CanFill = true
			s.Summary.Proposed++
		}
		if row.Due != "" && row.Finish > row.Due {
			row.Late = true
			s.Summary.LateTasks++
		}
		s.Tasks = append(s.Tasks, row)
	}
	for _, n := range blocked {
		s.Tasks = append(s.Tasks, n.Task)
	}
	if len(s.Days) > 0 && s.Summary.Complete {
		s.Summary.Finish = s.Days[len(s.Days)-1].Date
		s.Summary.Late = s.Due != "" && s.Summary.Finish > s.Due
	}
}
