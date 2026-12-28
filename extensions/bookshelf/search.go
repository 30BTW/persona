package main

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// In-book search: the contents page asks for a word or phrase, and every parsed chapter is scanned for it. Matching
// ignores case (one rune maps to one lower-case rune, so rune offsets stay exact) and treats the line break between
// paragraphs as a space. Every hit carries its chapter, the rune offset of the match in that chapter, a single-line
// excerpt cut on rune boundaries, and how far into the book it is; a tap opens the page holding that offset in
// whichever layout (full page or side panel) is drawing.

const (
	// maxQueryRunes bounds a search phrase (after whitespace is collapsed); longer input is refused with a hint.
	maxQueryRunes = 120
	// maxSearchHits bounds the results a search returns; more matches are reported as "showing the first N".
	maxSearchHits = 25
	// excerptMost bounds an excerpt in runes, ellipses included, so a row stays compact on a phone or in the side panel.
	excerptMost = 64
	// excerptBefore is how much text before the match the excerpt tries to keep.
	excerptBefore = 16
)

var (
	errEmptyQuery   = errors.New("empty search query")
	errQueryTooLong = errors.New("search query is too long")
)

// SearchHit is one match inside a chapter.
type SearchHit struct {
	Chapter int
	Offset  int // rune offset of the match in the chapter's text (paragraphs joined by newlines)
	Title   string
	Excerpt string
	Percent float64
}

// cleanQueryText makes a search phrase safe and canonical: valid UTF-8, no control or BiDi marks, whitespace runs
// collapsed to one space and trimmed. It does not apply the length limit, so a state phrase can be shown cleanly.
func cleanQueryText(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) || r == '\u3000' {
			inSpace = true
			continue
		}
		if isUnsafeTextRune(r) {
			continue
		}
		if inSpace && b.Len() > 0 {
			b.WriteByte(' ')
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
}

// cleanQuery makes a search phrase safe and canonical, non-empty and within maxQueryRunes runes.
func cleanQuery(s string) (string, error) {
	q := cleanQueryText(s)
	if q == "" {
		return "", errEmptyQuery
	}
	if utf8.RuneCountInString(q) > maxQueryRunes {
		return "", errQueryTooLong
	}
	return q, nil
}

// normalizeQuery cleans a phrase carried in page state and bounds it: a phrase over maxQueryRunes is dropped, so a
// crafted or replayed state can never echo control marks or oversized text back in the view or its state.
func normalizeQuery(raw string) string {
	q := cleanQueryText(raw)
	if utf8.RuneCountInString(q) > maxQueryRunes {
		return ""
	}
	return q
}

// chapterRunes is the chapter's text as runes: paragraphs joined by a newline, one trailing newline, matching the
// offsets Paginate and Chapter.Runes count.
func chapterRunes(c Chapter) []rune {
	if len(c.Paragraphs) == 0 {
		return nil
	}
	return []rune(strings.Join(c.Paragraphs, "\n") + "\n")
}

// foldText lower-cases each rune one to one (so indexes stay aligned) and turns paragraph line breaks into spaces so a
// phrase can match across a paragraph break.
func foldText(rs []rune) []rune {
	out := make([]rune, len(rs))
	for i, r := range rs {
		if r == '\n' {
			r = ' '
		}
		out[i] = unicode.ToLower(r)
	}
	return out
}

func sameRunes(a, b []rune) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// cleanExcerptRunes turns a window of chapter runes into one line of readable text: whitespace runs become one space,
// control and BiDi characters are dropped.
func cleanExcerptRunes(rs []rune) string {
	var b strings.Builder
	inSpace := false
	for _, r := range rs {
		if unicode.IsSpace(r) || r == '\u3000' {
			inSpace = true
			continue
		}
		if isUnsafeTextRune(r) {
			continue
		}
		if inSpace && b.Len() > 0 {
			b.WriteByte(' ')
		}
		inSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// excerptAround returns at most most runes of rs starting at start, keeping up to before runes of leading context,
// ellipses where the window was cut, and never splitting a rune. The window always includes start when rs is non-empty.
func excerptAround(rs []rune, start, before, most int) string {
	if len(rs) == 0 || most <= 0 {
		return ""
	}
	if most == 1 {
		return "…"
	}
	start = min(max(start, 0), len(rs))
	before = min(max(before, 0), most-1)
	from := max(0, start-before)
	to := min(len(rs), from+most)
	prefix := from > 0
	suffix := to < len(rs)
	text := []rune(cleanExcerptRunes(rs[from:to]))
	budget := most
	if prefix {
		budget--
	}
	if suffix {
		budget--
	}
	if budget < 0 {
		budget = 0
	}
	if len(text) > budget {
		text = text[:budget]
	}
	var b strings.Builder
	if prefix {
		b.WriteString("…")
	}
	b.WriteString(string(text))
	if suffix {
		b.WriteString("…")
	}
	return b.String()
}

// excerptAt returns at most most runes of rs starting at offset, for a bookmark's position. A position past the end
// (the book changed since) shows the chapter's end instead.
func excerptAt(rs []rune, offset, most int) string {
	if len(rs) == 0 || most <= 0 {
		return ""
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= len(rs) {
		from := max(0, len(rs)-(most-1))
		text := cleanExcerptRunes(rs[from:])
		if from > 0 {
			return "…" + text
		}
		return text
	}
	return excerptAround(rs, offset, 0, most)
}

// Search scans every parsed chapter of b for query. It returns at most maxSearchHits hits in reading order and whether
// more matches exist beyond them. An empty, whitespace-only or overlong query is an error.
func Search(b *Book, query string) (hits []SearchHit, truncated bool, err error) {
	q, err := cleanQuery(query)
	if err != nil {
		return nil, false, err
	}
	if b == nil {
		return nil, false, nil
	}
	qr := foldText([]rune(q))
	if len(qr) == 0 {
		return nil, false, errEmptyQuery
	}
	for ci := range b.Chapters {
		ch := b.Chapters[ci]
		rs := chapterRunes(ch)
		if len(rs) == 0 {
			continue
		}
		folded := foldText(rs)
		for i := 0; i+len(qr) <= len(folded); {
			if sameRunes(folded[i:i+len(qr)], qr) {
				if len(hits) == maxSearchHits {
					return hits, true, nil
				}
				hits = append(hits, SearchHit{
					Chapter: ci,
					Offset:  i,
					Title:   clip(cleanTitle(ch.Title), 80),
					Excerpt: excerptAround(rs, i, excerptBefore, excerptMost),
					Percent: b.Percent(ci, i),
				})
				i += len(qr)
				continue
			}
			i++
		}
	}
	return hits, false, nil
}
