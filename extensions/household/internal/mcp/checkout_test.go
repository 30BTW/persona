package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

func TestCheckoutStrictArgumentsAndSeparatePurchaseMode(t *testing.T) {
	const line = `{"buy_id":"e1","received":0.125,"unit":"kg"}`
	token := strings.Repeat("a", 64)
	preview := `{"checkout":{"lines":[` + line + `]}}`
	save := fmt.Sprintf(`{"ids":["e1"],"checkout":{"lines":[%s],"revision":%q}}`, line, token)
	if in, _, err := parseCheckout([]byte(preview), false); err != nil || len(in.Lines) != 1 || in.Lines[0].Received != .125 {
		t.Fatal(in, err)
	}
	if in, ids, err := parseCheckout([]byte(save), true); err != nil || len(ids) != 1 || in.Revision != token {
		t.Fatal(in, err)
	}
	for _, badLine := range []string{
		`{"buy_id":"e1"}`, `{"buy_id":"e1","received":0}`, `{"buy_id":"e1","received":1e-3}`,
		`{"buy_id":"e1","received":"1"}`, `{"buy_id":"e1","received":1.00001}`,
		`{"buy_id":"e1","received":1,"received":2}`, `{"buy_id":"e1","received":1,"close_remainder":null}`,
		`{"buy_id":"e1","Received":1}`, `{"buy_id":"e1","received":1,"unit":""}`,
		`{"buy_id":"e1","received":1,"close_remainder":1}`, `{"buy_id":"e1","received":1,"extra":true}`,
		`{"buy_id":"e1","received":1000000.001}`, `{"buy_id":"e1","received":0.125,"unit":" kg"}`,
		line + "," + line, "null",
	} {
		for _, write := range []bool{false, true} {
			text := preview
			if write {
				text = save
			}
			if _, _, err := parseCheckout([]byte(strings.Replace(text, line, badLine, 1)), write); err == nil {
				t.Error(badLine, write)
			}
		}
	}
	for _, bad := range []string{
		preview, save + "{}", strings.Replace(save, "checkout", "Checkout", 1),
		strings.Replace(save, `"ids":["e1"]`, `"ids":["e2"]`, 1),
		strings.Replace(save, `"ids":["e1"]`, `"ids":["e1"],"bought":true`, 1),
		strings.Replace(save, `"ids":["e1"]`, `"ids":["e1","e1"]`, 1),
		strings.Replace(save, token, "short", 1),
	} {
		if _, _, err := parseCheckout([]byte(bad), true); err == nil {
			t.Error(bad)
		}
	}
	if _, _, err := parseCheckout([]byte(save), false); err == nil {
		t.Fatal("write shape accepted as preview")
	}
	if _, err := runStatus(env{}, json.RawMessage(`{"checkout":{},"stocktake":{}}`)); err == nil {
		t.Fatal("another mode accepted")
	}
}

func TestCheckoutApprovalDescribesFallbacksRemainingAndExpiredStock(t *testing.T) {
	before, after := 3.0, .75
	plan := rules.Checkout{Date: "2028-03-01", Lines: []rules.CheckoutLine{
		{ID: "b1", Title: "Tea {date}", ItemID: "i1", Unit: "kg", Requested: 1000, Received: 750, Remaining: 250, Basis: "refill"},
		{ID: "b2", Title: "Paper", Requested: 1000, Received: 500, Closed: 500, Basis: "default_one"},
		{ID: "b3", Title: "Soap", ItemID: "i2", Requested: 1000, Received: 1500, Extra: 500, Basis: "listed"},
	}, Stock: []rules.StockReceipt{
		{ID: "i1", Title: "Tea stock", Tracked: true, Unit: "kg", Before: &before, After: &after, ReplacesExpired: true, Expires: "2028-02-29"},
		{ID: "i2", Title: "Soap stock", Tracked: false},
	}}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		text, err := checkoutSummary(lang, plan)
		if err != nil {
			t.Fatal(err)
		}
		for _, wanted := range []string{"Tea {date}", "2028-03-01", "2028-02-29", "3 kg", "0.75 kg", "b1", "b2", "b3", "i1", "i2",
			model.MealText(lang, "checkout_refill"), model.MealText(lang, "checkout_one"),
			model.MealText(lang, "checkout_unlinked"), model.MealText(lang, "checkout_untracked"),
			model.MealText(lang, "checkout_extra", "{amount}", "0.5"),
			model.MealText(lang, "checkout_keep", "{amount}", "0.25 kg"),
			model.MealText(lang, "checkout_decline", "{amount}", "0.5")} {
			if !strings.Contains(text, wanted) {
				t.Fatal(lang, wanted, text)
			}
		}
	}
	plan.Lines[0].Title = strings.Repeat("x", maxDescribeRunes)
	if text, err := checkoutSummary("en", plan); err == nil || text != "" {
		t.Fatal("clipped approval returned")
	}
}
