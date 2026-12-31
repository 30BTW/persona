// Wave 12-2 config-dir pure helpers: transcript entrypoint detection, newest
// copy comparison, profile scope comparison, shell command construction and
// managed-profile OAuth/API-key classification. The root node keeps the
// filesystem and root-helper callbacks; this package holds the node-free
// decisions behind narrow function ports.
package assistant

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// EntrypointReader reads the first entrypoint marker from a transcript reader.
type EntrypointReader func(r io.Reader, reach int64) string

// StartedOnAgentSDK reports whether the first entrypoint on the transcript at
// path is the Agent SDK's.
func StartedOnAgentSDK(path string, readEntrypoint EntrypointReader, reach int64) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return readEntrypoint(f, reach) == "sdk-ts"
}

// HoldsNewestCopy reports whether copy exists and is no older than newest: the
// same file reached through a symlink, or an equally recent copy.
func HoldsNewestCopy(copy, newest string) bool {
	c, err := os.Stat(copy)
	if err != nil {
		return false
	}
	m, err := os.Stat(newest)
	return err != nil || !m.ModTime().After(c.ModTime())
}

// SameAssistantProfile compares two profile names with the node's scope-aware
// path equality.
func SameAssistantProfile(a, b string, sameScope func(string, string) bool) bool {
	if a == "default" || b == "default" {
		return a == b
	}
	return sameScope(a, b)
}

// CommandInProfile wraps cmd so it runs in Claude profile dir ("" for
// "default"), using the node's shell quote and environment helpers.
func CommandInProfile(cmd, dir string, q func(string) string,
	envSet func(name, value, command string) string, envUnset func(name, command string) string) string {
	if runtime.GOOS == "windows" {
		if dir == "" {
			return envUnset("CLAUDE_CONFIG_DIR", cmd)
		}
		return envSet("CLAUDE_CONFIG_DIR", dir, cmd)
	}
	if dir == "" {
		// "default": unset after the shell's rc files, not an empty value (claudeProcessEnv)
		return "unset CLAUDE_CONFIG_DIR; " + cmd
	}
	return "CLAUDE_CONFIG_DIR=" + q(dir) + " " + cmd
}

// ProfileHasOAuthLogin reports whether Claude profile dir holds OAuth sign-in
// state that must stay isolated to its owning launcher.
func ProfileHasOAuthLogin(profile string, fileExists func(string) bool) bool {
	if profile == "" {
		return false
	}
	for _, name := range []string{".credentials.json", ".claude-custom-oauth.json"} {
		if fileExists(filepath.Join(profile, name)) {
			return true
		}
	}
	raw, err := os.ReadFile(filepath.Join(profile, ".claude.json"))
	if err != nil {
		return false
	}
	var cfg map[string]json.RawMessage
	if json.Unmarshal(raw, &cfg) != nil {
		return false
	}
	acct, ok := cfg["oauthAccount"]
	return ok && string(acct) != "null"
}

// ProviderEnv builds the provider environment for a managed launcher.
type ProviderEnv func(l proto.ManagedLauncher, model, effort string, mainConversation bool) map[string]string

// IsManagedAPIKeyClaude reports whether l is a managed Claude Messages gateway
// launcher whose credentials come exclusively from providerEnv without pinning
// a custom config/OAuth dir.
func IsManagedAPIKeyClaude(l proto.ManagedLauncher, providerEnv ProviderEnv) bool {
	if l.Local || l.AgentType() != "claude" || !l.MessagesBase() {
		return false
	}
	env := providerEnv(l, "", "", true)
	if env["ANTHROPIC_API_KEY"] == "" && env["ANTHROPIC_AUTH_TOKEN"] == "" {
		return false
	}
	if _, hasDir := env["CLAUDE_CONFIG_DIR"]; hasDir {
		return false
	}
	if strings.TrimSpace(env["CLAUDE_CODE_CUSTOM_OAUTH_URL"]) != "" {
		return false
	}
	return true
}
