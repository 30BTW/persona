//go:build unix

package hostpressure

import (
	"os"
	"syscall"
	"testing"
)

func checkSingleLink(t *testing.T, fi os.FileInfo) {
	t.Helper()
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no stat for %s", fi.Name())
	}
	if st.Nlink != 1 {
		t.Fatalf("%d hard links, want 1", st.Nlink)
	}
}
