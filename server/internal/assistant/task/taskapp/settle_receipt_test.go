package taskapp

import "testing"

// A turn receipt id is stable across a re-read that changes the transcript revision: it hashes the turn's identity.
func TestTaskTurnReceiptID(t *testing.T) {
	a := TurnReceiptID("todo1", "box", "s1", "turn-7")
	b := TurnReceiptID("todo1", "box", "s1", "turn-8")
	if a == b {
		t.Errorf("different turn keys got the same receipt id: %q", a)
	}
	if got := TurnReceiptID("todo1", "box", "s1", "turn-7"); got != a {
		t.Errorf("receipt id not stable: %q != %q", got, a)
	}
	if got := TurnReceiptID("todo1", "box", "s1", ""); got != "" {
		t.Errorf("empty turn key receipt id = %q, want empty", got)
	}
}

// A turn's receipt id hashes what it hashed before receipts named their run: a manager upgraded between a turn's
// receipt and a second look at that turn finds the receipt under the same id and writes no second one.
func TestReceiptIDKeepsItsInputs(t *testing.T) {
	if got := TurnReceiptID("todo1", "box", "s1", "turn-7"); got != "feed_turn_6ea0311ff3f9e31dc14e" {
		t.Fatalf("TurnReceiptID = %q", got)
	}
}
