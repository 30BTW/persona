package kbtoolstest

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// AssertSceneAutoAbsent checks a turn snapshot carries no legacy scene entry
// and that automatic context assembly issued no legacy scene read.
func AssertSceneAutoAbsent(t testing.TB, text string, r *SceneReader, forbidden ...string) {
	t.Helper()
	for _, want := range forbidden {
		if strings.Contains(text, want) {
			t.Fatalf("legacy automatic scene read leaked %q: %s", want, text)
		}
	}
	if len(r.Asked) != 0 {
		t.Fatalf("automatic context called the legacy scene read: %+v", r.Asked)
	}
}

// AssertExplicitMemoryQuery checks the decisions_query tool performed exactly
// one scoped legacy read with the expected params and returned the one allowed
// entry, with forbidden text absent from the raw result.
func AssertExplicitMemoryQuery(t testing.TB, raw string, r *SceneReader, want wire.MemoryEntriesParams, wantText string, forbidden ...string) {
	t.Helper()
	if len(r.Asked) != 1 {
		t.Fatalf("explicit tool reads = %d (%+v), want 1", len(r.Asked), r.Asked)
	}
	got := r.Asked[0]
	if got.Space != want.Space || got.Domain != want.Domain || got.Query != want.Query ||
		!slices.Equal(got.Projects, want.Projects) || !slices.Equal(got.Layers, want.Layers) {
		t.Fatalf("explicit tool params = %+v, want %+v", got, want)
	}
	var out struct {
		Memory []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"memory"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode decisions_query result: %v (%s)", err, raw)
	}
	if len(out.Memory) != 1 || !strings.Contains(out.Memory[0].Text, wantText) {
		t.Fatalf("explicit tool returned %+v, want one entry containing %q", out.Memory, wantText)
	}
	for _, banned := range forbidden {
		if strings.Contains(raw, banned) {
			t.Fatalf("explicit tool leaked %q: %s", banned, raw)
		}
	}
}

// AssertUnifiedRecall checks the unified passthrough returned the new result,
// issued one recall call for the conversation, and did not backfill the legacy
// scene.
func AssertUnifiedRecall(t testing.TB, text string, r *SceneReader, wantText string, forbidden ...string) {
	t.Helper()
	if !strings.Contains(text, wantText) {
		t.Fatalf("unified recall result missing %q: %s", wantText, text)
	}
	for _, banned := range forbidden {
		if strings.Contains(text, banned) {
			t.Fatalf("unified recall snapshot leaked %q: %s", banned, text)
		}
	}
	if len(r.RecallCalls) != 1 || r.RecallCalls[0].Space != "qa-plain" ||
		!strings.Contains(r.RecallCalls[0].Query, "checkpoint") || len(r.Asked) != 0 {
		t.Fatalf("unified recall calls=%+v legacy scene reads=%+v", r.RecallCalls, r.Asked)
	}
}

// AssertNoTurnRead checks neither the primary nor the legacy scene reader ran.
func AssertNoTurnRead(t testing.TB, r *TurnReader) {
	t.Helper()
	if r.Primary != 0 || len(r.Asked) != 0 {
		t.Fatalf("unexpected memory reads: primary=%d scene=%d", r.Primary, len(r.Asked))
	}
}

// AssertDisabledTurns runs the direct, main and leader turns with the reader
// disabled and requires the fixed snapshot and zero memory reads.
func AssertDisabledTurns(t testing.TB, r *TurnReader, run func(id string, direct bool) string) {
	t.Helper()
	for _, tc := range []struct {
		id     string
		direct bool
	}{{"qa-main", true}, {"qa-main", false}, {"qa-lead", false}} {
		if got := run(tc.id, tc.direct); got != "fixed snapshot" {
			t.Fatalf("disabled context for %s direct=%v changed: %q", tc.id, tc.direct, got)
		}
	}
	AssertNoTurnRead(t, r)
}
