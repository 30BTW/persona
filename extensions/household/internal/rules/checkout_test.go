package rules

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

func checkoutFixture() (*model.Home, []Delivery) {
	h := &model.Home{Items: []model.Item{
		{ID: "rice", Title: "Rice stock", HasQty: true, Qty: 2, Counted: planDay.Add(-3), Daily: .25, Unit: "kg", Expires: planDay.Add(1), Note: "Private pantry note"},
		{ID: "tea", Title: "Tea stock", HasQty: true, Qty: 7, Counted: planDay, Refill: 3, Unit: "box", Expires: planDay.Add(-1)},
		{ID: "paper", Title: "Paper", Unit: "roll", Expires: planDay.Add(-1)},
	}, Buys: []model.Buy{
		{ID: "first", Title: "Rice", ItemID: "rice", Status: model.BuyTodo, Amount: .3, Unit: "kg", Note: "Private list note"},
		{ID: "next", Title: "More rice", ItemID: "rice", Status: model.BuyTodo, Amount: .2, Unit: "kg"},
		{ID: "tea-line", Title: "Green tea", ItemID: "tea", Status: model.BuyTodo, Unit: "box"},
		{ID: "paper-line", Title: "Kitchen paper", ItemID: "paper", Status: model.BuyTodo, Amount: 2, Unit: "roll"},
		{ID: "loose", Title: "Extra", Status: model.BuyTodo},
	}}
	return h, []Delivery{
		{ID: "first", Received: .1, Unit: "kg"},
		{ID: "next", Received: .2, Unit: "kg"},
		{ID: "tea-line", Received: 2, Unit: "box", Close: true},
		{ID: "paper-line", Received: 3, Unit: "roll"},
		{ID: "loose", Received: 1},
	}
}

func TestActualQuantitiesShareStockAndPreserveSeparateListOutcomes(t *testing.T) {
	h, lines := checkoutFixture()
	original, _ := json.Marshal(h)
	plan, err := PlanCheckout(h, planDay, lines)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Revision) != 64 || plan.Date != planDay || len(plan.Lines) != 5 || len(plan.Stock) != 3 ||
		plan.Kept != 1 || plan.ClosedShort != 1 || plan.Over != 1 || plan.Unlinked != 1 {
		t.Fatal(plan)
	}
	if first := plan.Lines[0]; first.ID != "first" || first.Requested != 300 || first.Received != 100 || first.Remaining != 200 ||
		first.Closed != 0 || first.Extra != 0 || first.Basis != "listed" {
		t.Fatal(first)
	}
	if r := plan.Lines[2]; r.Requested != 3000 || r.Received != 2000 || r.Remaining != 0 || r.Closed != 1000 || r.Basis != "refill" {
		t.Fatal(r)
	}
	if plan.Lines[3].Extra != 1000 || plan.Lines[4].Basis != "default_one" {
		t.Fatal(plan.Lines)
	}
	rice, tea, paper := plan.Stock[0], plan.Stock[1], plan.Stock[2]
	if rice.ID != "rice" || rice.Received != 300 || *rice.Before != 1.25 || *rice.After != 1.55 || rice.ReplacesExpired {
		t.Fatal(rice)
	}
	if tea.ID != "tea" || *tea.Before != 7 || *tea.After != 2 || !tea.ReplacesExpired {
		t.Fatal(tea)
	}
	if paper.ID != "paper" || paper.After != nil || paper.Before != nil || !paper.ReplacesExpired {
		t.Fatal(paper)
	}
	result, _ := json.Marshal(plan)
	if strings.Contains(string(result), "Private") {
		t.Fatal("leaked notes", string(result))
	}
	after, _ := json.Marshal(h)
	if string(original) != string(after) {
		t.Fatal("checkout preview wrote to the board")
	}
}

func TestCheckoutRevisionPinsItemsDayAndDisposition(t *testing.T) {
	h, lines := checkoutFixture()
	first, err := PlanCheckout(h, planDay, lines)
	if err != nil {
		t.Fatal(err)
	}
	for _, which := range []string{"day", "delivery", "remainder", "expiry", "title", "quantity", "refill", "listed", "order", "other"} {
		other, input := checkoutFixture()
		today := planDay
		switch which {
		case "day":
			today = today.Add(1)
		case "delivery":
			input[0].Received = .2
		case "remainder":
			input[0].Close = true
		case "expiry":
			other.Items[0].Expires = planDay.Add(10)
		case "title":
			other.Buys[0].Title = "Another"
		case "quantity":
			other.Items[0].Qty = 2.5
		case "refill":
			other.Items[1].Refill = 4
		case "listed":
			other.Buys[4].Amount = 1
		case "order":
			input[0], input[1] = input[1], input[0]
		case "other":
			other.Items = append(other.Items, model.Item{ID: "other", Qty: 8, HasQty: true})
			other.Buys = append(other.Buys, model.Buy{ID: "other-purchase", ItemID: "rice", Amount: 42, Status: model.BuyTodo})
		}
		got, err := PlanCheckout(other, today, input)
		if err != nil || (got.Revision == first.Revision) != (which == "other") {
			t.Error(which, err, got)
		}
	}
}

func TestCheckoutRejectsWholeInvalidSubmission(t *testing.T) {
	for _, which := range []string{"missing", "finished", "wrong_unit", "changed", "untracked_unit", "missing_item", "twice", "negative", "zero", "fraction",
		"over", "missing_id", "infinite", "nan", "supply", "stale_amount", "total", "empty", "close_full", "too_many"} {
		h, lines := checkoutFixture()
		switch which {
		case "missing":
			lines[0].ID = "missing"
		case "finished":
			h.Buys[0].Status = model.BuyDone
		case "wrong_unit":
			lines[0].Unit = "g"
		case "changed":
			h.Items[0].Unit = "bag"
		case "untracked_unit":
			lines[3].Unit = ""
		case "missing_item":
			h.Buys[0].ItemID = "other"
		case "twice":
			lines = append(lines, lines[0])
		case "negative":
			lines[0].Received = -1
		case "zero":
			lines[0].Received = 0
		case "fraction":
			lines[0].Received = .0004
		case "over":
			lines[0].Received = 1e6 + 1
		case "missing_id":
			lines[0].ID = ""
		case "infinite":
			lines[0].Received = math.Inf(1)
		case "nan":
			lines[0].Received = math.NaN()
		case "supply":
			h.Items[0].Qty = -1
		case "stale_amount":
			h.Buys[0].Amount = .0001
		case "total":
			lines[0].Received = 1e6
		case "empty":
			lines = nil
		case "close_full":
			lines[1].Close = true
		case "too_many":
			lines = make([]Delivery, MaxDeliveries+1)
		}
		if r, err := PlanCheckout(h, planDay, lines); err == nil || !reflect.DeepEqual(r, Checkout{}) {
			t.Error(which, r, err)
		}
	}
}
