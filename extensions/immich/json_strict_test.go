package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateSingleObjectRejectsMalformedJSON(t *testing.T) {
	cases := map[string]string{
		"empty":          ``,
		"array":          `[]`,
		"scalar":         `"x"`,
		"trailing value": `{"a":1}{"b":2}`,
		"trailing token": `{"a":1} x`,
		"invalid utf8":   "{\"a\":\"x\xffy\"}",
		"dup exact":      `{"a":1,"a":2}`,
		"dup folded":     `{"A":1,"a":2}`,
		"nested dup":     `{"o":{"x":1,"X":2}}`,
		"deep":           strings.Repeat(`{"a":`, maxJSONNestDepth+2) + strings.Repeat(`0`, maxJSONNestDepth+2) + strings.Repeat(`}`, maxJSONNestDepth+2),
	}
	for name, raw := range cases {
		if err := validateSingleObject([]byte(raw), maxArgsBytes); err == nil {
			t.Errorf("%s: accepted invalid JSON %q", name, raw)
		}
	}
	if err := validateSingleObject([]byte(`{"a":{"b":[1,2,3]}}`), maxArgsBytes); err != nil {
		t.Fatalf("valid nested object rejected: %v", err)
	}
}

func TestToolArgsAreDecodedAgainstTheirOwnSchema(t *testing.T) {
	valid := map[string]string{
		"immich_search":       `{"query":"sun","favorites_only":false,"cursor":"c1"}`,
		"immich_smart_search": `{"query":"sun"}`,
		"immich_asset":        `{"asset_id":"123e4567-e89b-42d3-a456-426614174000"}`,
		"immich_albums":       `{}`,
		"immich_album":        `{"album_id":"223e4567-e89b-42d3-a456-426614174000"}`,
	}
	for name, raw := range valid {
		if _, err := decodeToolArgs(name, json.RawMessage(raw)); err != nil {
			t.Errorf("%s rejected valid args %s: %v", name, raw, err)
		}
	}

	foreign := map[string]string{
		"immich_search":       `{"asset_id":"123e4567-e89b-42d3-a456-426614174000"}`,
		"immich_smart_search": `{"cursor":"c1"}`,
		"immich_asset":        `{"query":"sun"}`,
		"immich_albums":       `{"query":"sun"}`,
		"immich_album":        `{"asset_id":"123e4567-e89b-42d3-a456-426614174000"}`,
	}
	for name, raw := range foreign {
		if _, err := decodeToolArgs(name, json.RawMessage(raw)); err == nil {
			t.Errorf("%s accepted foreign field: %s", name, raw)
		}
	}

	// Top-level names must match exactly; Unicode/ASCII case folding cannot bypass.
	for _, raw := range []string{
		`{"Query":"sun"}`,
		`{"FAVORITES_ONLY":true}`,
		`{"Asset_ID":"123e4567-e89b-42d3-a456-426614174000"}`,
	} {
		if _, err := decodeToolArgs("immich_search", json.RawMessage(raw)); err == nil {
			t.Errorf("accepted case-folded top-level key: %s", raw)
		}
	}

	// Unknown tool name is reported before argument parsing.
	_, err := decodeToolArgs("immich_not_real", json.RawMessage(`{not valid json`))
	if err == nil || !strings.Contains(err.Error(), "no tool immich_not_real") {
		t.Fatalf("unknown tool err = %v", err)
	}
}

func TestFavoriteArgsStrictAndExact(t *testing.T) {
	if _, err := decodeFavoriteArgs(json.RawMessage(`{"asset_id":"123e4567-e89b-42d3-a456-426614174000","favorite":true}`)); err != nil {
		t.Fatalf("valid favorite args rejected: %v", err)
	}
	for _, raw := range []string{
		`{"asset_id":"123e4567-e89b-42d3-a456-426614174000","favorite":true,"extra":1}`,
		`{"ASSET_ID":"123e4567-e89b-42d3-a456-426614174000","favorite":true}`,
		`{"asset_id":"123e4567-e89b-42d3-a456-426614174000","favorite":true,"favorite":false}`,
		`{}`,
	} {
		if _, err := decodeFavoriteArgs(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid favorite args: %s", raw)
		}
	}
}

func TestConnectorEnvelopeToleratesAdditiveFieldsAndNullParams(t *testing.T) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	raw := json.RawMessage(`{"contribution":"immich","name":"immich_search","args":{},"request_id":"r1","params":null,"future":"x"}`)
	if err := decodeConnectorObject(raw, &in); err != nil {
		t.Fatalf("additive envelope rejected: %v", err)
	}
	if in.Name != "immich_search" || in.RequestID != "r1" {
		t.Fatalf("decoded envelope = %+v", in)
	}

	for _, bad := range []string{
		`{"Name":"immich_search"}`,
		`{"contribution":"immich","name":"x","name":"y"}`,
		`{"args":{},"args":{}}`,
		`not-json`,
	} {
		if err := decodeConnectorObject(json.RawMessage(bad), &in); err == nil {
			t.Fatalf("accepted bad envelope: %s", bad)
		}
	}

	// Empty and null envelopes decode to an empty struct rather than erroring.
	for _, raw := range []json.RawMessage{nil, {}, json.RawMessage(`null`)} {
		if err := decodeConnectorObject(raw, &in); err != nil {
			t.Fatalf("empty envelope %q rejected: %v", raw, err)
		}
	}
}

func TestInitConfigAllowsAdditiveFieldsAndNull(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	dir := t.TempDir()
	for _, cfg := range []string{
		`{"instance_url":` + jsonString(f.srv.URL) + `,"future_option":true,"params":null}`,
		`null`,
		``,
	} {
		in := initParams(cfg, testToken, dir)
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("config %q rejected: %v", cfg, err)
		}
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
