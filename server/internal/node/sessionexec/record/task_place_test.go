package record

import "testing"

func TestTaskPlace(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		id, label             string
		adopted, same         bool
		wantID, wantLabelName string
	}{
		{"a new tab moves the task to its workspace", "w-new", "New", false, false, "w-new", "New"},
		{"the same task keeps what the new tab does not say", "", "", false, true, "w-old", "Old"},
		{"another task takes nothing of the one before", "", "", false, false, "", ""},
		{"an adopted shell leaves the task where it was", "w-user", "New", true, true, "w-old", "Old"},
		{"an adopted shell gives another task no workspace", "w-user", "New", true, false, "", "New"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if id, label := TaskPlace(tc.id, tc.label, "w-old", "Old", tc.adopted, tc.same); id != tc.wantID || label != tc.wantLabelName {
				t.Fatalf("got %q %q, want %q %q", id, label, tc.wantID, tc.wantLabelName)
			}
		})
	}
}
