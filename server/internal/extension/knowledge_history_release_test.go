package extension

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The first 0.30 beta cannot drive the marketplace engine.
func TestKnowledgeHistoryReleaseSelectionByHubBuild(t *testing.T) {
	raw, err := os.ReadFile("../../../extensions/knowledge-history/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var previous map[string]any
	if err := json.Unmarshal(raw, &previous); err != nil {
		t.Fatal(err)
	}
	previous["version"] = "1.0.0"
	delete(previous["engines"].(map[string]any), "persona")
	old, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	release := func(manifest []byte, name string) MarketRelease {
		return MarketRelease{Manifest: manifest, Packages: []MarketPackage{{URL: name + ".tar.gz", SHA256: strings.Repeat("a", 64)}}}
	}
	catalog := releaseCatalog(t, release(raw, "current"), release(old, "previous"))
	for _, tc := range []struct {
		build   int64
		version string
	}{
		{202612291201, "1.0.0"}, {202612299999, "1.0.0"},
		{202612300000, "1.0.0"}, {202612300703, "1.0.0"}, {202612301200, "2.0.1"},
	} {
		ix, _, err := ParseIndexForBuild(catalog, tc.build)
		if err != nil || len(ix.Extensions) != 1 {
			t.Fatal(tc.build, err)
		}
		e := ix.Extensions[0]
		if e.Parsed == nil || e.Parsed.Version != tc.version || e.EngineProblem(tc.build) != nil {
			t.Fatalf("build %d selected %v, want %s", tc.build, e.Parsed, tc.version)
		}
	}
}
