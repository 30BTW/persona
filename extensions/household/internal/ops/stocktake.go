package ops

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type StocktakeReceipt struct {
	Date     model.Day        `json:"counted_on"`
	Recorded []rules.CountRow `json:"recorded"`
}

// RecordCounts runs under Storage.Update. Recreate the preview inside the
// current household transaction before changing either quantity or date.
// The caller cannot replace a count while selecting an item.
func RecordCounts(b *kernel.Base, inputs []rules.StockCount, revision string, selected []string, now time.Time, loc *time.Location) (StocktakeReceipt, error) {
	var result StocktakeReceipt
	err := tx(b, now, loc, func(nb *kernel.Base, sp *kernel.Space, today model.Day) error {
		if len(selected) < 1 || len(selected) > rules.MaxStockCorrections {
			return model.InvalidParams(model.MealProblem("invalid_count_selection"))
		}
		plan, err := rules.PlanStocktake(model.Load(sp, loc), today, inputs)
		if err != nil {
			return err
		}
		if revision == "" || revision != plan.Revision {
			return model.Conflict(model.MealProblem("stale_stocktake"))
		}
		want := map[string]bool{}
		for _, id := range selected {
			if !rules.ValidStockID(id) || want[id] {
				return model.InvalidParams(model.MealProblem("invalid_count_selection"))
			}
			want[id] = true
		}
		result.Date = today
		for _, row := range plan.Rows {
			if want[row.ID] && row.CanRecord {
				result.Recorded = append(result.Recorded, row)
				delete(want, row.ID)
			}
		}
		if len(want) > 0 {
			return model.Conflict(model.MealProblem("invalid_count_selection"))
		}
		for _, row := range result.Recorded {
			_, err := sp.PutEntity(nb, kernel.EntityInput{ID: row.ID, Values: map[string]any{
				"qty": row.Count.Units(), "counted": string(today),
			}}, now)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return StocktakeReceipt{}, err
	}
	return result, nil
}
