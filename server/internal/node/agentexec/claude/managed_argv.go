package claude

import "github.com/nwverse/persona/server/internal/node/agentexec"

// ManagedArgv assembles a managed Claude launcher's argv directly: the
// caller's arguments follow the response arguments, the response model is
// offered when neither names one, and the provider effort is inserted at the
// caller start.
func ManagedArgv(args, respArgs []string, respModel, effort string) []string {
	launchArgs, _, _, _, _ := agentexec.PrepareManagedLaunchArgs("claude", args, respArgs, respModel, agentexec.WithoutModelArgs)
	return EffortArgs(append(launchArgs, args...), len(launchArgs), effort)
}
