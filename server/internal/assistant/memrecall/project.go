package memrecall

import "strings"

// ProjectScopePrefix marks project-scoped subject tags ("scope:project:<slug>")
// on memory-extension entries.
const ProjectScopePrefix = "scope:project:"

const bareProjectPrefix = "project:"

// NormalizeProject canonicalizes a project identifier by trimming whitespace,
// stripping any leading "scope:project:" or "project:" prefixes, collapsing internal
// whitespace, and lowercasing. Empty values and the sentinel "global" return "".
func NormalizeProject(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		low := strings.ToLower(s)
		switch {
		case strings.HasPrefix(low, ProjectScopePrefix):
			s = strings.TrimSpace(s[len(ProjectScopePrefix):])
		case strings.HasPrefix(low, bareProjectPrefix):
			s = strings.TrimSpace(s[len(bareProjectPrefix):])
		default:
			s = normalizeBareName(s)
			if s == "" || s == "global" {
				return ""
			}
			return s
		}
	}
}

func normalizeBareName(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
}

// EntryProjectMatch is the single source of truth for project-scope matching shared by
// leader bound-project memory and decisions_query recall:
//
//   - hasProjectScope is true iff subjects carries at least one non-empty
//     "scope:project:<X>" marker.
//   - When hasProjectScope is true: matchesProject is true iff at least one
//     "scope:project:<X>" marker equals projectSlug or projectName (preventing entries
//     explicitly scoped to another project from bleeding in via bare subject mentions).
//   - When hasProjectScope is false: matchesProject is true iff a bare subject equals
//     projectSlug or projectName exactly; entries with no project scope remain global
//     (hasProjectScope == false) so decisions_query preserves them without exclusion.
func EntryProjectMatch(subjects []string, projectSlug, projectName string) (hasProjectScope, matchesProject bool) {
	normSlug := NormalizeProject(projectSlug)
	normName := normalizeBareName(projectName)
	if normName == normSlug {
		normName = ""
	}

	prefixMatched := false
	bareMatched := false
	for _, raw := range subjects {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if len(trimmed) >= len(ProjectScopePrefix) && strings.EqualFold(trimmed[:len(ProjectScopePrefix)], ProjectScopePrefix) {
			scoped := NormalizeProject(trimmed[len(ProjectScopePrefix):])
			if scoped == "" {
				continue
			}
			hasProjectScope = true
			if (normSlug != "" && scoped == normSlug) || (normName != "" && scoped == normName) {
				prefixMatched = true
			}
			continue
		}
		bare := normalizeBareName(trimmed)
		if bare == "" {
			continue
		}
		if (normSlug != "" && bare == normSlug) || (normName != "" && bare == normName) {
			bareMatched = true
		}
	}
	if hasProjectScope {
		return true, prefixMatched
	}
	return false, bareMatched
}

// ResolveProject determines the effective (slug, displayName) filter for decisions_query:
//   - A non-empty explicitProject always takes precedence (when it matches a leader's
//     boundSlug, boundName is also retained for exact bare-name matching).
//   - When explicitProject is empty, a leader conversation falls back to its bound
//     direction project; main chat and non-leader/unbound sessions return ("", "").
func ResolveProject(explicitProject string, isLeader bool, boundSlug, boundName string) (slug, name string) {
	if exp := NormalizeProject(explicitProject); exp != "" {
		if isLeader && NormalizeProject(boundSlug) == exp {
			return exp, strings.TrimSpace(boundName)
		}
		return exp, ""
	}
	if !isLeader {
		return "", ""
	}
	if bSlug := NormalizeProject(boundSlug); bSlug != "" {
		return bSlug, strings.TrimSpace(boundName)
	}
	if bName := strings.TrimSpace(boundName); bName != "" {
		return NormalizeProject(bName), bName
	}
	return "", ""
}
