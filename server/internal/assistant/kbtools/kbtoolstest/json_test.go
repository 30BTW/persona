package kbtoolstest

import (
	"encoding/json"
	"testing"
)

func TestJSONEqualDetectsNumberPrecisionLossAndKeyChanges(t *testing.T) {
	big := `{"steps":[null,false,9007199254740993]}`
	if !JSONEqual(big, json.RawMessage(big)) {
		t.Fatal("same JSON should compare equal")
	}
	// A float64 round-trip would collapse 9007199254740993 to ...992; that must be detected.
	if JSONEqual(big, json.RawMessage(`{"steps":[null,false,9007199254740992]}`)) {
		t.Fatal("precision loss of 9007199254740993 was accepted")
	}
	// Keys must not be added or dropped.
	if JSONEqual(big, json.RawMessage(`{"steps":[null,false,9007199254740993],"extra":1}`)) {
		t.Fatal("an added key was accepted")
	}
	if JSONEqual(big, json.RawMessage(`{"steps":[null,false]}`)) {
		t.Fatal("a missing value was accepted")
	}
}
