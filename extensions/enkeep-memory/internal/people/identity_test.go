package people

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestFocusRosterExcludesAutomationAndNamelessContacts(t *testing.T) {
	const day = "2026-11-30"
	list := map[string]*entry.Contact{}
	for who, name := range map[string]string{
		"person:larksync-cli_example":           "Alys Chen",
		"person:mail-notifications@example.com": "Alice Chen",
		"person:mail-no-reply@example.com":      "Alice Chen",
		"person:mail-build-noreply@example.com": "Alice Chen",
		"person:opaque-1":                       "Alert Bot",
		"person:opaque-2":                       "Example Digital Employee",
		"person:opaque-3":                       " ",
	} {
		list[who] = &entry.Contact{Person: who, Name: name, Score: 500, Last: day,
			PortraitTier: entry.PortraitTierFocus, Manual: Added}
	}
	Observe(list, day, []Unit{{Entity: "meetings", Members: []string{"blank", "alice", "lark-cli_another"},
		Names: map[string]string{"alice": "Alice Chen", "lark-cli_another": "Alys Chen"}}}, nil)
	if list["person:blank"] != nil || list["person:lark-cli_another"] != nil {
		t.Fatal("observation stored an unnamed or automated contact")
	}
	for _, roster := range [][]*entry.Contact{FocusRoster(list, 25, day), RefreshFocusTiers(list, 25, day)} {
		if len(roster) != 1 || roster[0].Person != "person:alice" {
			t.Fatalf("unexpected focus roster: %+v", roster)
		}
	}
	idx := NewCardIndex(Input{Contacts: list, Today: day})
	if got := ExportPersonPortraitsWithIndex(idx, 25, "en"); len(got) != 1 {
		t.Fatalf("portrait export should use the same eligible roster: %d exports", len(got))
	}
}
