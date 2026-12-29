package modelswitch

import (
	"slices"
	"strings"
)

// WithProviderToolSearch is clear (what a launcher drops from the shell) with
// ENABLE_TOOL_SEARCH added when env, the provider's environment as the node
// gave it, sets it (#10365): the shell's value, the assistant's process's
// included, would otherwise come first in the agent's environment.
func WithProviderToolSearch(clear, env []string) []string {
	if !slices.Contains(envNames(env), toolSearchEnv) || slices.Contains(clear, toolSearchEnv) {
		return clear
	}
	return append(slices.Clone(clear), toolSearchEnv)
}

// GatewayModelArgsFor rewrites a Claude argv before the first "--" for a
// provider behind a gateway: each --model naming a tier alias is replaced by
// the model env gives that tier, or left out with its value when env gives
// none, which warn says (#10365). disableSuffix keeps the gateway's [1m] suffix
// handling as the launcher resolved it.
func GatewayModelArgsFor(args, env []string, disableSuffix bool, warn func(string)) []string {
	if anthropicEndpoint(envValue(env, "ANTHROPIC_BASE_URL")) {
		return args
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a, m, pair := args[i], "", false
		switch {
		case a == "--":
			return append(out, args[i:]...)
		case (a == "--model" || a == "-m") && i+1 < len(args):
			m, pair = args[i+1], true
		case strings.HasPrefix(a, "--model="):
			m = strings.TrimPrefix(a, "--model=")
		default:
			out = append(out, a)
			continue
		}
		if pair {
			i++
		}
		r := m
		if isTierAliasLocal(m) {
			r = resolveTierFor(planTier(m), func(k string) string { return envValue(env, k) }, disableSuffix)
		}
		switch {
		case isTierAliasLocal(r):
			warn("--model " + m + " is a Claude Code tier the provider names no model for: it runs the provider's default model")
		case pair:
			out = append(out, a, r)
		default:
			out = append(out, "--model="+r)
		}
	}
	return out
}
