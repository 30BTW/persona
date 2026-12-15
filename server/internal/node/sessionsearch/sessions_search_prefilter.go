// Package sessionsearch prefilters transcript lines and prepares redacted session search hits.
//
//persona:layer application
package sessionsearch

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"golang.org/x/text/unicode/norm"
)

// A sessions.search scan reads every candidate transcript's raw bytes before it ever asks transcript.File to parse
// one (docs/plans/plan-session-search.md "The prefilter"): parsing every candidate and calling searchtext.IndexText
// line by line, on every search, would cost far more than the budget allows. PrefilterLineHolds is the one check
// that stands between a raw line and that full parse: it may only say a line *cannot* hold every word of the
// query, never that it does. A line it cannot clear that way is read and matched for real; one it clears is
// skipped without ever reaching transcript.File.
//
// The danger is false exclusion. searchtext.IndexText shows a reply's Markdown the way the chat does, with its
// markup gone (searchPlain in searchtext): "foo**bar**" reads as "foobar", so a byte-for-byte search for
// "foobar" against the raw line would miss it. The same reduction has to apply to the raw line and to the query's
// words alike, or the prefilter would rule out matches the real index would still find.

// PrefilterLineHolds reports whether raw, one line of a transcript file as written on disk (still JSON: the whole
// line is one JSON object, and a message's text is a JSON string inside it, backslash escapes and all), might hold
// every word in words after the same reduction a real match uses. A nil or empty words always holds (nothing to
// rule out).
func PrefilterLineHolds(raw string, words []string) bool {
	if len(words) == 0 {
		return true
	}
	unescaped := jsonUnescapeLoose(raw)
	// Markdown and HTML carry real words inside markup this prefilter's own reduction cannot tell from punctuation:
	// a link or image target ("](", from "[text](url)"), a reference label ("]["), an HTML tag or entity start ("<"
	// or "&" right before a letter, "/" or "#"). Stripping punctuation from such a line can join or split letters
	// in ways the real index's Markdown-aware reduction (searchPlain) does not, so a line carrying any of these
	// marks is never ruled out here; the real parse decides it.
	if strings.Contains(unescaped, "](") || strings.Contains(unescaped, "][") || hasMarkupStart(unescaped) {
		return true
	}
	reduced := reduceForPrefilter(unescaped)
	for _, w := range words {
		rw := reduceForPrefilter(w)
		if rw == "" {
			continue // a word that reduces to nothing (all punctuation) rules nothing out
		}
		if !strings.Contains(reduced, rw) {
			return false
		}
	}
	return true
}

// hasMarkupStart reports whether s holds "<" or "&" immediately followed by a letter, digit, "/" or "#": an HTML
// tag's start ("<div", "</div", "<h1") or an entity's ("&amp", "&#39").
func hasMarkupStart(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '<' && s[i] != '&' {
			continue
		}
		r, _ := utf8.DecodeRuneInString(s[i+1:])
		if r == '/' || r == '#' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// reduceForPrefilter is the raw-line reduction: NFKC and lower case (searchtext.Fold, the same fold a real match
// uses), kept only to letters, digits and combining marks (Unicode category L, N and M; everything else, including
// every Markdown and JSON-structural character, is punctuation or space that a real match's own markup stripping
// would also remove), then recomposed to NFC so a decomposed and a precomposed spelling of the same letter compare
// equal.
func reduceForPrefilter(s string) string {
	folded := searchtext.Fold(s)
	var b strings.Builder
	b.Grow(len(folded))
	for _, r := range folded {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			b.WriteRune(r)
		}
	}
	return norm.NFC.String(b.String())
}

// jsonUnescapeLoose undoes JSON string escapes (\n, \t, \r, \", \\, \/, \uXXXX, including a surrogate pair)
// wherever they appear in s, without requiring s to be a single valid JSON string: it is a whole transcript line,
// one JSON object, and the text this prefilter cares about is only part of it. An escape this does not recognize,
// or a truncated one, is copied through unchanged rather than failing: a prefilter must never reject a line for
// being hard to parse, only for provably not holding the query.
func jsonUnescapeLoose(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		next := s[i+1]
		switch next {
		case 'n':
			b.WriteByte('\n')
			i++
		case 't':
			b.WriteByte('\t')
			i++
		case 'r':
			b.WriteByte('\r')
			i++
		case '"', '\\', '/':
			b.WriteByte(next)
			i++
		case 'u':
			if i+6 <= len(s) {
				if r1, ok := hex4(s[i+2 : i+6]); ok {
					if utf16SurrogateLead(r1) && i+12 <= len(s) && s[i+6] == '\\' && s[i+7] == 'u' {
						if r2, ok2 := hex4(s[i+8 : i+12]); ok2 && utf16SurrogateTrail(r2) {
							b.WriteRune(utf16Combine(r1, r2))
							i += 11
							continue
						}
					}
					b.WriteRune(rune(r1))
					i += 5
					continue
				}
			}
			b.WriteByte(c) // not a valid \uXXXX: pass the backslash through unchanged
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func hex4(s string) (int64, bool) {
	v, err := strconv.ParseInt(s, 16, 32)
	return v, err == nil
}

func utf16SurrogateLead(r int64) bool  { return r >= 0xD800 && r <= 0xDBFF }
func utf16SurrogateTrail(r int64) bool { return r >= 0xDC00 && r <= 0xDFFF }

func utf16Combine(lead, trail int64) rune {
	return rune(0x10000 + (lead-0xD800)<<10 + (trail - 0xDC00))
}
