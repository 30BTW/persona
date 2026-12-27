package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecodeRejectsDuplicateAndFoldedKeys(t *testing.T) {
	valid := `{"item_id":"` + itemID + `"}`
	if err := decode(json.RawMessage(valid), &readArgs{}); err != nil {
		t.Fatalf("valid args rejected: %v", err)
	}
	bad := []string{
		`{"item_id":"` + itemID + `","item_id":"` + itemID + `"}`,
		`{"ITEM_ID":"` + itemID + `"}`,
		`{"Item_ID":"` + itemID + `","item_id":"` + itemID + `"}`,
		`{"item_id":"` + itemID + `","Item_ID":"` + itemID + `"}`,
		`{"item_id":"` + itemID + `","item_` + "ſ" + `d":"x"}`,
		`{"item_id":"` + itemID + `","unknown":1}`,
		`["not","an","object"]`,
		`{"item_id":"` + itemID + `"} trailing`,
	}
	for _, raw := range bad {
		var in readArgs
		if err := decode(json.RawMessage(raw), &in); err == nil {
			t.Fatalf("accepted strict-invalid args: %s", raw)
		}
	}
}

func TestFoldJSONKeyMatchesSimpleFoldOrbits(t *testing.T) {
	pairs := [][2]string{{"s", "ſ"}, {"S", "ſ"}, {"k", "K"}, {"K", "K"}}
	for _, p := range pairs {
		if foldJSONKey(p[0]) != foldJSONKey(p[1]) {
			t.Errorf("fold %q vs %q: %q != %q", p[0], p[1], foldJSONKey(p[0]), foldJSONKey(p[1]))
		}
	}
	if foldJSONKey("item_id") != foldJSONKey("item_id") {
		t.Fatal("stable key changed")
	}
}

func TestDecodeEnvelopeAllowsNullHandOff(t *testing.T) {
	var in struct {
		Name string `json:"name"`
	}
	// Legacy callers pass a literal null argument object for no-parameter calls.
	if err := decodeStrictEnvelope([]byte("null"), &in); err != nil {
		t.Fatalf("null envelope rejected: %v", err)
	}
	if err := decodeStrictEnvelope([]byte("  null\n"), &in); err != nil {
		t.Fatalf("whitespace-wrapped null rejected: %v", err)
	}
	for _, raw := range []string{"null {}", "null{}", `null "x"`, `{"name":"x","name":"y"}`} {
		if err := decodeStrictEnvelope([]byte(raw), &in); err == nil {
			t.Fatalf("accepted malformed envelope %q", raw)
		}
	}
}

func TestDecodeEnvelopeRejectsDuplicatesButKeepsAdditiveFields(t *testing.T) {
	var in struct {
		Name      string          `json:"name"`
		Args      json.RawMessage `json:"args"`
		RequestID string          `json:"request_id"`
	}
	if err := decodeStrictEnvelope([]byte(`{"name":"x","request_id":"a","request_id":"b"}`), &in); err == nil {
		t.Fatal("duplicate envelope key accepted")
	}
	if err := decodeStrictEnvelope([]byte(`{"name":"x","request_id":"a","future":{"nested":[1,2]}}`), &in); err != nil {
		t.Fatalf("additive envelope field rejected: %v", err)
	}
	if in.RequestID != "a" {
		t.Fatalf("request id = %q", in.RequestID)
	}
}

func TestReceiptFieldsAreStrict(t *testing.T) {
	valid := []byte(`{"r1":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z"}}`)
	if err := checkStrictJSONObject(valid, maxReceiptStoreSize, false); err != nil {
		t.Fatalf("valid receipt rejected: %v", err)
	}
	if err := decodeReceiptStrict(json.RawMessage(`{"key":"k","status":"pending"}`)); err != nil {
		t.Fatalf("pending receipt rejected: %v", err)
	}
	for _, raw := range []string{
		`{"key":"k","status":"done","unknown":1}`,
		`{"key":"k","Key":"k2","status":"done"}`,
		`{"key":"k","status":"done","started_at":"x","text":"t","extra":true}`,
	} {
		if err := decodeReceiptStrict(json.RawMessage(raw)); err == nil {
			t.Fatalf("strict receipt accepted invalid fields: %s", raw)
		}
	}
	// Empty key and an unknown top-level request id are rejected on load.
	dir := t.TempDir()
	bad := filepath.Join(dir, "write-receipts.json")
	if err := os.WriteFile(bad, []byte(`{"r1":{"key":"  ","status":"done"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("empty receipt key accepted")
	}
}

func TestReceiptMapKeysStayCaseSensitive(t *testing.T) {
	raw := []byte(`{"Ab":{"key":"k","status":"done"},"ab":{"key":"k2","status":"done"}}`)
	if err := checkStrictJSONObject(raw, maxReceiptStoreSize, false); err != nil {
		t.Fatalf("case-sensitive top-level receipt keys rejected: %v", err)
	}
	var entries map[string]writeReceipt
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("folded receipt keys collapsed: %d entries", len(entries))
	}
}

func TestReceiptFileRejectsDuplicateRequestIDs(t *testing.T) {
	raw := []byte(`{"a":{"key":"k","status":"done"},"a":{"key":"k2","status":"done"}}`)
	if err := checkStrictJSONObject(raw, maxReceiptStoreSize, false); err == nil {
		t.Fatal("duplicate top-level receipt id accepted")
	}
	// Duplicate keys inside a receipt object are also refused.
	nested := []byte(`{"a":{"key":"k","key":"k2","status":"done"}}`)
	if err := checkStrictJSONObject(nested, maxReceiptStoreSize, false); err == nil {
		t.Fatal("duplicate nested receipt field accepted")
	}
}

func TestDecodeRejectsNonUTF8AndOversized(t *testing.T) {
	// Invalid UTF-8 is replaced by the decoder; the strict scanner rejects it.
	bad := append([]byte(`{"item_id":"`+itemID+`"`), 0xff)
	bad = append(bad, []byte(`}`)...)
	if err := decode(json.RawMessage(bad), &readArgs{}); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
	long := `{"item_id":"` + strings.Repeat("a", maxArgsBytes+1) + `"}`
	if err := decode(json.RawMessage(long), &readArgs{}); err == nil {
		t.Fatal("oversized args accepted")
	}
}
