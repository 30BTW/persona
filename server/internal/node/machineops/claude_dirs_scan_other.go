//go:build !windows

package machineops

import "github.com/nwverse/persona/server/internal/node/agentexec/claude"

// Windows process-table scan only exists on Windows; Unix reads /proc or ps directly.
func scanClaudeProcessesOSChecked() (map[int]claude.ProcEnv, bool) {
	return map[int]claude.ProcEnv{}, false
}
