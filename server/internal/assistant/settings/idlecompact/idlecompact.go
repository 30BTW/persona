// Package idlecompact owns the pure resolution of the assistant idle auto-compaction thresholds and role switches.
// It is a leaf library: it takes the saved *bool/*int fields rather than the root Settings type, so the manager
// package can move this policy here without an import cycle.
//
//persona:layer library
package idlecompact

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// Assistant thresholds (assistant.idle_auto_compact_*).
	DefaultMinutes = assistantwire.DefaultAssistantIdleAutoCompactMinutes
	MinMinutes     = 1
	MaxMinutes     = 1440
	DefaultTokens  = assistantwire.DefaultAssistantIdleAutoCompactTokens
	MinTokens      = 10_000
	MaxTokens      = 10_000_000

	// The main conversation's idle process is let go this long after its last activity (#12008). Unset keeps the
	// node's own 20 minutes; the range stays below the prompt cache's one-hour lifetime (assistantwire).
	DefaultReleaseMinutes = 20
	MinReleaseMinutes     = assistantwire.MinReleaseMinutes
	MaxReleaseMinutes     = assistantwire.MaxReleaseMinutes
)

// autoEnabled reports assistant.idle_auto_compact: unset means on.
func autoEnabled(enabled *bool) bool { return enabled == nil || *enabled }

// mainLeadsOnly reports the opt-in main/leads-only scope; unset or false keeps compacting every Assistant chat.
func mainLeadsOnly(on *bool) bool { return on != nil && *on }

// minutes resolves assistant.idle_auto_compact_minutes with the default and bounds.
func minutes(v *int) int {
	if v == nil || *v < MinMinutes || *v > MaxMinutes {
		return DefaultMinutes
	}
	return *v
}

// tokens resolves assistant.idle_auto_compact_tokens with the default and bounds.
func tokens(v *int) int {
	if v == nil || *v < MinTokens || *v > MaxTokens {
		return DefaultTokens
	}
	return *v
}

// releaseMinutes resolves assistant.idle_release_minutes; an unset/out-of-range value keeps the node default.
func releaseMinutes(v *int) int {
	if v == nil || *v < MinReleaseMinutes || *v > MaxReleaseMinutes {
		return DefaultReleaseMinutes
	}
	return *v
}

// agyEnabled reports assistant.agy_idle_auto_compact: when unset, it follows the unified assistant.idle_auto_compact.
func agyEnabled(override, unified *bool) bool {
	if override != nil {
		return *override
	}
	return autoEnabled(unified)
}

// agyMinutes resolves Antigravity idle minutes: when unset or invalid, it follows the unified idle_auto_compact_minutes.
func agyMinutes(override, unified *int) int {
	if override != nil && assistantwire.AgyIdleMinutesValid(*override) {
		return *override
	}
	return minutes(unified)
}

// agyTokens resolves Antigravity idle tokens: when unset or invalid, it follows the unified idle_auto_compact_tokens.
func agyTokens(override, unified *int) int {
	if override != nil && assistantwire.AgyIdleTokensValid(*override) {
		return *override
	}
	return tokens(unified)
}

// releaseTokens reports whether a saved token threshold is a valid pre-release compaction size.
func releaseTokens(v *int) (int, bool) {
	if v != nil && *v >= MinTokens && *v <= MaxTokens {
		return *v, true
	}
	return 0, false
}
