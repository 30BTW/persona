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

func pantryFoods() []groceryRecipe {
	flour := groceryFood(1, "Flour")
	grams := groceryFood(100, "g")
	first := measured(flour, grams, "100")
	second := measured(flour, grams, "20")
	second.Note = "for dusting"
	other := measured(groceryFood(2, "Milk"), groceryFood(101, "L"), "0.5")
	return []groceryRecipe{
		groceryTestRecipe(1, "3", first, second, other, measured(groceryFood(3, "Onion"), nil, "1")),
		groceryTestRecipe(2, "2", measured(flour, grams, "50"), measured(&groceryIdentity{Name: "Rice"}, nil, "1"),
			groceryIngredient{Original: "Salt to taste"}),
	}
}

func TestGroceryRevisionUsesEffectiveBatchAcrossOffsets(t *testing.T) {
	rows := make([]groceryIngredient, groceryPageSize+2)
	for i := range rows {
		rows[i] = measured(groceryFood(i+1, fmt.Sprintf("food-%02d", i)), nil, "1")
	}
	recipes := []groceryRecipe{groceryTestRecipe(1, "2", rows...)}
	raw := []string{`{"recipes":[{"slug":"meal-1"}]}`, `{"section":"all","recipes":[{"batches":1,"slug":"meal-1"}]}`}
	for i, input := range raw {
		firstRequest, err := readGroceryRequest(json.RawMessage(input))
		if err != nil {
			t.Fatal(err)
		}
		before := slices.Clone(firstRequest.Recipes)
		first := mustGroceries(t, recipes, firstRequest)
		if !slices.Equal(before, firstRequest.Recipes) {
			t.Fatal("revision calculation mutated the caller's selection")
		}
		secondRequest, err := readGroceryRequest(json.RawMessage(raw[1-i]))
		if err != nil {
			t.Fatal(err)
		}
		secondRequest.Offset, secondRequest.Revision = first.Next, first.Revision
		last := mustGroceries(t, recipes, secondRequest)
		if last.Revision != first.Revision || len(last.Rows) != 2 || last.Rows[0].Number != groceryPageSize+1 ||
			last.Rows[1].Number != len(rows) || last.Next != 0 {
			t.Fatal("one-batch continuation changed pages", last)
		}
		for _, changed := range []groceryChoice{{Slug: "meal-1", Batches: 2}, {Slug: "meal-1", Servings: 2}} {
			secondRequest.Recipes[0] = changed
			if _, err := planGroceries(secondRequest, recipes, "connection"); !errors.Is(err, errGroceryChanged) {
				t.Fatal("an explicit serving target or different batch count reused a page", err)
			}
		}
	}
}

func pantryQueryFor(t *testing.T, recipes []groceryRecipe, stock ...pantryCount) pantryQuery {
	t.Helper()
	base := groceryRequestFor(recipes)
	first := mustGroceries(t, recipes, base)
	base.Revision = first.Revision
	return pantryQuery{source: base, counts: stock}
}

func TestPantryBalancesOnlyExplicitRowsWithoutCrossingPreparations(t *testing.T) {
	recipes := pantryFoods()
	q := pantryQueryFor(t, recipes, pantryCount{Row: 1, Quantity: "140.5", Unit: "g"},
		pantryCount{Row: 3, Quantity: "3/4", Unit: "L"}, pantryCount{Row: 4, Quantity: "0"})
	r, err := balanceGroceries(q, recipes, "connection")
	if err != nil || len(r.Rows) != 6 || r.Checked != 3 || r.Short != 2 || r.Covered != 1 || r.Unchecked != 1 || r.Manual != 2 {
		t.Fatal(r, err)
	}
	flour, other, milk, onion, rice, salt := r.Rows[0], r.Rows[1], r.Rows[2], r.Rows[3], r.Rows[4], r.Rows[5]
	if flour.Quantity != "150" || flour.Used != "140.5" || flour.Needed != "9.5" || flour.Surplus != "0" ||
		len(flour.Sources) != 2 || flour.State != "short" || !flour.CanCount {
		t.Fatal(flour)
	}
	if other.Note != "for dusting" || other.State != "unchecked" || other.Needed != "" || other.OnHand != "" || other.Quantity != "20" {
		t.Fatal(other)
	}
	if milk.State != "covered" || milk.Used != "0.5" || milk.Surplus != "0.25" || milk.Needed != "0" {
		t.Fatal(milk)
	}
	if onion.OnHand != "0" || onion.Needed != "1" || onion.State != "short" {
		t.Fatal(onion)
	}
	for _, row := range []pantryRow{rice, salt} {
		if row.CanCount || row.State != "manual" || row.Used != "" || row.Needed != "" {
			t.Fatal("unknown stock treated as zero", row)
		}
	}
	if r.SourceRevision != q.source.Revision || len(r.Revision) != 64 || r.Revision == r.SourceRevision {
		t.Fatal("missing separate guard")
	}
}

func TestPantryNoRoundingUntilAfterSubtraction(t *testing.T) {
	food := groceryFood(1, "Onion")
	recipes := []groceryRecipe{groceryTestRecipe(1, "3", measured(food, nil, "1"))}
	for _, tc := range []struct{ available, used, left, spare string }{
		{"1/6", "1/6", "1/6", "0"}, {"1/3", "1/3", "0", "0"}, {"0.5", "1/3", "0", "1/6"},
		{"0.333333", "0.333333", "1/3000000", "0"},
	} {
		source := groceryRequestFor(recipes)
		source.Recipes[0].Servings = 1
		source.Revision = mustGroceries(t, recipes, source).Revision
		r, err := balanceGroceries(pantryQuery{source: source, counts: []pantryCount{{Row: 1, Quantity: tc.available}}}, recipes, "connection")
		if err != nil {
			t.Fatal(err)
		}
		got := r.Rows[0]
		if got.Used != tc.used || got.Needed != tc.left || got.Surplus != tc.spare {
			t.Error(tc, got)
		}
		parse := func(v string) *big.Rat {
			n, ok := new(big.Rat).SetString(v)
			if !ok {
				t.Fatal("non-numeric result", v)
			}
			return n
		}
		if new(big.Rat).Add(parse(got.Used), parse(got.Needed)).Cmp(parse(got.Quantity)) != 0 ||
			new(big.Rat).Add(parse(got.Used), parse(got.Surplus)).Cmp(parse(got.OnHand)) != 0 {
			t.Fatal("amounts did not reconcile", got)
		}
	}
}

func TestPantryRejectsWrongUnitsUnknownIdentitiesAndChangedData(t *testing.T) {
	recipes := pantryFoods()
	for _, choice := range []pantryCount{
		{Row: 1, Quantity: "5", Unit: "kg"}, {Row: 1, Quantity: "5"}, {Row: 4, Quantity: "1", Unit: "piece"},
		{Row: 5, Quantity: "1"}, {Row: 6, Quantity: "1"}, {Row: 7, Quantity: "1"},
	} {
		q := pantryQueryFor(t, recipes, choice)
		if r, err := balanceGroceries(q, recipes, "connection"); !errors.Is(err, errPantrySelection) || len(r.Rows) > 0 {
			t.Fatal(choice, err)
		}
	}
	q := pantryQueryFor(t, recipes, pantryCount{Row: 1, Unit: "g", Quantity: "1"})
	if _, err := balanceGroceries(q, recipes, "replaced"); !errors.Is(err, errGroceryChanged) {
		t.Fatal(err)
	}
	recipes[1].Ingredients[0].Quantity = json.RawMessage("25")
	if _, err := balanceGroceries(q, recipes, "connection"); !errors.Is(err, errGroceryChanged) {
		t.Fatal("changed source reused row", err)
	}
}

func TestPantryPagesBindExactEquivalentCountsAndRows(t *testing.T) {
	var lines []groceryIngredient
	for i := range groceryPageSize + 3 {
		lines = append(lines, measured(groceryFood(i+1, fmt.Sprintf("Item %02d", i)), nil, "1"))
	}
	recipes := []groceryRecipe{groceryTestRecipe(1, "4", lines...)}
	last := len(lines)
	q := pantryQueryFor(t, recipes, pantryCount{Row: last, Quantity: "1/2"}, pantryCount{Row: 1, Quantity: "0"})
	original := slices.Clone(q.counts)
	first, err := balanceGroceries(q, recipes, "connection")
	if err != nil || first.Next != groceryPageSize || first.Checked != 2 || first.Unchecked != last-2 ||
		!reflect.DeepEqual(original, q.counts) {
		t.Fatal(first, err)
	}
	q.revision, q.offset = first.Revision, first.Next
	q.source.Recipes[0].Batches = 1
	q.counts = []pantryCount{{Row: 1, Quantity: "0.0"}, {Row: last, Quantity: "0.5"}}
	final, err := balanceGroceries(q, recipes, "connection")
	if err != nil || len(final.Rows) != 3 || final.Rows[2].Number != last || final.Rows[2].Needed != "0.5" || final.Revision != first.Revision {
		t.Fatal("lost row identity or changed equivalent amounts", err, final)
	}
	q.counts[0].Quantity = "1"
	if _, err := balanceGroceries(q, recipes, "connection"); !errors.Is(err, errPantryChanged) {
		t.Fatal("mixed pantry observations", err)
	}
}

func TestPantryEscapedUnitLabelsFitTheDeclaredSelection(t *testing.T) {
	counts := make([]pantryCount, maxPantryCounts)
	for i := range counts {
		counts[i] = pantryCount{Row: i + 1, Unit: strings.Repeat("&", 60), Quantity: "1/2"}
	}
	raw := groceryJSON(t, map[string]any{"on_hand": counts, "checklist": map[string]any{
		"recipes": []groceryChoice{{Slug: "meal-1"}}, "revision": strings.Repeat("a", 64),
	}})
	if len(raw) <= 8<<10 {
		t.Fatal("fixture did not exercise escaped labels")
	}
	p, err := readPantryRequest(raw)
	if err != nil || len(p.counts) != maxPantryCounts {
		t.Fatal("failed valid escaped selection", err)
	}
}
