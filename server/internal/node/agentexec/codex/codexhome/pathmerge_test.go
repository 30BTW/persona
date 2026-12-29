package codexhome

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestResolveRolloutPath(t *testing.T) {
	files := fstest.MapFS{"present": {}}
	for _, tc := range []struct {
		old, candidate, want string
		lookups              int
	}{
		{"", "new", "new", 0},
		{"old", "", "old", 0},
		{"same", "same", "same", 0},
		{"present", "missing", "present", 2},
		{"present", "unknown", "unknown", 2},
		{"missing", "unknown", "unknown", 2},
		{"unknown", "missing", "missing", 2},
	} {
		lookups := 0
		got := ResolveRolloutPath(tc.old, tc.candidate, func(name string) (fs.FileInfo, error) {
			lookups++
			if name == "unknown" {
				return nil, fs.ErrPermission
			}
			return fs.Stat(files, name)
		})
		if got != tc.want || lookups != tc.lookups {
			t.Errorf("resolve %q and %q = %q with %d lookups, want %q with %d", tc.old, tc.candidate, got, lookups, tc.want, tc.lookups)
		}
	}
}
