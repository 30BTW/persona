//go:build windows

package machineops

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// claudeImages are the images Claude Code itself can run as: its native binary, or its script under node / bun.
var claudeImages = map[string]bool{"claude": true, "node": true, "bun": true}

// scanClaudeProcessesOSChecked reads the Windows process table and its selected environment variables. The values are
// taken whole (a config directory under a home with a space in it is common here), not through the listing parsers.
func scanClaudeProcessesOSChecked() (map[int]claude.ProcEnv, bool) {
	out := map[int]claude.ProcEnv{}
	procs, _, complete, err := hostproc.ListWinProcsChecked(
		func(name string) bool { return claudeImages[name] }, hostproc.HereProcessReadable,
		"CLAUDE_CONFIG_DIR", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL",
		"CLAUDE_CODE_DISABLE_FAST_MODE", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_VERTEX")
	if err != nil {
		return out, false
	}
	for _, p := range procs {
		if !claude.IsClaudeCmd(p.Argv()) {
			continue
		}
		env := p.Env()
		pe := claude.ProcEnv{
			ConfigDir: env["CLAUDE_CONFIG_DIR"], BaseURL: env["ANTHROPIC_BASE_URL"], Model: env["ANTHROPIC_MODEL"],
			FastUnavailable: claude.EnvFlag(env["CLAUDE_CODE_DISABLE_FAST_MODE"]) || claude.EnvFlag(env["CLAUDE_CODE_USE_BEDROCK"]) || claude.EnvFlag(env["CLAUDE_CODE_USE_FOUNDRY"]),
			Vertex:          claude.EnvFlag(env["CLAUDE_CODE_USE_VERTEX"]),
		}
		if pe != (claude.ProcEnv{}) {
			out[p.PID()] = pe
		}
	}
	return out, complete
}
