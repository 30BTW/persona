package ops

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type ScheduledMeal struct {
	rules.MenuSlot
	MealID   string `json:"meal_id"`
	RecipeID string `json:"recipe_id"`
	Recipe   string `json:"recipe"`
}

type MenuResult struct {
	Added         []ScheduledMeal `json:"added"`
	Skipped       int             `json:"skipped"`
	Unscheduled   int             `json:"unscheduled"`
	SearchLimited bool            `json:"search_limited"`
}

// SaveMenu derives the exact meal list inside the storage transaction.
// A caller can neither substitute a recipe nor force an occupied slot.
func SaveMenu(b *kernel.Base, request rules.MenuRequest, revision string, now time.Time, loc *time.Location) (MenuResult, error) {
	var result MenuResult
	err := tx(b, now, loc, func(nb *kernel.Base, sp *kernel.Space, today model.Day) error {
		menu, err := rules.ProposeMenu(model.Load(sp, loc), today, request)
		if err != nil {
			return err
		}
		if revision == "" || revision != menu.Revision {
			return model.Conflict(model.MealProblem("stale_plan"))
		}
		if !menu.CanSave {
			return model.Conflict(model.MealProblem("no_menu"))
		}
		result.Skipped = len(menu.Gaps)
		result.Unscheduled = menu.Unscheduled
		result.SearchLimited = menu.SearchLimited
		for _, p := range menu.Proposals {
			meal, err := save(sp, nb, kernel.EntityInput{Type: model.TMeal, Title: strPtr(p.Recipe), Values: map[string]any{
				"date": string(p.Date), "slot": p.StoredSlot(), "recipe": []string{p.RecipeID},
			}}, now, today)
			if err != nil {
				return err
			}
			result.Added = append(result.Added, ScheduledMeal{MenuSlot: p.MenuSlot, MealID: meal.ID, RecipeID: p.RecipeID, Recipe: p.Recipe})
		}
		return nil
	})
	if err != nil {
		return MenuResult{}, err
	}
	return result, nil
}
