package node

import (
	"mvdan.cc/sh/v3/syntax"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// forwardedClaudeWrapper reads a thin exec wrapper and one helper targeting Claude.
func forwardedClaudeWrapper(path, head, home string) (wrapper, bool) {
	w, ok := forwardedWrapper(path, head, home)
	if !ok || w.agent != "" && w.agent != "claude" {
		return wrapper{}, false
	}
	return w, true
}

// forwardedWrapper reads a thin exec wrapper and one helper with fixed arguments for Claude
// or Codex. The helper and its setup commands are never run.
func forwardedWrapper(path, head, home string) (wrapper, bool) {
	agent, program, helperPath, settings, env, args, envUnknown, _, ok := codexwrapper.ParseForwardedWrapper(
		path, head, home, scriptHead, settingsArg, scriptMaxSize, scriptHeadSize,
	)
	if !ok {
		return wrapper{}, false
	}
	return wrapper{
		agent:      agent,
		program:    program,
		helperPath: helperPath,
		settings:   settings,
		env:        env,
		args:       args,
		envUnknown: envUnknown,
	}, true
}

func launcherQuotedParam(word *syntax.Word) string {
	return shellcmd.LauncherQuotedParam(word)
}
