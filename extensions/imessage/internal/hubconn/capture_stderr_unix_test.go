//go:build unix

package hubconn

import (
	"bytes"
	"io"
	"os"
	"syscall"
	"testing"
)

// captureStderr runs fn with fd 2 redirected to a pipe and returns everything written to the process stderr. The
// hubconn port has no logging path (the built-in look/context/Changes never log content), so the parity replays
// must leave it empty. Unix fd surgery; other platforms use capture_stderr_other_test.go.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	saved, err := syscall.Dup(2)
	if err != nil {
		t.Fatalf("dup stderr fd: %v", err)
	}
	var buf bytes.Buffer
	readerDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(readerDone)
	}()
	restore := func() {
		_ = syscall.Dup2(saved, 2)
		_ = syscall.Close(saved)
	}
	t.Cleanup(restore)
	if err := syscall.Dup2(int(w.Fd()), 2); err != nil {
		t.Fatalf("redirect stderr: %v", err)
	}
	fn()
	restore()
	_ = w.Close()
	<-readerDone
	_ = r.Close()
	return buf.String()
}
