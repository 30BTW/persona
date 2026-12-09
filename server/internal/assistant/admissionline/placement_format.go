package admissionline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// PlacementHitView is one normalized rule hit recorded for a candidate machine during automatic placement.
type PlacementHitView struct {
	Key  string
	Args i18n.Args
}

// PlacementCandidateView holds a machine's display label, ID, and recorded rule hits for formatting.
type PlacementCandidateView struct {
	Machine string
	Label   string
	Hits    []PlacementHitView
}

// PlacementArg reads key from args as a non-empty trimmed string, falling back to fallback.
func PlacementArg(args i18n.Args, key, fallback string) string {
	if args == nil {
		return fallback
	}
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
		return s
	}
	return fallback
}

// PlacementHitText renders one placement hit into localized owner-facing text.
func PlacementHitText(lang i18n.Lang, h PlacementHitView) string {
	if strings.HasPrefix(h.Key, "assistant-tasks.") {
		return strings.TrimRightFunc(i18n.T(lang, h.Key, h.Args), func(r rune) bool {
			return r == '.' || r == '\u3002'
		})
	}
	switch h.Key {
	case "offline":
		return i18n.T(lang, "assistant-tasks.placement_hit_offline")
	case "hub_excluded":
		return i18n.T(lang, "assistant-tasks.placement_hit_hub_excluded")
	case "hub_required":
		return i18n.T(lang, "assistant-tasks.placement_hit_hub_required")
	case "not_candidate":
		return i18n.T(lang, "assistant-tasks.placement_hit_not_candidate")
	case "os_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_os_mismatch", i18n.Args{
			"actual":   PlacementArg(h.Args, "actual", "unknown"),
			"required": PlacementArg(h.Args, "required", "unknown"),
		})
	case "capability_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_capability_mismatch", i18n.Args{
			"capability": PlacementArg(h.Args, "capability", "unknown"),
		})
	case "assistant_workspace":
		return i18n.T(lang, "assistant-tasks.placement_hit_assistant_workspace")
	case "directory_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_directory_missing")
	case "directory_unknown":
		return i18n.T(lang, "assistant-tasks.placement_hit_directory_unknown")
	case "scratch_unsupported":
		return i18n.T(lang, "assistant-tasks.placement_hit_scratch_unsupported")
	case "launcher_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_launcher_missing", i18n.Args{
			"launcher": PlacementArg(h.Args, "launcher", "unknown"),
		})
	case "launcher_unhealthy":
		return i18n.T(lang, "assistant-tasks.placement_hit_launcher_unhealthy", i18n.Args{
			"launcher": PlacementArg(h.Args, "launcher", "unknown"),
			"kind":     PlacementArg(h.Args, "kind", "unhealthy"),
		})
	case "no_resources":
		return i18n.T(lang, "assistant-tasks.placement_hit_no_resources")
	default:
		return h.Key
	}
}

// FormatPlacementNoMatch renders a localized no-match summary across candidate machines, placing online refusals before offline ones.
func FormatPlacementNoMatch(lang i18n.Lang, candidates []PlacementCandidateView) string {
	if len(candidates) == 0 {
		return i18n.T(lang, "assistant-tasks.placement_no_match")
	}
	var onlineParts, offlineParts []string
	for _, c := range candidates {
		if len(c.Hits) == 0 {
			continue
		}
		hits := make([]string, 0, len(c.Hits))
		onlyOffline := true
		for _, h := range c.Hits {
			if h.Key != "offline" {
				onlyOffline = false
			}
			hits = append(hits, PlacementHitText(lang, h))
		}
		entry := fmt.Sprintf("%s: %s", c.Label, strings.Join(hits, ", "))
		if onlyOffline {
			offlineParts = append(offlineParts, entry)
		} else {
			onlineParts = append(onlineParts, entry)
		}
	}
	parts := append(onlineParts, offlineParts...)
	if len(parts) == 0 {
		return i18n.T(lang, "assistant-tasks.placement_no_match")
	}
	return strings.Join(parts, "; ")
}

// FormatPlacementDiagnosticLog renders a compact deterministic diagnostic line for placement candidates.
func FormatPlacementDiagnosticLog(candidates []PlacementCandidateView) string {
	if len(candidates) == 0 {
		return "no_candidates"
	}
	parts := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if len(c.Hits) == 0 {
			continue
		}
		hits := make([]string, 0, len(c.Hits))
		for _, h := range c.Hits {
			if len(h.Args) == 0 {
				hits = append(hits, h.Key)
				continue
			}
			keys := make([]string, 0, len(h.Args))
			for k := range h.Args {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			kvs := make([]string, 0, len(keys))
			for _, k := range keys {
				kvs = append(kvs, fmt.Sprintf("%s=%v", k, h.Args[k]))
			}
			hits = append(hits, fmt.Sprintf("%s(%s)", h.Key, strings.Join(kvs, ",")))
		}
		parts = append(parts, fmt.Sprintf("%s[%s]", c.Machine, strings.Join(hits, ",")))
	}
	if len(parts) == 0 {
		return "no_hits"
	}
	return strings.Join(parts, " ")
}
