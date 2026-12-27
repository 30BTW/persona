package nodekit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCompactText(t *testing.T) {
	const command = "/compact keep decisions"
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("Other rules\nkeep decisions\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command, dir string
		localAgy           bool
		text               string
		only               bool
	}{
		{"native instructions", command, cwd, true, "/compact", true},
		{"custom instructions", "/compact keep dates", cwd, true, "/compact keep dates", true},
		{"missing rules", command, t.TempDir(), true, command, true},
		{"bare command", "/compact", cwd, true, "/compact", false},
		{"other runtime", command, cwd, false, command, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if text, only := CompactText(tc.command, tc.dir, tc.localAgy); text != tc.text || only != tc.only {
				t.Fatalf("CompactText = %q, %v, want %q, %v", text, only, tc.text, tc.only)
			}
		})
	}
}
