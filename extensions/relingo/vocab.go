package main

import (
	"strings"
	"unicode"
)

const (
	filterAll      = "all"
	filterLearning = "learning"
	filterMastered = "mastered"

	// maxSearchRunes bounds the vocabulary search box text.
	maxSearchRunes = 120
	// maxCSVBytes bounds the exported CSV text so the code component stays within
	// the view's per-string limit (2000 runes) on every client.
	maxCSVBytes = 2000
)

func validFilter(filter string) bool {
	return filter == filterAll || filter == filterLearning || filter == filterMastered
}

func normalizeFilter(filter string) string {
	if validFilter(filter) {
		return filter
	}
	return filterAll
}

// sanitizeSearchQuery cleans a vocabulary search box value: invalid UTF-8,
// control characters and format characters (BiDi marks, zero-width joiners) are
// dropped, line breaks become spaces, and the result is clipped to maxSearchRunes.
func sanitizeSearchQuery(raw string) string {
	valid := strings.ToValidUTF8(raw, "")
	var b strings.Builder
	b.Grow(len(valid))
	for _, r := range valid {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(' ')
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
		default:
			b.WriteRune(r)
		}
	}
	query := strings.Join(strings.Fields(b.String()), " ")
	return clipRunes(query, maxSearchRunes)
}

// filterWords returns saved words matching the status filter and a
// case-insensitive keyword over the lemma or the gloss, sorted by lemma.
func filterWords(words map[string]savedWord, filter, query string) []savedWord {
	sorted := sortedWords(words)
	q := strings.ToLower(sanitizeSearchQuery(query))
	out := make([]savedWord, 0, len(sorted))
	for _, word := range sorted {
		switch filter {
		case filterLearning:
			if word.Mastered {
				continue
			}
		case filterMastered:
			if !word.Mastered {
				continue
			}
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(word.Lemma), q) &&
			!strings.Contains(strings.ToLower(word.Gloss), q) {
			continue
		}
		out = append(out, word)
	}
	return out
}

// buildCSV writes the saved words as RFC 4180 CSV with columns
// lemma,gloss,status,saved_at. Every text cell is guarded against spreadsheet
// formula injection before quoting, and rows stop before maxCSVBytes.
func buildCSV(words map[string]savedWord) (string, bool) {
	var b strings.Builder
	b.WriteString("lemma,gloss,status,saved_at\r\n")
	truncated := false
	for _, word := range sortedWords(words) {
		status := "learning"
		if word.Mastered {
			status = "mastered"
		}
		row := csvCell(word.Lemma) + "," + csvCell(word.Gloss) + "," + status + "," + csvCell(word.At) + "\r\n"
		if b.Len()+len(row) > maxCSVBytes {
			truncated = true
			break
		}
		b.WriteString(row)
	}
	return b.String(), truncated
}

// csvCell neutralizes a cell that a spreadsheet would read as a formula, then
// quotes it when it holds a comma, quote or line break. A formula trigger at
// the start, or after leading spaces, tabs or line breaks, gets a leading quote.
func csvCell(s string) string {
	if formulaRisk(s) {
		s = "'" + s
	}
	if strings.ContainsAny(s, ",\"\r\n") {
		s = `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

func formulaRisk(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return true
	}
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if trimmed == "" {
		return false
	}
	switch trimmed[0] {
	case '=', '+', '-', '@':
		return true
	}
	return false
}
