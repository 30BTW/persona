package ops

import (
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type ReceivedPurchase struct {
	ID       string `json:"buy_id"`
	BoughtID string `json:"bought_id"`
	OpenID   string `json:"open_id,omitempty"`
}

type CheckoutReceipt struct {
	Plan      rules.Checkout     `json:"checkout"`
	Purchases []ReceivedPurchase `json:"purchases"`
}

// Receive rechecks the exact lines and the local date before changing
// any records. Never call Purchase once per line here. The reviewed stock
// totals already account for every line linked to the same item.
func Receive(b *kernel.Base, inputs []rules.Delivery, ids []string, revision string, now time.Time, loc *time.Location) (CheckoutReceipt, error) {
	var receipt CheckoutReceipt
	err := tx(b, now, loc, func(nb *kernel.Base, sp *kernel.Space, today model.Day) error {
		plan, err := rules.PlanCheckout(model.Load(sp, loc), today, inputs)
		if err != nil {
			return err
		}
		if revision == "" || revision != plan.Revision || !slices.Equal(ids, plan.IDs) {
			return model.Conflict(model.MealProblem("checkout_stale"))
		}
		if len(sp.Entities)+plan.Kept > kernel.MaxEntities {
			return model.Conflict(model.MealProblem("checkout_capacity"))
		}
		receipt.Plan = plan
		for _, line := range plan.Lines {
			entry, err := receiveLine(nb, sp, line, now, today)
			if err != nil {
				return err
			}
			receipt.Purchases = append(receipt.Purchases, entry)
		}
		for _, change := range plan.Stock {
			values := map[string]any{}
			if change.ReplacesExpired {
				values["expires"] = nil
			}
			if change.After != nil {
				values["qty"] = *change.After
				values["counted"] = string(today)
			}
			if len(values) > 0 {
				if _, err := save(sp, nb, kernel.EntityInput{ID: change.ID, Values: values}, now, today); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return CheckoutReceipt{}, err
	}
	return receipt, nil
}

func receiveLine(nb *kernel.Base, sp *kernel.Space, line rules.CheckoutLine, now time.Time, today model.Day) (ReceivedPurchase, error) {
	entry := ReceivedPurchase{ID: line.ID, BoughtID: line.ID}
	bought := kernel.EntityInput{ID: line.ID, Status: strPtr(model.BuyDone), Values: map[string]any{"amount": line.Received.Units()}}
	if line.Remaining > 0 {
		// Keep the open record, its identity, note and derivation intact.
		// Copy only the shopping facts needed by the bought record.
		original, err := find(nb, line.ID, model.TBuy)
		if err != nil {
			return ReceivedPurchase{}, err
		}
		bought.ID = ""
		bought.Type = model.TBuy
		bought.Title = strPtr(line.Title)
		if line.ItemID != "" {
			bought.Values["item"] = []string{line.ItemID}
		}
		if line.Unit != "" {
			bought.Values["unit"] = line.Unit
		}
		for _, key := range []string{"reason", "category"} {
			if value, ok := original.Values[key]; ok {
				bought.Values[key] = value
			}
		}
		if _, err := save(sp, nb, kernel.EntityInput{ID: line.ID, Values: map[string]any{"amount": line.Remaining.Units()}}, now, today); err != nil {
			return ReceivedPurchase{}, err
		}
		entry.OpenID = line.ID
	}
	record, err := save(sp, nb, bought, now, today)
	if err != nil {
		return ReceivedPurchase{}, err
	}
	entry.BoughtID = record.ID
	return entry, nil
}
