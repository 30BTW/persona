package record

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"

	"pgregory.net/rapid"
)

// TestRapidAutomaticCompactOrigin pins attribution binding and failure-drop
// properties: a pending record binds only its exact history and after-seq, the
// original slice is not mutated, and failure drops only unbound records.
func TestRapidAutomaticCompactOrigin(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		history := rapid.StringMatching(`[a-z0-9]{8}`).Draw(t, "history")
		boundary := rapid.StringMatching(`[a-f0-9-]{36}`).Draw(t, "boundary")
		records := []recordwire.AutomaticCompact{NewAutomaticCompact(10, history)}

		next, changed := BindAutomaticCompactBoundary(records, 10, history, boundary)
		if !changed || next[0].Boundary != boundary {
			t.Fatalf("bound not recorded: %+v changed=%v", next, changed)
		}
		if !PendingAutomaticCompacts(records) {
			t.Fatal("original record should still be pending")
		}
		if PendingAutomaticCompacts(next) {
			t.Fatalf("bound record should no longer be pending: %+v", next)
		}

		// A failed/interrupted compaction drops only the still-unbound record.
		if dropped := DropPendingAutomaticCompacts(records); len(dropped) != 0 {
			t.Fatalf("pending record survived failure: %+v", dropped)
		}
		// A record that already bound a boundary is kept even when the overall
		// compaction later fails; it names the real boundary.
		kept := DropPendingAutomaticCompacts(next)
		if len(kept) != 1 || kept[0].Boundary != boundary {
			t.Fatalf("bound record must survive failure: %+v", kept)
		}

		// A different after-seq must not bind.
		if other, changed := BindAutomaticCompactBoundary(records, 99, history, boundary); changed || other[0].Boundary != "" {
			t.Fatalf("wrong seq bound: %+v changed=%v", other, changed)
		}
		// A different history must not bind.
		if other, changed := BindAutomaticCompactBoundary(records, 10, history+"-other", boundary); changed || other[0].Boundary != "" {
			t.Fatalf("wrong history bound: %+v changed=%v", other, changed)
		}
	})
}
