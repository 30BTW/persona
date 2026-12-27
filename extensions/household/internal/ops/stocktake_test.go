package ops

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func TestRecordCountsIsOneTransactionAndLeavesUnrelatedRecordsAlone(t *testing.T) {
	b := newBase()
	place := create(t, b, model.TPlace, "Pantry", nil)
	flour := create(t, b, model.TItem, "Flour", map[string]any{
		"qty": 4, "counted": string(today.Add(-2)), "daily": 0.25, "min": 1, "expires": string(today.Add(12)),
		"unit": "kg", "place": place.ID, "note": "private pantry note",
	})
	newItem := create(t, b, model.TItem, "Tea", map[string]any{"unit": "box"})
	separate := create(t, b, model.TItem, "Pears", map[string]any{"qty": 8, "unit": "piece"})
	fixed := create(t, b, model.TItem, "Soap", map[string]any{"qty": 1})
	create(t, b, model.TBuy, "Flour", map[string]any{"amount": 3, "item": flour.ID, "unit": "kg"})
	create(t, b, model.TRecipe, "Bread", map[string]any{"needs": []string{flour.ID}})
	inputs := []rules.StockCount{
		{ID: flour.ID, Quantity: 1.25, Unit: "kg"}, {ID: newItem.ID, Quantity: 0, Unit: "box"},
		{ID: separate.ID, Quantity: 1, Unit: "piece"}, {ID: fixed.ID, Quantity: 1},
	}
	before := homeOf(t, b)
	preview, err := rules.PlanStocktake(before, today, inputs)
	if err != nil {
		t.Fatal(err)
	}
	prior := snapshot(t, b)
	for _, bad := range [][]string{nil, {flour.ID, flour.ID}, {flour.ID, "unknown"}, {newItem.ID, fixed.ID}} {
		if value, err := RecordCounts(b, inputs, preview.Revision, bad, now, shanghai); err == nil ||
			len(value.Recorded) != 0 || snapshot(t, b) != prior {
			t.Fatal("partial or unreviewed write", bad, value, err)
		}
	}
	receipt, err := RecordCounts(b, inputs, preview.Revision, []string{newItem.ID, flour.ID}, now.Add(time.Hour), shanghai)
	if err != nil || len(receipt.Recorded) != 2 || receipt.Recorded[0].ID != flour.ID || receipt.Date != today {
		t.Fatal(receipt, err)
	}
	after := homeOf(t, b)
	if !reflect.DeepEqual(before.Buys, after.Buys) || !reflect.DeepEqual(before.Recipes, after.Recipes) ||
		!reflect.DeepEqual(before.Places, after.Places) {
		t.Fatal("count changed an order, recipe or storage place")
	}
	stock, _ := after.Item(flour.ID)
	first, _ := after.Item(newItem.ID)
	ignored, _ := after.Item(separate.ID)
	if stock.Qty != 1.25 || stock.Counted != today || stock.Daily != 0.25 || stock.Min != 1 || stock.Expires != today.Add(12) ||
		stock.Note != "private pantry note" || stock.PlaceID != place.ID || rules.Estimate(stock, today.Add(1)) != 1 ||
		!first.HasQty || first.Qty != 0 || first.Counted != today || ignored.Qty != 8 {
		t.Fatal("wrong balances or previous details lost", stock, first, ignored)
	}
	saved := snapshot(t, b)
	if _, err := RecordCounts(b, inputs, preview.Revision, []string{flour.ID}, now, shanghai); err == nil || saved != snapshot(t, b) {
		t.Fatal("accepted a consumed preview")
	}
}

func TestRecordCountsRevalidatesAtLocalMidnightAndAfterAnotherEdit(t *testing.T) {
	b := newBase()
	item := create(t, b, model.TItem, "Paper", map[string]any{"qty": 3, "daily": 1})
	inputs := []rules.StockCount{{ID: item.ID, Quantity: 1}}
	r, err := rules.PlanStocktake(homeOf(t, b), today, inputs)
	if err != nil {
		t.Fatal(err)
	}
	prior := snapshot(t, b)
	midnight := time.Date(2026, 11, 10, 16, 0, 0, 0, time.UTC)
	if _, err := RecordCounts(b, inputs, r.Revision, []string{item.ID}, midnight, shanghai); err == nil || snapshot(t, b) != prior {
		t.Fatal("used the UTC date instead of the household date")
	}
	mustSave(t, b, kernel.EntityInput{ID: item.ID, Values: map[string]any{"qty": 8}})
	edited := snapshot(t, b)
	if _, err := RecordCounts(b, inputs, r.Revision, []string{item.ID}, now, shanghai); err == nil || edited != snapshot(t, b) {
		t.Fatal("stale count overwrote another edit")
	}
}
