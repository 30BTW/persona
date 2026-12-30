package nodekit

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Log and settings masking for node output. The value scrubber used by secret fills lives in
// internal/secretref/scrub; this file keeps the form-based redaction of free text and settings.

var secretValue = lazyre.New(`(?i)((?:key|token|secret|password|passwd|auth)[A-Za-z0-9_]*\s*=\s*)("[^"]*"|'[^']*'|\S+)`)

// tokenLike: a literal that looks like a key wherever it sits (an argument to _claude_proxy, "Bearer …"): a known
// prefix, or a long run of letters and digits with no path or URL in it.
var tokenLike = lazyre.New(`Bearer\s+[^\s"']+|\b(?:sk|vk|at|ak|pk|rk|plat|trxp_ak|ghp|gho|xox[bp])[-_][A-Za-z0-9._+/=-]{8,}|[A-Za-z0-9_+=-]{28,}`)

func RedactSecrets(s string) string {
	s = tokenLike.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(m, "Bearer") {
			return "Bearer •••"
		}
		hasDigit, hasLetter := strings.ContainsAny(m, "0123456789"), strings.ContainsAny(strings.ToLower(m), "abcdefghijklmnopqrstuvwxyz")
		if len(m) >= 28 && !(hasDigit && hasLetter) {
			return m // a long word, not a key
		}
		if len(m) >= 28 && strings.Count(m, "_") > 3 && !strings.ContainsAny(m, "0123456789") {
			return m
		}
		return "•••"
	})
	s = secretValue.ReplaceAllStringFunc(s, func(m string) string {
		sub := secretValue.FindStringSubmatch(m)
		v := sub[2]
		// A value read from a file or another variable shows where it comes from, not a secret.
		if strings.Contains(v, "$") || strings.Contains(v, "<") {
			return m
		}
		return sub[1] + "•••"
	})
	return maskNamed(s)
}

// maskNamed masks a value a name marks as secret in JSON ("ANTHROPIC_AUTH_TOKEN": "…", an inline --settings) and in
// a header ("x-api-key: …"), and a URL's user and password (a proxy's).
func maskNamed(s string) string {
	s = secretJSON.ReplaceAllString(s, `$1$2"•••$2"`)
	s = secretHeader.ReplaceAllString(s, "$1•••")
	return urlUser.ReplaceAllString(s, "$1•••@")
}

// MaskSecrets is RedactSecrets without its guess by length: for values a page shows as they are (a launcher's
// arguments and settings, where a long model id is no key). A key by its form (a known prefix, after Bearer) or by its
// name (KEY=…, JSON, a header) is masked.
func MaskSecrets(s string) string {
	s = knownToken.ReplaceAllStringFunc(s, func(m string) string {
		sub := knownToken.FindStringSubmatch(m)
		if strings.HasPrefix(sub[2], "Bearer") {
			return sub[1] + "Bearer •••"
		}
		return sub[1] + "•••"
	})
	s = secretValue.ReplaceAllStringFunc(s, func(m string) string {
		sub := secretValue.FindStringSubmatch(m)
		if strings.Contains(sub[2], "$") || strings.Contains(sub[2], "<") {
			return m
		}
		return sub[1] + "•••"
	})
	return maskNamed(s)
}

// knownToken: Bearer and a known key prefix, not inside a path or a name (settings.ak-prod.json, ~/work/sk-tools).
var knownToken = lazyre.New(`(^|[^A-Za-z0-9./_-])(Bearer\s+[^\s"']+|(?:sk|vk|at|ak|pk|rk|plat|trxp_ak|ghp|gho|xox[bp])[-_][A-Za-z0-9._+/=-]{8,})`)

var urlUser = lazyre.New(`(://)[^/@\s]+@`)

var secretJSON = lazyre.New(`(?i)(\\?"[A-Za-z0-9_-]*(?:key|token|secret|password|passwd|auth)[A-Za-z0-9_-]*\\?"\s*:\s*)(\\?)"[^"\\]*\\?"`)

var secretHeader = lazyre.New(`(?i)\b((?:x-)?[a-z0-9-]*(?:api-key|token|secret|password|authorization|auth)\s*:[ \t]*)([^\s"',;\\]+)`)
