package reviewowner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"pgregory.net/rapid"
)

// The shipped built-in manifest is the frozen host entry sample; variants are
// mutated from it and parsed by the real strict manifest parser.
func shippedManifest(t *testing.T, program string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "extensions", program, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func mustManifest(t *testing.T, raw string) *extension.Manifest {
	t.Helper()
	m, err := extension.Parse(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	return m
}

func mutateManifest(t *testing.T, raw string, mutate func(doc map[string]any)) *extension.Manifest {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	mutate(doc)
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return mustManifest(t, string(out))
}

type proofCase struct {
	name string
	id   string
	full *extension.Manifest
	// pageHidden marks the ui/reviews contribution switched off separately
	// from the whole extension.
	pageHidden bool
	source     bool
	current    bool
	// want is handwritten from the authorization truth table; it is never
	// computed from Revision.
	want bool
}

type fatalLogger interface {
	Helper()
	Fatalf(format string, args ...any)
}

// TestReviewOwnerProofRapid runs a frozen, hand-written truth table in a
// rapid-generated order. Hiding the reviews page alone must not revoke the
// owner identity; turning the whole extension off or losing provenance/current
// snapshot does.
func TestReviewOwnerProofRapid(t *testing.T) {
	shipped := shippedManifest(t, "weekly-review")
	full := mustManifest(t, shipped)
	missing := mutateManifest(t, shipped, func(doc map[string]any) {
		contributes := doc["contributes"].(map[string]any)
		contributes["ui"] = []any{map[string]any{"id": "other", "title": "Other", "placement": "nav_page"}}
	})
	noHTTP := mutateManifest(t, shipped, func(doc map[string]any) {
		runtime := doc["runtime"].(map[string]any)
		runtime["http"] = false
	})
	briefingReviews := mutateManifest(t, shippedManifest(t, "briefing"), func(doc map[string]any) {
		contributes := doc["contributes"].(map[string]any)
		contributes["ui"] = []any{map[string]any{"id": "reviews", "title": "Weekly review", "placement": "nav_page"}}
	})

	// Every expected value below is a literal decision from the review truth
	// table (issue 29e9f35a review, rows 35-36).
	cases := []proofCase{
		{name: "verified current builtin", id: "weekly-review", full: full, source: true, current: true, want: true},
		{name: "verified handoff successor", id: "weekly-review", full: full, source: true, current: true, want: true},
		{name: "fresh official install", id: "weekly-review", full: full, source: true, current: true, want: true},
		{name: "source unverified community package", id: "weekly-review", full: full, source: false, current: true, want: false},
		{name: "other official briefing carries reviews", id: "briefing", full: briefingReviews, source: true, current: true, want: false},
		{name: "missing reviews entry", id: "weekly-review", full: missing, source: true, current: true, want: false},
		{name: "runtime without http", id: "weekly-review", full: noHTTP, source: true, current: true, want: false},
		{name: "whole extension disabled or stale snapshot", id: "weekly-review", full: full, source: true, current: false, want: false},
		{name: "source lost with stale snapshot", id: "weekly-review", full: full, source: false, current: false, want: false},
		// Page-only switch keeps the identity; existing appointments and calls
		// must still be owned by the weekly review.
		{name: "page hidden but extension current", id: "weekly-review", full: full, pageHidden: true, source: true, current: true, want: true},
		{name: "page hidden and whole extension off", id: "weekly-review", full: full, pageHidden: true, source: true, current: false, want: false},
		{name: "page hidden with unverified source", id: "weekly-review", full: full, pageHidden: true, source: false, current: true, want: false},
	}

	runCase := func(t fatalLogger, tc proofCase) {
		t.Helper()
		record := extension.Record{ID: tc.id, StorageID: tc.id, Enabled: tc.current}
		if tc.pageHidden {
			record.DisabledContributions = []string{extension.ContributionKey("ui", "reviews")}
		}
		got := Revision(record, tc.full, tc.source, tc.current).ReviewOwner
		if got != tc.want {
			t.Fatalf("%s: ReviewOwner=%v, want handwritten %v (pageHidden=%v source=%v current=%v)",
				tc.name, got, tc.want, tc.pageHidden, tc.source, tc.current)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runCase(t, tc) })
	}

	// The property layer only samples frozen rows with a seed; expectations
	// stay literal.
	rapid.Check(t, func(rt *rapid.T) {
		idx := rapid.IntRange(0, len(cases)-1).Draw(rt, "case")
		runCase(rt, cases[idx])
	})
}

func TestOwnerIdentityTruncatesInstallTime(t *testing.T) {
	installed := time.Date(2026, 12, 29, 8, 0, 0, 123456789, time.UTC)
	got := Owner(extension.Record{ID: "weekly-review", StorageID: "slot", InstalledAt: installed})
	if got.Extension != "weekly-review" || got.StorageID != "slot" ||
		!got.InstalledAt.Equal(installed.Truncate(time.Microsecond)) {
		t.Fatalf("owner identity: %+v", got)
	}
}
