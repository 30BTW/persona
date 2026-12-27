package main

import (
	"encoding/json"
	"testing"
)

func TestHardeningDecodeRejectsDuplicateKeysAndInvalidUTF8(t *testing.T) {
	var in struct {
		URL string `json:"url"`
	}
	if err := decode(json.RawMessage(`{"url":"a","url":"b"}`), &in); err == nil {
		t.Fatal("duplicate exact key accepted")
	}
	if err := decode(json.RawMessage("{\"url\":\"bad\xff\"}"), &in); err == nil {
		t.Fatal("invalid UTF-8 accepted")
	}
}

func TestHardeningDecodeRejectsUnknownTopLevelKey(t *testing.T) {
	var in struct {
		URL string `json:"url"`
	}
	if err := decode(json.RawMessage(`{"url":"https://example.com","slug":"x"}`), &in); err == nil {
		t.Fatal("unknown key accepted for the action schema")
	}
}

func TestHardeningEnvelopeRejectsDuplicateKeyKeepsAdditive(t *testing.T) {
	a := newApp()
	if _, err := a.connector(t.Context(), "tools.list",
		json.RawMessage(`{"contribution":"mealie","contribution":"mealie"}`)); err == nil {
		t.Fatal("duplicate envelope key accepted")
	}
	out, err := a.connector(t.Context(), "tools.list",
		json.RawMessage(`{"contribution":"mealie","future_field":true}`))
	if err != nil {
		t.Fatalf("additive envelope field rejected: %v", err)
	}
	if _, ok := out.(map[string]any); !ok {
		t.Fatalf("unexpected result type %T", out)
	}
	if _, err := a.connector(t.Context(), "tools.list", json.RawMessage(`[]`)); err == nil {
		t.Fatal("top-level array accepted")
	}
}
