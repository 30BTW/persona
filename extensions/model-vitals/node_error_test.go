package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNodeRPCErrorDoesNotLeakHostPaths drives a real filesystem failure (state directory
// created beneath a regular file) through the RPC handler and asserts no host path is returned.
func TestNodeRPCErrorDoesNotLeakHostPaths(t *testing.T) {
	home := t.TempDir()
	blocker := filepath.Join(home, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	dataDir := filepath.Join(blocker, "state-data")
	w := newNodeWorker(home, dataDir, configSpec{})

	_, err := w.rpc(context.Background(), "sync", []byte(`{}`))
	if err == nil {
		t.Fatalf("expected scan failure for uncreatable state path")
	}
	msg := err.Error()
	for _, leaked := range []string{home, blocker, dataDir, "not-a-directory"} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("RPC error leaks path component %q: %s", leaked, msg)
		}
	}
	if !strings.Contains(msg, "local scan failed") {
		t.Fatalf("expected sanitized operation prefix, got %q", msg)
	}
}

func TestSanitizeNodeErrorStripsWrappedPathErrors(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "secret", "state.gob")
	absErr := fmt.Errorf("save: %w", &os.PathError{Op: "rename", Path: abs, Err: errors.New("permission denied")})
	got := sanitizeNodeError(absErr)
	if got == nil || strings.Contains(got.Error(), abs) || strings.Contains(got.Error(), "secret") {
		t.Fatalf("absolute path leaked: %v", got)
	}
	if !strings.Contains(got.Error(), "permission denied") {
		t.Fatalf("expected safe errno reason, got %v", got)
	}

	relErr := &os.LinkError{Op: "rename", Old: "relative/trace.jsonl", New: "relative/state.gob", Err: errors.New("no such file or directory")}
	got = sanitizeNodeError(relErr)
	if strings.Contains(got.Error(), "relative/") || strings.Contains(got.Error(), "trace.jsonl") {
		t.Fatalf("relative path leaked: %v", got)
	}

	// Unknown errors must not be echoed verbatim because their text may contain a path.
	got = sanitizeNodeError(errors.New("/home/user/.codex/secret.jsonl: malformed"))
	if got.Error() != "local scan failed" {
		t.Fatalf("unexpected fallback: %v", got)
	}
}
