package nodekit

import (
	"os"
	"path/filepath"
	"strings"
)

// CompactText is what a runtime is sent to compact a conversation with command, and only whether it must take the text
// as a compaction alone: agy treats trailing text as a question. The summary-only command goes when the workspace
// already supplies the instructions, otherwise they are marked as maintenance.
func CompactText(command, cwd string, localAgy bool) (text string, only bool) {
	instructions, ok := strings.CutPrefix(command, "/compact ")
	if !localAgy || !ok || instructions == "" {
		return command, false
	}
	if rules, err := os.ReadFile(filepath.Join(cwd, "AGENTS.md")); err == nil && strings.Contains(string(rules), instructions) {
		return "/compact", true
	}
	return command, true
}
