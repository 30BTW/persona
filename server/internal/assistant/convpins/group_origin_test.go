package convpins

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func makePins(ids ...string) []assistantwire.ConversationPin {
	out := make([]assistantwire.ConversationPin, len(ids))
	for i, id := range ids {
		out[i] = assistantwire.ConversationPin{ConversationID: wireids.ConversationID(id), MachineID: "mac"}
	}
	return out
}

func pinIDs(pins []assistantwire.ConversationPin) []string {
	out := make([]string, len(pins))
	for i, p := range pins {
		out[i] = string(p.ConversationID)
	}
	return out
}

func TestGroupPinOriginPositionRestorationAndFallbacks(t *testing.T) {
	t.Run("sequential moves preserve relative order between surviving anchors", func(t *testing.T) {
		var s Settings
		s.SetPins(makePins("a", "b", "c", "d"))
		if !s.DropForGroup("b") || !s.DropForGroup("c") {
			t.Fatal("expected both drops to record origins")
		}
		if got := pinIDs(s.Pins()); !slices.Equal(got, []string{"a", "d"}) {
			t.Fatalf("after drops pins = %v, want [a d]", got)
		}
		// Restore in reversed input order to prove topological ordering does not depend on input slice order.
		restored := s.RestoreFromGroup([]string{"c", "b"})
		if !slices.Equal(restored, []string{"b", "c"}) {
			t.Fatalf("restored = %v, want [b c]", restored)
		}
		if got := pinIDs(s.Pins()); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
			t.Fatalf("after restore pins = %v, want [a b c d]", got)
		}
		if s.HasGroupPinOrigin("b") || s.HasGroupPinOrigin("c") {
			t.Fatal("restored origins were not cleared")
		}
	})

	t.Run("batch absorption preserves order even when only successor anchor survives", func(t *testing.T) {
		var s Settings
		s.SetPins(makePins("a", "b", "c", "d"))
		dropped := s.DropForGroups([]string{"c", "a", "b"})
		if !slices.Equal(dropped, []string{"c", "a", "b"}) {
			t.Fatalf("dropped = %v", dropped)
		}
		if got := pinIDs(s.Pins()); !slices.Equal(got, []string{"d"}) {
			t.Fatalf("after batch drop pins = %v, want [d]", got)
		}
		s.RestoreFromGroup([]string{"c", "b", "a"})
		if got := pinIDs(s.Pins()); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
			t.Fatalf("after restore pins = %v, want [a b c d]", got)
		}
	})

	t.Run("reverse sequential moves still restore original top-to-bottom order", func(t *testing.T) {
		var s Settings
		s.SetPins(makePins("a", "b", "c", "d"))
		if !s.DropForGroup("c") || !s.DropForGroup("b") {
			t.Fatal("expected both drops to record origins")
		}
		s.RestoreFromGroup([]string{"c", "b"})
		if got := pinIDs(s.Pins()); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
			t.Fatalf("after reverse-drop restore pins = %v, want [a b c d]", got)
		}
	})

	t.Run("interleaved three-chat sequential moves restore exact original order with and without surviving anchor", func(t *testing.T) {
		// Initial [A, B, C, D]; move C, then B, then D -> only A remains.
		var withAnchor Settings
		withAnchor.SetPins(makePins("a", "b", "c", "d"))
		for _, id := range []string{"c", "b", "d"} {
			if !withAnchor.DropForGroup(id) {
				t.Fatalf("expected drop for %s", id)
			}
		}
		withAnchor.RestoreFromGroup([]string{"d", "c", "b"})
		if got := pinIDs(withAnchor.Pins()); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
			t.Fatalf("interleaved with anchor pins = %v, want [a b c d]", got)
		}

		// Same interleaved moves, then remove surviving anchor A too -> fall back to front as [B, C, D, Z].
		var noAnchor Settings
		noAnchor.SetPins(makePins("a", "b", "c", "d"))
		for _, id := range []string{"c", "b", "d"} {
			if !noAnchor.DropForGroup(id) {
				t.Fatalf("expected drop for %s", id)
			}
		}
		noAnchor.SetPins(makePins("z"))
		noAnchor.RestoreFromGroup([]string{"d", "c", "b"})
		if got := pinIDs(noAnchor.Pins()); !slices.Equal(got, []string{"b", "c", "d", "z"}) {
			t.Fatalf("interleaved without anchor pins = %v, want [b c d z]", got)
		}
	})

	t.Run("asymmetric anchor survival preserves B before C when C has empty neighbors", func(t *testing.T) {
		var s Settings
		s.SetPins(makePins("a", "b", "c"))
		// Move B while A and C are in Pinned -> B.Before=[a], B.After=[c].
		if !s.DropForGroup("b") {
			t.Fatal("expected drop for b")
		}
		// Unpin A so only C is left, then move C -> C.Before=[], C.After=[].
		s.SetPins(makePins("c"))
		if !s.DropForGroup("c") {
			t.Fatal("expected drop for c")
		}
		// Later Z and A are in Pinned ([z, a]); B anchors after A (slot 2) and C must follow B, not jump to slot 0.
		s.SetPins(makePins("z", "a"))
		s.RestoreFromGroup([]string{"c", "b"})
		if got := pinIDs(s.Pins()); !slices.Equal(got, []string{"z", "a", "b", "c"}) {
			t.Fatalf("asymmetric anchor restore pins = %v, want [z a b c]", got)
		}
	})

	t.Run("falls back to front preserving relative order when all anchors are gone", func(t *testing.T) {
		var s Settings
		s.SetPins(makePins("a", "b", "c"))
		s.DropForGroups([]string{"a", "b"})
		// Remove remaining anchor c and pin a brand new chat z.
		s.SetPins(makePins("z"))
		s.RestoreFromGroup([]string{"b", "a"})
		if got := pinIDs(s.Pins()); !slices.Equal(got, []string{"a", "b", "z"}) {
			t.Fatalf("fallback pins = %v, want [a b z]", got)
		}
	})

	t.Run("ReadOnly, Drop, ClearGroupPinOrigins, and JSON omitempty behave cleanly", func(t *testing.T) {
		var s Settings
		s.SetPins(makePins("a", "b"))
		s.DropForGroup("a")
		if !s.HasGroupPinOrigin("a") {
			t.Fatal("expected origin for a")
		}
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var roundTripped Settings
		if err := json.Unmarshal(raw, &roundTripped); err != nil {
			t.Fatal(err)
		}
		if !roundTripped.HasGroupPinOrigin("a") {
			t.Fatalf("JSON round-trip lost grouped_pin_origins: %s", raw)
		}
		// Copy isolation: mutating a copy must not mutate the original.
		copyS := roundTripped
		copyS.Drop("a")
		if !roundTripped.HasGroupPinOrigin("a") || copyS.HasGroupPinOrigin("a") {
			t.Fatal("Drop did not isolate copy or clear origin")
		}
		roundTripped.ClearGroupPinOrigins()
		if roundTripped.HasGroupPinOrigin("a") {
			t.Fatal("ClearGroupPinOrigins did not clear origins")
		}
		// Empty origins must be omitted from JSON.
		clearedRaw, err := json.Marshal(roundTripped)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(clearedRaw, &fields); err != nil {
			t.Fatal(err)
		}
		if _, present := fields["grouped_pin_origins"]; present {
			t.Fatalf("cleared grouped_pin_origins was not omitted: %s", clearedRaw)
		}
		// ReadOnly strips origins from ordinary settings writes.
		s.ReadOnly()
		if s.HasGroupPinOrigin("a") {
			t.Fatal("ReadOnly did not strip grouped_pin_origins")
		}
	})
}
