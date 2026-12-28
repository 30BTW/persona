package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestManifestPackagingBoundaries(t *testing.T) {
	raw := `{
		"manifest_version": 1,
		"id": "briefing",
		"name": "Daily briefing",
		"version": "2.3.4",
		"tags": ["daily", "routine"],
		"replaces": "legacy-briefing",
		"icon": "assets/icon.png",
		"extra": {"nested": [1, 2, 3]},
		"engines": {"extension_protocol": 1}
	}
	`
	packaged := packagedManifest([]byte(raw))
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(packaged, &fields); err != nil {
		t.Fatalf("packaged manifest is not JSON: %v", err)
	}
	for _, stripped := range []string{"tags", "replaces", "icon"} {
		if _, exists := fields[stripped]; exists {
			t.Fatalf("packaged manifest kept source-only field %q", stripped)
		}
	}
	for _, kept := range []string{"manifest_version", "id", "name", "version", "extra", "engines"} {
		if _, exists := fields[kept]; !exists {
			t.Fatalf("packaged manifest dropped field %q", kept)
		}
	}
	meta, err := parseManifestMetadata(packaged)
	if err != nil || meta.ID != "briefing" || meta.Version != "2.3.4" {
		t.Fatalf("packaged metadata = %+v, %v", meta, err)
	}

	// Field order and surrounding whitespace do not change the packaged bytes.
	reordered := `{"engines":{"extension_protocol":1},"version":"2.3.4","name":"Daily briefing","id":"briefing","manifest_version":1,"extra":{"nested":[1,2,3]},"icon":"assets/icon.png","replaces":"legacy-briefing","tags":["daily","routine"]}`
	if again := packagedManifest([]byte(reordered)); !bytes.Equal(again, packaged) {
		t.Fatalf("packaged manifest depends on input order:\n got=%s\nwant=%s", again, packaged)
	}
	// Escaped object keys normalize to their decoded names.
	escaped := packagedManifest([]byte("{\"\\u0069d\":\"briefing\",\"\\u0076ersion\":\"1.0.0\"}"))
	var escapedFields map[string]json.RawMessage
	if err := json.Unmarshal(escaped, &escapedFields); err != nil {
		t.Fatal(err)
	}
	if string(escapedFields["id"]) != `"briefing"` || string(escapedFields["version"]) != `"1.0.0"` {
		t.Fatalf("escaped keys were not normalized: %s", escaped)
	}

	malformed := []struct {
		name string
		raw  string
	}{
		{"empty", ``},
		{"whitespace", " \n\t "},
		{"object_open", `{`},
		{"missing_value", `{"id":}`},
		{"missing_comma", `{"id":"briefing" "version":"1.0.0"}`},
		{"unterminated", `{"id":"briefing"`},
		{"trailing_array", `{"id":"briefing"}{}`},
		{"trailing_string", `{"id":"briefing"}"x"`},
		{"trailing_number", `{"id":"briefing"}1`},
		{"top_string", `"briefing"`},
		{"top_number", `1`},
		{"top_bool", `true`},
		{"top_array", `[]`},
		{"top_null", `null`},
		{"duplicate_id", `{"id":"briefing","id":"other"}`},
		{"duplicate_escaped_id", "{\"id\":\"briefing\",\"\\u0069d\":\"other\"}"},
		{"duplicate_version", `{"version":"1.0.0","version":"1.0.1"}`},
		{"trailing_comma", `{"id":"briefing",}`},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("packagedManifest(%s) did not panic", tc.name)
				}
			}()
			_ = packagedManifest([]byte(tc.raw))
		})
	}
}

func TestManifestMetadataValidationMatrix(t *testing.T) {
	valid := []struct {
		name    string
		raw     string
		id      string
		version string
	}{
		{"minimal", `{"id":"briefing","version":"1.0.0"}`, "briefing", "1.0.0"},
		{"extra_fields", `{"id":"briefing","version":"1.0.0","name":"Daily briefing","extra":{"a":1}}`, "briefing", "1.0.0"},
		{"semver_suffix", `{"id":"briefing","version":"1.2.3-rc.1+build.5"}`, "briefing", "1.2.3-rc.1+build.5"},
		{"whitespace_around_object", " \n{\"id\":\"briefing\",\"version\":\"1.0.0\"}\t", "briefing", "1.0.0"},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			meta, err := parseManifestMetadata([]byte(tc.raw))
			if err != nil || meta.ID != tc.id || meta.Version != tc.version {
				t.Fatalf("parseManifestMetadata(%s) = %+v, %v", tc.raw, meta, err)
			}
		})
	}

	const sentinel = "secret-sentinel-value"
	invalid := []struct {
		name string
		raw  string
	}{
		{"null", `null`},
		{"array", `[]`},
		{"string", `"briefing"`},
		{"number", `1`},
		{"bool", `true`},
		{"empty_object", `{}`},
		{"missing_version", `{"id":"briefing"}`},
		{"missing_id", `{"version":"1.0.0"}`},
		{"null_id", `{"id":null,"version":"1.0.0"}`},
		{"null_version", `{"id":"briefing","version":null}`},
		{"empty_id", `{"id":"","version":"1.0.0"}`},
		{"empty_version", `{"id":"briefing","version":""}`},
		{"spaces_id", `{"id":"   ","version":"1.0.0"}`},
		{"spaces_version", `{"id":"briefing","version":"   "}`},
		{"leading_space_id", `{"id":" briefing","version":"1.0.0"}`},
		{"trailing_space_id", `{"id":"briefing ","version":"1.0.0"}`},
		{"leading_space_version", `{"id":"briefing","version":" 1.0.0"}`},
		{"trailing_space_version", `{"id":"briefing","version":"1.0.0 "}`},
		{"newline_id", `{"id":"briefing\n","version":"1.0.0"}`},
		{"tab_version", `{"id":"briefing","version":"\t1.0.0"}`},
		{"number_id", `{"id":1,"version":"1.0.0"}`},
		{"number_version", `{"id":"briefing","version":1}`},
		{"bool_id", `{"id":true,"version":"1.0.0"}`},
		{"bool_version", `{"id":"briefing","version":false}`},
		{"object_id", `{"id":{"value":"` + sentinel + `"},"version":"1.0.0"}`},
		{"array_version", `{"id":"briefing","version":["` + sentinel + `"]}`},
		{"case_folded_id", `{"ID":"briefing","version":"1.0.0"}`},
		{"case_folded_version", `{"id":"briefing","VERSION":"1.0.0"}`},
		{"trailing_token", `{"id":"briefing","version":"1.0.0"} {}`},
		{"trailing_garbage", `{"id":"briefing","version":"1.0.0"}x`},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			meta, err := parseManifestMetadata([]byte(tc.raw))
			if err == nil {
				t.Fatalf("parseManifestMetadata(%s) = %+v, want error", tc.name, meta)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Fatalf("error leaked input content: %v", err)
			}
		})
	}
}

func TestManifestOverlayHTTPAndCloneIsolation(t *testing.T) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(authorManifest, &fields); err != nil {
		t.Fatal(err)
	}
	fields["version"] = json.RawMessage(`"9.8.7"`)
	fields["tags"] = json.RawMessage(`["daily"]`)
	fields["replaces"] = json.RawMessage(`"legacy-briefing"`)
	fields["icon"] = json.RawMessage(`"assets/icon.png"`)
	overlaid, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	first := programFromAuthorManifest(overlaid)
	second := programFromAuthorManifest(overlaid)
	if first.ID != "briefing" || first.Version != "9.8.7" || second.ID != "briefing" || second.Version != "9.8.7" {
		t.Fatalf("overlaid identities = (%q, %q) and (%q, %q)", first.ID, first.Version, second.ID, second.Version)
	}
	for _, prog := range []struct {
		name string
		body []byte
	}{{"first", first.Manifest}, {"second", second.Manifest}} {
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal(prog.body, &parsed); err != nil {
			t.Fatalf("%s manifest invalid: %v", prog.name, err)
		}
		for _, stripped := range []string{"tags", "replaces", "icon"} {
			if _, exists := parsed[stripped]; exists {
				t.Fatalf("%s manifest kept %q", prog.name, stripped)
			}
		}
		if string(parsed["version"]) != `"9.8.7"` {
			t.Fatalf("%s manifest version = %s", prog.name, parsed["version"])
		}
	}
	first.Manifest[0] = 'X'
	if second.Manifest[0] != '{' {
		t.Fatal("mutating one program manifest changed another")
	}
	if len(manifest) == 0 || manifest[0] != '{' {
		t.Fatal("mutating a program manifest changed the package manifest")
	}

	rec := newPrepareRecorder()
	first.HTTP.ServeHTTP(rec, prepareRequest(`{"At":"2026-12-01T00:00:00Z","Waiting":31}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("overlaid program HTTP status = %d", rec.Code)
	}
	var got plan
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode overlaid plan: %v", err)
	}
	if got.WaitingRows != 30 || !got.Checkpoint || got.Quiet {
		t.Fatalf("overlaid plan = %+v", got)
	}
	bad := newPrepareRecorder()
	first.HTTP.ServeHTTP(bad, prepareRequest(`{"At":"2026-12-01T00:00:00Z","Waiting":-1}`))
	if bad.Code != http.StatusBadRequest || bad.Body.Len() != 0 {
		t.Fatalf("overlaid program accepted negative count: %d %q", bad.Code, bad.Body.String())
	}
}
