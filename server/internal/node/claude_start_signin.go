package node

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
)

// claudeStartAuthOf asks whether a start's launcher/profile is signed in; tests replace it because the probe depends
// on the machine's installed and signed-in Claude Code (#23212).
var claudeStartAuthOf = (*Node).claudeAuthStatusWith

// claudeStartSignInRefusal enforces the pre-start signed-in gate for terminal Claude launches. The fail-open decision
// and refusal wording live in claude.StartSignInRefusal; this shell adapts the Node auth probe and refusal payload.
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
	message, names, refused := claude.StartSignInRefusal(status, err, launcher, execution.launcherGuessed, n.claudeLauncherNames)
	if !refused {
		return nil
	}

	data := map[string]any{"launcher": launcher, "retryable": false}
	if execution.ConfigDir != "" {
		data["config_dir"] = execution.ConfigDir
	}
	if execution.launcherGuessed {
		data["launcher_guessed"], data["launchers"] = true, names
	}
	return refusal(proto.CodeClaudeNotLoggedIn, message, data)
}

// A headless `claude -p` probe answers with first-run setup unfinished, but an interactive start stops on those
// screens; the health check reads hasCompletedOnboarding first and fails with the cause. The pure global-config
// resolution, readiness verdict and hint text live in node/agentexec/claude/coreflow_w9b.go.

// claudeOnboardingReady reports whether first-run setup is finished; known=false means the state cannot be judged and
// the caller runs the real probe instead of failing on a guess.
func (n *Node) claudeOnboardingReady(ctx context.Context) (ready, known bool) {
	path := claude.ResolveOnboardingConfig(ctx, os.Environ(), shellClaudeConfigDir)
	return claude.OnboardingReady(path, n.claudeDirsOwner().ConfigDirs())
}

// shellClaudeConfigDir reads CLAUDE_CONFIG_DIR from the interactive login shell when the default config file is absent.
func shellClaudeConfigDir(ctx context.Context) string {
	pctx, cancel := context.WithTimeout(ctx, claude.OnboardingShellEnvTimeout)
	defer cancel()
	out, err := oneShot(loginShell(pctx, localEnvironmentRead("CLAUDE_CONFIG_DIR", ""))).Output()
	if err != nil {
		return ""
	}
	return claude.LastShellLine(string(out))
}

// onboardingBlockHint turns the interactive start's generic readiness timeout into the unfinished-setup error.
func (n *Node) onboardingBlockHint(ctx context.Context) string {
	ready, known := n.claudeOnboardingReady(ctx)
	return claude.OnboardingBlockHint(ready, known)
}

// claudePolicyPaths are native policy layers whose presence changes what a bounded local integration can establish.
func claudePolicyPaths(profile string) []string {
	return claude.PolicyPaths(profile, claudeLinuxManagedSettings, claudeLinuxManagedSettingsDirs, claudeManagedSettings, claudeManagedSettingsDirs, os.Getenv("ProgramFiles"))
}

// claudeManagedSettingsFiles are the managed-settings.json files an administrator's Claude Code policy may be in
// (Linux and WSL, macOS, Windows: claudePolicyPaths' file-based ones), each with its managed-settings.d beside it.
// A variable for the tests.
var claudeManagedSettingsFiles = func() []string {
	return claude.ManagedSettingsFiles(claudeManagedSettings, os.Getenv("ProgramFiles"))
}

// claudeManagedEnvLayers lists the managed settings documents highest-first (drop-ins then the file); the ordering
// and directory scan core is in the sink, the file list stays the test-overridable seam above.
func claudeManagedEnvLayers() []string {
	return claude.ManagedEnvLayers(claudeManagedSettingsFiles())
}
