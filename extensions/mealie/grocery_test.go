package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func groceryUUID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func groceryFood(n int, name string) *groceryIdentity {
	return &groceryIdentity{ID: groceryUUID(n), Name: name}
}

func measured(food, unit *groceryIdentity, quantity string) groceryIngredient {
	return groceryIngredient{Food: food, Unit: unit, Quantity: json.RawMessage(quantity)}
}

func groceryTestRecipe(n int, servings string, lines ...groceryIngredient) groceryRecipe {
	return groceryRecipe{ID: groceryUUID(100 + n), Slug: fmt.Sprintf("meal-%d", n), Name: fmt.Sprintf("Meal %d", n),
		Servings: json.RawMessage(servings), Updated: "v1", Ingredients: lines}
}

func groceryRequestFor(recipes []groceryRecipe) groceryRequest {
	q := groceryRequest{Section: "all"}
	for _, recipe := range recipes {
		q.Recipes = append(q.Recipes, groceryChoice{Slug: recipe.Slug})
	}
	return q
}

func mustGroceries(t *testing.T, recipes []groceryRecipe, q groceryRequest) groceryReport {
	t.Helper()
	r, err := planGroceries(q, recipes, "connection")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestGroceryAdjustsServingsCombinesMatchingUnitsAndKeepsNotes(t *testing.T) {
	flour, egg := groceryFood(1, "Flour"), groceryFood(2, "Egg")
	gram, cup := groceryFood(10, "g"), groceryFood(11, "cup")
	eggs := measured(egg, nil, "1")
	eggs.Note = "beaten"
	recipes := []groceryRecipe{
		groceryTestRecipe(1, "4", measured(flour, gram, "101.25"), measured(flour, cup, "0.5"), measured(egg, nil, "2")),
		groceryTestRecipe(2, "2", measured(flour, gram, "0.125"), eggs, measured(egg, nil, "3")),
	}
	q := groceryRequestFor(recipes)
	q.Recipes[0].Servings = 2
	q.Recipes[1].Batches = 3
	r := mustGroceries(t, recipes, q)
	if r.Counts.Lines != 6 || r.Counts.Measured != 6 || r.Counts.Checklist != 4 || r.Counts.Review != 0 ||
		r.Matches != 4 || len(r.Rows) != 4 || r.Recipes[0].Multiplier != "0.5" || r.Recipes[1].Multiplier != "3" {
		t.Fatalf("wrong source or combined counts: %+v", r)
	}
	assert := func(name, unit, note, total string, want []grocerySource) {
		t.Helper()
		i := slices.IndexFunc(r.Rows, func(row groceryRow) bool { return row.Food == name && row.Unit == unit && row.Note == note })
		if i < 0 || r.Rows[i].Quantity != total || !reflect.DeepEqual(r.Rows[i].Sources, want) {
			t.Fatal(name, unit, r.Rows)
		}
	}
	assert("Flour", "g", "", "51", []grocerySource{{1, 1}, {2, 1}})
	assert("Flour", "cup", "", "0.25", []grocerySource{{1, 2}})
	assert("Egg", "", "", "10", []grocerySource{{1, 3}, {2, 3}})
	assert("Egg", "", "beaten", "3", []grocerySource{{2, 2}})
}

func TestGroceryNeverMergesNamesOrUnknownUnitsByGuess(t *testing.T) {
	a, b := groceryFood(1, "Rice"), groceryFood(2, "Rice")
	x, y := groceryFood(3, "cup"), groceryFood(4, "cup")
	anonymous := &groceryIdentity{Name: "Rice"}
	unit := &groceryIdentity{Name: "cup"}
	recipes := []groceryRecipe{groceryTestRecipe(1, "2",
		measured(a, x, "1"), measured(a, y, "2"), measured(b, x, "3"), measured(anonymous, x, "4"),
		measured(anonymous, x, "5"), measured(a, unit, "6"), measured(a, unit, "7"),
	)}
	r := mustGroceries(t, recipes, groceryRequestFor(recipes))
	if len(r.Rows) != 7 || r.Counts.Separate != 4 || r.Counts.Measured != 7 || r.Counts.Review != 0 {
		t.Fatal(r)
	}
	for _, row := range r.Rows {
		if len(row.Sources) != 1 || row.Quantity != fmt.Sprint(row.Sources[0].Line) {
			t.Fatal(row)
		}
		if (row.Sources[0].Line >= 4) != (row.Kind == "separate") {
			t.Fatal("uncertain identity was merged", row)
		}
	}
}

func TestGroceryUsesExactArithmeticBeforeRounding(t *testing.T) {
	beans := groceryFood(2, "Beans")
	recipes := []groceryRecipe{
		groceryTestRecipe(1, "3", measured(beans, nil, "0.1"), measured(beans, nil, "0.2")),
		groceryTestRecipe(2, "3", measured(groceryFood(3, "Carrot"), nil, "1")),
	}
	q := groceryRequestFor(recipes)
	q.Recipes[0].Servings, q.Recipes[1].Servings = 1, 1
	r := mustGroceries(t, recipes, q)
	if len(r.Rows) != 2 || r.Rows[0].Quantity != "0.1" || r.Rows[1].Quantity != "1/3" || r.Recipes[0].Multiplier != "1/3" {
		t.Fatal("rounded an intermediate fraction", r)
	}
	for _, sample := range []struct{ raw, want string }{
		{"1e-6", "0.000001"}, {"0.1000", "0.1"}, {"10.125", "10.125"}, {"1e3", "1000"},
	} {
		n := groceryNumber(json.RawMessage(sample.raw))
		if n == nil || groceryAmount(n) != sample.want {
			t.Error(sample)
		}
	}
	for _, raw := range []string{"", "0", "-1", "null", "1e999999999", "1.2.3", "1000001", "1e-900", `"a pinch"`, `"2"`, "true"} {
		if groceryNumber(json.RawMessage(raw)) != nil {
			t.Error("accepted", raw)
		}
	}
	if got := groceryAmount(big.NewRat(1, 20000000)); got != "1/20000000" {
		t.Fatal("rounded tiny amount to zero", got)
	}
}

func TestGroceryManualReviewIsSeparateFromShoppingTotals(t *testing.T) {
	spice := groceryFood(1, "Spice")
	nested := measured(spice, nil, "3")
	nested.Referenced = json.RawMessage(`{"slug":"private-other"}`)
	free := groceryIngredient{Original: "salt to taste"}
	noYield := groceryTestRecipe(2, "0", measured(spice, nil, "2"))
	recipes := []groceryRecipe{
		groceryTestRecipe(1, "2",
			measured(spice, nil, "0"), measured(spice, nil, "null"), free, nested,
			measured(spice, nil, "-1"), measured(spice, nil, "1.25")),
		noYield,
	}
	q := groceryRequestFor(recipes)
	q.Recipes[1].Servings = 6
	r := mustGroceries(t, recipes, q)
	if r.Counts.Lines != 7 || r.Counts.Review != 6 || r.Counts.Measured != 1 || r.Counts.Checklist != 1 ||
		r.Recipes[1].Issue != "missing_servings" || r.Recipes[1].Multiplier != "" {
		t.Fatal(r)
	}
	q.Section = "review"
	review := mustGroceries(t, recipes, q)
	if review.Counts != r.Counts || len(review.Rows) != 6 || review.Matches != 6 {
		t.Fatal(review)
	}
	reasons := map[string]int{}
	for _, row := range review.Rows {
		if row.Kind != "review" || row.Quantity != "" || row.Reason == "" || len(row.Sources) != 1 {
			t.Fatal(row)
		}
		reasons[row.Reason]++
		if row.Sources[0].Line == 3 && row.Original != "salt to taste" {
			t.Fatal(row)
		}
	}
	if reasons["referenced_recipe"] != 1 || reasons["missing_servings"] != 1 {
		t.Fatal(reasons)
	}
	q.Section = "checklist"
	only := mustGroceries(t, recipes, q)
	if len(only.Rows) != 1 || only.Rows[0].Quantity != "1.25" || only.Counts.Review != 6 {
		t.Fatal(only)
	}
	q.Recipes[1].Servings = 0
	q.Recipes[1].Batches = 2
	scaled := mustGroceries(t, recipes, q)
	if len(scaled.Rows) != 1 || scaled.Rows[0].Quantity != "5.25" || scaled.Counts.Review != 5 {
		t.Fatal(scaled)
	}
}

func TestGroceryContinuesWithoutLosingSources(t *testing.T) {
	var rows []groceryIngredient
	for i := 1; i <= groceryPageSize+4; i++ {
		rows = append(rows, measured(groceryFood(i, fmt.Sprintf("item %02d", i)), nil, "1"))
	}
	recipes := []groceryRecipe{groceryTestRecipe(1, "2", rows...)}
	q := groceryRequestFor(recipes)
	first := mustGroceries(t, recipes, q)
	if first.Next != groceryPageSize || len(first.Rows) != first.Next || first.Matches != len(rows) {
		t.Fatal(first)
	}
	q.Offset, q.Revision = first.Next, first.Revision
	second := mustGroceries(t, recipes, q)
	if len(second.Rows) != 4 || second.Counts != first.Counts || second.Revision != first.Revision || second.Next != 0 {
		t.Fatal(second)
	}
	for _, edit := range []string{"source", "updated", "selection", "segment", "connection"} {
		t.Run(edit, func(t *testing.T) {
			copyQ := q
			copyQ.Recipes = slices.Clone(q.Recipes)
			copyRecipes := slices.Clone(recipes)
			copyRecipes[0].Ingredients = slices.Clone(rows)
			scope := "connection"
			switch edit {
			case "source":
				copyRecipes[0].Ingredients[0].Quantity = json.RawMessage("3")
			case "updated":
				copyRecipes[0].Updated = "v2"
			case "selection":
				copyQ.Recipes[0].Batches = 2
			case "segment":
				copyQ.Section = "checklist"
			case "connection":
				scope = "other"
			}
			if result, err := planGroceries(copyQ, copyRecipes, scope); !errors.Is(err, errGroceryChanged) || len(result.Rows) > 0 {
				t.Fatal("accepted stale continuation", err)
			}
		})
	}
}

func TestGroceryBoundedChecklistSurvivesEscaping(t *testing.T) {
	ingredients := make([]groceryIngredient, 60)
	for i := range ingredients {
		ingredients[i] = measured(groceryFood(i+1, strings.Repeat("<&>", 45)), nil, "1.5")
		ingredients[i].Note = strings.Repeat("🫛", 80)
	}
	recipes := []groceryRecipe{groceryTestRecipe(1, "2", ingredients...)}
	q := groceryRequestFor(recipes)
	seen := map[int]bool{}
	for {
		r := mustGroceries(t, recipes, q)
		data, _ := json.Marshal(r)
		if len(data) > maxGroceryResultBytes || len(r.Rows) == 0 {
			t.Fatal("invalid page", len(data))
		}
		for _, row := range r.Rows {
			line := row.Sources[0].Line
			if seen[line] {
				t.Fatal("repeated row", line)
			}
			seen[line] = true
		}
		if r.Next == 0 {
			break
		}
		q.Offset, q.Revision = r.Next, r.Revision
	}
	if len(seen) != 60 {
		t.Fatal("lost an ingredient", len(seen))
	}
}
