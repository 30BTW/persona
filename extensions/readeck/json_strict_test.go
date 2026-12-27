package main

import (
	"strings"
	"testing"
)

func TestStrictDecodeRejectsAmbiguousObjects(t *testing.T) {
	invalid := map[string]string{
		"duplicate url key":     `{"url":"https://a.example.com/1","url":"https://b.example.com/2"}`,
		"duplicate bookmark id": `{"bookmark_id":"bm_1","bookmark_id":"bm_2"}`,
		"folded url key":        `{"URL":"https://fold.example.com/"}`,
		"folded progress key":   `{"bookmark_id":"bm_1","Read_Progress":50}`,
		"unknown field":         `{"url":"https://a.example.com/","evil":1}`,
		"trailing value":        `{"url":"https://a.example.com/"} {}`,
		"json array":            `["https://a.example.com/"]`,
		"json scalar":           `"hello"`,
		"nested duplicate":      `{"bookmark_id":"bm_1","labels":["a"],"x":{"a":1,"a":2}}`,
		"invalid utf8":          "{\"url\":\"https://a.example.com/\"}\xff",
	}
	for name, raw := range invalid {
		var in saveArgs
		err := decode([]byte(raw), &in)
		if err == nil {
			t.Errorf("%s: expected strict decode error, got url=%q", name, in.URL)
		}
	}

	// The tool-arguments struct has its own canonical key set.
	for _, raw := range []string{
		`{"view":"search","query":"x","offset":1,"unknown":true}`,
		`{"view":"unread","view":"favorites"}`,
	} {
		var in struct {
			BookmarkID string `json:"bookmark_id"`
			View       string `json:"view"`
			Query      string `json:"query"`
			Offset     int    `json:"offset"`
		}
		if err := decode([]byte(raw), &in); err == nil {
			t.Errorf("tool args accepted ambiguous object: %s", raw)
		}
	}
}

func TestStrictDecodeAcceptsCanonicalObjects(t *testing.T) {
	var save saveArgs
	if err := decode([]byte(`{"url":"https://a.example.com/","title":"T","labels":["x"]}`), &save); err != nil {
		t.Fatalf("canonical save args rejected: %v", err)
	}
	if save.URL != "https://a.example.com/" || len(save.Labels) != 1 {
		t.Fatalf("decoded save args wrong: %+v", save)
	}

	var update updateArgs
	if err := decode([]byte(`{"bookmark_id":"bm_1","read_progress":50}`), &update); err != nil {
		t.Fatalf("canonical update args rejected: %v", err)
	}
	if update.ReadProgress == nil || *update.ReadProgress != 50 {
		t.Fatalf("progress not decoded: %+v", update.ReadProgress)
	}

	// Empty and null arguments normalize to an empty object, as before.
	for _, raw := range []string{"", "null", "   "} {
		var in saveArgs
		if err := decode([]byte(raw), &in); err != nil {
			t.Fatalf("empty args %q rejected: %v", raw, err)
		}
	}
}

func TestStrictDecodeBoundsArguments(t *testing.T) {
	const maxArgsBytes = 256 << 10

	big := `{"note":"` + strings.Repeat("a", maxArgsBytes+10) + `"}`
	var in updateArgs
	if err := decode([]byte(big), &in); err == nil {
		t.Fatal("oversized argument object was accepted")
	}
}

func TestStrictCheckerRejectsDeepNesting(t *testing.T) {
	const maxDepth = 64
	deep := `{"a":`
	for range maxDepth + 5 {
		deep += `{"b":`
	}
	deep += `1`
	for range maxDepth + 5 {
		deep += `}`
	}
	deep += `}`
	if err := checkStrictJSONObject([]byte(deep), maxArgsBytes, true); err == nil {
		t.Fatal("deeply nested object was accepted")
	}
}
