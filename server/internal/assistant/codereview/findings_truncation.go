package codereview

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// FindingsCutMarker is the exact ellipsis rune textfmt.ClipMiddle inserts on its own line between the kept head
// and tail. It is a single U+2026, so ordinary ASCII "..." inside prose never matches.
const FindingsCutMarker = "…"

// ClipFindings persists findings within FindingMaxRunes head/tail budget and reports whether the middle was cut.
// textfmt.ClipMiddle keeps the whole text when it is at most 2*n runes; beyond that it replaces the middle with
// the cut marker.
func ClipFindings(raw string) (clipped string, truncated bool) {
	if utf8.RuneCountInString(raw) <= 2*FindingMaxRunes {
		return textfmt.ClipMiddle(raw, FindingMaxRunes), false
	}
	return textfmt.ClipMiddle(raw, FindingMaxRunes), true
}

// FindingsHaveCutMarker reports whether stored findings carry the exact ClipMiddle cut marker on its own line.
// It protects historical ledger records written before FindingsTruncated existed; ordinary inline ellipses
// (ASCII "...", or an ellipsis attached to words) are not standalone marker lines and do not match.
func FindingsHaveCutMarker(stored string) bool {
	for _, line := range strings.Split(stored, "\n") {
		if strings.TrimSpace(line) == FindingsCutMarker {
			return true
		}
	}
	return false
}

// FindingsTextTruncated reports whether a view input's findings are known-truncated or carry the historical cut
// marker.
func FindingsTextTruncated(truncated bool, findings string) bool {
	return truncated || FindingsHaveCutMarker(findings)
}
