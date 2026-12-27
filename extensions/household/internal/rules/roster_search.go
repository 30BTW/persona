package rules

import (
	"cmp"
	"slices"
)

// Retain only the best partial assignments at each step. Each candidate
// stores small integer day totals and one owner index per chore.
const rosterWidth = 32

type rosterCandidate struct {
	used                  [MaxPeople][MaxRosterDays]uint16
	owners                [MaxChores]uint8
	assigned, occurrences int
	imbalance             int64
}

type rosterJob struct {
	row     int
	cost    int
	days    []int
	choices []int
}

func (r *Roster) jobs() []rosterJob {
	var jobs []rosterJob
	for index, row := range r.Chores {
		if row.Owner != "" || row.Issue != "" {
			continue
		}
		job := rosterJob{row: index, cost: row.Minutes}
		for _, date := range row.Dates {
			job.days = append(job.days, date.Sub(r.Today))
		}
		for person, load := range r.People {
			if slices.ContainsFunc(job.days, func(day int) bool { return load.Days[day].Remaining < job.cost }) {
				continue
			}
			job.choices = append(job.choices, person)
		}
		jobs = append(jobs, job)
	}
	// Consider constrained work first. Retain chronological input order
	// when both the choice count and total work are equal.
	slices.SortStableFunc(jobs, func(a, b rosterJob) int {
		return cmp.Or(cmp.Compare(len(a.choices), len(b.choices)), cmp.Compare(b.cost*len(b.days), a.cost*len(a.days)))
	})
	return jobs
}

// Square each day's occupied share of that person's budget. The existing
// load contributes a constant. Only changes to that load affect ranking.
func occupiedCost(used, available int) int64 {
	basisPoints := int64(used) * 10000 / int64(available)
	return basisPoints * basisPoints
}

func (c rosterCandidate) assign(person int, load PersonLoad, job rosterJob) (rosterCandidate, bool) {
	for _, index := range job.days {
		day := load.Days[index]
		used := int(c.used[person][index])
		if used+job.cost > day.Remaining {
			return rosterCandidate{}, false
		}
		c.imbalance += occupiedCost(day.Existing+used+job.cost, day.Available) - occupiedCost(day.Existing+used, day.Available)
		c.used[person][index] += uint16(job.cost)
	}
	c.owners[job.row] = uint8(person + 1)
	c.assigned++
	c.occurrences += len(job.days)
	return c, true
}

func (r *Roster) suggest() {
	current := []rosterCandidate{{}}
	for _, job := range r.jobs() {
		next := make([]rosterCandidate, 0, len(current)*(1+len(job.choices)))
		for _, state := range current {
			for _, person := range job.choices {
				candidate, ok := state.assign(person, r.People[person], job)
				if ok {
					next = append(next, candidate)
				}
			}
			// Leaving this chore open might let several others fit.
			next = append(next, state)
		}
		slices.SortStableFunc(next, func(a, b rosterCandidate) int {
			return cmp.Or(cmp.Compare(b.assigned, a.assigned), cmp.Compare(b.occurrences, a.occurrences), cmp.Compare(a.imbalance, b.imbalance))
		})
		if len(next) > rosterWidth {
			next = next[:rosterWidth]
			r.SearchLimited = true
		}
		current = next
	}
	best := current[0]
	for i := range r.Chores {
		row := &r.Chores[i]
		if row.Owner != "" || row.Issue != "" {
			continue
		}
		if best.owners[i] == 0 {
			row.Issue = "no_capacity"
			continue
		}
		person := &r.People[int(best.owners[i])-1]
		row.Proposed = person.Name
		r.Proposed++
		for _, date := range row.Dates {
			day := &person.Days[date.Sub(r.Today)]
			day.Proposed += row.Minutes
			day.Remaining -= row.Minutes
			person.ProposedMinutes += row.Minutes
		}
	}
}
