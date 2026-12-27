package syncalgo

import (
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
)

// The scopes of the two tiers, and the older names that stand for them. The hub has the table it asks for scopes by, with
// the reasons for each (larksyncwire.ScopesDocs). A run here only has to tell which of them a refusal names, and the two
// must agree (larksync TestScopeRulesAreTheHubs).
var scopesDocs = []string{
	"offline_access",
	"search:message",
	"space:document:retrieve",
	"drive:file:download",
	"drive:drive.metadata:readonly",
	"docx:document:readonly",
	"docs:document.content:read",
	"sheets:spreadsheet:read",
	"base:table:read",
	"base:record:retrieve",
	"wiki:node:read",
	"wiki:node:retrieve",
	"wiki:space:retrieve",
	"minutes:minutes.basic:read",
	"minutes:minutes.transcript:export",
	"search:docs:read",
	"minutes:minutes.search:read",
}

var scopesFullExtra = []string{
	"im:chat:read",
	"im:chat.members:read",
	"im:message:readonly",
	"im:message.group_msg:get_as_user",
	"im:message.p2p_msg:get_as_user",
	"contact:user.base:readonly",
	"contact:contact.base:readonly",
}

var scopeEquivalents = map[string][]string{
	"space:document:retrieve":           {"drive:drive:readonly"},
	"drive:file:download":               {"drive:file:readonly", "drive:drive:readonly"},
	"sheets:spreadsheet:read":           {"sheets:spreadsheet:readonly", "drive:drive:readonly"},
	"base:table:read":                   {"bitable:app:readonly"},
	"base:record:retrieve":              {"bitable:app:readonly"},
	"wiki:node:read":                    {"wiki:wiki:readonly"},
	"wiki:node:retrieve":                {"wiki:wiki:readonly"},
	"wiki:space:retrieve":               {"wiki:wiki:readonly"},
	"minutes:minutes.basic:read":        {"minutes:minutes:readonly"},
	"minutes:minutes.transcript:export": {"minutes:minute:download"},
	"im:chat:read":                      {"im:chat:readonly"},
	"im:chat.members:read":              {"im:chat:readonly"},
}

// ScopesFor is a tier's preferred user scopes; an unknown tier is TierDocs.
func ScopesFor(tier string) []string {
	out := append([]string(nil), scopesDocs...)
	if tier == wire.TierFull {
		out = append(out, scopesFullExtra...)
	}
	return out
}

func scopeSet(scopes []string) map[string]struct{} {
	have := make(map[string]struct{}, len(scopes))
	for _, s := range scopes {
		if s = strings.TrimSpace(s); s != "" {
			have[s] = struct{}{}
		}
	}
	return have
}

func isScopeChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == ':' || b == '-'
}

// containsScopeToken reports whether text contains scope as a complete scope identifier (not as a prefix or
// suffix of a longer scope such as im:chat:read inside im:chat:readonly).
func containsScopeToken(text, scope string) bool {
	if scope == "" {
		return false
	}
	for i := 0; i < len(text); {
		idx := strings.Index(text[i:], scope)
		if idx < 0 {
			return false
		}
		start := i + idx
		end := start + len(scope)
		leftOK := start == 0 || !isScopeChar(text[start-1])
		rightOK := end == len(text) || !isScopeChar(text[end])
		if leftOK && rightOK {
			return true
		}
		i = start + 1
	}
	return false
}

// MissingScopesFromError maps scope identifiers named in a platform scope-refusal error (such as Feishu
// 99991672) to canonical missing scopes in ScopesFor(tier). Preferred scopes mentioned directly take precedence
// so broad fallback scopes listed alongside a specific scope (for example drive:drive:readonly listed on a
// Sheets error) do not blame unrelated readers; only when no preferred scope appears in errText are legacy
// equivalent scope names mapped to any preferred scopes they cover that are not directly present in granted.
// The same holds among equivalents: one standing in for a single requirement of the tier (sheets:spreadsheet:readonly)
// names the refused reader, so a broad one listed beside it (drive:drive:readonly, which also covers Drive listing and
// downloads) blames its other readers only when the error names no such narrow equivalent.
func MissingScopesFromError(tier, errText string, granted []string) []string {
	if errText == "" {
		return nil
	}
	req := ScopesFor(tier)
	var direct []string
	for _, s := range req {
		if containsScopeToken(errText, s) {
			direct = append(direct, s)
		}
	}
	if len(direct) > 0 {
		return direct
	}
	covers := map[string]int{} // equivalent -> how many requirements of the tier it stands in for
	for _, s := range req {
		for _, eq := range scopeEquivalents[s] {
			covers[eq]++
		}
	}
	have := scopeSet(granted)
	var narrow, broad []string
	for _, s := range req {
		if _, ok := have[s]; ok {
			continue
		}
		named, single := false, false
		for _, eq := range scopeEquivalents[s] {
			if containsScopeToken(errText, eq) {
				named = true
				single = single || covers[eq] == 1
			}
		}
		switch {
		case single:
			narrow = append(narrow, s)
		case named:
			broad = append(broad, s)
		}
	}
	if len(narrow) > 0 {
		return narrow
	}
	return broad
}
