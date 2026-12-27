package rules

import (
	"slices"
	"strconv"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

// A reservation is the stock that an existing meal would actually use.
// A pending purchase or an existing shortage cannot reserve more.
type reservation struct {
	on              model.Day
	used, remaining Quantity
}

type pantryReserve map[string][]reservation

func reserve(plan MealPlan) (pantryReserve, bool) {
	result := pantryReserve{}
	for _, meal := range plan.Meals {
		if meal.Issue != "" || len(meal.Ingredients) == 0 {
			return nil, false
		}
		for _, in := range meal.Ingredients {
			if in.Allocation == nil {
				return nil, false
			}
			if in.Allocation.FromStock > 0 {
				result[in.ItemID] = append(result[in.ItemID], reservation{meal.Date, in.Allocation.FromStock, in.Allocation.Remaining})
			}
		}
	}
	return result, true
}

// Subtract existing meals through this date. A later meal's remaining
// stock is also an upper bound on extra use today. Taking the minimum
// preserves every later allocation, including a partial one after daily
// use. A meal after expiry has no stock to protect.
func (p pantryReserve) free(item model.Item, on model.Day) (Quantity, bool) {
	balance, issue := pantryBalance(item, on)
	if issue != "" {
		return 0, false
	}
	if item.Expires != "" && item.Expires < on {
		return 0, true
	}
	for _, hold := range p[item.ID] {
		if hold.on <= on {
			balance -= hold.used
		} else {
			balance = min(balance, hold.remaining)
		}
	}
	return max(0, balance), true
}

// Verify the combined plan through the grocery calculator before offering
// a save. This also enforces its meal, ingredient and response-size limits.
func checkMenu(h *model.Home, base MealPlan, menu Menu) error {
	combined := *h
	combined.Meals = slices.Clone(h.Meals)
	added := map[string]bool{}
	for i, p := range menu.Proposals {
		id := "proposed-menu-meal-" + strconv.Itoa(i)
		added[id] = true
		combined.Meals = append(combined.Meals, model.Meal{ID: id, RecipeID: p.RecipeID, Title: p.Recipe, Date: p.Date, Slot: p.StoredSlot(), Status: model.MealPlan})
	}
	after, err := Forecast(&combined, menu.Today, base.Window)
	if err != nil {
		return err
	}
	original := map[string]PlannedMeal{}
	for _, m := range base.Meals {
		original[m.ID] = m
	}
	for _, m := range after.Meals {
		if added[m.ID] {
			if !m.Covered {
				return model.Conflict(model.MealProblem("check_stock"))
			}
			continue
		}
		old := original[m.ID]
		for i, line := range m.Ingredients {
			if i >= len(old.Ingredients) || line.Allocation == nil || old.Ingredients[i].Allocation == nil ||
				line.ItemID != old.Ingredients[i].ItemID || line.Allocation.FromStock != old.Ingredients[i].Allocation.FromStock {
				return model.Conflict(model.MealProblem("check_stock"))
			}
		}
	}
	return nil
}
