package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

func (n *Node) taskInstructionFile(text string) (string, error) {
	return nodekit.WriteTaskInstructionFile(n.dir, text)
}

// Only positively identified terminal launchers get CLI flags. Other runtimes and wrappers
// keep the same rules in their first message; unknown support must never silently drop them.
func (n *Node) taskClaudeChannel(ctx context.Context, launcher string) bool {
	const marker = "persona-task-instruction-file"
	probe, err := n.launcherProbe(ctx, launcher, "--append-system-prompt-file", marker)
	if err != nil {
		return nativeClaudeFile(launcher, probe.File)
	}
	return nodekit.ClaudeProbeAllowsTaskInstructions(probe.Agent, probe.Args, marker)
}

// taskCodexChannel reserves the dedicated channel for plain Codex starts whose configuration
// can be inspected without replacing an existing instruction policy.
func (n *Node) taskCodexChannel(ctx context.Context, launcher, cwd string, argv, pane []string) bool {
	if launcher != "codex" || len(argv) != 1 || argv[0] != "codex" {
		return false
	}
	// The generic launcher probe stubs codex and can hide a same-name function.
	exe, home, configDir := n.codexStartCLI(ctx, argv, pane, nil, cwd)
	if exe == "" || !filepath.IsAbs(home) || filepath.Clean(home) != filepath.Clean(n.codexHome()) || configDir != "" {
		return false
	}
	if !nodekit.CodexConfigAllowsTaskInstructions(filepath.Join(home, "config.toml")) {
		return false
	}
	// Codex walks the ancestors of its physical working directory.
	resolved, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return false
	}
	return nodekit.CodexProjectAllowsTaskInstructions(cwd) && (resolved == cwd || nodekit.CodexProjectAllowsTaskInstructions(resolved))
}

func codexTaskArgs(argv []string, instructions string) []string {
	if instructions == "" {
		return argv
	}
	return codexstart.InsertBeforeDashDash(argv, []string{"-c", codexTaskConfig(instructions)})
}

func codexKeptTaskInstructions(st record.View) string {
	if st.TaskInstructionChannel() == "codex" {
		return st.TaskInstructions()
	}
	return ""
}

// codexTaskFlags is a Codex resume's -c for its kept task instructions, quoting with q (resumeArgv's: dquote for the
// eval line, shellQuote for a PowerShell pane's Git Bash handoff).
func codexTaskFlags(text string, q func(string) string) string {
	if text == "" {
		return ""
	}
	return " -c " + q(codexTaskConfig(text))
}

// Herdr refuses an apostrophe even inside quoted argv; TOML's Unicode escape preserves it.
func codexTaskConfig(text string) string {
	value, _ := json.Marshal(text)
	return "developer_instructions=" + strings.ReplaceAll(string(value), "'", `\u0027`)
}
