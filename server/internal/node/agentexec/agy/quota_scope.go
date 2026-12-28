package agy

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
)

// RuntimeID is the built-in Antigravity runtime id.
const RuntimeID = "agy"

// AgentName is the native launcher name the built-in runtime answers for.
const AgentName = "agy"

// StampResolver reads the effective sign-in stamp for a token file path. The node supplies its
// GOOS/keychain composition seam; the name and explicit-key rules stay here.
type StampResolver func(tokenPath string) string

// explicitAPIKey reports whether the node process selected the built-in agy through an explicit
// API key rather than its native sign-in.
func explicitAPIKey() bool {
	return os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("GOOGLE_API_KEY") != ""
}

// IsBuiltinRuntimeLauncher reports the native agy launcher row of the built-in runtime. A different
// name or a remote/external runtime is not the built-in.
func IsBuiltinRuntimeLauncher(runtime, launcher string) bool {
	return runtime == RuntimeID && launcher == AgentName
}

// RuntimeQuotaScope answers the quota scope for one runtime launcher. The generic runtime scope is
// the fallback for every runtime; the native same-name built-in launcher without an explicit API key
// folds the active OAuth account stamp so switching accounts invalidates stale hub health records.
func RuntimeQuotaScope(runtime, launcher, dataRoot string, resolve StampResolver) string {
	base := proto.RuntimeQuotaScope(runtime, launcher)
	if !IsBuiltinRuntimeLauncher(runtime, launcher) || dataRoot == "" || explicitAPIKey() || resolve == nil {
		return base
	}
	stamp := resolve(filepath.Join(dataRoot, LegacyTokenFile))
	if stamp == "" || stamp == "none" {
		return base
	}
	return proto.RuntimeAccountQuotaScope(runtime, launcher, stamp)
}

// StampRuntimeLauncherScopes fills the account-qualified scope on native built-in agy rows. Other
// launchers keep whatever scope their own source set.
func StampRuntimeLauncherScopes(list []proto.Launcher, dataRoot string, resolve StampResolver) {
	for i := range list {
		if IsBuiltinRuntimeLauncher(list[i].Source, list[i].Name) {
			list[i].QuotaScope = RuntimeQuotaScope(list[i].Source, list[i].Name, dataRoot, resolve)
		}
	}
}
