package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestDecodeArgsRejectsFoldDuplicateAndBadUTF8(t *testing.T) {
	var in struct {
		URL string `json:"url"`
	}
	cases := map[string]string{
		"upper key":       `{"URL":"https://example.com"}`,
		"mixed fold key":  `{"uRL":"https://example.com"}`,
		"duplicate exact": `{"url":"a","url":"b"}`,
		"duplicate fold":  `{"url":"a","URL":"b"}`,
		"unknown field":   `{"url":"a","extra":1}`,
		"trailing value":  `{"url":"a"}{}`,
		"not an object":   `["https://example.com"]`,
		"bad utf8":        "{\"url\":\"a\xffb\"}",
	}
	for name, raw := range cases {
		if err := decode([]byte(raw), &in); err == nil {
			t.Fatalf("%s: accepted invalid arguments %s", name, raw)
		}
	}

	// Depth beyond the bound is rejected even though encoding/json's own limit is higher.
	deep := `{"url":"` + "x" + `","nested":` + repeatObject(maxJSONDepth+2) + `}`
	if err := decode([]byte(deep), &struct {
		URL    string         `json:"url"`
		Nested map[string]any `json:"nested"`
	}{}); err == nil {
		t.Fatal("accepted nesting deeper than the bound")
	}

	var ok struct {
		URL string `json:"url"`
	}
	if err := decode([]byte(`{"url":"https://example.com"}`), &ok); err != nil || ok.URL != "https://example.com" {
		t.Fatalf("exact key rejected: %v %+v", err, ok)
	}
	if err := decode(nil, &ok); err != nil {
		t.Fatalf("empty args should decode to zero value: %v", err)
	}
	if err := decode([]byte(`null`), &ok); err != nil {
		t.Fatalf("null args should decode to zero value: %v", err)
	}
}

func repeatObject(n int) string {
	out := ""
	for range n {
		out += `{"a":`
	}
	out += `1`
	for range n {
		out += `}`
	}
	return out
}

func TestUnknownToolNameIsRejectedBeforeArgsDecode(t *testing.T) {
	a := newApp()
	// Malformed args would fail decoding first if the name switch ran too early.
	_, err := a.callTool(t.Context(), "linkwarden_not_a_tool", []byte(`{broken`))
	if err == nil {
		t.Fatal("unknown tool accepted")
	}
	if !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("expected unknown-tool error, got %v", err)
	}
}

func TestEnvelopeAllowsAdditiveFieldsAndNull(t *testing.T) {
	for _, raw := range []string{
		``,
		`null`,
		`{}`,
		`{"contribution":"linkwarden","name":"linkwarden_search","args":{"query":"x"},"request_id":"r1","future_field":{"ok":true}}`,
	} {
		var in struct {
			Contribution string          `json:"contribution"`
			Name         string          `json:"name"`
			Args         json.RawMessage `json:"args"`
			RequestID    string          `json:"request_id"`
		}
		if err := decodeEnvelope([]byte(raw), &in); err != nil {
			t.Fatalf("envelope %q rejected: %v", raw, err)
		}
	}

	// Duplicate envelope keys are still rejected.
	var in struct {
		Name string `json:"name"`
	}
	if err := decodeEnvelope([]byte(`{"name":"a","name":"b"}`), &in); err == nil {
		t.Fatal("duplicate envelope key accepted")
	}
}

func TestInitConfigAllowsAdditiveFieldsAndNull(t *testing.T) {
	for _, cfg := range []string{
		`{"instance_url":"https://linkwarden.example.com","future_option":true}`,
		`null`,
		``,
	} {
		in := &ext.Init{}
		in.InitializeParams.Config = []byte(cfg)
		var out struct {
			InstanceURL string `json:"instance_url"`
		}
		if err := in.Config(&out); err != nil {
			t.Fatalf("init config %q rejected: %v", cfg, err)
		}
	}
}

func TestReceiptFileStrictNestedFieldsAndCaseSensitiveKeys(t *testing.T) {
	write := func(t *testing.T, body string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	// Top-level receipt ids are case-sensitive map keys: both spellings are distinct.
	dir := write(t, `{"Abc-1":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z","text":"ok"},"abc-1":{"key":"k2","status":"done","started_at":"2026-01-01T00:00:00Z","text":"ok2"}}`)
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("case-sensitive receipt ids rejected: %v", err)
	}

	for name, body := range map[string]string{
		"unknown nested field": `{"r1":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z","bogus":1}}`,
		"folded nested key":    `{"r1":{"key":"k","status":"done","Status":"pending","started_at":"2026-01-01T00:00:00Z"}}`,
		"duplicate receipt id": `{"r1":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z"},"r1":{"key":"k","status":"pending","started_at":"2026-01-01T00:00:00Z"}}`,
		"invalid status":       `{"r1":{"key":"k","status":"maybe","started_at":"2026-01-01T00:00:00Z"}}`,
		"oversized id":         `{"` + longID(129) + `":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z"}}`,
	} {
		if _, err := openWriteStore(write(t, body)); err == nil {
			t.Fatalf("%s: invalid receipt file accepted", name)
		}
	}
}

func longID(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'a'
	}
	return string(b)
}

func TestRequestIDAndDraftIDRejectInternalWhitespaceAndBiDi(t *testing.T) {
	invalid := []string{
		"a b",
		"a\tb",
		"a\nb",
		" leading",
		"trailing ",
		"a\u202eb", // right-to-left override
		"a\u200eb", // left-to-right mark
		"a\u2066b", // left-to-right isolate
		"a\u0000b",
	}
	for _, id := range invalid {
		if validRequestID(id) {
			t.Fatalf("validRequestID accepted %q", id)
		}
		if validDraftID(id) {
			t.Fatalf("validDraftID accepted %q", id)
		}
	}
	valid := []string{
		"ui-save:0123456789abcdef0123456789abcdef",
		"ui-archive:0123456789abcdef0123456789abcdef",
		"s0-req-0",
		"a.b-c_d",
	}
	for _, id := range valid {
		if !validRequestID(id) {
			t.Fatalf("validRequestID rejected %q", id)
		}
		if !validDraftID(id) {
			t.Fatalf("validDraftID rejected %q", id)
		}
	}
}
