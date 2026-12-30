package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestFastHotOverlayDoesNotRecheckBand0GateForNewOrExistingCalmRequirement(t *testing.T) {
	ld, _, err := OpenLiveDelta(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const day = "2026-12-29"
	base := &State{Version: Version, Entries: map[string]*entry.Entry{
		"i-existing": {
			ID: "i-existing", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Text: "End the reply after the result", Status: entry.Candidate, Origin: entry.Behavior,
			First: day, Last: day,
		},
	}}
	for _, id := range []string{"i-new", "i-existing"} {
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Text: "End the reply after the result", Status: entry.Candidate, Origin: entry.Behavior,
			First: day, Last: day, Count: 1,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/synthetic", Day: day,
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
				Quote: "End after the result",
			}},
		}
		if _, _, err := ld.Append(LiveDeltaEvent{
			Kind: LiveDeltaFastObserve, At: day + "T12:00:00Z", Day: day, RunID: "fast-test",
			Entry: e, FastHot: true,
		}); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	ov, _, _ := ld.OverlayState(base)
	for _, id := range []string{"i-new", "i-existing"} {
		if got := entry.FastHotDay(ov.Entries[id]); got != day {
			t.Errorf("%s fast_hot day = %q, want %q (overlay must trust ev.FastHot)", id, got, day)
		}
	}
}
