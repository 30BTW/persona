package node

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// claudeStartAuthOf is how the start gate asks whether a start's launcher and profile are signed in (tests replace
// it: the probe runs whatever Claude Code the machine's login shell finds, so what a test expects would depend on
// whether one is installed there and signed in, #23212).
var claudeStartAuthOf = (*Node).claudeAuthStatusWith

// claudeStartSignInRefusal enforces the pre-start signed-in gate for terminal
// Claude launches. The probe is the same zero-model `claude auth status --json`
// check used by launcher health, resolved with the start's launcher and pinned
// profile. Only an authoritative not-logged-in answer refuses; probe errors,
// old CLI versions, unreadable output and timeouts fail open so an auth probe
// problem cannot block a start that the terminal's own readiness path can
// still handle. The check runs before a tab is opened or the launch command is
// typed, so neither the initial start nor a permission-mode resume consumes the
// first message on a signed-out profile.
func (n *Node) claudeStartSignInRefusal(
	ctx context.Context,
	launcher string,
	execution modelExecution,
) error {
	opts := claudeAuthOpts{}
	if execution.ConfigDir != "" {
		opts.configDir = execution.ConfigDir
	}
	status, err := claudeStartAuthOf(n, ctx, launcher, opts)
	if err != nil || status.State != proto.ClaudeNotLoggedIn {
		return nil
	}

	message := fmt.Sprintf(
		"Claude Code for launcher %q is not signed in on this computer; run `claude auth login` in a terminal using that launcher/profile, then start the agent again. Nothing was started.",
		launcher,
	)
	data := map[string]any{"launcher": launcher, "retryable": false}
	if execution.ConfigDir != "" {
		data["config_dir"] = execution.ConfigDir
	}
	return refusal(proto.CodeClaudeNotLoggedIn, message, data)
}
