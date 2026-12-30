package screen

import "strings"

// StalledScreen returns the last DialogLines rows of a stalled start's pane, trimming the blank rows the agent drew
// under the text it left.
func StalledScreen(shown string) string {
	lines := strings.Split(strings.TrimRight(shown, "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > DialogLines {
		lines = lines[len(lines)-DialogLines:]
	}
	return strings.Join(lines, "\n")
}
