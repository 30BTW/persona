package taskworkspace

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOwnerWordsTriageSetting(t *testing.T) {
	s := ownerWordsTriageSetting(testPrompts{})
	for proposed, want := range map[string]string{" \ttrue\n": "true", "false": "false", "null": ""} {
		if got, err := s.Check(json.RawMessage(proposed)); err != nil || string(got) != want {
			t.Errorf("Check(%q) = %s, %v, want %q", proposed, got, err, want)
		}
	}
	for _, invalid := range []string{"", "0", `"true"`, "{}", "[]", "true false", "\u00a0true"} {
		if _, err := s.Check(json.RawMessage(invalid)); err == nil || !strings.Contains(err.Error(), "true or false") {
			t.Errorf("Check(%q) = %v, want a boolean validation error", invalid, err)
		}
		if got := string(s.Value(json.RawMessage(invalid))); got != "false" {
			t.Errorf("Value(%q) = %s, want false", invalid, got)
		}
	}
	for stored, want := range map[string]string{"": "false", "false": "false", "null": "false", "true": "true"} {
		if got := string(s.Value(json.RawMessage(stored))); got != want {
			t.Errorf("Value(%q) = %s, want %s", stored, got, want)
		}
	}
	// The approval card's line is the catalog's, in the card's language (the words: assistant/settings).
	off, on := s.Describe(s.Value(nil), "zh-Hans"), s.Describe(s.Value(json.RawMessage("true")), "zh-Hans")
	if off != "zh-Hans:assistant-settings_tool.owner_words_triage_off" || on != "zh-Hans:assistant-settings_tool.owner_words_triage_on" {
		t.Errorf("descriptions = %q and %q", off, on)
	}
}
