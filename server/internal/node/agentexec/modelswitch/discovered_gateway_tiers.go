// Filtering unconfigured built-in Claude Code tier fallback rows for discovered
// custom-gateway launchers.
//
// When a user defines a shell or PATH wrapper Claude launcher targeting a
// non-Anthropic gateway (ANTHROPIC_BASE_URL != api.anthropic.com) and explicitly
// pins its model(s) via ANTHROPIC_MODEL and/or ANTHROPIC_DEFAULT_*_MODEL,
// Claude Code's headless initialize catalog still includes every built-in tier
// alias (opus, sonnet, haiku, fable, and any future built-in tier). Any tier
// whose ANTHROPIC_DEFAULT_<TIER>_MODEL variable was not set falls back to
// Claude Code's built-in claude-* default ID, which the custom gateway does not
// serve. Managed launchers avoid this because providerEnv fills every unset
// tier with the primary model; discovered launchers run verbatim and need those
// unconfigured fallback rows pruned before the catalog reaches pickers or
// node-side fallback recovery.

package modelswitch

import (
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResolveDiscoveredClaudeEnv merges a probed launcher's inherited shell
// environment (minus unset variables), launcher exports, profile settings.json
// env, and optional explicit --settings env. It returns (nil, false) when the
// inherited shell environment is unknown, CLAUDE_CONFIG_DIR cannot be resolved,
// or a settings file fails to read.
func ResolveDiscoveredClaudeEnv(
	shell, probeEnv map[string]string,
	unset []string,
	home, ownSettings string,
	absDir func(value, home string) (string, bool),
	readEnv func(path string) (map[string]string, error),
) (map[string]string, bool) {
	if shell == nil || readEnv == nil {
		return nil, false
	}
	env := maps.Clone(shell)
	for _, key := range unset {
		delete(env, key)
	}
	maps.Copy(env, probeEnv)
	var dir string
	if value := env["CLAUDE_CONFIG_DIR"]; value != "" {
		if absDir == nil {
			return nil, false
		}
		var known bool
		dir, known = absDir(value, home)
		if !known {
			return nil, false
		}
	} else {
		if strings.TrimSpace(home) == "" {
			return nil, false
		}
		var known bool
		if absDir != nil {
			dir, known = absDir(filepath.Join(home, ".claude"), home)
		} else {
			dir, known = AbsConfigDir(filepath.Join(home, ".claude"), home)
		}
		if !known {
			return nil, false
		}
	}
	userEnv, err := readEnv(filepath.Join(dir, "settings.json"))
	if err != nil && !os.IsNotExist(err) {
		return nil, false
	}
	maps.Copy(env, userEnv)
	if ownSettings != "" {
		ownEnv, err := readEnv(ownSettings)
		if err != nil {
			return nil, false
		}
		maps.Copy(env, ownEnv)
	}
	return env, true
}

// ResolveAndFilterDiscoveredGatewayTiers builds the discovered launcher's
// effective environment (returning models unchanged if the environment cannot
// be determined) and filters unconfigured built-in Claude tier fallback rows.
func ResolveAndFilterDiscoveredGatewayTiers(
	shell, probeEnv map[string]string,
	unset []string,
	home, ownSettings string,
	absDir func(value, home string) (string, bool),
	readEnv func(path string) (map[string]string, error),
	models []proto.AgentModel,
) []proto.AgentModel {
	env, known := ResolveDiscoveredClaudeEnv(shell, probeEnv, unset, home, ownSettings, absDir, readEnv)
	if !known {
		return models
	}
	return filterDiscoveredGatewayTiers(env, models)
}

// PickOwnSettings returns the explicit --settings path from probeArgs if set,
// otherwise the discovered own settings path.
func PickOwnSettings(probeArgs []string, discoveredOwn string) string {
	var arg string
	for i := 0; i < len(probeArgs); i++ {
		if probeArgs[i] == "--" {
			break
		}
		if probeArgs[i] == "--settings" && i+1 < len(probeArgs) && probeArgs[i+1] != "--" {
			i++
			arg = probeArgs[i]
		} else if v, ok := strings.CutPrefix(probeArgs[i], "--settings="); ok {
			arg = v
		}
	}
	return cmp.Or(arg, discoveredOwn)
}

// filterDiscoveredGatewayTiers removes unconfigured built-in Claude Code tier
// alias rows that fell back to an undeclared claude-* default model ID on a
// discovered custom-gateway launcher.
//
// The filter is a no-op unless all of the following hold:
//  1. Effective ANTHROPIC_BASE_URL is a non-Anthropic endpoint.
//  2. The launcher's effective environment explicitly sets at least one model
//     configuration variable (ANTHROPIC_MODEL or ANTHROPIC_DEFAULT_*_MODEL).
//
// When active, a row is dropped only if all of the following hold:
//  1. It is not the Default row and not a user-typed Custom row.
//  2. It behaves as a built-in Claude Code tier alias row: its ID (without
//     "[1m]") is a simple ASCII tier word (not "default"/"inherit"), it resolves
//     to a different concrete model ID (m.Resolved != "" && m.Resolved != m.ID),
//     and that resolved ID looks like a built-in Claude model ID (claudeKnows).
//  3. The corresponding tier override variable (ANTHROPIC_DEFAULT_<TIER>_MODEL,
//     or ANTHROPIC_DEFAULT_OPUS_MODEL for "best"/"opusplan", or
//     ANTHROPIC_SMALL_FAST_MODEL for "haiku") is not explicitly set in env.
//  4. The resolved model ID is not declared in any model environment variable
//     configured on the launcher (ANTHROPIC_MODEL, ANTHROPIC_DEFAULT_*_MODEL,
//     ANTHROPIC_SMALL_FAST_MODEL, CLAUDE_CODE_SUBAGENT_MODEL,
//     ANTHROPIC_CUSTOM_MODEL_OPTION) and is not offered as a concrete non-alias
//     model row in models (e.g. returned by the gateway's own /v1/models list).
//
// The input slice is never mutated.
func filterDiscoveredGatewayTiers(env map[string]string, models []proto.AgentModel) []proto.AgentModel {
	if len(models) == 0 || len(env) == 0 {
		return models
	}
	if anthropicEndpoint(env["ANTHROPIC_BASE_URL"]) {
		return models
	}
	declaredModels := configuredGatewayModels(env)
	if len(declaredModels) == 0 {
		return models
	}
	offeredConcrete := concreteGatewayModelIDs(models)

	var out []proto.AgentModel
	for i, m := range models {
		if shouldDropUnconfiguredGatewayTier(m, env, declaredModels, offeredConcrete) {
			if out == nil {
				out = slices.Clone(models[:i])
			}
			continue
		}
		if out != nil {
			out = append(out, m)
		}
	}
	if out == nil {
		return models
	}
	return out
}

// configuredGatewayModels collects the normalized model IDs explicitly declared
// by a discovered launcher's effective environment (ANTHROPIC_MODEL,
// ANTHROPIC_DEFAULT_*_MODEL, ANTHROPIC_SMALL_FAST_MODEL,
// CLAUDE_CODE_SUBAGENT_MODEL, ANTHROPIC_CUSTOM_MODEL_OPTION). It returns nil
// unless ANTHROPIC_MODEL or at least one ANTHROPIC_DEFAULT_*_MODEL is set, so
// a passthrough Anthropic relay that only sets ANTHROPIC_BASE_URL is never
// filtered.
func configuredGatewayModels(env map[string]string) map[string]bool {
	hasPrimaryOrTier := false
	declared := map[string]bool{}
	record := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if id := normalizedGatewayModelID(v); id != "" {
			declared[id] = true
		}
	}
	for k, v := range env {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		switch {
		case k == "ANTHROPIC_MODEL":
			hasPrimaryOrTier = true
			record(trimmed)
		case isAnthropicDefaultTierEnv(k):
			hasPrimaryOrTier = true
			record(trimmed)
		case k == "ANTHROPIC_SMALL_FAST_MODEL" || k == "CLAUDE_CODE_SUBAGENT_MODEL" || k == "ANTHROPIC_CUSTOM_MODEL_OPTION":
			record(trimmed)
		}
	}
	if !hasPrimaryOrTier {
		return nil
	}
	return declared
}

// isAnthropicDefaultTierEnv reports whether k has the shape
// ANTHROPIC_DEFAULT_<TIER>_MODEL (including future built-in Claude Code tiers).
func isAnthropicDefaultTierEnv(k string) bool {
	mid, ok := strings.CutPrefix(k, "ANTHROPIC_DEFAULT_")
	if !ok {
		return false
	}
	tier, ok := strings.CutSuffix(mid, "_MODEL")
	if !ok || tier == "" {
		return false
	}
	for i := 0; i < len(tier); i++ {
		c := tier[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

// concreteGatewayModelIDs collects the normalized IDs of non-alias rows in
// models (rows that stand for themselves rather than resolving a tier alias to
// another ID, such as entries returned by the gateway's /v1/models endpoint).
func concreteGatewayModelIDs(models []proto.AgentModel) map[string]bool {
	offered := map[string]bool{}
	for _, m := range models {
		if m.Default || m.Custom || m.ID == "" {
			continue
		}
		if m.Resolved != "" && !strings.EqualFold(m.Resolved, m.ID) {
			continue
		}
		if id := normalizedGatewayModelID(m.ID); id != "" {
			offered[id] = true
		}
	}
	return offered
}

func shouldDropUnconfiguredGatewayTier(m proto.AgentModel, env map[string]string, declaredModels, offeredConcrete map[string]bool) bool {
	if m.Default || m.Custom || m.ID == "" || m.Resolved == "" {
		return false
	}
	if strings.EqualFold(m.Resolved, m.ID) {
		return false
	}
	alias, ok := claudeTierAliasBase(m.ID)
	if !ok {
		return false
	}
	if tierExplicitlyConfigured(alias, env) {
		return false
	}
	resolved := strings.TrimSpace(m.Resolved)
	if !isBuiltinClaudeDefaultID(resolved) {
		return false
	}
	normResolved := normalizedGatewayModelID(resolved)
	if declaredModels[normResolved] || offeredConcrete[normResolved] {
		return false
	}
	return true
}

// claudeTierAliasBase returns the lowercase base name of a Claude Code tier
// alias row ID (stripping any "[1m]" window suffix). It accepts both currently
// known tier aliases and simple lowercase alphabetic future built-in tier names
// (e.g. a hypothetical 5th Claude Code tier), while excluding "default",
// "inherit", and concrete model IDs containing separators or digits.
func claudeTierAliasBase(id string) (string, bool) {
	base := strings.ToLower(strings.TrimSpace(proto.TrimModelWindow(id)))
	if base == "" || base == "default" || base == "inherit" {
		return "", false
	}
	for i := 0; i < len(base); i++ {
		if base[i] < 'a' || base[i] > 'z' {
			return "", false
		}
	}
	return base, true
}

// tierExplicitlyConfigured reports whether the launcher's effective environment
// explicitly sets the tier override variable(s) that control alias.
func tierExplicitlyConfigured(alias string, env map[string]string) bool {
	if envKey, known := tierAliasVars[alias]; known {
		if strings.TrimSpace(env[envKey]) != "" {
			return true
		}
	}
	if alias == "opusplan" {
		return strings.TrimSpace(env["ANTHROPIC_DEFAULT_OPUS_MODEL"]) != "" &&
			strings.TrimSpace(env["ANTHROPIC_DEFAULT_SONNET_MODEL"]) != ""
	}
	if alias == "haiku" && strings.TrimSpace(env["ANTHROPIC_SMALL_FAST_MODEL"]) != "" {
		return true
	}
	// Generic check for any future built-in Claude Code tier alias:
	// e.g. tier "nova" -> ANTHROPIC_DEFAULT_NOVA_MODEL.
	genericKey := "ANTHROPIC_DEFAULT_" + strings.ToUpper(alias) + "_MODEL"
	return strings.TrimSpace(env[genericKey]) != ""
}

// isBuiltinClaudeDefaultID reports whether resolved looks like a built-in
// Anthropic Claude model ID that Claude Code falls back to when a tier env var
// is unset (e.g. "claude-fable-5-2", "claude-opus-5-5[1m]",
// "claude-sonnet-4-6-20260101").
func isBuiltinClaudeDefaultID(resolved string) bool {
	base := strings.ToLower(strings.TrimSpace(proto.TrimModelWindow(resolved)))
	if !strings.HasPrefix(base, "claude-") {
		return false
	}
	if claudeKnows(base) {
		return true
	}
	// Accept future built-in Claude family IDs of the form "claude-<family>-<digit>..."
	// without matching unrelated non-versioned names like "claude-compat-router".
	rest := strings.TrimPrefix(base, "claude-")
	family, ver, ok := strings.Cut(rest, "-")
	if !ok || family == "" || ver == "" {
		return false
	}
	for i := 0; i < len(family); i++ {
		if family[i] < 'a' || family[i] > 'z' {
			return false
		}
	}
	return ver[0] >= '0' && ver[0] <= '9'
}

func normalizedGatewayModelID(id string) string {
	return strings.ToLower(strings.TrimSpace(proto.TrimModelWindow(id)))
}
