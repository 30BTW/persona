package main

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"testing"

	"pgregory.net/rapid"
)

func TestProtectionPlanAllowsZeroUnboundedExchangeFilterBounds(t *testing.T) {
	env := protectionEnv(t, false, func(string) float64 { return 0.5 })
	r := env.market.rules[marketUSDM]["BTCUSDT"]
	// Binance exchangeInfo represents disabled/unbounded filter limits as "0".
	r.MinPrice = big.NewRat(0, 1)
	r.MaxPrice = big.NewRat(0, 1)
	r.MinQty = big.NewRat(0, 1)
	r.MaxQty = big.NewRat(0, 1)

	p, err := protectionPlanFor(t, env, `{"symbol":"BTCUSDT","type":"STOP_MARKET","trigger_price":"90","quantity":"0.1"}`)
	if err != nil {
		t.Fatalf("zero (unbounded) exchange filter bounds rejected valid protection order: %v", err)
	}
	if p.Params.Get("triggerPrice") != "90" || p.Params.Get("quantity") != "0.1" {
		t.Fatalf("unexpected protection params: %v", p.Params)
	}
}

func TestProtectionRejectsNonFiniteMarkPrice(t *testing.T) {
	nonFinite := []struct {
		name string
		mark float64
	}{
		{name: "NaN", mark: math.NaN()},
		{name: "+Inf", mark: math.Inf(1)},
		{name: "-Inf", mark: math.Inf(-1)},
	}
	for _, tc := range nonFinite {
		t.Run("plan_"+tc.name, func(t *testing.T) {
			env := protectionEnv(t, false, func(string) float64 { return 0.5 })
			env.market.marks[marketUSDM]["BTCUSDT"] = tc.mark

			if _, err := protectionPlanFor(t, env, `{"symbol":"BTCUSDT","type":"STOP_MARKET","trigger_price":"90","quantity":"0.1"}`); err == nil {
				t.Fatalf("planProtection accepted non-finite mark %v", tc.mark)
			}
		})

		t.Run("autoCancel_"+tc.name, func(t *testing.T) {
			env := protectionEnv(t, false, func(string) float64 { return 0.5 })
			env.cfg.AutoConfirmMaxUSDT = 10
			env.market.marks[marketUSDM]["BTCUSDT"] = tc.mark

			a := &app{}
			err := a.autoProtectionCancelEligible(
				context.Background(),
				env,
				protectionCancelArgs{Symbol: "BTCUSDT", AlgoID: 42},
				algoOrderStatus{Symbol: "BTCUSDT", AlgoID: 42, OrderType: "STOP_MARKET", AlgoStatus: "NEW", Quantity: "5"},
				false,
			)
			if err == nil {
				t.Fatalf("autoProtectionCancelEligible accepted non-finite mark %v", tc.mark)
			}
		})
	}
}

func TestProtectionAutoCancelRequiresAllowProtectionOrders(t *testing.T) {
	env := protectionEnv(t, false, func(string) float64 { return 0.5 })
	env.cfg.AllowProtectionOrders = false
	env.cfg.AutoConfirmMaxUSDT = 500

	a := &app{}
	err := a.autoProtectionCancelEligible(
		context.Background(),
		env,
		protectionCancelArgs{Symbol: "BTCUSDT", AlgoID: 42},
		algoOrderStatus{Symbol: "BTCUSDT", AlgoID: 42, OrderType: "STOP_MARKET", AlgoStatus: "NEW", Quantity: "0.1"},
		false,
	)
	if err == nil {
		t.Fatal("autoProtectionCancelEligible succeeded when AllowProtectionOrders is false")
	}
}

func TestProtectionBoundsAndMarkProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		minPrice := rapid.IntRange(0, 50).Draw(rt, "minPrice")
		maxPrice := rapid.IntRange(0, 200).Draw(rt, "maxPrice")
		if minPrice > 0 && maxPrice > 0 && maxPrice < minPrice {
			maxPrice = minPrice + 50
		}
		minQtyTen := rapid.IntRange(0, 5).Draw(rt, "minQtyTen")
		maxQtyTen := rapid.IntRange(0, 20).Draw(rt, "maxQtyTen")
		if minQtyTen > 0 && maxQtyTen > 0 && maxQtyTen < minQtyTen {
			maxQtyTen = minQtyTen + 5
		}

		markKind := rapid.IntRange(0, 3).Draw(rt, "markKind")
		var mark float64
		switch markKind {
		case 0:
			mark = math.NaN()
		case 1:
			mark = math.Inf(1)
		case 2:
			mark = math.Inf(-1)
		default:
			mark = float64(rapid.IntRange(50, 150).Draw(rt, "mark"))
		}

		triggerInt := rapid.IntRange(1, 250).Draw(rt, "trigger")
		qtyTen := rapid.IntRange(1, 25).Draw(rt, "qtyTen")
		orderType := "STOP_MARKET"
		if rapid.Bool().Draw(rt, "takeProfit") {
			orderType = "TAKE_PROFIT_MARKET"
		}

		env := protectionEnv(t, false, func(string) float64 { return 10.0 })
		env.market.marks[marketUSDM]["BTCUSDT"] = mark
		r := env.market.rules[marketUSDM]["BTCUSDT"]
		r.TickSize = big.NewRat(1, 1)
		r.StepSize = big.NewRat(1, 10)
		r.MinPrice = big.NewRat(int64(minPrice), 1)
		r.MaxPrice = big.NewRat(int64(maxPrice), 1)
		r.MinQty = big.NewRat(int64(minQtyTen), 10)
		r.MaxQty = big.NewRat(int64(maxQtyTen), 10)

		raw := fmt.Sprintf(`{"symbol":"BTCUSDT","type":%q,"trigger_price":"%d","quantity":"%d.%d"}`,
			orderType, triggerInt, qtyTen/10, qtyTen%10)
		_, err := (&app{}).planProtection(context.Background(), env, []byte(raw), false)

		if markKind < 3 {
			if err == nil {
				rt.Fatalf("non-finite mark %v was accepted for raw=%s", mark, raw)
			}
			return
		}

		priceOK := (minPrice == 0 || triggerInt >= minPrice) && (maxPrice == 0 || triggerInt <= maxPrice)
		qtyOK := (minQtyTen == 0 || qtyTen >= minQtyTen) && (maxQtyTen == 0 || qtyTen <= maxQtyTen)
		sideOK := (orderType == "STOP_MARKET" && float64(triggerInt) < mark) ||
			(orderType == "TAKE_PROFIT_MARKET" && float64(triggerInt) > mark)
		wantOK := priceOK && qtyOK && sideOK

		if wantOK && err != nil {
			rt.Fatalf("expected valid protection plan (minP=%d maxP=%d minQ=%d maxQ=%d mark=%.0f raw=%s), got err: %v",
				minPrice, maxPrice, minQtyTen, maxQtyTen, mark, raw, err)
		}
		if !wantOK && err == nil {
			rt.Fatalf("expected error (minP=%d maxP=%d minQ=%d maxQ=%d mark=%.0f raw=%s), got nil",
				minPrice, maxPrice, minQtyTen, maxQtyTen, mark, raw)
		}
	})
}
