package rules

import (
	"math"
	"strings"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

const (
	MaxStockCounts      = 24
	MaxStockCorrections = 12
)

// StockCount is an absolute observation in the item's current unit. A
// missing quantity in a record must never turn an explicit zero into a no-op.
type StockCount struct {
	ID       string  `json:"item_id"`
	Unit     string  `json:"unit,omitempty"`
	Quantity float64 `json:"quantity"`
}

type CountRow struct {
	ID         string    `json:"item_id"`
	Name       string    `json:"name,omitempty"`
	Unit       string    `json:"unit,omitempty"`
	SavedUnit  string    `json:"saved_unit,omitempty"`
	Count      Quantity  `json:"count"`
	Recorded   *float64  `json:"recorded_quantity,omitempty"`
	WasCounted model.Day `json:"previous_count_date,omitempty"`
	Estimate   *float64  `json:"estimated_today,omitempty"`
	Difference *float64  `json:"count_minus_estimate,omitempty"`
	Status     string    `json:"status"`
	Issue      string    `json:"issue,omitempty"`
	Pending    int       `json:"pending_purchases"`
	Before     Kind      `json:"finding_before,omitempty"`
	After      Kind      `json:"finding_after,omitempty"`
	Restock    bool      `json:"would_restock"`
	CanRecord  bool      `json:"can_record"`
}

type Stocktake struct {
	Date      model.Day  `json:"date"`
	Rows      []CountRow `json:"rows"`
	First     int        `json:"first_counts"`
	Matched   int        `json:"matched"`
	Lower     int        `json:"lower"`
	Higher    int        `json:"higher"`
	Blocked   int        `json:"needs_review"`
	CanRecord int        `json:"recordable"`
	Restock   int        `json:"would_restock"`
	Revision  string     `json:"revision"`
}

func ValidStockID(id string) bool {
	return id != "" && len(id) <= 128 && strings.TrimSpace(id) == id &&
		strings.IndexFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) }) < 0
}

// ValidateStockCounts rejects invalid inputs before any write receipt lookup.
func ValidateStockCounts(inputs []StockCount) error {
	invalid := model.InvalidParams(model.MealProblem("invalid_stocktake"))
	if len(inputs) < 1 || len(inputs) > MaxStockCounts {
		return invalid
	}
	seen := map[string]bool{}
	for _, in := range inputs {
		q, ok := measured(in.Quantity)
		if !ok || q.Units() != in.Quantity || !ValidStockID(in.ID) || seen[in.ID] ||
			in.Unit != "" && !validUnit(in.Unit) {
			return invalid
		}
		seen[in.ID] = true
	}
	return nil
}

// Suppress binary noise from daily consumption without changing the
// stored rate or rounding the owner's actual count. Show at most nine
// decimal places for an estimate derived from pre-existing records.
func cleanEstimate(value float64) float64 {
	if math.Abs(value) > 1e6 {
		return value
	}
	rounded := math.Round(value*1e9) / 1e9
	if rounded == 0 {
		return 0
	}
	return rounded
}

func countOne(item model.Item, exists bool, today model.Day, in StockCount, pending int) CountRow {
	count, _ := measured(in.Quantity)
	row := CountRow{ID: in.ID, Name: item.Title, Unit: in.Unit, Count: count, Pending: pending, WasCounted: item.Counted}
	switch {
	case !exists:
		row.Issue = "missing_item"
	case item.Unit != in.Unit:
		row.Issue = "unit_changed"
		row.SavedUnit = item.Unit
	case item.Counted > today:
		row.Issue = "future_count"
	case item.HasQty && (item.Qty < 0 || math.IsNaN(item.Qty) || math.IsInf(item.Qty, 0)):
		row.Issue = "invalid_stock"
	}
	if row.Issue != "" {
		row.Status = "needs_review"
		return row
	}
	if before, ok := finding(item, today); ok {
		row.Before = before.Kind
	}
	if !item.HasQty {
		row.Status = "first"
	} else {
		recorded := item.Qty
		balance := cleanEstimate(Estimate(item, today))
		delta := cleanEstimate(count.Units() - balance)
		row.Recorded, row.Estimate, row.Difference = &recorded, &balance, &delta
		switch {
		case delta < 0:
			row.Status = "lower"
		case delta > 0:
			row.Status = "higher"
		default:
			row.Status = "matched"
		}
	}
	row.CanRecord = !item.HasQty || item.Qty != count.Units() || item.Counted != today
	// Use the status page's real finding precedence. Counting more of an
	// expired item does not extend its expiry date or receive an order.
	item.HasQty, item.Qty, item.Counted, item.Updated = true, count.Units(), today, today
	if after, ok := finding(item, today); ok {
		row.After = after.Kind
		row.Restock = after.Kind.Buyable() && pending == 0
	}
	return row
}

// PlanStocktake reads only the requested items and their pending orders.
// Unrelated household edits do not invalidate the owner's comparison.
func PlanStocktake(home *model.Home, today model.Day, inputs []StockCount) (Stocktake, error) {
	if err := ValidateStockCounts(inputs); err != nil {
		return Stocktake{}, err
	}
	pending := map[string]int{}
	for _, b := range home.Buys {
		if b.Status == model.BuyTodo {
			pending[b.ItemID]++
		}
	}
	report := Stocktake{Date: today}
	var items []model.Item
	for _, input := range inputs {
		item, exists := home.Item(input.ID)
		row := countOne(item, exists, today, input, pending[input.ID])
		report.Rows = append(report.Rows, row)
		switch row.Status {
		case "first":
			report.First++
		case "lower":
			report.Lower++
		case "higher":
			report.Higher++
		case "matched":
			report.Matched++
		default:
			report.Blocked++
		}
		if row.Restock {
			report.Restock++
		}
		if row.CanRecord {
			report.CanRecord++
		}
		item.Note = ""
		items = append(items, item)
	}
	revision, err := planRevision("stocktake-v1", []any{today, inputs, items, report.Rows})
	if err != nil {
		return Stocktake{}, err
	}
	report.Revision = revision
	return report, nil
}
