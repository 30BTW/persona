package textfmt

import (
	"strings"
)

// DiagnosticFirstLine is the first line of s, trimmed and cut to 200 runes on a whole character. Unlike FirstLine it
// keeps a leading Markdown heading marker (#), because launcher diagnostics quote what the program printed.
func DiagnosticFirstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return Cut(s, 200)
}

// ClipText truncates s to at most n runes, marking the cut with an ellipsis. It is the shared short-text clip for
// notes and diagnostics.
func ClipText(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}
