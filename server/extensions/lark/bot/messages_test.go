package bot

import "testing"

// Every plugin string must exist in all shipped languages with the same keys as English.
func TestMessageKeysParity(t *testing.T) {
	en := messages["en"]
	if len(en) == 0 {
		t.Fatal("english messages empty")
	}
	for lang, table := range messages {
		if lang == "en" {
			continue
		}
		if len(table) != len(en) {
			t.Fatalf("%s has %d keys, en has %d", lang, len(table), len(en))
		}
		for key := range en {
			if _, ok := table[key]; !ok {
				t.Errorf("%s missing key %q", lang, key)
			}
			if table[key] == "" {
				t.Errorf("%s key %q is empty", lang, key)
			}
		}
	}
}
