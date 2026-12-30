package record

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexRestoreCheckAllowsOnlyUntouchedAssistantRows(t *testing.T) {
	allowed := NewCodexRestoreCheck("", false, false, false, false, "", "", false, false, false, false, "", "", "codex")
	if !allowed.Allows() {
		t.Fatal("a fresh codex row should be restorable")
	}
	for _, tc := range []struct {
		name string
		check CodexRestoreCheck
	}{
		{"pane", NewCodexRestoreCheck("p1", false, false, false, false, "", "", false, false, false, false, "", "", "codex")},
		{"persona tab", NewCodexRestoreCheck("", true, false, false, false, "", "", false, false, false, false, "", "", "codex")},
		{"orca terminal", NewCodexRestoreCheck("", false, true, false, false, "", "", false, false, false, false, "", "", "codex")},
		{"orca workspace", NewCodexRestoreCheck("", false, false, true, false, "", "", false, false, false, false, "", "", "codex")},
		{"runtime assistant", NewCodexRestoreCheck("", false, false, false, true, "", "", false, false, false, false, "", "", "codex")},
		{"engine runtime", NewCodexRestoreCheck("", false, false, false, false, "herdr", "", false, false, false, false, "", "", "codex")},
		{"launch transcript", NewCodexRestoreCheck("", false, false, false, false, "", "t.jsonl", false, false, false, false, "", "", "codex")},
		{"remote", NewCodexRestoreCheck("", false, false, false, false, "", "", true, false, false, false, "", "", "codex")},
		{"external resume", NewCodexRestoreCheck("", false, false, false, false, "", "", false, true, false, false, "", "", "codex")},
		{"subagent", NewCodexRestoreCheck("", false, false, false, false, "", "", false, false, true, false, "", "", "codex")},
		{"retired", NewCodexRestoreCheck("", false, false, false, false, "", "", false, false, false, true, "", "", "codex")},
		{"side of", NewCodexRestoreCheck("", false, false, false, false, "", "", false, false, false, false, "parent", "", "codex")},
		{"fork of", NewCodexRestoreCheck("", false, false, false, false, "", "", false, false, false, false, "", "base", "codex")},
		{"external launcher", NewCodexRestoreCheck("", false, false, false, false, "", "", false, false, false, false, "", "", proto.ExternalLauncherName("adapter", "target"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.check.Allows() {
				t.Fatalf("%s row must not be restorable", tc.name)
			}
		})
	}
}
