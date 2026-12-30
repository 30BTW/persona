package store

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestLiveDeltaAppliesAndRestoresScopedNearTombstone(t *testing.T) {
	root := &entry.Entry{
		ID: "root", Facet: entry.Tools, Status: entry.Stable, Object: "fixture-kiln",
		Text:   "Inspect the ceramic filter gauge before starting the kiln at 800 degrees",
		Scopes: []entry.Scope{{Kind: entry.ScopeObject, Name: "fixture-room"}},
	}
	variant := root.Clone()
	variant.ID, variant.Status = "variant", entry.Candidate
	variant.Text = strings.Replace(root.Text, "starting", "heating", 1)
	base := &State{Entries: map[string]*entry.Entry{root.ID: root, variant.ID: variant}}
	mark := LiveDeltaEvent{
		EventID: "mark", Kind: LiveDeltaMarkWrong, TargetIDs: []string{root.ID}, At: "2026-02-05T00:00:00Z",
		TextFingerprint: root.Text, NearScope: EntryObjectScope(root),
	}
	effective, _, _ := ApplyLiveDeltaOverlay(base, &LiveDeltaSnapshot{Events: []LiveDeltaEvent{mark}})
	if effective.Entries[root.ID].Status != entry.Retired || effective.Entries[variant.ID].Status != entry.Retired {
		t.Fatalf("pending correction did not retire the cohort: %+v", effective.Entries)
	}
	restore := LiveDeltaEvent{
		EventID: "restore", Kind: LiveDeltaRestore, TargetIDs: []string{root.ID}, At: "2026-02-05T00:01:00Z",
	}
	restored, _, _ := ApplyLiveDeltaOverlay(base, &LiveDeltaSnapshot{Events: []LiveDeltaEvent{mark, restore}})
	if restored.Entries[root.ID].Status != entry.Stable || restored.Entries[variant.ID].Status != entry.Candidate ||
		len(restored.WrongLineages) != 0 || len(base.WrongLineages) != 0 || root.Status != entry.Stable || variant.Status != entry.Candidate {
		t.Fatalf("restore or snapshot isolation failed: %+v", restored.Entries)
	}
}
