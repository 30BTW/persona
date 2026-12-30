package agy

import "strings"

// SendTextMatches reports whether the user input echoed on the screen contains the first wordLimit normalized
// words of the text sent. Antigravity CLI merges multiple queued follow-ups into one newline-joined USER_INPUT,
// so subsequent line boundaries are checked too. stripDecorations removes the echo framing the node owns.
func SendTextMatches(text string, want []rune, wordLimit int, stripDecorations func(string) string) bool {
	if len(want) == 0 {
		return false
	}
	clean := stripDecorations(text)
	got := []rune(strings.Join(strings.Fields(clean), ""))
	k := min(len(want), wordLimit)
	wantPrefix := string(want[:k])
	if len(got) >= k && string(got[:k]) == wantPrefix {
		return true
	}
	// Antigravity CLI merges multiple queued follow-ups into one newline-joined USER_INPUT.
	// Check subsequent line boundaries so every merged follow-up is acknowledged (#19548).
	lines := strings.Split(clean, "\n")
	if len(lines) <= 1 {
		return false
	}
	for i := 1; i < len(lines); i++ {
		if len(strings.Fields(lines[i])) == 0 {
			continue
		}
		var acc []rune
		for j := i; j < len(lines); j++ {
			acc = append(acc, []rune(strings.Join(strings.Fields(lines[j]), ""))...)
			if len(want) >= wordLimit {
				if len(acc) >= wordLimit {
					if string(acc[:wordLimit]) == wantPrefix {
						return true
					}
					break
				}
			} else {
				if len(acc) == len(want) {
					if string(acc) == wantPrefix {
						return true
					}
					break
				}
				if len(acc) > len(want) {
					break
				}
			}
		}
	}
	return false
}
