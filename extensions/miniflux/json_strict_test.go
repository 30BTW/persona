package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDecodeRejectsDuplicateFoldedAndUnknownKeys(t *testing.T) {
	valid := `{"entry_id":42}`
	var ok entryArgs
	if err := decode(json.RawMessage(valid), &ok); err != nil || ok.EntryID != 42 {
		t.Fatalf("valid args rejected: %v %+v", err, ok)
	}

	bad := []string{
		`{"entry_id":42,"entry_id":43}`,
		`{"ENTRY_ID":42}`,
		`{"Entry_ID":42,"entry_id":43}`,
		`{"entry_id":42,"Entry_ID":43}`,
		`{"entry_id":42,"entry_` + "ſ" + `d":43}`,
		`{"entry_id":42,"unknown":1}`,
		`[42]`,
		`{"entry_id":42} trailing`,
		`{"entry_id":"not-a-number"}`,
	}
	for _, raw := range bad {
		var in entryArgs
		if err := decode(json.RawMessage(raw), &in); err == nil {
			t.Fatalf("accepted strict-invalid args: %s", raw)
		}
	}

	// listArgs has its own exact top-level schema; folded "View" must not bind.
	var list listArgs
	if err := decode(json.RawMessage(`{"VIEW":"starred"}`), &list); err == nil {
		t.Fatalf("folded list field accepted: %+v", list)
	}
}

func TestDecodeAcceptsEmptyAndNullArgs(t *testing.T) {
	for _, raw := range []string{``, `null`, `{ }`} {
		var in listArgs
		if err := decode(json.RawMessage(raw), &in); err != nil {
			t.Fatalf("empty args %q rejected: %v", raw, err)
		}
	}
}

func TestDecodeRejectsNonUTF8AndOversized(t *testing.T) {
	bad := append([]byte(`{"entry_id":42`), 0xff)
	bad = append(bad, []byte(`}`)...)
	var in entryArgs
	if err := decode(json.RawMessage(bad), &in); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
	long := `{"query":"` + strings.Repeat("a", 300) + `"}`
	// The query validator still caps runes, but the byte decoder bound must also exist.
	var q listArgs
	if err := decode(json.RawMessage(long), &q); err == nil {
		// decode itself is byte-bounded; the semantic validator rejects >200 runes.
		if err := q.validate(); err == nil {
			t.Fatal("oversized query passed validation")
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
}

func TestEnvelopeAllowsAdditiveFieldsButRejectsDuplicates(t *testing.T) {
	var in struct {
		Name      string          `json:"name"`
		Args      json.RawMessage `json:"args"`
		RequestID string          `json:"request_id"`
	}
	if err := decodeStrictEnvelope([]byte(`{"name":"miniflux_entry","request_id":"a","future":{"nested":[1,2]},"args":null}`), &in); err != nil {
		t.Fatalf("additive envelope or null args rejected: %v", err)
	}
	if in.RequestID != "a" || in.Name != "miniflux_entry" {
		t.Fatalf("envelope decoded wrong: %+v", in)
	}
	if err := decodeStrictEnvelope([]byte(`{"name":"x","request_id":"a","request_id":"b"}`), &in); err == nil {
		t.Fatal("duplicate envelope key accepted")
	}
	for _, raw := range []string{``, `null`} {
		if err := decodeStrictEnvelope([]byte(raw), &in); err != nil {
			t.Fatalf("empty/params-null handoff rejected (%q): %v", raw, err)
		}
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

func TestReceiptFileRejectsDuplicateAndUnknownFields(t *testing.T) {
	if err := checkStrictJSONObject([]byte(`{"a":{"key":"k","status":"done"},"a":{"key":"k2","status":"done"}}`), maxReceiptStoreSize, false); err == nil {
		t.Fatal("duplicate top-level receipt id accepted")
	}
	if err := checkStrictJSONObject([]byte(`{"a":{"key":"k","key":"k2","status":"done"}}`), maxReceiptStoreSize, false); err == nil {
		t.Fatal("duplicate nested receipt field accepted")
	}
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, []byte(`{"a":{"key":"k","status":"done","unknown":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("receipt with unknown nested field accepted")
	}
}
