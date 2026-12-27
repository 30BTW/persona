package main

import (
	"strings"
	"unicode"
)

// BiDi and line-separator code points that must never appear as raw bytes in a
// single-line field shown to the user. They are written as numeric code points so
// this source stays pure ASCII.
const (
	runeArabicMark = 0x061C // Arabic letter mark (right-to-left mark)
	runeLTRMark    = 0x200E // left-to-right mark
	runeRTLMark    = 0x200F // right-to-left mark
	runeLRE        = 0x202A // left-to-right embedding
	runeRLO        = 0x202E // right-to-left override
	runeLRI        = 0x2066 // left-to-right isolate
	runePDI        = 0x2069 // pop directional isolate
	runeNEL        = 0x0085 // next line
	runeLineSep    = 0x2028 // line separator
	runeParaSep    = 0x2029 // paragraph separator
)

// isBiDiRune reports bidirectional formatting marks and overrides that can make a
// plain single-line string display differently from its bytes.
func isBiDiRune(r rune) bool {
	switch {
	case r == runeArabicMark || r == runeLTRMark || r == runeRTLMark:
		return true
	case r >= runeLRE && r <= runeRLO:
		return true
	case r >= runeLRI && r <= runePDI:
		return true
	default:
		return false
	}
}

// cleanSingleLine neutralizes text that is displayed on one line: line breaks
// become spaces, while control characters and BiDi marks are removed. Normal
// letters (including CJK and other scripts) are kept unchanged.
func cleanSingleLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n' || r == '\r' || r == runeNEL ||
			r == runeLineSep || r == runeParaSep:
			b.WriteByte(' ')
		case unicode.IsControl(r) || isBiDiRune(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}
