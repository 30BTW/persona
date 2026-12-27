package devices

import "testing"

// TestFailedTellStateTranslated ensures a terminal failed tell never renders
// the raw "tell.state.failed" key in the list or detail view.
func TestFailedTellStateTranslated(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if translations[lang]["tell.state.failed"] == "" {
			t.Fatalf("tell.state.failed missing for %s", lang)
		}
		if got := tr(lang, "tell.state.failed"); got == "tell.state.failed" {
			t.Fatalf("fallback returned the raw key for %s", lang)
		}
	}
}
