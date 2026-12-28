package claude

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

func TestProfileDirSourceResolvesProjectsParent(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "projects", "-home-me", "s1.jsonl")
	source := NewProfileDirSource(func(id string) string {
		if id == "s1" {
			return path
		}
		return ""
	})
	for _, agent := range []string{"", tokenuse.Claude} {
		agentKey, dir, known := source.ProfileDir("s1", agent)
		if !known || agentKey != tokenuse.Claude || dir != filepath.Join(home, ".claude") {
			t.Fatalf("agent %q: key=%q dir=%q known=%v", agent, agentKey, dir, known)
		}
	}
	if _, _, known := source.ProfileDir("s1", tokenuse.Codex); known {
		t.Fatal("codex agent accepted by the Claude source")
	}
	if _, _, known := source.ProfileDir("missing", tokenuse.Claude); !known {
		t.Fatal("known Claude agent should claim the session even without a transcript")
	}

	// A transcript outside projects names no profile directory, but the source still owns the agent.
	bare := filepath.Join(home, "elsewhere", "s2.jsonl")
	bareSource := NewProfileDirSource(func(string) string { return bare })
	if _, dir, known := bareSource.ProfileDir("s2", tokenuse.Claude); !known || dir != "" {
		t.Fatalf("outside projects: known=%v dir=%q", known, dir)
	}
}
