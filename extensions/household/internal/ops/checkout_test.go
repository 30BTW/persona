package ops

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func receiptLine(t *testing.T, h *model.Home, id string) model.Buy {
	t.Helper()
	for _, buy := range h.Buys {
		if buy.ID == id {
			return buy
		}
	}
	t.Fatal("no such purchase", id)
	return model.Buy{}
}

func TestTwoPartialDeliveriesBalanceTheOriginalListAndHistory(t *testing.T) {
	b := newBase()
	item := create(t, b, model.TItem, "Oats", map[string]any{"unit": "kg", "qty": 1, "daily": .1, "counted": string(today.Add(-4)),
		"min": 5, "refill": .3, "note": "private shelf"})
	shopping, err := Restock(b, now, shanghai)
	if err != nil || len(shopping) != 1 {
		t.Fatal(err, shopping)
	}
	original := shopping[0].ID
	mustSave(t, b, kernel.EntityInput{ID: original, Values: map[string]any{"note": "private preferences"}})
	input := []rules.Delivery{{ID: original, Received: .1, Unit: "kg"}}
	preview, err := rules.PlanCheckout(homeOf(t, b), today, input)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := Receive(b, input, preview.IDs, preview.Revision, now, shanghai)
	if err != nil || len(receipt.Purchases) != 1 || !reflect.DeepEqual(receipt.Plan, preview) {
		t.Fatal(receipt, err)
	}
	row := receipt.Purchases[0]
	if row.OpenID != original || row.ID != original || row.BoughtID == original || row.BoughtID == "" {
		t.Fatal(row)
	}
	h := homeOf(t, b)
	pending, bought := receiptLine(t, h, original), receiptLine(t, h, row.BoughtID)
	if pending.Amount != .2 || pending.Status != model.BuyTodo || pending.Origin != item.ID || pending.Note != "private preferences" ||
		bought.Amount != .1 || bought.Status != model.BuyDone || bought.Note != "" || bought.Unit != "kg" || bought.ItemID != item.ID ||
		bought.Reason != pending.Reason || bought.Category != pending.Category || bought.Title != pending.Title {
		t.Fatal(pending, bought)
	}
	it, _ := h.Item(item.ID)
	if it.Qty != .7 || it.Counted != today || it.Daily != .1 || it.Note != "private shelf" {
		t.Fatal(it)
	}
	if data, err := json.Marshal(receipt); err != nil || strings.Contains(string(data), "private") {
		t.Fatal(string(data), err)
	}
	saved := snapshot(t, b)
	if _, err := Receive(b, input, preview.IDs, preview.Revision, now, shanghai); err == nil || snapshot(t, b) != saved {
		t.Fatal("received a line twice")
	}
	if fresh, err := Restock(b, now, shanghai); err != nil || len(fresh) > 0 {
		t.Fatal("lost pending relationship", fresh, err)
	}
	input[0].Received = .2
	next, err := rules.PlanCheckout(homeOf(t, b), today, input)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Receive(b, input, next.IDs, next.Revision, now, shanghai)
	if err != nil || result.Purchases[0].OpenID != "" || result.Purchases[0].BoughtID != original {
		t.Fatal(result, err)
	}
	final := homeOf(t, b)
	if originalBuy := receiptLine(t, final, original); originalBuy.Status != model.BuyDone || originalBuy.Amount != .2 || originalBuy.Note != "private preferences" {
		t.Fatal(originalBuy)
	}
	if stock, _ := final.Item(item.ID); stock.Qty != .9 || len(final.Buys) != 2 {
		t.Fatal(stock, final.Buys)
	}
}

func TestReceiptAggregatesExpiredStockAndLeavesUntrackedItemsUntracked(t *testing.T) {
	b := newBase()
	rice := create(t, b, model.TItem, "Rice", map[string]any{"qty": 8, "unit": "kg", "expires": string(today.Add(-1))})
	soap := create(t, b, model.TItem, "Soap", map[string]any{"expires": string(today.Add(-2))})
	first := create(t, b, model.TBuy, "First", map[string]any{"item": rice.ID, "unit": "kg", "amount": 3})
	second := create(t, b, model.TBuy, "Second", map[string]any{"item": rice.ID, "unit": "kg", "amount": 1})
	third := create(t, b, model.TBuy, "Soap order", map[string]any{"item": soap.ID, "amount": 4})
	last := create(t, b, model.TBuy, "Unlinked", map[string]any{"amount": 1})
	inputs := []rules.Delivery{{ID: first.ID, Received: 1.1, Unit: "kg", Close: true}, {ID: second.ID, Received: 1.2, Unit: "kg"},
		{ID: third.ID, Received: 4}, {ID: last.ID, Received: .5}}
	preview, err := rules.PlanCheckout(homeOf(t, b), today, inputs)
	if err != nil {
		t.Fatal(err)
	}
	received, err := Receive(b, inputs, preview.IDs, preview.Revision, now, shanghai)
	if err != nil || len(received.Plan.Stock) != 2 || received.Plan.Kept != 1 || received.Plan.ClosedShort != 1 || received.Plan.Over != 1 {
		t.Fatal(received, err)
	}
	h := homeOf(t, b)
	if item, _ := h.Item(rice.ID); item.Qty != 2.3 || item.Expires != "" || item.Counted != today {
		t.Fatal(item)
	}
	if item, _ := h.Item(soap.ID); item.HasQty || item.Expires != "" || item.Counted != "" {
		t.Fatal(item)
	}
	if r := receiptLine(t, h, first.ID); r.Amount != 1.1 || r.Status != model.BuyDone {
		t.Fatal(r)
	}
	if r := receiptLine(t, h, second.ID); r.Amount != 1.2 || r.Status != model.BuyDone {
		t.Fatal(r)
	}
	if r := receiptLine(t, h, last.ID); r.Amount != .5 || r.ItemID != "" || r.Status != model.BuyTodo {
		t.Fatal(r)
	}
	if len(h.Items) != 2 || len(h.Buys) != 5 {
		t.Fatal(h)
	}
}

func TestActualDeliveryRechecksTheLocalDayAndAllRecordsBeforeCommit(t *testing.T) {
	for _, scenario := range []string{"date", "first", "last", "quantity", "stock", "id_order", "splice", "unit", "missing_revision"} {
		t.Run(scenario, func(t *testing.T) {
			b := newBase()
			stock := create(t, b, model.TItem, "Food", map[string]any{"qty": 2, "unit": "kg"})
			first := create(t, b, model.TBuy, "First", map[string]any{"item": stock.ID, "unit": "kg", "amount": 4})
			second := create(t, b, model.TBuy, "Second", map[string]any{"item": stock.ID, "unit": "kg", "amount": 3})
			inputs := []rules.Delivery{{ID: first.ID, Unit: "kg", Received: 2}, {ID: second.ID, Unit: "kg", Received: 1}}
			p, err := rules.PlanCheckout(homeOf(t, b), today, inputs)
			if err != nil {
				t.Fatal(err)
			}
			when := now
			switch scenario {
			case "date":
				when = time.Date(2026, 11, 10, 16, 0, 0, 0, time.UTC)
			case "first":
				mustSave(t, b, kernel.EntityInput{ID: first.ID, Values: map[string]any{"amount": 7}})
			case "last":
				if _, err := Purchase(b, second.ID, false, now, shanghai); err != nil {
					t.Fatal(err)
				}
			case "quantity":
				inputs[1].Received = 3
			case "stock":
				mustSave(t, b, kernel.EntityInput{ID: stock.ID, Values: map[string]any{"qty": 8}})
			case "id_order":
				p.IDs[0], p.IDs[1] = p.IDs[1], p.IDs[0]
			case "splice":
				p.IDs = p.IDs[:1]
			case "unit":
				mustSave(t, b, kernel.EntityInput{ID: stock.ID, Values: map[string]any{"unit": "bag"}})
			case "missing_revision":
				p.Revision = ""
			}
			before := snapshot(t, b)
			if got, err := Receive(b, inputs, p.IDs, p.Revision, when, shanghai); err == nil || len(got.Purchases) > 0 || before != snapshot(t, b) {
				t.Fatal(got, err)
			}
		})
	}
}
