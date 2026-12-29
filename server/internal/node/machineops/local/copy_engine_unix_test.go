//go:build !windows

package local

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCopyRejectsTopLevelFIFOBeforeTrashingReplaceTarget(t *testing.T) {
	host, home := newTestCopyHost(t)
	eng := NewCopyEngine(host, host)
	if err := os.MkdirAll(filepath.Join(home, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "dest"), 0o755); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(home, "proj", "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	existing := filepath.Join(home, "dest", "pipe")
	makeCopyTestFile(t, existing, "keep-me")
	_, err := eng.CopyFiles(context.Background(), []string{"~/proj/pipe"}, "", "~/dest", proto.UploadConflictReplace, testProgress{})
	if err == nil {
		t.Fatal("expected top-level FIFO copy to fail")
	}
	if host.trashCalls != 0 {
		t.Fatalf("top-level FIFO rejection called ToTrash %d times, want 0", host.trashCalls)
	}
	if got, rerr := os.ReadFile(existing); rerr != nil || string(got) != "keep-me" {
		t.Fatalf("top-level FIFO rejection disturbed existing destination: got=%q err=%v", string(got), rerr)
	}
}
