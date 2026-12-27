package settingsmeta

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// TestRegisteredMetadataComesFromTheSameRegistration proves the catalog entry and the sidecar metadata for a
// module-registered setting are both derived from one modapi.Setting.Meta: there is no second central table.
func TestRegisteredMetadataComesFromTheSameRegistration(t *testing.T) {
	s := modapi.Setting{
		Key: "module.example.answer",
		Meta: &modapi.SettingMeta{
			Title: "Example answer", About: "What the answer means.", Value: "an integer",
			Default: assistantwire.SettingDefaultID("int:42"),
			Scope:   assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
			Risk: assistantwire.SettingRiskLow,
		},
	}
	entry := settings.RegisteredCatalogEntry(s, []string{"get", "set"})
	md := settings.RegisteredMetadata(s)
	if entry.Title != s.Meta.Title || entry.About != s.Meta.About || entry.Value != s.Meta.Value {
		t.Fatalf("catalog entry did not come from Meta: %+v", entry)
	}
	if md.Key != assistantwire.SettingKey(s.Key) || md.Impact != s.Meta.About || md.Default != s.Meta.Default ||
		md.Scope != s.Meta.Scope || md.Exposure != s.Meta.Exposure || md.Risk != s.Meta.Risk {
		t.Fatalf("metadata did not come from Meta: %+v", md)
	}
	if len(entry.Actions) != 2 {
		t.Fatalf("actions = %v", entry.Actions)
	}
}

// TestNewWithRegisteredMergesAndRehashes checks the opt-in sidecar appends registered entries, sorts them with the
// static catalog and recomputes the hash, while the static New(true) view is unchanged.
func TestNewWithRegisteredMergesAndRehashes(t *testing.T) {
	extra := []assistantwire.SettingMetadata{{
		Key: "module.example.answer", Scope: account, Exposure: advanced, Risk: low,
		Default: "int:42", Impact: "What the answer means.",
	}}
	plain, ok := New(true).View()
	if !ok {
		t.Fatal("plain sidecar unavailable")
	}
	merged, ok := NewWithRegistered(true, extra).View()
	if !ok {
		t.Fatal("registered sidecar unavailable")
	}
	if len(merged.Entries) != len(plain.Entries)+1 {
		t.Fatalf("entries = %d, want %d", len(merged.Entries), len(plain.Entries)+1)
	}
	if merged.CatalogHash == plain.CatalogHash {
		t.Fatal("adding a registered entry did not change the catalog hash")
	}
	// Sorted order is preserved.
	for i := 1; i < len(merged.Entries); i++ {
		if merged.Entries[i-1].Key > merged.Entries[i].Key {
			t.Fatalf("entries not sorted at %d: %s > %s", i, merged.Entries[i-1].Key, merged.Entries[i].Key)
		}
	}
	// Disabled sidecar still exposes nothing even with extras.
	if _, ok := NewWithRegistered(false, extra).View(); ok {
		t.Fatal("disabled sidecar exposed a view")
	}
}
