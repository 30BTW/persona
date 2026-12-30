package personas

import (
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestLookCacheReuseDedupAndDigestInvalidation(t *testing.T) {
	var cache LookCache[string]
	ref := extwire.LookRef{
		Extension: "example-looks",
		Version:   "1.0.0",
		Item:      json.RawMessage(`{"id":"aurora"}`),
		Digest:    "digest-v1",
	}

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]string, 4)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			v, err := cache.GetOrFetchRef("assistant", ref, "aurora", func() (string, error) {
				if calls.Add(1) == 1 {
					close(started)
					<-release
				}
				return "pkg-v1", nil
			})
			if err != nil {
				t.Errorf("GetOrFetchRef: %v", err)
			}
			results[idx] = v
		}(i)
	}
	<-started
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("concurrent flights made %d calls, want 1", calls.Load())
	}
	for i, got := range results {
		if got != "pkg-v1" {
			t.Fatalf("results[%d] = %q, want pkg-v1", i, got)
		}
	}

	// Subsequent hit reuses cache without invoking loader.
	v, err := cache.GetOrFetchRef("assistant", ref, "aurora", func() (string, error) {
		calls.Add(1)
		return "unexpected", nil
	})
	if err != nil || v != "pkg-v1" || calls.Load() != 1 {
		t.Fatalf("cache hit failed: v=%q err=%v calls=%d", v, err, calls.Load())
	}

	// Digest change invalidates cache and triggers a fresh load.
	ref.Digest = "digest-v2"
	v, err = cache.GetOrFetchRef("assistant", ref, "aurora", func() (string, error) {
		calls.Add(1)
		return "pkg-v2", nil
	})
	if err != nil || v != "pkg-v2" || calls.Load() != 2 {
		t.Fatalf("digest invalidation failed: v=%q err=%v calls=%d", v, err, calls.Load())
	}
}

func TestBuildExtensionLookBundleFSVerifiesDigest(t *testing.T) {
	item := extension.LookItem{
		ID:              "aurora",
		Name:            "Aurora",
		AppIconFallback: "persona",
		Avatar:          extension.LookAvatar{Sizes: map[string]string{"64": "looks/aurora/a.png"}},
	}
	rawItem, _ := json.Marshal(item)
	files := map[string][]byte{"looks/aurora/a.png": []byte("png")}
	digest := extension.LookPackageDigest(files)
	ref := extwire.LookRef{Extension: "ex", ExtensionName: "Ex", Version: "1.0.0", Item: rawItem, Digest: digest}
	bundle := extwire.LookBundle{Extension: "ex", ExtensionName: "Ex", Version: "1.0.0", Item: rawItem, Digest: digest, Files: files}

	fsys, err := BuildExtensionLookBundleFS(ref, bundle, item)
	if err != nil || fsys["persona.json"] == nil || fsys["looks/aurora/a.png"] == nil {
		t.Fatalf("valid bundle rejected: err=%v", err)
	}

	badRef := ref
	badRef.Digest = "0000"
	if _, err := BuildExtensionLookBundleFS(badRef, bundle, item); err == nil {
		t.Fatal("accepted bundle whose digest does not match LookRef")
	}

	badBundle := bundle
	badBundle.Digest = "0000"
	if _, err := BuildExtensionLookBundleFS(ref, badBundle, item); err == nil {
		t.Fatal("accepted bundle whose self digest does not match its files")
	}
}

func TestStripExtReportLooksForStoreAndSignatures(t *testing.T) {
	r := extwire.Report{
		Looks: []extwire.LookPackage{{
			Extension: "legacy-ext",
			Version:   "1.0.0",
			Item:      json.RawMessage(`{"id":"aurora"}`),
			Files:     map[string][]byte{"looks/aurora/a.png": make([]byte, 4096), "persona.json": []byte(`{}`)},
		}},
		LookRefs: []extwire.LookRef{{
			Extension: "new-ext",
			Version:   "2.0.0",
			Item:      json.RawMessage(`{"id":"nwverse"}`),
			Digest:    "d1",
			Tiered:    true,
		}},
	}
	stripped := StripExtReportLooksForStore(r)
	if len(stripped.Looks[0].Files) != 0 {
		t.Fatalf("stripped report still holds %d inline files", len(stripped.Looks[0].Files))
	}
	if len(r.Looks[0].Files) != 2 {
		t.Fatalf("StripExtReportLooksForStore mutated caller report")
	}
	if !ReportHasTieredLook(r) || !ReportHasTieredLook(extwire.Report{LookRefs: r.LookRefs}) || ReportHasTieredLook(extwire.Report{}) {
		t.Fatal("ReportHasTieredLook mismatch")
	}
	sig1 := LooksReportSignature(extwire.Report{LookRefs: r.LookRefs})
	r2 := extwire.Report{LookRefs: []extwire.LookRef{r.LookRefs[0]}}
	r2.LookRefs[0].Digest = "d2"
	if slices.Equal(sig1, LooksReportSignature(r2)) {
		t.Fatal("digest change did not change LooksReportSignature")
	}
}

func TestCollectLookGroupsPrecedenceAndFallback(t *testing.T) {
	reports := map[string]*extwire.Report{
		"assistant": {
			LookRefs: []extwire.LookRef{{
				Extension: "custom-looks",
				Version:   "1.0.0",
				Item:      json.RawMessage(`{"id":"nwverse"}`),
				Digest:    "d1",
			}},
		},
		"m2": {
			LookRefs: []extwire.LookRef{
				{
					Extension: "custom-looks",
					Version:   "1.0.0",
					Item:      json.RawMessage(`{"id":"nwverse"}`),
					Digest:    "d1",
				},
				{
					Extension: "other-ext",
					Version:   "1.0.0",
					Item:      json.RawMessage(`{"id":"nwverse"}`),
					Digest:    "d2",
				},
			},
		},
	}
	groups := collectLookGroups([]string{"assistant", "m2"}, func(id string) *extwire.Report { return reports[id] }, []string{"builtin"})
	if len(groups) != 1 || groups[0].id != "nwverse" || len(groups[0].cands) != 2 {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	if groups[0].cands[0].managerID != "assistant" || groups[0].cands[1].managerID != "m2" {
		t.Fatalf("unexpected fallback order: %+v", groups[0].cands)
	}
}

func TestLookupReportedLookItemAndResolveCachedLookByID(t *testing.T) {
	item := extension.LookItem{
		ID:              "aurora",
		Name:            "极光",
		Names:           map[string]string{"en": "Aurora"},
		AppIconFallback: "persona",
		Avatar:          extension.LookAvatar{Sizes: map[string]string{"64": "looks/aurora/a.png"}},
	}
	rawItem, _ := json.Marshal(item)
	files := map[string][]byte{"looks/aurora/a.png": []byte("png")}
	digest := extension.LookPackageDigest(files)
	ref := extwire.LookRef{Extension: "example-looks", ExtensionName: "Example", Version: "1.0.0", Item: rawItem, Digest: digest}
	reports := map[string]*extwire.Report{
		"assistant": {LookRefs: []extwire.LookRef{ref}},
	}
	reportOf := func(id string) *extwire.Report { return reports[id] }

	gotItem, ok := LookupReportedLookItem("aurora", []string{"assistant"}, reportOf, nil)
	if !ok || gotItem.Name != "极光" || gotItem.Names["en"] != "Aurora" {
		t.Fatalf("LookupReportedLookItem = (%+v, %v)", gotItem, ok)
	}
	if _, ok := LookupReportedLookItem("aurora", []string{"assistant"}, reportOf, []string{"aurora"}); ok {
		t.Fatal("LookupReportedLookItem returned a builtin-shadowed look")
	}

	var cache LookCache[string]
	if _, ok := ResolveCachedLookByID(&cache, "aurora", []string{"assistant"}, reportOf, nil, nil); ok {
		t.Fatal("ResolveCachedLookByID hit before cache was populated")
	}
	if _, err := cache.GetOrFetchRef("assistant", ref, "aurora", func() (string, error) { return "cached-aurora", nil }); err != nil {
		t.Fatal(err)
	}
	got, ok := ResolveCachedLookByID(&cache, "aurora", []string{"assistant"}, reportOf, nil, nil)
	if !ok || got != "cached-aurora" {
		t.Fatalf("ResolveCachedLookByID = (%q, %v), want cached-aurora", got, ok)
	}
}
