package localpath

import "testing"

func TestDirHasParent(t *testing.T) {
	for _, dir := range []string{"/a/../b", `C:\Users\a\..\b`, `..\b`, `a\..`} {
		if !DirHasParent(dir) {
			t.Errorf("DirHasParent(%q) = false, want true", dir)
		}
	}
	for _, dir := range []string{"/a/b..c", `C:\Users\a\b..c`, "", "/a/b"} {
		if DirHasParent(dir) {
			t.Errorf("DirHasParent(%q) = true, want false", dir)
		}
	}
}
