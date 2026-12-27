package main

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStrictArgsRejectFoldedAndTrailingKeys(t *testing.T) {
	var folded orderArgs
	if err := decodeStrict(json.RawMessage(`{"SYMBOL":"BTCUSDT","side":"BUY","type":"LIMIT"}`), &folded); err == nil {
		t.Fatal("case-folded key was accepted")
	}
	var trailing orderArgs
	if err := decodeStrict(json.RawMessage(`{"symbol":"BTCUSDT"} {"side":"BUY"}`), &trailing); err == nil {
		t.Fatal("trailing JSON value was accepted")
	}
	var dup orderArgs
	if err := decodeStrict(json.RawMessage(`{"symbol":"BTCUSDT","symbol":"ETHUSDT"}`), &dup); err == nil {
		t.Fatal("duplicate key was accepted")
	}
	var unknown orderArgs
	if err := decodeStrict(json.RawMessage(`{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","nope":1}`), &unknown); err == nil {
		t.Fatal("unknown field was accepted")
	}
}

func TestEnvelopeStrictnessSeeded(t *testing.T) {
	for seed := 0; seed < propertySeeds; seed++ {
		var in struct {
			wire.ConnectorDoParams
			ApprovalProtocol string `json:"approval_protocol"`
		}
		raw := json.RawMessage(`{"request_id":"r1","name":"binance_price","args":{},"future_additive":{"x":1}}`)
		if err := decodeEnvelopeObject(raw, &in); err != nil {
			t.Fatalf("seed %d: additive envelope rejected: %v", seed, err)
		}
		if in.RequestID != "r1" {
			t.Fatalf("seed %d: request id not decoded", seed)
		}
		folded := json.RawMessage(`{"request_id":"r1","REQUEST_ID":"r2"}`)
		if err := decodeEnvelopeObject(folded, &in); err == nil {
			t.Fatalf("seed %d: folded/duplicate envelope key accepted", seed)
		}
	}
}
