package record

import (
	"path/filepath"
	"testing"
)

func TestKeepSpaceCwd(t *testing.T) {
	home := t.TempDir()
	charts := filepath.Join(home, ".persona", "health", "charts")
	notes := filepath.Join(home, ".persona", "health", "notes")
	otherSpace := filepath.Join(home, ".persona", "tracks", "work", "sub")
	outside := filepath.Join(home, "proj")
	otherOutside := filepath.Join(home, "other")

	cases := []struct {
		name string
		prev string
		next string
		want string
	}{
		{"space to outside stays in space", charts, outside, charts},
		{"space to another space stays in original space", charts, otherSpace, charts},
		{"space to same space updates", charts, notes, notes},
		{"outside to outside updates", outside, otherOutside, otherOutside},
		{"outside to space updates", outside, charts, charts},
	}
	for _, tc := range cases {
		if got := KeepSpaceCwd(tc.prev, tc.next); got != tc.want {
			t.Errorf("%s: KeepSpaceCwd(%q, %q) = %q, want %q", tc.name, tc.prev, tc.next, got, tc.want)
		}
	}
}
