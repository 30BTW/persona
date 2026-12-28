package claude

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// AgentName is the agent id Persona records for Claude Code launchers.
const AgentName = "claude"

// ParseAlias reads an alias's words as one Claude command. It returns the launcher row (without the alias name),
// the last --settings value and whether the record is a Claude alias.
func ParseAlias(words []string, home string) (proto.Launcher, string, bool) {
	exported := map[string]string{}
	for len(words) > 0 {
		end := len(words)
		for i, w := range words {
			if w == ";" || w == "&&" || w == "||" || w == "|" || w == "&" {
				end = i
				break
			}
		}
		cmd := words[:end]
		if end < len(words) {
			words = words[end+1:]
		} else {
			words = nil
		}
		if len(cmd) > 0 && cmd[0] == "export" {
			for _, w := range cmd[1:] {
				if k, v, ok := strings.Cut(w, "="); ok && shellcmd.AssignRe.MatchString(w) {
					exported[k] = v
				}
			}
			continue
		}
		env := map[string]string{}
		for k, v := range exported {
			env[k] = v
		}
		i := shellcmd.CommandIndex(cmd, env)
		if i < 0 {
			continue
		}
		if filepath.Base(cmd[i]) != AgentName {
			continue
		}
		l := proto.Launcher{
			BaseURL:   env["ANTHROPIC_BASE_URL"],
			Model:     env["ANTHROPIC_MODEL"],
			ConfigDir: shellcmd.LiteralPath(env["CLAUDE_CONFIG_DIR"], home),
			Source:    "zshrc",
		}
		settings := ""
		for j := i + 1; j < len(cmd); j++ {
			if cmd[j] == "--model" && j+1 < len(cmd) && l.Model == "" {
				l.Model = cmd[j+1]
			} else if m, ok := strings.CutPrefix(cmd[j], "--model="); ok && l.Model == "" {
				l.Model = m
			}
			if cmd[j] == "--settings" && j+1 < len(cmd) {
				settings = cmd[j+1]
			} else if s, ok := strings.CutPrefix(cmd[j], "--settings="); ok {
				settings = s
			}
		}
		return l, settings, true
	}
	return proto.Launcher{}, "", false
}
