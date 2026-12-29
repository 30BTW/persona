package codex

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// AgentName is the agent id Persona records for Codex launchers.
const AgentName = "codex"

// ParseAlias reads one Codex command from an alias's words: exports and leading assignments are kept as argv,
// the model comes from -m/--model or -c model=.... The alias must contain exactly one command; a codex command
// followed by another command (codex; echo done, codex && notify) is rejected.
func ParseAlias(words []string, home string) (proto.Launcher, []string, string, bool) {
	var exported []string
	found := false
	var argv []string
	model := ""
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
		if len(cmd) == 0 {
			continue
		}
		if cmd[0] == "export" {
			for _, w := range cmd[1:] {
				if shellcmd.AssignRe.MatchString(w) {
					exported = append(exported, w)
				}
			}
			continue
		}
		if found {
			return proto.Launcher{}, nil, "", false // more than one command
		}
		env := map[string]string{}
		i := shellcmd.CommandIndex(cmd, env)
		if i < 0 || filepath.Base(cmd[i]) != AgentName {
			return proto.Launcher{}, nil, "", false
		}
		found = true
		argv = append([]string(nil), exported...)
		for _, w := range cmd[:i] {
			if shellcmd.AssignRe.MatchString(w) {
				argv = append(argv, w)
			}
		}
		argv = append(argv, cmd[i:]...)
		for j := i + 1; j < len(cmd); j++ {
			switch {
			case (cmd[j] == "-m" || cmd[j] == "--model") && j+1 < len(cmd):
				model = cmd[j+1]
			case strings.HasPrefix(cmd[j], "--model="):
				model = strings.TrimPrefix(cmd[j], "--model=")
			case (cmd[j] == "-c" || cmd[j] == "--config") && j+1 < len(cmd) && strings.HasPrefix(cmd[j+1], "model="):
				model = strings.Trim(strings.TrimPrefix(cmd[j+1], "model="), `"'`)
			}
		}
	}
	if !found {
		return proto.Launcher{}, nil, "", false
	}
	homeDir := LiteralHome(argv, home)
	l := proto.Launcher{
		Model: model, Agent: AgentName, Source: "zshrc",
		PromptOptional: true, RunHere: true,
	}
	return l, argv, homeDir, true
}

// LiteralHome reads the literal CODEX_HOME assignment among argv.
func LiteralHome(argv []string, home string) string {
	for _, kv := range argv {
		if v, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok {
			return shellcmd.LiteralPath(v, home)
		}
	}
	return ""
}
