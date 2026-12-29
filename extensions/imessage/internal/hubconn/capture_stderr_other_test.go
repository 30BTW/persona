//go:build !unix

package hubconn

import (
	"bytes"
	"io"
	"os"
	"testing"
)

// captureStderr runs fn with os.Stderr pointed at a pipe and returns what Go code wrote there. Non-Unix platforms
// have no fd-2 duplication, so the parity replays still check the Go stderr writer stays empty.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	old := os.Stderr
	os.Stderr = w
	restored := false
	restore := func() {
		if !restored {
			restored = true
			os.Stderr = old
		}
	}
	defer restore()
	var buf bytes.Buffer
	readerDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(readerDone)
	}()
	fn()
	restore()
	_ = w.Close()
	<-readerDone
	_ = r.Close()
	return buf.String()
}
