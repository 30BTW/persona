package agentexec

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestVisitorCodeModeScope(t *testing.T) {
	for name, args := range map[string][]string{
		"visitor": VisitorCodexArgs("bin", "home", "visitor", true),
		"child":   VisitorCodexArgs("bin", "home", "child", false),
		"review":  CodexModelRunArgs(proto.ModelRunParams{}),
	} {
		for _, feature := range []string{"code_mode_host", "shell_tool", "unified_exec", "plugins", "apps", "hooks", "memories", "multi_agent", "browser_use", "computer_use"} {
			want := "--disable"
			if name == "visitor" && feature == "code_mode_host" {
				want = "--enable"
			}
			if i := slices.Index(args, feature); i <= 0 || args[i-1] != want || slices.Contains(args[i+1:], feature) {
				t.Errorf("%s: expected only %s %s", name, want, feature)
			}
		}
	}
}
