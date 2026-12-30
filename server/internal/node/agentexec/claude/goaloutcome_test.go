package claude

import (
	"strings"
	"testing"
)

// What Claude Code answers to /goal, read off the screen: only what is new since the command was typed counts.
func TestGoalOutcome(t *testing.T) {
	before := "╭────╮\n│ > │\n╰────╯\n"
	for _, tc := range []struct {
		name, shown string
		set         bool
		note        string
	}{
		{"set", before + "❯ /goal tests pass\n  ⎿  Goal set: tests pass\n", true, ""},
		{"wrapped", before + "❯ /goal the whole\n  suite passes\n  ⎿  Goal\n  set: the whole suite passes\n", true, ""},
		{"untrusted", before + "  ⎿  /goal is only available in trusted workspaces. Restart, accept the trust dialog, and try again.\n", false, "trusted"},
		{"hooks", before + "  ⎿  /goal can't run while hooks are restricted (disableAllHooks or allowManagedHooksOnly is set in settings or by policy).\n", false, "hooks"},
		{"policy", before + "  ⎿  /goal can't run yet: your organization's settings haven't been read, so it isn't known whether it allows hooks.\n", false, "organization"},
		{"long", before + "  ⎿  Goal condition is limited to 4000 characters (got 4100)\n", false, "too long"},
		{"empty", before + "  ⎿  The goal condition is empty once whitespace and invisible characters are removed. Provide a visible condition.\n", false, "empty"},
		{"old", before + "  ⎿  Unknown command: /goal\n", false, "no /goal"},
		{"nothing yet", before + "❯ /goal tests pass\n", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, note := GoalOutcome(before, tc.shown)
			if set != tc.set || tc.note == "" && note != "" || tc.note != "" && !strings.Contains(note, tc.note) {
				t.Fatalf("set=%v note=%q", set, note)
			}
		})
	}
	// An earlier goal's line on the screen is not this one's answer.
	old := before + "  ⎿  Goal set: an earlier goal\n"
	if set, _ := GoalOutcome(old, old+"❯ /goal tests pass\n"); set {
		t.Fatal("an earlier goal's line counted")
	}
}
