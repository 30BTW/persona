package node

import (
	"context"
	"errors"
	"os"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/osproc"
)

// The Codex provider-source resolution lives in node/agentexec/modelswitch;
// the open-shaped TOML configuration tree lives in modelhttp (a core package, where
// the untyped config map is allowed). These package aliases keep the modelhttp
// call sites and white-box tests unchanged.
var (
	codexSourceConfig = modelhttp.CodexConfig
	setSourceOverride = modelhttp.SetCodexOverride
)

// ModelSourceLaunch is the final CLI hop, after shell functions set their environment and provider flags.
// Provider credentials remain in memory/environment; only header-to-environment bindings reach argv.
func ModelSourceLaunch(args []string) error {
	if len(args) == 0 || args[0] != "codex" {
		return errors.New("model-source: expected codex arguments")
	}
	exe, err := agentExecutable("codex")
	if err != nil {
		return err
	}
	env := os.Environ()
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	argv, env := modelswitch.CodexModelSource(args, env, cwd, home)
	if err := guardCodexWritableSymlinks(context.Background(), argv, env, cwd, home); err != nil {
		return err
	}
	exe, env, err = codexstart.StartProgram(exe, true, env)
	if err != nil {
		return err
	}
	return osproc.Exec(exe, argv, env)
}
