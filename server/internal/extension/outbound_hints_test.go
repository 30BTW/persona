package extension

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
)

// outboundHintManifest builds a minimal valid manifest whose outbound
// contribution is exactly the supplied items JSON.
func outboundHintManifest(t *testing.T, itemsJSON string) []byte {
	t.Helper()
	command := fmt.Sprintf("%s-%s", runtime.GOOS, runtime.GOARCH)
	return []byte(fmt.Sprintf(`{
		"manifest_version":1,
		"id":"hint-test",
		"name":"Hint Test",
		"version":"1.0.0",
		"engines":{"extension_protocol":1},
		"runtime":{"command":{"%s":"bin/hint-test"},"http":true},
		"activation_events":["on_startup"],
		"contributes":{"outbound":%s}
	}`, command, itemsJSON))
}

func TestOutboundAnnotationHintsValidation(t *testing.T) {
	valid := map[string]string{
		"message": `[{"id":"hint-test","surfaces":["message"],"annotation_hints":[
			{"code":"style.group_review","hint":"missing_decision_ask"},
			{"code":"style.dialect_residual","hint":"dialect_residual"}]}]`,
		"document": `[{"id":"hint-test","surfaces":["document"],"annotation_hints":[
			{"code":"brief.referenced_doc_stale","hint":"referenced_doc_stale"}]}]`,
		"dual-surface-cross": `[{"id":"hint-test","surfaces":["message","document"],"annotation_hints":[
			{"code":"shared.code","hint":"missing_decision_ask"},
			{"code":"shared.code","hint":"referenced_doc_stale"}]}]`,
		"cross-item-message": `[
			{"id":"a","surfaces":["message"],"annotation_hints":[{"code":"x","hint":"dialect_residual"}]},
			{"id":"b","surfaces":["message"],"annotation_hints":[{"code":"y","hint":"missing_decision_ask"}]}]`,
	}
	for name, items := range valid {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(outboundHintManifest(t, items)); err != nil {
				t.Fatalf("valid declaration rejected: %v", err)
			}
		})
	}

	invalid := map[string]struct {
		items string
		want  string
	}{
		"bad hint value": {
			items: `[{"id":"hint-test","surfaces":["message"],"annotation_hints":[
				{"code":"x","hint":"some_other_hint"}]}]`,
			want: "must be missing_decision_ask",
		},
		"document hint on message surface": {
			items: `[{"id":"hint-test","surfaces":["message"],"annotation_hints":[
				{"code":"brief.stale","hint":"referenced_doc_stale"}]}]`,
			want: "requires the document surface",
		},
		"message hint on document surface": {
			items: `[{"id":"hint-test","surfaces":["document"],"annotation_hints":[
				{"code":"style.review","hint":"missing_decision_ask"}]}]`,
			want: "requires the message surface",
		},
		"duplicate code same surface": {
			items: `[
				{"id":"a","surfaces":["message"],"annotation_hints":[{"code":"same","hint":"dialect_residual"}]},
				{"id":"b","surfaces":["message"],"annotation_hints":[{"code":"same","hint":"missing_decision_ask"}]}]`,
			want: "declared twice for the message surface",
		},
		"duplicate code within one item": {
			items: `[{"id":"hint-test","surfaces":["message"],"annotation_hints":[
				{"code":"same","hint":"dialect_residual"},
				{"code":"same","hint":"missing_decision_ask"}]}]`,
			want: "declared twice for the message surface",
		},
		"code too long": {
			items: `[{"id":"hint-test","surfaces":["message"],"annotation_hints":[
				{"code":"` + strings.Repeat("a", 65) + `","hint":"dialect_residual"}]}]`,
			want: "1-64",
		},
		"code illegal characters": {
			items: `[{"id":"hint-test","surfaces":["message"],"annotation_hints":[
				{"code":"bad code!","hint":"dialect_residual"}]}]`,
			want: "1-64",
		},
		"unknown field": {
			items: `[{"id":"hint-test","surfaces":["message"],"annotation_hints":[
				{"code":"x","hint":"dialect_residual","source":"self"}]}]`,
			want: "unknown field",
		},
	}
	for name, tc := range invalid {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(outboundHintManifest(t, tc.items))
			if err == nil {
				t.Fatalf("expected rejection for %s", name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestOutboundItemsDecodesEffectiveManifest(t *testing.T) {
	raw := outboundHintManifest(t, `[{"id":"hint-test","surfaces":["message","document"],"annotation_hints":[
		{"code":"style.group_review","hint":"missing_decision_ask"}]}]`)
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ext := &Extension{Manifest: m}
	items := ext.OutboundItems()
	if len(items) != 1 || len(items[0].AnnotationHints) != 1 {
		t.Fatalf("items = %+v", items)
	}
	if items[0].AnnotationHints[0].Code != "style.group_review" {
		t.Fatalf("unexpected hint: %+v", items[0].AnnotationHints[0])
	}

	var nilExt *Extension
	if nilExt.OutboundItems() != nil {
		t.Fatal("nil extension must yield no items")
	}
}

// outboundManifestHints returns the annotation_hints declarations of the
// single outbound item in a decoded manifest map.
func outboundManifestHints(t *testing.T, m map[string]any) []any {
	t.Helper()
	contributes, ok := m["contributes"].(map[string]any)
	if !ok {
		t.Fatal("manifest has no contributes object")
	}
	items, ok := contributes["outbound"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("want exactly one outbound item, got %#v", contributes["outbound"])
	}
	item := items[0].(map[string]any)
	hints, _ := item["annotation_hints"].([]any)
	return hints
}

// TestOutboundHintsMarketReleaseSelectionByHubBuild protects the rollout: the
// market catalog must keep a pre-support hub build (202612290529, whose strict
// parser rejects annotation_hints) on the previous package, while builds from
// 202612290600 on select the release carrying the declaration. Removing the
// engines.persona lower bound makes the old build select the new manifest and
// fails this test.
func TestOutboundHintsMarketReleaseSelectionByHubBuild(t *testing.T) {
	const (
		oldBuild     int64 = 202612290529
		newBuild     int64 = 202612290600
		oldVersion         = "0.0.9"
		enginesBound       = ">=202612290600"
	)
	for _, id := range []string{"outbound-style", "proposal-brief"} {
		t.Run(id, func(t *testing.T) {
			raw, err := os.ReadFile("../../../extensions/" + id + "/persona-extension.json")
			if err != nil {
				t.Fatal(err)
			}
			var current map[string]any
			if err := json.Unmarshal(raw, &current); err != nil {
				t.Fatal(err)
			}
			engines, _ := current["engines"].(map[string]any)
			hints := outboundManifestHints(t, current)
			if len(hints) == 0 {
				t.Fatal("market manifest must declare annotation_hints")
			}
			newVersion, _ := current["version"].(string)

			// The previously published package: lower version, no hint field and
			// no hub-build bound.
			oldMap := map[string]any{}
			if err := json.Unmarshal(raw, &oldMap); err != nil {
				t.Fatal(err)
			}
			oldMap["version"] = oldVersion
			oldEngines := oldMap["engines"].(map[string]any)
			delete(oldEngines, "persona")
			oldItems := oldMap["contributes"].(map[string]any)["outbound"].([]any)
			delete(oldItems[0].(map[string]any), "annotation_hints")
			oldRaw, err := json.Marshal(oldMap)
			if err != nil {
				t.Fatal(err)
			}

			newRelease := MarketRelease{
				Manifest: raw,
				Packages: []MarketPackage{{URL: id + "-new.tar.gz", SHA256: strings.Repeat("a", 64)}},
			}
			oldRelease := MarketRelease{
				Manifest: oldRaw,
				Packages: []MarketPackage{{URL: id + "-old.tar.gz", SHA256: strings.Repeat("b", 64)}},
			}
			catalog := releaseCatalog(t, newRelease, oldRelease)

			newHintCount := len(hints)
			for _, tc := range []struct {
				build       int64
				version     string
				hintCount   int
				wantPackage string
			}{
				{oldBuild, oldVersion, 0, id + "-old.tar.gz"},
				{newBuild, newVersion, newHintCount, id + "-new.tar.gz"},
				{newBuild + 1, newVersion, newHintCount, id + "-new.tar.gz"},
			} {
				ix, _, err := ParseIndexForBuild(catalog, tc.build)
				if err != nil {
					t.Fatalf("build %d must resolve the catalog without error: %v", tc.build, err)
				}
				if len(ix.Extensions) != 1 {
					t.Fatalf("build %d: %d entries", tc.build, len(ix.Extensions))
				}
				e := &ix.Extensions[0]
				if e.Parsed == nil || e.Parsed.Version != tc.version {
					t.Fatalf("build %d selected version %v, want %s", tc.build, e.Parsed, tc.version)
				}
				if e.EngineProblem(tc.build) != nil {
					t.Fatalf("build %d selected release is engine-incompatible: %v", tc.build, e.EngineProblem(tc.build))
				}
				var items []map[string]any
				if err := json.Unmarshal(e.Parsed.Contributes["outbound"], &items); err != nil {
					t.Fatal(err)
				}
				hintCount := 0
				for _, item := range items {
					if h, ok := item["annotation_hints"].([]any); ok {
						hintCount += len(h)
					}
				}
				if hintCount != tc.hintCount {
					t.Fatalf("build %d selected hints=%d, want %d", tc.build, hintCount, tc.hintCount)
				}
				if pkg := e.PackageFor(Platform()); pkg == nil || pkg.URL != tc.wantPackage {
					t.Fatalf("build %d package = %+v, want %s", tc.build, pkg, tc.wantPackage)
				}
			}

			// The lower bound is what routes the old build away from this new
			// release; assert it last so removing it fails the selection above.
			if got := engines["persona"]; got != enginesBound {
				t.Fatalf("market manifest must declare engines.persona %q, got %v", enginesBound, got)
			}
		})
	}
}
