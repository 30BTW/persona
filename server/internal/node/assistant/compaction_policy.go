// Wave 12-2 compaction-policy core: the node-free window/capacity math,
// settings and environment-layer reading, and the launcher endpoint decision.
// The node root keeps the assistantCompaction shell, the readLauncherSettings
// JSON boundary and the Node adapters; this package never imports the node
// root.
package assistant

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// IdleThreshold is Persona's idle /compact threshold before the agent reports
// its model's window.
func IdleThreshold(window int) int { return assistant.IdleThreshold(window) }

// SmallerCapacity returns the conservative (smaller) of two capacity limits.
func SmallerCapacity(a, b int) int { return assistant.SmallerCapacity(a, b) }

// ContextLimit parses a context-window value as Claude Code or a provider env
// string writes it.
func ContextLimit(s string) int { return assistant.ContextLimit(s) }

// ProviderCapacity is the context window a managed launcher's selected model
// holds, with the launcher's explicit MaxContext taking part in the rule.
func ProviderCapacity(l proto.ManagedLauncher, model string) int {
	return assistant.ProviderCapacity(l, model)
}

// ReportedWindow is the context window the conversation's model reports, with
// the richest-reading entry as the fallback.
func ReportedWindow(usage map[string]assistant.ModelUsage, model string) int {
	return assistant.ReportedWindow(usage, model)
}

// CanCapMainCompactWindow reports whether a start on launcher may apply
// assistant.main_compact_window.
func CanCapMainCompactWindow(managed bool, launcher, agent string, agentErr error) bool {
	return assistant.CanCapMainCompactWindow(managed, launcher, agent, agentErr)
}

// SettingsCompaction reads the auto-compact window and context window a Claude
// settings file's env declares. The node root supplies the typed env reader
// that owns the JSON map boundary.
func SettingsCompaction(arg, cwd, home string, read assistant.SettingsEnvReader) (window, capacity int) {
	return assistant.SettingsCompaction(arg, cwd, home, read)
}

// EnvValueString stringifies one decoded settings-env value, keeping the
// historical truncating coercion for numeric values.
func EnvValueString(v any) string {
	switch n := v.(type) {
	case float64:
		return strconv.Itoa(max(int(n), 0))
	default:
		return fmt.Sprint(v)
	}
}

// FollowWindow applies the window the agent reports for the conversation's
// model to the idle threshold. It returns the new threshold and whether it
// changed. The caller owns the process lock and the compactIdleAt write.
func FollowWindow(declaredWindow, compactIdleAt, reported int) (newIdle int, changed bool) {
	window := SmallerCapacity(declaredWindow, reported)
	if window <= 0 {
		return compactIdleAt, false
	}
	idle := IdleThreshold(window)
	if idle == compactIdleAt {
		return compactIdleAt, false
	}
	return idle, true
}

// ProbeEnv is the subset of the node Probe the environment-layer decision
// reads. It has no exported fields: the node adapter constructs it and the
// core reads it through accessors.
type ProbeEnv struct {
	args  []string
	env   map[string]string
	shell map[string]string
	unset []string
}

// NewProbeEnv builds a probe environment projection.
func NewProbeEnv(args []string, env, shell map[string]string, unset []string) ProbeEnv {
	return ProbeEnv{args: args, env: env, shell: shell, unset: unset}
}

func (p ProbeEnv) Args() []string           { return p.args }
func (p ProbeEnv) Env() map[string]string   { return p.env }
func (p ProbeEnv) Shell() map[string]string { return p.shell }
func (p ProbeEnv) Unset() []string          { return p.unset }

// SettingsEnvReader reads a settings file's stringified env object. The node
// root implements it on top of readLauncherSettings; no untyped map crosses
// this package's boundary.
type SettingsEnvReader = assistant.SettingsEnvReader

// ManagedEnvLayers returns the administrator's managed settings file paths,
// read above every other layer.
type ManagedEnvLayers func() []string

// ClaudeEnvLayers reads the settings env layers in precedence order: managed
// settings first, then the launcher's --settings, the project local and shared
// settings, the user config-directory settings, and finally the launcher's
// own exported environment. The shell environment is the last fallback unless
// the launcher unset a variable.
func ClaudeEnvLayers(p ProbeEnv, own, configDir, cwd, home string, read SettingsEnvReader, managedLayers ManagedEnvLayers) ([]map[string]string, map[string]string) {
	readLayer := func(arg string) map[string]string {
		if arg == "" {
			return nil
		}
		m, err := read(arg, cwd, home)
		if err != nil {
			return nil
		}
		return m
	}
	var layers []map[string]string
	for _, f := range managedLayers() {
		layers = append(layers, readLayer(f))
	}
	layers = append(layers, readLayer(own), readLayer(filepath.Join(cwd, ".claude", "settings.local.json")),
		readLayer(filepath.Join(cwd, ".claude", "settings.json")), readLayer(filepath.Join(configDir, "settings.json")), p.env)
	shell := map[string]string{}
	if p.shell == nil {
		for _, kv := range os.Environ() {
			if k, v, ok := strings.Cut(kv, "="); ok {
				shell[k] = v
			}
		}
	} else {
		for k, v := range p.shell {
			if !slices.Contains(p.unset, k) {
				shell[k] = v
			}
		}
	}
	return layers, shell
}

// ClaudeEndpoint is where a Claude launcher's requests go (an
// ANTHROPIC_BASE_URL, "" for Anthropic's own API) and whether the launcher
// sets ENABLE_TOOL_SEARCH itself, read with the same precedence as
// ClaudeEnvLayers.
func ClaudeEndpoint(p ProbeEnv, own, configDir, cwd, home, toolSearchEnv string, read SettingsEnvReader, managedLayers ManagedEnvLayers) (endpoint string, ownToolSearch bool) {
	layers, shell := ClaudeEnvLayers(p, own, configDir, cwd, home, read, managedLayers)
	base, set := "", false
	for _, layer := range layers {
		if v, ok := layer["ANTHROPIC_BASE_URL"]; ok && !set {
			base, set = v, true
		}
		if _, ok := layer[toolSearchEnv]; ok {
			ownToolSearch = true
		}
	}
	if !set {
		base = shell["ANTHROPIC_BASE_URL"]
	}
	if v, ok := shell[toolSearchEnv]; ok && p.shell != nil && os.Getenv(toolSearchEnv) != v {
		ownToolSearch = true
	}
	return base, ownToolSearch
}

// ClaudeEffectiveEnv reads key using the same precedence as ClaudeEndpoint.
// It returns "" when unset.
func ClaudeEffectiveEnv(p ProbeEnv, own, configDir, cwd, home, toolSearchEnv, key string, read SettingsEnvReader, managedLayers ManagedEnvLayers) string {
	layers, shell := ClaudeEnvLayers(p, own, configDir, cwd, home, read, managedLayers)
	for _, layer := range layers {
		if v, ok := layer[key]; ok {
			return v
		}
	}
	return shell[key]
}
