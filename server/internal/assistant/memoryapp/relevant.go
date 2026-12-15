package memoryapp

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
)

// relevantTerms is how many terms an entry shares with a hand-off or Inbox
// query to bear on it.
const relevantTerms = 2

// EntryRelevant reports whether e's text and tags share at least two
// significant terms with query. It is the deterministic keyword placeholder
// used by hand-off and Inbox selection, moved here from the assistant root so
// the root package only wires it.
func EntryRelevant(e proto.AssistantEntry, query string) bool {
	q := memoryTerms(query)
	if len(q) == 0 {
		return false
	}
	n := 0
	for t := range memoryTerms(e.Text + " " + strings.Join(e.Tag, " ")) {
		if q[t] {
			n++
			if n >= relevantTerms {
				return true
			}
		}
	}
	return false
}

// MostImportantWithin keeps the legacy contiguous suffix by default. With both
// memory budget v2 switches on, it instead measures the exact rendered bytes and
// skips oversized entries without starving older, smaller ones.
func MostImportantWithin(entries []proto.AssistantEntry, most int) []proto.AssistantEntry {
	if memoryBudgetV2On() {
		return mostImportantWithinV2(entries, most)
	}
	return mostImportantWithinContiguous(entries, most)
}

// mostImportantWithinContiguous returns the last entries (the assembler's order
// puts the most important last) whose texts fit in most bytes together.
func mostImportantWithinContiguous(entries []proto.AssistantEntry, most int) []proto.AssistantEntry {
	start := len(entries)
	for i := len(entries) - 1; i >= 0; i-- {
		if most -= len(entries[i].Text); most < 0 {
			break
		}
		start = i
	}
	return entries[start:]
}

// memoryStopwords are English words of three letters or more too common to
// tell what a text is about: two texts sharing them share nothing (memoryTerms
// leaves them out).
var memoryStopwords = map[string]bool{
	"the": true, "and": true, "for": true, "are": true, "but": true, "not": true, "you": true, "all": true, "any": true,
	"can": true, "has": true, "had": true, "was": true, "our": true, "out": true, "its": true, "may": true, "who": true,
	"how": true, "did": true, "yes": true, "with": true, "this": true, "that": true, "from": true, "have": true,
	"will": true, "your": true, "they": true, "them": true, "then": true, "than": true, "into": true, "what": true,
	"when": true, "where": true, "which": true, "there": true, "their": true, "about": true, "been": true, "were": true, "also": true,
	"only": true, "just": true, "some": true, "such": true, "each": true, "more": true, "most": true, "very": true,
	"should": true, "would": true, "could": true, "please": true,
}

// memoryTerms are text's terms: its words of three letters or digits or more,
// lower-cased, but for memoryStopwords, and every two characters in a row of
// Chinese or Japanese.
func memoryTerms(text string) map[string]bool {
	out := map[string]bool{}
	var word, cjk []rune
	flush := func() {
		if w := strings.ToLower(string(word)); len(word) >= 3 && !memoryStopwords[w] {
			out[w] = true
		}
		for i := 0; i+1 < len(cjk); i++ {
			out[string(cjk[i:i+2])] = true
		}
		word, cjk = word[:0], cjk[:0]
	}
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana):
			if len(word) > 0 {
				flush()
			}
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if len(cjk) > 0 {
				flush()
			}
			word = append(word, r)
		default:
			flush()
		}
	}
	flush()
	return out
}
