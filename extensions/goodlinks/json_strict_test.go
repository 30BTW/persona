package main

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLinkIDRejectsUnsafeBytes(t *testing.T) {
	for _, id := range []string{
		"a\tb", "a b", "a\x01b", "a‮b", "..", ".", "\xff", "a/b", "a?b", "a#b",
	} {
		if err := validLinkID(id); err == nil {
			t.Fatalf("accepted unsafe link id %q", id)
		}
	}
}

func TestToolRejectsKeysOutsideItsSchema(t *testing.T) {
	f := newFakeGoodLinks(t)
	a := f.app()
	// goodlinks_link only accepts link_id; view must not be silently ignored.
	_, err := a.callTool(t.Context(), "goodlinks_link",
		json.RawMessage(`{"view":"starred","link_id":"link-1"}`))
	if err == nil {
		t.Fatal("goodlinks_link accepted an unknown view argument")
	}
	// Case-folded duplicate keys must be rejected.
	_, err = a.callTool(t.Context(), "goodlinks_links",
		json.RawMessage(`{"LINK_ID":"x","link_id":"link-1"}`))
	if err == nil {
		t.Fatal("accepted case-folded duplicate keys")
	}
}

func TestConnectorRejectsFoldedEnvelopeKey(t *testing.T) {
	a := newApp()
	raw := json.RawMessage(`{"contribution":"goodlinks","CONTRIBUTION":"goodlinks"}`)
	if _, err := a.connector(t.Context(), "tools.list", raw); err == nil {
		t.Fatal("connector accepted case-folded duplicate contribution keys")
	}
	// A single top-level null envelope remains valid.
	if _, err := a.connector(t.Context(), "tools.list", json.RawMessage(`null`)); err != nil {
		t.Fatalf("null envelope should be accepted: %v", err)
	}
}

func TestStrictJSONDepthSizeAndSurrogateExpansion(t *testing.T) {
	// Deep nesting is rejected.
	deep := []byte(strings.Repeat(`{"a":`, 80) + `{}` + strings.Repeat(`}`, 80))
	if err := validateSingleObject(deep, maxArgsBytes); err == nil {
		t.Fatal("accepted nesting beyond the depth cap")
	}

	// A 30k-rune surrogate-pair string expands to ~360 KiB of escaped JSON;
	// the size cap must cover it.
	payload := `{"note":"` + strings.Repeat(`😀`, 30000) + `"}`
	var out struct {
		Note string `json:"note"`
	}
	if err := decodeStrictObject(json.RawMessage(payload), maxArgsBytes, &out, true, "note"); err != nil {
		t.Fatalf("legal surrogate payload rejected: %v", err)
	}
	if utf8.RuneCountInString(out.Note) != 30000 {
		t.Fatalf("decoded runes=%d want 30000", utf8.RuneCountInString(out.Note))
	}

	// Oversized payload is rejected.
	big := `{"note":"` + strings.Repeat("x", maxArgsBytes+10) + `"}`
	if err := validateSingleObject([]byte(big), maxArgsBytes); err == nil {
		t.Fatal("accepted payload over the size cap")
	}

	// Additive connector fields are tolerated while known keys stay exact.
	var env struct {
		Contribution string          `json:"contribution"`
		Args         json.RawMessage `json:"args"`
	}
	if err := decodeConnectorObject(json.RawMessage(`{"contribution":"goodlinks","future":1}`), &env); err != nil {
		t.Fatalf("additive connector field rejected: %v", err)
	}

	// Action schemas reject keys outside their own contract.
	if _, err := decodeReadArgs(json.RawMessage(`{"link_id":"link-1","extra":1}`)); err == nil {
		t.Fatal("read action accepted unknown key")
	}
}

func TestRequestIDAndDraftBounds(t *testing.T) {
	if err := validRequestID(strings.Repeat("d", maxRequestIDBytes+1)); err == nil {
		t.Fatal("request id over 128 bytes accepted")
	}
	if err := validRequestID("ok-id"); err != nil {
		t.Fatal(err)
	}
	if validDraftID(strings.Repeat("d", maxDraftIDLen+1)) {
		t.Fatal("draft id over prefix-aware bound accepted")
	}
	if !validDraftID(strings.Repeat("d", maxDraftIDLen)) {
		t.Fatal("draft id at prefix-aware bound rejected")
	}
	if err := validRequestID(uiReadPrefix + strings.Repeat("d", maxDraftIDLen)); err != nil {
		t.Fatalf("full UI request id at boundary rejected: %v", err)
	}
}
