package modelswitch

import "github.com/nwverse/persona/server/internal/proto"

// LegacyManagedConfigDiffers: for a pre-upgrade process, the node can verify only values which the launcher controls. Inherited proxy bypasses
// and variables removed from the provider's arbitrary Env have no reliable provenance in an old process. A local
// launcher has nothing here to compare with: its script exports its own gateway and sign-in. proxyVars are the
// proxy variables the node knows.
func LegacyManagedConfigDiffers(env map[string]string, l proto.ManagedLauncher, proxyVars []string) bool {
	if l.Local {
		return false
	}
	want := providerEnv(l, "", "", false)
	for _, key := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS"} {
		if env[key] != want[key] {
			return true
		}
	}
	for _, key := range proxyVars {
		if value, set := want[key]; set && env[key] != value {
			return true
		}
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if value, set := want[key]; set && env[key] != value {
			if !mergesNoProxy(l) || mergeNoProxy(env[key], value) != mergeNoProxy(env[key], "") {
				return true
			}
		}
	}
	for _, kv := range launcherEnvVars(l.Env) {
		wantVal, wantSet := want[kv[0]]
		got, ok := env[kv[0]]
		if wantSet != ok || (wantSet && got != wantVal) {
			return true
		}
	}
	return false
}
