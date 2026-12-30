//go:build !persona_core_only

package integration_test

import (
	"github.com/nwverse/persona/server/internal/extension"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

// TestAliasDefaultsRapid freezes the old opt-in order and the bootstrap id
// set while varying the extra choice list. The expected id set is written out
// explicitly; an extra or missing registered id fails the test.
func TestAliasDefaultsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		extras := make([]string, 0, 6)
		for i := 0; i < 6; i++ {
			extras = append(extras, rapid.SampledFrom([]string{
				"", "execution-pools", "health", "personal-todos", "recording",
				"task-workspace", "custom-extra", "custom-extra",
			}).Draw(rt, "extra"))
		}
		got := settings.ModuleOptIns(extras)
		wantPrefix := []string{"cache-monitor", "external-review", "weekly-review"}
		if !slices.Equal(got[:len(wantPrefix)], wantPrefix) {
			rt.Fatalf("legacy prefix = %v, want %v", got[:len(wantPrefix)], wantPrefix)
		}
		seen := map[string]bool{}
		for _, id := range got {
			if seen[id] {
				rt.Fatalf("duplicate opt-in id %q in %v", id, got)
			}
			seen[id] = true
		}
		for _, id := range modapi.OptInModules() {
			if !seen[id] {
				rt.Fatalf("declared opt-in %q missing from %v", id, got)
			}
		}
	})

	// Without a dedicated weekly importer, weekly-review must not be
	// registered at all (never a generic fallback). The other five aliases are
	// the legacy opt-in cache plus the four compiled default-on items.
	got := settings.BuiltinBootstraps(nil)
	wantKeys := map[string]bool{
		"cache-monitor":     true,
		"second-opinion":    true,
		"web-publishing":    true,
		"briefing":          true,
		"knowledge-history": true,
	}
	if !slices.Equal(sortedKeys(got), sortedKeys(wantKeys)) {
		t.Fatalf("bootstrap ids = %v, want handwritten %v", sortedKeys(got), sortedKeys(wantKeys))
	}
	if _, ok := got[string(modapi.WeeklyReviewID)]; ok {
		t.Fatal("weekly-review registered without a dedicated importer")
	}

	// The composition root's dedicated weekly importer is preserved and adds
	// weekly-review exactly once.
	weekly := reviews.WeeklyBootstrap(time.UTC)
	withWeekly := settings.BuiltinBootstraps(map[string]extension.BuiltinBootstrap{
		reviews.WeeklyID: weekly,
	})
	if len(withWeekly) != len(wantKeys)+1 {
		t.Fatalf("weekly table size = %d, want %d", len(withWeekly), len(wantKeys)+1)
	}
	if _, ok := withWeekly[reviews.WeeklyID]; !ok {
		t.Fatal("dedicated weekly importer missing")
	}
	wantKeys[reviews.WeeklyID] = true
	if !slices.Equal(sortedKeys(withWeekly), sortedKeys(wantKeys)) {
		t.Fatalf("bootstrap ids = %v, want %v", sortedKeys(withWeekly), sortedKeys(wantKeys))
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
