package assistant

import (
	"cmp"
	"strings"
)

// AgyWarmUpstream is the Cloud Code address an Antigravity worker with env sends to, and whether its cache can be kept
// warm: only an account signed in with OAuth gets a proxy, never an API key's. authMode is its account's.
func AgyWarmUpstream(authMode string, env map[string]string) (string, bool) {
	provider := env["PERSONA_AGY_MODEL_PROVIDER"]
	if authMode != "oauth" || strings.TrimSpace(env["GEMINI_API_KEY"]) != "" ||
		strings.EqualFold(provider, "gemini") || strings.EqualFold(provider, "openai") {
		return "", false
	}
	return cmp.Or(strings.TrimSpace(env["CLOUD_CODE_URL"]), "https://cloudcode-pa.googleapis.com"), true
}
