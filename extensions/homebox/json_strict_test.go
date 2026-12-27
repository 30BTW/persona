package main

import (
	"os"
	"strings"
	"testing"
)

func TestStrictArgsRejectFoldDuplicateUnknownAndTrailing(t *testing.T) {
	valid := `{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"x","quantity":1}`
	invalid := []string{
		`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","Name":"x","quantity":1}`,
		`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"x","NAME":"y","quantity":1}`,
		`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"x","quantity":1,"extra":2}`,
		valid + ` {}`,
		`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"x","quantity":1}x`,
		`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"x","quantity":1}`,
	}
	// The last entry is valid; move it out by testing the first five separately.
	for i, raw := range invalid[:5] {
		var in createArgs
		if err := decodeArgsObject([]byte(raw), &in); err == nil {
			t.Fatalf("case %d accepted invalid JSON: %s", i, raw)
		}
	}
	var ok createArgs
	if err := decodeArgsObject([]byte(valid), &ok); err != nil {
		t.Fatalf("valid args rejected: %v", err)
	}
}

func TestStrictArgsRejectInvalidUTF8AndDepthAndSize(t *testing.T) {
	var in searchArgs
	if err := decodeArgsObject([]byte("{\"query\":\"bad\xff\"}"), &in); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
	deep := `{"tag_ids":` + strings.Repeat(`[`, 80) + `"x"` + strings.Repeat(`]`, 80) + `}`
	var tags struct {
		TagIDs []string `json:"tag_ids"`
	}
	if err := decodeArgsObject([]byte(deep), &tags); err == nil {
		t.Fatal("over-deep JSON accepted")
	}
	big := `{"query":"` + strings.Repeat("a", maxArgsBytes+1) + `"}`
	if err := decodeArgsObject([]byte(big), &searchArgs{}); err == nil {
		t.Fatal("oversized JSON accepted")
	}
}

func TestEmptyAndNullArgsBecomeEmptyObject(t *testing.T) {
	var in emptyArgs
	for _, raw := range []string{"", "null", "  null  "} {
		if err := decodeArgsObject([]byte(raw), &in); err != nil {
			t.Fatalf("raw %q rejected: %v", raw, err)
		}
	}
}

func TestEnvelopeAllowsAdditiveFieldsButRejectsDuplicate(t *testing.T) {
	var env struct {
		Name      string `json:"name"`
		RequestID string `json:"request_id"`
	}
	if err := decodeEnvelopeObject([]byte(`{"name":"homebox_create_item","request_id":"r1","additive":{"x":1}}`), &env); err != nil {
		t.Fatalf("additive envelope rejected: %v", err)
	}
	for _, raw := range []string{`{"name":"a"} {"name":"b"}`, `{"name":"a","name":"b"}`, `["x"]`, `{"name":"a"}x`} {
		if err := decodeEnvelopeObject([]byte(raw), &env); err == nil {
			t.Fatalf("invalid envelope accepted: %s", raw)
		}
	}
	if err := decodeEnvelopeObject(nil, &env); err != nil {
		t.Fatalf("empty envelope rejected: %v", err)
	}
	if err := decodeEnvelopeObject([]byte("null"), &env); err != nil {
		t.Fatalf("null envelope rejected: %v", err)
	}
}

func TestReceiptFileStrictObjectAndCaseSensitiveKeys(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.entries["req-1"] = writeReceipt{Key: "k", Status: "done"}
	if err := store.write(); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		"unknown field":       `{"req-1":{"key":"k","status":"done","mystery":1}}`,
		"folded status":       `{"req-1":{"key":"k","status":"pending","Status":"done"}}`,
		"duplicate top key":   `{"req-1":{"key":"k","status":"done"},"req-1":{"key":"k","status":"done"}}`,
		"non object root":     `["req-1"]`,
		"unknown receipt key": `{"req-1":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z","text":"t","extra":true}}`,
	}
	for name, raw := range cases {
		if err := os.WriteFile(store.path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatalf("%s: invalid receipt file accepted", name)
		}
	}

	// Top-level map keys are case-sensitive identifiers and coexist.
	valid := `{"req-1":{"key":"a","status":"done"},"Req-1":{"key":"b","status":"pending"}}`
	if err := os.WriteFile(store.path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("case-sensitive distinct keys rejected: %v", err)
	}
	if len(reloaded.entries) != 2 {
		t.Fatalf("entries=%d, want 2 case-sensitive keys", len(reloaded.entries))
	}
}
