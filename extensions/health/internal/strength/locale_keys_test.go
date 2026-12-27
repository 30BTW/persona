package strength

import "testing"

// TestLowerBackMuscleTranslated guards the static catalog muscle id whose
// label was missing and fell back to English in zh-Hans and ja.
func TestLowerBackMuscleTranslated(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if translations[lang]["muscle.lower_back"] == "" {
			t.Fatalf("muscle.lower_back missing for %s", lang)
		}
	}
}
