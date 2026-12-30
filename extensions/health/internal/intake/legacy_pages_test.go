package intake

import (
	"encoding/json"
	"fmt"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

// Entry pages carry no settings, and the settings page knows about entries it does not hold: together they give the
// records of the whole domain, the computed default item list included.
func TestLegacyIntakePagesEqualTheWholeDomain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		convert := func(input map[string]any) legacyio.DomainResult {
			raw, _ := json.Marshal(input)
			result, err := ConvertLegacy(raw)
			if err != nil {
				t.Fatalf("convert: %v", err)
			}
			return result
		}
		count := rapid.IntRange(0, 9).Draw(t, "entries")
		entries := make([]map[string]any, count)
		for i := range entries {
			entries[i] = map[string]any{"id": fmt.Sprintf("11111111-1111-4111-8111-%012d", i), "kind": "water", "amount": 200 + i,
				"at": "2026-12-01T01:02:03Z", "created_at": "2026-12-01T01:02:03Z", "seq": i + 1}
		}
		head := map[string]any{}
		if rapid.Bool().Draw(t, "settings") {
			head["settings"] = map[string]any{"water": map[string]any{"goal_ml": 1800}}
		}
		if rapid.Bool().Draw(t, "pending") {
			head["water_pending"] = true
		}
		whole := map[string]any{"entries": entries}
		for key, value := range head {
			whole[key] = value
		}
		want := convert(whole)

		head["has_entries"] = count > 0
		got := convert(head).Ops
		for start := 0; start < count; {
			end := min(count, start+rapid.IntRange(1, 4).Draw(t, "page"))
			got = append(got, convert(map[string]any{"partial": true, "entries": entries[start:end]}).Ops...)
			start = end
		}
		merged, err := legacyio.Finalize(LegacyDomain, got, nil)
		if err != nil {
			t.Fatal(err)
		}
		if merged.Digest != want.Digest {
			t.Fatalf("pages gave %v, the whole domain %v", merged.Counts, want.Counts)
		}
	})
}
