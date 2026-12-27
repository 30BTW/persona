package rules

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

const (
	MaxMenuSlots   = 7
	MaxMenuRecipes = 24
	MaxMenuMinutes = 1440
)

type MenuSlot struct {
	Date model.Day `json:"date"`
	Slot string    `json:"slot"`
}
type MenuRequest struct {
	Slots        []MenuSlot `json:"slots"`
	RecipeIDs    []string   `json:"recipe_ids,omitempty"`
	MaxMinutes   int        `json:"max_minutes,omitempty"`
	MaxPerRecipe int        `json:"max_per_recipe,omitempty"`
}
type MenuIngredient struct {
	Ingredient
	Expires   model.Day `json:"expires,omitempty"`
	Available Quantity  `json:"available"`
	Remaining Quantity  `json:"remaining"`
}
type Proposal struct {
	MenuSlot
	RecipeID    string           `json:"recipe_id"`
	Recipe      string           `json:"recipe"`
	Minutes     float64          `json:"minutes,omitempty"`
	UseSoon     int              `json:"use_soon_ingredients"`
	Ingredients []MenuIngredient `json:"ingredients"`
}

type Gap struct {
	MenuSlot
	Reason string `json:"reason"`
}

type Menu struct {
	Today         model.Day  `json:"today"`
	Through       model.Day  `json:"protected_through"`
	SearchLimited bool       `json:"search_limited"`
	Eligible      int        `json:"eligible_recipes"`
	Unscheduled   int        `json:"unscheduled"`
	Protected     int        `json:"protected"`
	Proposals     []Proposal `json:"proposals"`
	Gaps          []Gap      `json:"gaps"`
	CanSave       bool       `json:"can_save"`
	Revision      string     `json:"revision,omitempty"`
}

var slotKeys = []string{"breakfast", "lunch", "dinner", "snack"}

func (s MenuSlot) StoredSlot() string {
	i := slices.Index(slotKeys, s.Slot)
	if i < 0 || i >= len(model.Slots) {
		return ""
	}
	return model.Slots[i]
}

func (r MenuRequest) normalized(today model.Day, k kitchen) (MenuRequest, error) {
	invalid := model.InvalidParams(model.MealProblem("menu_request"))
	if len(r.Slots) < 1 || len(r.Slots) > MaxMenuSlots || r.MaxMinutes < 0 || r.MaxMinutes > MaxMenuMinutes ||
		r.MaxPerRecipe < 0 || r.MaxPerRecipe > MaxMenuSlots || len(r.RecipeIDs) > MaxMenuRecipes {
		return MenuRequest{}, invalid
	}
	if r.MaxPerRecipe == 0 {
		r.MaxPerRecipe = 1
	}
	r.Slots = slices.Clone(r.Slots)
	slices.SortFunc(r.Slots, func(a, b MenuSlot) int {
		return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(slices.Index(slotKeys, a.Slot), slices.Index(slotKeys, b.Slot)))
	})
	for i, slot := range r.Slots {
		if _, ok := model.ParseDay(string(slot.Date)); !ok || slot.Date < today || slot.Date > today.Add(MaxMealDays-1) ||
			slot.StoredSlot() == "" || i > 0 && slot == r.Slots[i-1] {
			return MenuRequest{}, invalid
		}
	}
	r.RecipeIDs = slices.Clone(r.RecipeIDs)
	slices.Sort(r.RecipeIDs)
	for i, id := range r.RecipeIDs {
		if _, ok := k.recipes[id]; !ok || i > 0 && id == r.RecipeIDs[i-1] {
			return MenuRequest{}, invalid
		}
	}
	return r, nil
}

func (r MenuRequest) candidates(k kitchen) ([]RecipeSheet, error) {
	var list []RecipeSheet
	for id, recipe := range k.recipes {
		if len(r.RecipeIDs) > 0 && !slices.Contains(r.RecipeIDs, id) {
			continue
		}
		if r.MaxMinutes > 0 && (recipe.Minutes <= 0 || recipe.Minutes > float64(r.MaxMinutes)) {
			continue
		}
		sheet, err := k.sheet(id)
		if err != nil || !sheet.Complete {
			continue
		}
		if len(list) == MaxMenuRecipes {
			return nil, model.Conflict(model.MealProblem("menu_shortlist"))
		}
		list = append(list, sheet)
	}
	return list, nil
}

type menuItem struct {
	ID, Unit                  string
	HasQty                    bool
	Qty, Daily                float64
	Counted, Updated, Expires model.Day
}

// ProposeMenu protects saved meals across the full grocery forecast, even
// if a request names only tonight. It never reserves or deducts real stock.
func ProposeMenu(h *model.Home, today model.Day, request MenuRequest) (Menu, error) {
	k := kitchenOf(h)
	request, err := request.normalized(today, k)
	if err != nil {
		return Menu{}, err
	}
	forecast, err := Forecast(h, today, MealWindow{Days: MaxMealDays})
	if err != nil {
		return Menu{}, err
	}
	recipes, err := request.candidates(k)
	if err != nil {
		return Menu{}, err
	}
	m := Menu{Today: today, Through: forecast.Through, Protected: len(forecast.Meals),
		Eligible: len(recipes), Proposals: []Proposal{}, Gaps: []Gap{}}
	holds, known := reserve(forecast)
	m.Unscheduled = forecast.Unscheduled
	var slots []MenuSlot
	var rows [][]Proposal
	for _, slot := range request.Slots {
		occupied := slices.ContainsFunc(h.Meals, func(meal model.Meal) bool {
			return meal.Date == slot.Date && meal.Slot == slot.StoredSlot() && meal.Status != model.MealCancel
		})
		if occupied {
			m.Gaps = append(m.Gaps, Gap{slot, "occupied"})
			continue
		}
		if !known {
			m.Gaps = append(m.Gaps, Gap{slot, "check_planned_meals"})
			continue
		}
		slots = append(slots, slot)
		rows = append(rows, choices(k, holds, slot, recipes))
	}
	m.choose(slots, rows, request.MaxPerRecipe)
	slices.SortFunc(m.Gaps, func(a, b Gap) int {
		return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(slices.Index(slotKeys, a.Slot), slices.Index(slotKeys, b.Slot)))
	})
	m.CanSave = len(m.Proposals) > 0
	if m.CanSave {
		if err := checkMenu(h, forecast, m); err != nil {
			return Menu{}, err
		}
	}
	if data, err := json.Marshal(m); err != nil || len(data) > 60<<10 {
		return Menu{}, model.Conflict(model.MealProblem("too_many"))
	}
	// Bind stock facts even when a later reservation leaves the same free
	// amount after a recount. Exclude private notes and unrelated items.
	items := map[string]menuItem{}
	for _, p := range m.Proposals {
		for _, in := range p.Ingredients {
			item := k.items[in.ItemID]
			items[item.ID] = menuItem{item.ID, item.Unit, item.HasQty, item.Qty, item.Daily, item.Counted, item.Updated, item.Expires}
		}
	}
	m.Revision, err = planRevision("pantry-menu-v1", struct {
		Request  MenuRequest
		Menu     Menu
		Forecast string
		Items    map[string]menuItem
	}{request, m, forecast.Revision, items})
	return m, err
}
