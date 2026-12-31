package orchestrator

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestQuotaWindowsFirstPersistCreatesUsageDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh-data")
	w := NewWindows(Sources{}, Ports{}, t.TempDir(), dir, nil, nil, nil)
	if err := w.WriteAccounts(map[string]proto.UsageNodeAccount{
		"codex:test": {SourceKey: "codex:test"},
	}); err != nil {
		t.Fatalf("first persist into a missing data directory failed: %v", err)
	}
	path := filepath.Join(dir, "usage", "windows.json")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("usage/windows.json was not written: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("windows.json mode = %o, want 0600", st.Mode().Perm())
	}
}
