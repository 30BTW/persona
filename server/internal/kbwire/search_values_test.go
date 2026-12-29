package kbwire

import (
	"encoding/json"
	"testing"
)

func TestProjectStatusWireCompatibility(t *testing.T) {
	empty, err := json.Marshal(Entry{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		raw   string
		known ProjectStatus
	}{
		{"active", ProjectStatusActive}, {"paused", ProjectStatusPaused}, {"done", ProjectStatusDone},
		{"ignored", ProjectStatusIgnored}, {"merged", ProjectStatusMerged}, {"", ProjectStatusUnknown},
		{"scheduled", ProjectStatusUnknown},
	} {
		var entry Entry
		raw := `"` + tc.raw + `"`
		if err := json.Unmarshal([]byte(raw), &entry.ProjectStatus); err != nil {
			t.Fatal(err)
		}
		if got := entry.ProjectStatus.Known(); got != tc.known {
			t.Fatalf("status %q classified as %q", tc.raw, got)
		}
		if data, err := json.Marshal(entry.ProjectStatus); err != nil || string(data) != raw {
			t.Fatalf("status %s round trip: %s, %v", raw, data, err)
		}
		// Project status is internal filter metadata, never part of the list payload.
		data, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(empty) {
			t.Fatalf("status leaked into entry: %s", data)
		}
	}
}

func TestSearchCitationWireCompatibility(t *testing.T) {
	for _, tc := range []struct {
		rawKind, rawLayer string
		kind              CitationKind
		layer             CitationLayer
	}{
		{"projects", "derived", CitationKindProject, CitationLayerDerived},
		{"topics", "derived", CitationKindTopic, CitationLayerDerived},
		{"chats", "original", CitationKindChat, CitationLayerOriginal},
		{"people", "original", CitationKindPerson, CitationLayerOriginal},
		{"docs", "original", CitationKindDoc, CitationLayerOriginal},
		{"meetings", "original", CitationKindMeeting, CitationLayerOriginal},
		{"events", "original", CitationKindEvent, CitationLayerOriginal},
		{"recordings", "original", CitationKindRecording, CitationLayerOriginal},
		{"", "original", CitationKindUnknown, CitationLayerOriginal},
		{"new-kind", "new-layer", CitationKindUnknown, CitationLayerUnknown},
	} {
		raw := `{"path":"sample.md",`
		if tc.rawKind != "" {
			raw += `"kind":"` + tc.rawKind + `",`
		}
		raw += `"start_line":1,"end_line":2,"snippet":"sample","layer":"` + tc.rawLayer + `"}`
		var hit SearchCitation
		if err := json.Unmarshal([]byte(raw), &hit); err != nil {
			t.Fatal(err)
		}
		if hit.Kind.Known() != tc.kind || hit.Layer.Known() != tc.layer {
			t.Fatalf("classification for %s: %q, %q", raw, hit.Kind.Known(), hit.Layer.Known())
		}
		if data, err := json.Marshal(hit); err != nil || string(data) != raw {
			t.Fatalf("citation %s round trip: %s, %v", raw, data, err)
		}
	}
}
