package main

import (
	"context"
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
)

const propertySeeds = 16

func TestRequestIDValidationSeeded(t *testing.T) {
	alphabet := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_:"
	var accepted, rejected int
	for seed := 0; seed < propertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed + 100)))
		for i := 0; i < 64; i++ {
			n := 1 + rng.Intn(48)
			var b strings.Builder
			for j := 0; j < n; j++ {
				b.WriteByte(alphabet[rng.Intn(len(alphabet))])
			}
			id := b.String()
			if !validRequestID(id) {
				t.Fatalf("seed %d: valid id rejected: %q", seed, id)
			}
			accepted++
			bad := id
			switch rng.Intn(5) {
			case 0:
				bad = id + " "
			case 1:
				bad = id + "\n"
			case 2:
				bad = id + string(rune(0x061C))
			case 3:
				bad = "../" + id
			case 4:
				bad = id + "/etc"
			}
			if validRequestID(bad) {
				t.Fatalf("seed %d: spoofed id accepted: %q", seed, bad)
			}
			rejected++
		}
	}
	if accepted == 0 || rejected == 0 {
		t.Fatalf("anti-vacuity: accepted=%d rejected=%d", accepted, rejected)
	}
}

func TestConnectorValidatesRequestIDAndExactEnvelopeKeys(t *testing.T) {
	f := newFakeBinance(t)
	a := testApp(t, f, tradeCfg, t.TempDir())
	ctx := context.Background()

	t.Run("space request id", func(t *testing.T) {
		raw := json.RawMessage(`{"name":"binance_spot_order","args":{},"request_id":"bad id"}`)
		if _, err := a.connector(ctx, "actions.do", raw); err == nil || !strings.Contains(err.Error(), "request_id") {
			t.Fatalf("invalid request id accepted: %v", err)
		}
	})
	t.Run("bidi request id", func(t *testing.T) {
		raw := json.RawMessage(`{"name":"binance_spot_order","args":{},"request_id":"r\u061c1"}`)
		if _, err := a.connector(ctx, "actions.do", raw); err == nil || !strings.Contains(err.Error(), "request_id") {
			t.Fatalf("bidi request id accepted: %v", err)
		}
	})
	t.Run("folded envelope key", func(t *testing.T) {
		raw := json.RawMessage(`{"REQUEST_ID":"r1","method":"status"}`)
		if _, err := a.connector(ctx, "status", raw); err == nil {
			t.Fatal("case-folded envelope key accepted")
		}
	})
	t.Run("empty and null envelope", func(t *testing.T) {
		for _, raw := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("null")} {
			if _, err := a.connector(ctx, "status", raw); err != nil {
				t.Fatalf("empty/null envelope rejected: %v", err)
			}
		}
	})
}

func TestUnknownToolIsRejectedBeforeArgsDecode(t *testing.T) {
	f := newFakeBinance(t)
	a := testApp(t, f, tradeCfg, t.TempDir())
	_, err := a.callTool(context.Background(), "binance_does_not_exist", json.RawMessage(`{not json`))
	if err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("want unknown tool error, got %v", err)
	}
}
