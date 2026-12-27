package strength

import (
	"strconv"
	"strings"
	"testing"
)

// TestExercisesTruncationNotice pins the display cap: more than 50 exercises
// render exactly 50 rows plus a caption, while exactly 50 is a normal last page.
func TestExercisesTruncationNotice(t *testing.T) {
	env := newTestEnv(t)
	for i := 0; i < pageSetLimit+1; i++ {
		env.store.seedExercise(Exercise{
			ID:   ExerciseID("ex-bulk-" + strconv.Itoa(i)),
			Name: "Bulk movement " + strconv.Itoa(i),
		})
	}

	view := renderOK(t, t.Context(), env.strength, "en", `{"page":"strength.exercises"}`, writeAccess())

	rows, captions := 0, 0
	found := false
	for _, section := range view.Sections {
		if section.Key != "exercises" {
			continue
		}
		found = true
		for _, item := range section.Items {
			if item.Type == "row" {
				rows++
			}
			if item.Style == "caption" && item.Text != "" {
				captions++
				if !strings.Contains(item.Text, "50") {
					t.Fatalf("caption does not mention the limit: %q", item.Text)
				}
			}
		}
	}
	if !found {
		t.Fatal("exercises section missing")
	}
	if rows != pageSetLimit {
		t.Fatalf("rows=%d, want %d", rows, pageSetLimit)
	}
	if captions != 1 {
		t.Fatalf("captions=%d, want 1", captions)
	}

	// Exactly the cap is the final page and must not claim truncation.
	if note := truncationNote("en", pageSetLimit); note != nil {
		t.Fatalf("exactly %d rows must not show a truncation note", pageSetLimit)
	}
	if note := truncationNote("en", pageSetLimit+1); note == nil {
		t.Fatal("more than the cap must show a truncation note")
	}
}
