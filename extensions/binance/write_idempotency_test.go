package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// TestWithinAmountLimitRejectsNonFinite guards the NaN/Inf comparison panic.
func TestWithinAmountLimitRejectsNonFinite(t *testing.T) {
	d, err := decFromString("10")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("withinAmountLimit panicked on NaN limit: %v", r)
		}
	}()
	if withinAmountLimit(d, math.NaN()) {
		t.Fatal("NaN limit must not bound an amount")
	}
	if withinAmountLimit(d, math.Inf(1)) {
		t.Fatal("+Inf limit must not bound an amount")
	}
}

// TestConcurrentSameRequestIDSingleWrite runs bounded seeded property cases:
// many goroutines sharing one request id must produce exactly one exchange
// write and identical receipts.
func TestConcurrentSameRequestIDSingleWrite(t *testing.T) {
	cfg := `{"trading_enabled":true,"markets":["spot"],"symbol_whitelist":["BTCUSDT"],"max_order_usdt":100,"max_daily_usdt":1000000,"max_orders_per_day":1000,"timezone":"UTC"}`
	args := json.RawMessage(`{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.1","price":"96"}`)
	for seed := 1; seed <= propertySeeds; seed++ {
		f := newFakeBinance(t)
		a := testApp(t, f, cfg, t.TempDir())
		id := fmt.Sprintf("seed-%d", seed)
		goroutines := 2 + seed%4
		results := make(chan map[string]any, goroutines)
		errs := make(chan error, goroutines)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < goroutines; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				out, err := a.do(context.Background(), id, "binance_spot_order", args)
				if err != nil {
					errs <- err
					return
				}
				results <- out
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		close(errs)
		for err := range errs {
			t.Fatalf("seed %d: unexpected error: %v", seed, err)
		}
		var first string
		count := 0
		for out := range results {
			count++
			if first == "" {
				first = out["text"].(string)
			} else if out["text"].(string) != first {
				t.Fatalf("seed %d: divergent receipts", seed)
			}
		}
		if count != goroutines {
			t.Fatalf("seed %d: only %d/%d receipts", seed, count, goroutines)
		}
		if n := f.seen("POST api.binance.com /api/v3/order"); n != 1 {
			t.Fatalf("seed %d: %d exchange writes for one request id", seed, n)
		}
		used, orders := a.ledger.usage(a.cfg.dayKey(a.now()))
		if orders != 1 || used < 9.59 || used > 9.61 {
			t.Fatalf("seed %d: ledger used=%v orders=%d, want one ~9.6", seed, used, orders)
		}
	}
}

// TestCancelDuringPreWriteReadLeavesNoOrderOrPending cancels the caller while
// the fresh price read is in flight. The request must use the caller context
// (not a detached write context), abort before the pending row or allowance
// reservation is written, and send no order.
func TestCancelDuringPreWriteReadLeavesNoOrderOrPending(t *testing.T) {
	f := newFakeBinance(t)
	cfg := `{"trading_enabled":true,"markets":["spot"],"symbol_whitelist":["BTCUSDT"],"max_order_usdt":100,"max_daily_usdt":1000000,"timezone":"UTC"}`
	a := testApp(t, f, cfg, t.TempDir())
	args := json.RawMessage(`{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.1","price":"96"}`)

	entered := make(chan struct{})
	block := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer block.Close()
	a.cl.hostURL = func(host string) string {
		if host == hostPublic {
			return block.URL + "/data-api.binance.vision"
		}
		return f.hostURL(host)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()

	_, err := a.do(ctx, "cancel-before-write", "binance_spot_order", args)
	if err == nil {
		t.Fatal("expected the canceled pre-write read to fail the write")
	}
	if n := f.seen("POST api.binance.com /api/v3/order"); n != 0 {
		t.Fatalf("exchange order sent after pre-write cancellation: %d", n)
	}
	snap := a.ledger.snapshot()
	if len(snap.Placed) != 0 {
		t.Fatalf("pending order row left behind: %+v", snap.Placed)
	}
	if _, ok := a.ledger.result("cancel-before-write"); ok {
		t.Fatal("result receipt written before the remote write")
	}
	used, orders := a.ledger.usage(a.cfg.dayKey(a.now()))
	if orders != 0 || used != 0 {
		t.Fatalf("allowance reserved after cancellation: used=%v orders=%d", used, orders)
	}
}
