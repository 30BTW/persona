package modelpool

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// A codex launcher's model catalog advertises ultra (#6181): the general execution check runs before the launcher
// dispatch, so Claude Code's own effort list, which stops at max, must not refuse a Codex start's effort.
func TestValidModesForLauncherEffort(t *testing.T) {
	ok := [][3]string{
		{"codex", "", "ultra"},
		{"codex", "", "minimal"},
		{"codex", "", "auto"},
		{"codex", "bypassPermissions", "ultra"},
		{"claude", "plan", "xhigh"},
		{"", "", "max"},
		{"", "", "auto"},
	}
	for _, c := range ok {
		if err := ValidateModesForAgent(string(agentexec.FamilyForName(c[0])), c[1], c[2]); err != nil {
			t.Errorf("ValidateModesForAgent(%q, %q, %q): %v", c[0], c[1], c[2], err)
		}
	}
	bad := [][3]string{
		{"codex", "", "huge"},
		{"codex", "yolo", "ultra"},
		{"claude", "", "ultra"},
		{"", "", "ultra"},
		{"claude", "", "minimal"},
	}
	for _, c := range bad {
		if err := ValidateModesForAgent(string(agentexec.FamilyForName(c[0])), c[1], c[2]); err == nil {
			t.Errorf("ValidateModesForAgent(%q, %q, %q) accepted", c[0], c[1], c[2])
		}
	}
}
