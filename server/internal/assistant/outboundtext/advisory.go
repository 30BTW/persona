package outboundtext

import "strings"

// SanitizeAdvisory hardens model-generated advisory text against prompt/markup injection
// before inserting it into a supervisor prompt: strips terminal escapes, control and BiDi
// runes, plus angle brackets (<, >), pipe separators (|), and backticks (`).
func SanitizeAdvisory(raw string, maxRunes int) string {
	base := SingleLine(raw, 0)
	if base == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(base))
	for _, r := range base {
		switch r {
		case '<', '>', '|', '`':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	clean := strings.Join(strings.Fields(b.String()), " ")
	if maxRunes <= 0 || clean == "" {
		return clean
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}
