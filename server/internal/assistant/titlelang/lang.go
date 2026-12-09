// Package titlelang holds the deterministic script-language hint for generated agent/conversation
// titles and the selection of which recent user line the hint reads. It is pure: no state, model or
// IO; the assistant root package calls it while rendering the agent naming prompt
// (docs/server/architecture.md "The assistant root package").
//
//persona:layer library
package titlelang

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// slugTitleRe matches an all-lowercase ASCII identifier with at least three segments joined by - or _,
// e.g. "list-persona-hub-files" or "list_persona_hub_files". A two-segment terse name ("fix-bug") is
// left alone.
var slugTitleRe = lazyre.New(`^[a-z0-9]+(?:[-_][a-z0-9]+){2,}$`)

// IsSlugTitle reports whether a proposed agent title is an English kebab/snake slug rather than a
// readable localized title (UX review G16: a Chinese request was named with an English slug).
func IsSlugTitle(title string) bool {
	return slugTitleRe.MatchString(strings.TrimSpace(title))
}

// stripQuotedSpans removes the contents of quote-delimited spans (ASCII double quotes, boundary-aware
// ASCII single quotes, curly quotes, CJK corner brackets 「」 and 『』 and single curly quotes), replacing
// each span with a space. Quoted material is usually the text the request asks to translate, summarize or
// title — not the language of the request itself — so counting it let `Hi "你好"`, `Hi '你好'` or
// `Translate 『こんにちは』 to English` guess the quoted script instead of the outer request (UX review G16,
// review rounds 2-3 finding 3). ASCII apostrophes inside contractions (don't, it's, you're) are not quote
// delimiters.
func stripQuotedSpans(s string) string {
	closeOf := map[rune]rune{'"': '"', '“': '”', '「': '」', '『': '』', '‘': '’'}
	runes := []rune(s)
	var b strings.Builder
	isLetter := func(r rune) bool { return unicode.IsLetter(r) }
	for i := 0; i < len(runes); {
		if close, quoted := closeOf[runes[i]]; quoted {
			j := i + 1
			for j < len(runes) && runes[j] != close {
				j++
			}
			if j < len(runes) {
				b.WriteRune(' ') // keep adjacent words apart
				i = j + 1
				continue
			}
			// Unmatched quote: keep the quote character and the rest.
			b.WriteRune(runes[i])
			i++
			continue
		}
		if runes[i] == '\'' {
			// A paired ASCII single quote delimits a span only at word boundaries on both sides, so
			// contraction apostrophes between letters stay literal.
			j := i + 1
			for j < len(runes) && runes[j] != '\'' {
				j++
			}
			if j < len(runes) {
				before := rune(0)
				if i > 0 {
					before = runes[i-1]
				}
				afterClose := rune(0)
				if j+1 < len(runes) {
					afterClose = runes[j+1]
				}
				openBoundary := i == 0 || !isLetter(before)
				closeBoundary := j+1 >= len(runes) || !isLetter(afterClose)
				if openBoundary && closeBoundary {
					b.WriteRune(' ')
					i = j + 1
					continue
				}
			}
			b.WriteRune(runes[i])
			i++
			continue
		}
		b.WriteRune(runes[i])
		i++
	}
	return b.String()
}

// Hint names the language of the first user message for the naming prompt's <title_language> hint.
// Script detection is deterministic and only returns a hint for high-confidence input (UX review G16):
// quoted spans are stripped first so quoted content cannot override the request's own language; any
// Hiragana is a strong Japanese signal (kanji-heavy Japanese still has kana); Han means Chinese only
// when Hiragana is absent and the message is Chinese-dominant rather than an English request quoting
// Chinese; unicode.Latin is the Latin script (not the broad < 0x2FF0 range that also catches
// Cyrillic/Arabic/…). Other scripts return "" so the prompt's own request-language rule decides.
func Hint(first string) string {
	first = stripQuotedSpans(first)
	var hiragana, katakana, han, latin, otherLetters int
	for _, r := range first {
		switch {
		case unicode.Is(unicode.Hiragana, r):
			hiragana++
		case unicode.Is(unicode.Katakana, r):
			katakana++
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.Is(unicode.Latin, r):
			latin++
		case unicode.IsLetter(r):
			otherLetters++
		}
	}
	switch {
	case hiragana > 0:
		return "Japanese"
	case katakana > 0 && han == 0:
		return "Japanese" // katakana-only Japanese
	case otherLetters > 0:
		return "" // Cyrillic, Arabic, Hebrew, Greek, Devanagari, …: leave to the prompt rule
	case han > 0 && latin == 0:
		return "Chinese" // pure CJK (no embedded Latin terms)
	case han > 0 && han >= latin:
		return "Chinese" // Chinese-dominant with embedded Latin product/path terms
	case latin > 0 && han == 0 && katakana == 0:
		return "English"
	default:
		// Mixed Han + Latin with Latin dominant (e.g. an English request quoting a Chinese sentence),
		// or no letters: do not guess.
		return ""
	}
}

// Source picks the text used for the language hint: the opening request is the stable signal for the
// conversation's language; when it is ambiguous (other/mixed script), the most recent user line in the
// recent dialogue can clarify the current subject.
func Source(first, recent string) string {
	if hint := Hint(first); hint != "" {
		return first
	}
	for _, line := range strings.Split(recent, "\n") {
		if strings.HasPrefix(line, "user: ") {
			// last user line wins; iterate all and keep the last
			first = strings.TrimPrefix(line, "user: ")
		}
	}
	return first
}
