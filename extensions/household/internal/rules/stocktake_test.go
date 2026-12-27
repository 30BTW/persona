package rules

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

func stocktakeFixture() (*model.Home, []StockCount) {
	h := &model.Home{Items: []model.Item{
		{ID: "flour", Title: "Flour", Unit: "kg", Qty: 2, HasQty: true, Daily: 0.2, Counted: planDay.Add(-3), HasMin: true, Min: 0.5, Note: "private note"},
		{ID: "soap", Title: "Soap", Qty: 1, HasQty: true, Counted: planDay.Add(-10)},
		{ID: "tea", Title: "Tea", Unit: "box", HasQty: false},
		{ID: "beans", Title: "Beans", Unit: "g", Qty: 0, HasQty: true, Counted: planDay},
		{ID: "rice", Title: "Rice", Unit: "bag", Qty: 2, HasQty: true, Expires: planDay.Add(-1)},
	}, Buys: []model.Buy{
		{ID: "pending", ItemID: "flour", Status: model.BuyTodo, Amount: 9, Unit: "kg", Note: "private purchase"},
		{ID: "done", ItemID: "soap", Status: model.BuyDone, Amount: 10},
	}}
	return h, []StockCount{
		{ID: "flour", Unit: "kg", Quantity: 0.3}, {ID: "soap", Quantity: 1},
		{ID: "tea", Unit: "box", Quantity: 0}, {ID: "beans", Unit: "g", Quantity: 0},
		{ID: "rice", Unit: "bag", Quantity: 4},
	}
}

func TestStocktakeUsesEstimatedBalanceAndPreservesOpenPurchases(t *testing.T) {
	h, counts := stocktakeFixture()
	before, _ := json.Marshal(h)
	r, err := PlanStocktake(h, planDay, counts)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(h)
	if string(before) != string(after) || r.Date != planDay || len(r.Revision) != 64 || len(r.Rows) != 5 ||
		r.First != 1 || r.Lower != 1 || r.Higher != 1 || r.Matched != 2 || r.CanRecord != 4 ||
		r.Restock != 3 || r.Blocked != 0 {
		t.Fatalf("wrong stocktake: %+v", r)
	}
	flour, soap, tea, beans, rice := r.Rows[0], r.Rows[1], r.Rows[2], r.Rows[3], r.Rows[4]
	if flour.Estimate == nil || *flour.Estimate != 1.4 || *flour.Difference != -1.1 || flour.Pending != 1 ||
		flour.Before != "" || flour.After != Low || flour.Restock || flour.WasCounted != planDay.Add(-3) {
		t.Fatalf("counted a pending delivery or compared to stale balance: %+v", flour)
	}
	if !soap.CanRecord || soap.Status != "matched" || soap.Pending != 0 || tea.Estimate != nil || tea.Difference != nil ||
		tea.Status != "first" || tea.After != Out || !tea.Restock || beans.CanRecord || beans.Estimate == nil ||
		*beans.Estimate != 0 || *beans.Difference != 0 || rice.Before != Expired || rice.After != Expired {
		t.Fatalf("lost unknown/zero distinction or expiry precedence: %+v", r.Rows)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "private") || !strings.Contains(string(raw), `"count":0`) {
		t.Fatal("missing zero or exposed private notes", string(raw))
	}
}

func TestStocktakeDoesNotCombineDifferentUnitsOrGuessUnverifiedRows(t *testing.T) {
	h, counts := stocktakeFixture()
	counts[0].Unit = "g"
	counts[1].Unit = "box"
	h.Items[2].Counted = planDay.Add(1)
	counts = append(counts, StockCount{ID: "lost", Quantity: 0})
	r, err := PlanStocktake(h, planDay, counts)
	if err != nil || r.Blocked != 4 || r.CanRecord != 1 {
		t.Fatal(r, err)
	}
	for index, issue := range map[int]string{0: "unit_changed", 1: "unit_changed", 2: "future_count", 5: "missing_item"} {
		row := r.Rows[index]
		if row.Issue != issue || row.CanRecord || row.Difference != nil || row.Restock {
			t.Error(index, row)
		}
	}
}

func TestStocktakeRevisionPinsReviewedInputsAndLocalDay(t *testing.T) {
	h, counts := stocktakeFixture()
	base, err := PlanStocktake(h, planDay, counts)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"quantity", "unit", "rate", "date", "minimum", "expiration", "delivery", "name", "input", "order", "midnight"} {
		t.Run(change, func(t *testing.T) {
			h, c := stocktakeFixture()
			today := planDay
			switch change {
			case "quantity":
				h.Items[0].Qty++
			case "unit":
				h.Items[0].Unit = "g"
			case "rate":
				h.Items[0].Daily += 0.1
			case "date":
				h.Items[0].Counted = planDay
			case "minimum":
				h.Items[0].Min = 0.1
			case "expiration":
				h.Items[0].Expires = planDay.Add(2)
			case "delivery":
				h.Buys[0].Status = model.BuyDone
			case "name":
				h.Items[0].Title = "Different"
			case "input":
				c[0].Quantity = 0.2
			case "order":
				c[1], c[0] = c[0], c[1]
			case "midnight":
				today = today.Add(1)
			}
			r, err := PlanStocktake(h, today, c)
			if err != nil || r.Revision == base.Revision {
				t.Fatalf("unchanged revision: %v", err)
			}
		})
	}
	h.Items = append(h.Items, model.Item{ID: "unrelated", Qty: 300})
	h.Chores = append(h.Chores, model.Chore{ID: "nothing-to-do-with-stock"})
	if r, err := PlanStocktake(h, planDay, counts); err != nil || r.Revision != base.Revision {
		t.Fatal("unrelated edits invalidated count", err)
	}
}

func TestStocktakeRefusesUnsafePrecisionAndRepeatedInputs(t *testing.T) {
	h, c := stocktakeFixture()
	for _, n := range []float64{-1, math.NaN(), math.Inf(1), 0.0001, 0.0000000001, 1000000.001} {
		invalid := c[0]
		invalid.Quantity = n
		if _, err := PlanStocktake(h, planDay, []StockCount{invalid}); err == nil {
			t.Error(n)
		}
	}
	for _, bad := range [][]StockCount{nil, {c[0], c[0]}, {{ID: "", Quantity: 1}}, {{ID: "a", Unit: "\u202e"}}} {
		if _, err := PlanStocktake(h, planDay, bad); err == nil {
			t.Fatal(bad)
		}
	}
	h.Items[0].Qty, h.Items[0].Daily = 0.4, 0.1
	c[0].Quantity = 0.1
	r, err := PlanStocktake(h, planDay, c[:1])
	if err != nil || r.Matched != 1 || *r.Rows[0].Difference != 0 || !r.Rows[0].CanRecord {
		t.Fatal("floating-point noise created a discrepancy", r, err)
	}
}
