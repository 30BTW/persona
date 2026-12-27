package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func validCreateJSON() string {
	return `{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","subject":"Keep context"}`
}

func TestStrictDecodeRejectsDuplicateAndFoldedKeys(t *testing.T) {
	cases := map[string]string{
		"duplicate top-level":   `{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","subject":"a","subject":"b"}`,
		"folded collision":      `{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","Subject":"a","subject":"b"}`,
		"folded unicode orbit":  `{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","SUBJECT":"a","subject":"b"}`,
		"nested duplicate":      `{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","subject":"a","extra":{"x":1,"x":2}}`,
		"trailing value":        `{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","subject":"a"} {}`,
		"array instead object":  `["/api/v3/projects/7"]`,
		"scalar instead object": `"subject"`,
		"unknown field":         `{"project_href":"/api/v3/projects/7","type_href":"/api/v3/types/1","subject":"a","is_admin":true}`,
		"invalid utf8":          "{\"project_href\":\"/api/v3/projects/7\",\"type_href\":\"/api/v3/types/1\",\"subject\":\"\xff\"}",
	}
	for name, raw := range cases {
		var in createArgs
		if err := decode([]byte(raw), &in); err == nil {
			t.Errorf("%s: expected rejection, decoded %+v", name, in)
		}
	}
}

func TestStrictDecodeAcceptsCanonicalAndEmpty(t *testing.T) {
	var in createArgs
	if err := decode(json.RawMessage(validCreateJSON()), &in); err != nil {
		t.Fatalf("canonical object rejected: %v", err)
	}
	if in.Subject != "Keep context" {
		t.Fatalf("subject = %q", in.Subject)
	}
	var empty createArgs
	if err := decode(nil, &empty); err != nil {
		t.Fatalf("empty args should decode to an empty object: %v", err)
	}
	if err := decode(json.RawMessage(`null`), &empty); err != nil {
		t.Fatalf("null args should decode to an empty object: %v", err)
	}
}

func TestStrictDecodeBlocksFoldedShadowInToolArgs(t *testing.T) {
	a := newFakeOpenProject(t).app()
	raw := json.RawMessage(`{"work_package_id":42,"Work_Package_ID":43}`)
	// The fake answers /work_packages/42; either value would be ambiguous, but the
	// duplicate folded key must be refused before any request is sent.
	if _, err := a.callTool(t.Context(), "openproject_work_package", raw); err == nil {
		t.Fatal("folded duplicate tool argument was accepted")
	}
}

func TestConnectorEnvelopeRejectsDuplicateAndNonObject(t *testing.T) {
	a := newApp()
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"contribution":"openproject","contribution":"openproject","name":"tools.list","args":{}}`),
		json.RawMessage(`{"name":"tools.list","args":{"x":1,"x":2}}`),
		json.RawMessage(`[1,2]`),
	} {
		if _, err := a.connector(context.Background(), "tools.list", raw); err == nil {
			t.Fatalf("envelope accepted %s", raw)
		}
	}
	// A well-formed envelope with an unknown forward-compatible field is allowed.
	ok := json.RawMessage(`{"contribution":"openproject","name":"tools.list","args":{},"future":true}`)
	if _, err := a.connector(context.Background(), "tools.list", ok); err != nil {
		t.Fatalf("valid envelope rejected: %v", err)
	}
}

func TestStrictJSONNestedDepthAndSize(t *testing.T) {
	deep := `{"a":` + strings.Repeat(`{"b":`, 80) + `1` + strings.Repeat(`}`, 80) + `}`
	if err := checkStrictJSONObject([]byte(deep), maxArgsBytes, true); err == nil {
		t.Fatal("deeply nested object accepted")
	}
	huge := `{"subject":"` + strings.Repeat("x", maxArgsBytes+1) + `"}`
	if err := checkStrictJSONObject([]byte(huge), maxArgsBytes, true); err == nil {
		t.Fatal("oversized object accepted")
	}
}
