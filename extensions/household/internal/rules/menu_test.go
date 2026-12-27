package rules

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

func dinners(days ...int) MenuRequest {
	var r MenuRequest
	for _, n := range days {
		r.Slots = append(r.Slots, MenuSlot{Date: planDay.Add(n), Slot: "dinner"})
	}
	return r
}

func planMenu(t *testing.T, h *model.Home, r MenuRequest) Menu {
	t.Helper()
	before, _ := json.Marshal(h)
	menu, err := ProposeMenu(h, planDay, r)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(h)
	if string(before) != string(after) || len(menu.Revision) != 64 {
		t.Fatal("menu mutated data or has no revision")
	}
	return menu
}

func TestMenuProtectsLaterMealsAndIgnoresPendingPurchases(t *testing.T) {
	h := pantry()
	h.Meals[0].Date = planDay.Add(1)
	h.Buys = []model.Buy{{ID: "buy", ItemID: "grain", Status: model.BuyTodo, Amount: 2, Unit: "kg"}}
	h.Items[0].Qty = .79
	r := dinners(0)
	m := planMenu(t, h, r)
	if m.CanSave || len(m.Proposals) != 0 || m.Protected != 1 || m.Gaps[0].Reason != "insufficient_stock" {
		t.Fatal(m)
	}
	h.Items[0].Qty = .8
	m = planMenu(t, h, r)
	if !m.CanSave || len(m.Proposals) != 1 || m.Proposals[0].RecipeID != "bowl" {
		t.Fatal(m)
	}
	grain := m.Proposals[0].Ingredients[0]
	if grain.Available != 400 || grain.Amount != 400 || grain.Remaining != 0 {
		t.Fatal(grain)
	}
	h.Items[0].Daily = .001
	if planMenu(t, h, r).CanSave {
		t.Fatal("daily use consumed tomorrow's reserve")
	}
	h.Items[0].Qty = .801
	next := planMenu(t, h, r)
	if !next.CanSave || m.Revision == next.Revision {
		t.Fatal(next)
	}
	if !reflect.DeepEqual(r.Slots, dinners(0).Slots) || !slices.Equal(h.Recipes[0].Needs, []string{"grain", "milk"}) || strings.Contains(m.Revision, "grain") {
		t.Fatal("unexpected change")
	}
}

func TestMenuChoosesTwoMealsOverOneAndRespectsExpiry(t *testing.T) {
	h := pantry()
	h.Meals = nil
	h.Items[0].Qty = .4
	h.Items[1].Qty = .5
	h.Items[1].Expires = planDay
	for i, name := range []string{"bread", "latte"} {
		item := h.Items[i]
		h.Recipes = append(h.Recipes, model.Recipe{ID: name, Title: name, Minutes: 10, Needs: []string{item.ID}})
		h.Amounts = append(h.Amounts, model.RecipeAmount{RecipeID: name, ItemID: item.ID, Amount: item.Qty, Unit: item.Unit})
	}
	request := dinners(1, 0)
	menu := planMenu(t, h, request)
	if len(menu.Proposals) != 2 || menu.Proposals[0].RecipeID != "latte" || menu.Proposals[1].RecipeID != "bread" || menu.SearchLimited ||
		menu.Proposals[0].Date != planDay || menu.Proposals[0].UseSoon != 1 {
		t.Fatal(menu)
	}
	if request.Slots[0].Date != planDay.Add(1) {
		t.Fatal("reordered caller input")
	}
	slices.Reverse(h.Recipes)
	if other := planMenu(t, h, dinners(0, 1)); !reflect.DeepEqual(menu, other) {
		t.Fatal(other)
	}
	request.RecipeIDs = []string{"bowl"}
	limited := planMenu(t, h, request)
	if len(limited.Proposals) != 1 || limited.Proposals[0].RecipeID != "bowl" || limited.Gaps[0].Reason != "insufficient_stock" {
		t.Fatal(limited)
	}
	request.MaxMinutes = 15
	if planMenu(t, h, request).CanSave {
		t.Fatal("unknown cooking time passed the filter")
	}
	request.RecipeIDs = nil
	request.MaxMinutes = 9
	if planMenu(t, h, request).CanSave {
		t.Fatal("too slow")
	}
	request.MaxMinutes = 10
	if m := planMenu(t, h, request); len(m.Proposals) != 2 {
		t.Fatal(m)
	}
}

func TestMenuRespectsOccupiedSlotsAndIncompleteReservations(t *testing.T) {
	h := pantry()
	h.Items[0].Qty = 2
	h.Meals = append(h.Meals,
		model.Meal{ID: "done", Date: planDay, Slot: model.Slots[1], Status: model.MealDone},
		model.Meal{ID: "canceled", Date: planDay, Slot: model.Slots[2], Status: model.MealCancel},
		model.Meal{ID: "unscheduled", RecipeID: "bowl", Status: model.MealPlan})
	r := MenuRequest{Slots: []MenuSlot{{planDay, "dinner"}, {planDay, "lunch"}, {planDay, "breakfast"}}}
	m := planMenu(t, h, r)
	if m.Unscheduled != 1 || len(m.Gaps) != 2 || m.Gaps[0].Reason != "occupied" || m.Gaps[1].Reason != "occupied" ||
		len(m.Proposals) != 1 || m.Proposals[0].Slot != "dinner" || !m.CanSave {
		t.Fatal(m)
	}
	h.Meals = append(h.Meals, model.Meal{ID: "no-dish", Date: planDay.Add(13), Status: model.MealPlan})
	if result := planMenu(t, h, dinners(0)); result.CanSave || result.Gaps[0].Reason != "check_planned_meals" {
		t.Fatal(result)
	}
	h.Meals[4].Date = planDay.Add(14)
	if result := planMenu(t, h, dinners(0)); !result.CanSave {
		t.Fatal(result)
	}
	h.Amounts = h.Amounts[:1]
	if result := planMenu(t, h, dinners(0)); result.CanSave || result.Eligible != 0 {
		t.Fatal(result)
	}
}

func TestMenuBoundedDeterministicSearchAndValidation(t *testing.T) {
	h := pantry()
	h.Meals = nil
	h.Items[0].Qty = 10
	h.Items[1].Qty = 10
	h.Items[1].Expires = ""
	invalid := []MenuRequest{{}, dinners(0, 0), dinners(-1), dinners(14), dinners(0, 1, 2, 3, 4, 5, 6, 7),
		{Slots: []MenuSlot{{"2028-02-30", "dinner"}}}, {Slots: []MenuSlot{{planDay, "tea"}}}}
	for _, ids := range [][]string{{"bowl", "bowl"}, {"unknown"}} {
		r := dinners(0)
		r.RecipeIDs = ids
		invalid = append(invalid, r)
	}
	for _, r := range invalid {
		if _, err := ProposeMenu(h, planDay, r); err == nil {
			t.Fatalf("accepted %+v", r)
		}
	}
	r := dinners(0, 1, 2, 3, 4, 5, 6)
	if m := planMenu(t, h, r); len(m.Proposals) != 1 || m.Proposals[0].Date != planDay {
		t.Fatal(m)
	}
	r.MaxPerRecipe = 2
	if m := planMenu(t, h, r); len(m.Proposals) != 2 || m.Proposals[1].Ingredients[0].Remaining != 9200 {
		t.Fatal(m)
	}
	for i := range MaxMenuRecipes {
		id := string(rune('a' + i))
		h.Recipes = append(h.Recipes, model.Recipe{ID: id, Title: id, Needs: []string{"grain"}})
		h.Amounts = append(h.Amounts, model.RecipeAmount{RecipeID: id, ItemID: "grain", Unit: "kg", Amount: 1})
		r.RecipeIDs = append(r.RecipeIDs, id)
	}
	if _, err := ProposeMenu(h, planDay, dinners(0)); err == nil {
		t.Fatal("too many candidates")
	}
	m := planMenu(t, h, r)
	if !m.SearchLimited || len(m.Proposals) != 7 || !reflect.DeepEqual(m, planMenu(t, h, r)) {
		t.Fatal(m)
	}
}

func TestMenuStaysWithinGroceryForecastAndKeepsPartialAllocations(t *testing.T) {
	h := pantry()
	h.Items[0].Qty = .65
	h.Items[1].Expires = ""
	h.Meals[0].Date = planDay.Add(2)
	h.Items[0].Daily = .15
	h.Amounts[0].Amount = .4
	h.Recipes = append(h.Recipes, model.Recipe{ID: "small", Title: "Side", Needs: []string{"grain"}})
	h.Amounts = append(h.Amounts, model.RecipeAmount{ID: "s", RecipeID: "small", ItemID: "grain", Unit: "kg", Amount: .01})
	if m := planMenu(t, h, dinners(0)); m.CanSave {
		t.Fatal("stole grain from a meal with a shortage", m)
	}
	h.Items[0].Daily = 0
	h.Items[0].Qty = 100
	h.Items[1].Qty = 100
	for len(h.Meals) < maxPlanMeals {
		h.Meals = append(h.Meals, model.Meal{ID: "planned-" + string(rune(100+len(h.Meals))), RecipeID: "bowl", Status: model.MealPlan, Date: planDay, Slot: model.Slots[0]})
	}
	if _, err := ProposeMenu(h, planDay, dinners(1)); err == nil {
		t.Fatal("saving would make the grocery forecast unreadable")
	}
}
