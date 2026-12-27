package archive

import "testing"

// TestValidateBatchRejectsBidiInSourceName ensures bidirectional formatting
// marks cannot enter archive text fields through an otherwise valid batch.
func TestValidateBatchRejectsBidiInSourceName(t *testing.T) {
	batch := testBatch("b1", 1, 1)
	batch.Sources[0].Name = "safe\u202ehidden"
	if err := ValidateBatch(batch, testNow); err == nil {
		t.Fatal("BiDi formatting mark in source name was accepted")
	}
}

// TestValidateBatchRejectsControlInDeviceModel ensures C0 controls other
// than tab/newline are rejected in header text.
func TestValidateBatchRejectsControlInDeviceModel(t *testing.T) {
	batch := testBatch("b1", 1, 1)
	batch.Devices[0].Model = "Watch\x00Pro"
	if err := ValidateBatch(batch, testNow); err == nil {
		t.Fatal("NUL control in device model was accepted")
	}
}
