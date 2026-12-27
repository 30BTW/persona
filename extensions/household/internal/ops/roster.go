package ops

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type Assignment struct {
	ChoreID string `json:"chore_id"`
	Person  string `json:"person"`
}

type AssignedChore struct {
	Assignment
	Chore       string `json:"chore"`
	Occurrences int    `json:"occurrences"`
	Minutes     int    `json:"total_minutes"`
}

type AssignedRoster struct {
	From    model.Day       `json:"from"`
	Through model.Day       `json:"through"`
	Updated []AssignedChore `json:"updated"`
}

// AssignChores rechecks every selected pairing under the original storage
// lock. Never take a replacement name, date, or duration from the caller.
func AssignChores(b *kernel.Base, req rules.RosterRequest, revision string, selection []Assignment, now time.Time, loc *time.Location) (AssignedRoster, error) {
	var result AssignedRoster
	err := tx(b, now, loc, func(nb *kernel.Base, sp *kernel.Space, today model.Day) error {
		if len(selection) == 0 || len(selection) > rules.MaxAssignments {
			return model.InvalidParams(model.MealProblem("invalid_assignments"))
		}
		plan, err := rules.PlanRoster(model.Load(sp, loc), today, req)
		if err != nil {
			return err
		}
		if revision == "" || revision != plan.Revision {
			return model.Conflict(model.MealProblem("stale_roster"))
		}
		available := map[string]rules.ChoreLine{}
		for _, row := range plan.Chores {
			if row.Proposed != "" && row.Owner == "" && row.Issue == "" {
				available[row.ID] = row
			}
		}
		result.From, result.Through = plan.Today, plan.Through
		for _, choice := range selection {
			row, ok := available[choice.ChoreID]
			if !ok || choice.Person != row.Proposed {
				return model.Conflict(model.MealProblem("invalid_assignments"))
			}
			delete(available, row.ID)
			result.Updated = append(result.Updated, AssignedChore{Assignment: choice, Chore: row.Name, Occurrences: len(row.Dates), Minutes: row.Minutes * len(row.Dates)})
		}
		for _, row := range result.Updated {
			_, err := sp.PutEntity(nb, kernel.EntityInput{ID: row.ChoreID, Values: map[string]any{"who": row.Person}}, now)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return AssignedRoster{}, err
	}
	return result, nil
}
