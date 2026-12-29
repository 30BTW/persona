package codex

import (
	"path/filepath"
	"testing"
)

func TestProfileDirSourceAnswersVerifiedHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	source := NewProfileDirSource(func(id string) string {
		if id == "t1" {
			return home
		}
		return ""
	})
	agentKey, dir, known := source.ProfileDir("t1", "codex")
	if !known || agentKey != "codex" || dir != home {
		t.Fatalf("key=%q dir=%q known=%v", agentKey, dir, known)
	}
	if _, _, known := source.ProfileDir("t1", "claude"); known {
		t.Fatal("claude agent accepted by the Codex source")
	}
	if _, _, known := source.ProfileDir("missing", "codex"); !known {
		t.Fatal("known Codex agent should claim the session even without a verified home")
	}
}
