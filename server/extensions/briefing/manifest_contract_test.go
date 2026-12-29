package briefing

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestEmbeddedManifestPackagingBoundaries(t *testing.T) {
	packaged := bytes.Clone(Manifest)
	if !json.Valid(packaged) {
		t.Fatal("embedded manifest is not valid JSON")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(packaged, &fields); err != nil {
		t.Fatalf("packaged manifest is not JSON: %v", err)
	}
	for _, stripped := range []string{"tags", "replaces", "icon"} {
		if _, exists := fields[stripped]; exists {
			t.Fatalf("packaged manifest kept source-only field %q", stripped)
		}
	}
	for _, kept := range []string{"manifest_version", "id", "name", "version", "engines"} {
		if _, exists := fields[kept]; !exists {
			t.Fatalf("packaged manifest dropped field %q", kept)
		}
	}
	meta, err := parseManifestMetadata(packaged)
	if err != nil || meta.ID != "briefing" || meta.Version == "" {
		t.Fatalf("packaged metadata = %+v, %v", meta, err)
	}
	if meta != about {
		t.Fatalf("parsed metadata = %+v, package metadata = %+v", meta, about)
	}

	// Program() hands out isolated copies of the embedded manifest bytes.
	first := Program()
	second := Program()
	if !bytes.Equal(first.Manifest, packaged) || !bytes.Equal(second.Manifest, packaged) {
		t.Fatal("program manifest differs from embedded manifest")
	}
	if first.ID != meta.ID || first.Version != meta.Version || second.ID != meta.ID || second.Version != meta.Version {
		t.Fatalf("program identities = (%q, %q) and (%q, %q), want (%q, %q)", first.ID, first.Version, second.ID, second.Version, meta.ID, meta.Version)
	}
	first.Manifest[0] = 'X'
	if !bytes.Equal(second.Manifest, packaged) || !bytes.Equal(Manifest, packaged) {
		t.Fatal("mutating one program manifest changed another or the embedded manifest")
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

func TestProgramManifestCloneIsolationAndHTTP(t *testing.T) {
	first := Program()
	second := Program()
	if first.ID != "briefing" || first.Version != about.Version || second.ID != "briefing" || second.Version != about.Version {
		t.Fatalf("program identities = (%q, %q) and (%q, %q)", first.ID, first.Version, second.ID, second.Version)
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
		if string(parsed["version"]) != `"`+about.Version+`"` {
			t.Fatalf("%s manifest version = %s", prog.name, parsed["version"])
		}
	}
	first.Manifest[0] = 'X'
	if second.Manifest[0] != '{' {
		t.Fatal("mutating one program manifest changed another")
	}
	if len(Manifest) == 0 || Manifest[0] != '{' {
		t.Fatal("mutating a program manifest changed the package manifest")
	}

	rec := newPrepareRecorder()
	first.HTTP.ServeHTTP(rec, prepareRequest(`{"At":"2026-12-01T00:00:00Z","Waiting":31}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("program HTTP status = %d", rec.Code)
	}
	var got plan
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if got.WaitingRows != 30 || !got.Checkpoint || got.Quiet {
		t.Fatalf("plan = %+v", got)
	}
	bad := newPrepareRecorder()
	first.HTTP.ServeHTTP(bad, prepareRequest(`{"At":"2026-12-01T00:00:00Z","Waiting":-1}`))
	if bad.Code != http.StatusBadRequest || bad.Body.Len() != 0 {
		t.Fatalf("program accepted negative count: %d %q", bad.Code, bad.Body.String())
	}
}
