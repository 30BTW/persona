package node

import (
	"context"
	"io"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
)

// Login/status rendering for managed profiles. The token inspection, OAuth URL
// validation and line-filtering writer live in node/agentexec/agy/profile; the node
// root supplies the platform CLI finder through the leaf's injected port.

const agyProfileToken = profile.TokenFile

func readAgyProfileSignIn(home, id string) (string, bool, error) {
	return profile.ReadSignIn(home, id)
}

func agyProfileBinding(identity string, signedIn bool) string {
	return profile.Binding(identity, signedIn)
}

// LoginAgyProfile invokes the installed CLI's OAuth login in the profile HOME.
func LoginAgyProfile(ctx context.Context, home, id string, noBrowser bool, in io.Reader, out io.Writer) error {
	return profile.LoginWith(ctx, home, id, noBrowser, in, out, findAgyExecutable)
}

// Profile home/data layout and environment construction. The pure path,
// symlink and environment rules live in node/agentexec/agy/profile; the node root
// keeps the isolation-mode variant that depends on the node's agygeminidir.

func agyProfileHome(home, id string) string { return profile.HomeDir(home, id) }

func agyProfileData(home string) string { return profile.DataDir(home) }

func enabledAgyProfileEnv(home, id string) (map[string]string, error) {
	return profile.EnabledEnv(home, id)
}

func agyProfileEnv(home, id string) map[string]string { return profile.Env(home, id) }

func agyProfileProcessEnv(base []string, env map[string]string) []string {
	return profile.ProcessEnv(base, env)
}

func agyProfileRunEnv(base []string, home, id string) []string {
	return profile.RunEnv(base, home, id)
}

// agyProfileIsolatedEnv is an account's environment for a model.run in iso: its file sign-in in iso's data directory,
// HOME replaced only when agy does not take the folder flag.
func agyProfileIsolatedEnv(base []string, iso agygeminidir.Isolation, id string) []string {
	if !iso.ByFlag() {
		return agyProfileRunEnv(base, iso.Home(), id)
	}
	env := agyProfileEnv("", id)
	delete(env, "HOME")
	delete(env, "USERPROFILE")
	env["ANTIGRAVITY_CLI_CONFIG_DIR"], env["AGY_CLI_DISABLE_AUTO_UPDATE"] = iso.DataDir(), "true"
	return agyProfileProcessEnv(base, env)
}
