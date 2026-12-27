package ops

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

func TestMenuSavePreservesMealsStockAndShopping(t *testing.T) {
	f := cookingHome(t)
	f.amounts(t, .1, .1)
	req := rules.MenuRequest{MaxPerRecipe: 2, Slots: []rules.MenuSlot{{Date: today, Slot: "breakfast"}, {Date: today, Slot: "lunch"}, {Date: today.Add(1), Slot: "dinner"}}}
	before := homeOf(t, f.b)
	proposal, err := rules.ProposeMenu(before, today, req)
	if err != nil || len(proposal.Proposals) != 2 {
		t.Fatal(err, proposal)
	}
	if _, err := SaveMenu(f.b, req, proposal.Revision, now.AddDate(0, 0, 1), shanghai); err == nil {
		t.Fatal("accepted on next day")
	}
	if !reflect.DeepEqual(before, homeOf(t, f.b)) {
		t.Fatal("changed on failure")
	}
	result, err := SaveMenu(f.b, req, proposal.Revision, now, shanghai)
	if err != nil || len(result.Added) != 2 || result.Skipped != 1 {
		t.Fatal(err, result)
	}
	after := homeOf(t, f.b)
	if len(after.Meals) != 3 || after.Meals[0] != before.Meals[0] || !reflect.DeepEqual(after.Items, before.Items) || !reflect.DeepEqual(after.Buys, before.Buys) {
		t.Fatal(after)
	}
	for i, saved := range result.Added {
		meal := after.Meals[i+1]
		if meal.ID != saved.MealID || meal.Status != model.MealPlan || meal.RecipeID != f.recipe || meal.Slot != proposal.Proposals[i].StoredSlot() || meal.Date != saved.Date {
			t.Fatal(meal)
		}
	}
	stable, _ := json.Marshal(f.b)
	if _, err := SaveMenu(f.b, req, proposal.Revision, now, shanghai); err == nil {
		t.Fatal("reused stale preview")
	}
	if fresh, _ := json.Marshal(f.b); !bytes.Equal(stable, fresh) {
		t.Fatal("second save changed the home")
	}
	for _, meal := range f.plan(t, "").Meals {
		if !meal.Covered {
			t.Fatal(meal)
		}
	}
}

func TestMenuRejectsConcurrentEditsBeforeAddingAnything(t *testing.T) {
	for _, edit := range []string{"stock", "schedule", "recipe", "request"} {
		t.Run(edit, func(t *testing.T) {
			f := cookingHome(t)
			f.amounts(t, .075, .1)
			req := rules.MenuRequest{MaxPerRecipe: 2, Slots: []rules.MenuSlot{{Date: today, Slot: "lunch"}, {Date: today.Add(1), Slot: "lunch"}}}
			p, err := rules.ProposeMenu(homeOf(t, f.b), today, req)
			if err != nil || !p.CanSave {
				t.Fatal(err, p)
			}
			switch edit {
			case "stock":
				if _, err := Use(f.b, f.grain, .05, now, shanghai); err != nil {
					t.Fatal(err)
				}
			case "recipe":
				f.amounts(t, .08, .1)
			case "schedule":
				create(t, f.b, model.TMeal, "Elsewhere", map[string]any{"date": string(today.Add(1)), "slot": model.Slots[1]})
			case "request":
				req.Slots[1].Slot = "dinner"
			}
			old, _ := json.Marshal(f.b)
			if _, err := SaveMenu(f.b, req, p.Revision, now, shanghai); err == nil {
				t.Fatal("accepted stale menu")
			}
			if fresh, _ := json.Marshal(f.b); !bytes.Equal(old, fresh) {
				t.Fatal("partial change")
			}
		})
	}
}
