package main

import (
	"html"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The sample is original text written for this reader. Vocabulary mode underlines
// candidates inside it; translation mode translates the same blocks.

const articleOpen = "<article>\n<h1>A morning in the harbor</h1>\n"

const articleBody = "" +
	"<p>The lanterns along the quay still glowed when the merchant opened his stall. A resilient breeze carried the smell of tar and rope across the lane.</p>\n" +
	"<p>By noon the tide had shifted. Erosion had narrowed the old footpath, so travelers followed the brighter lane beside the granite dock. The forecast on the coast stayed calm.</p>\n" +
	"<p>The same resilient merchant looked over the harvest barrels and the quiet meadow beyond the orchard.</p>\n"

const articleExtra = "<p>A second vessel brought cargo to the wharf after that remarkable harvest.</p>\n"

const articleClose = "</article>"

func articleSource(more bool) string {
	if !more {
		return articleOpen + articleBody + articleClose
	}
	return articleOpen + articleBody + articleExtra + articleClose
}

const (
	// maxCustomTextRunes bounds a pasted passage. 8000 runes is about two pages of
	// English prose.
	maxCustomTextRunes = 8000
	// maxCustomParas bounds the paragraphs drawn and translated for a custom
	// passage so the view stays within its component budget and translation calls
	// stay bounded. A paragraph holds at most maxCustomParaRunes runes and breaks
	// no earlier than minCustomParaRunes. One unbroken 8000-rune passage fits in
	// twenty pieces; forty lets up to seventeen blank-line separated 451-rune
	// paragraphs (34 pieces) or forty short paragraphs render without losing text,
	// while the worst view stays under 300 components.
	maxCustomParas     = 40
	maxCustomParaRunes = 450
	minCustomParaRunes = 400
)

type customTextStatus int

const (
	customTextOK customTextStatus = iota
	customTextEmpty
	customTextTooLong
)

// cleanCustomText removes invalid UTF-8, control characters (keeping newlines,
// tabs and spaces) and format characters such as bidirectional overrides. It
// normalizes line endings to "\n" and trims outer whitespace.
func cleanCustomText(raw string) (string, customTextStatus) {
	valid := strings.ToValidUTF8(raw, "")
	valid = strings.ReplaceAll(valid, "\r\n", "\n")
	valid = strings.ReplaceAll(valid, "\r", "\n")
	var b strings.Builder
	b.Grow(len(valid))
	for _, r := range valid {
		switch {
		case r == '\n' || r == '\t' || r == ' ':
			b.WriteRune(r)
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			// Drop control and format characters (BiDi marks, zero-width joiners,
			// byte-order marks) so stored text stays plain reading text.
		default:
			b.WriteRune(r)
		}
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" {
		return "", customTextEmpty
	}
	if utf8.RuneCountInString(clean) > maxCustomTextRunes {
		return clean, customTextTooLong
	}
	return clean, customTextOK
}

func clipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// customParagraphs splits a cleaned passage into paragraphs of at most
// maxCustomParaRunes runes, capped at maxCustomParas. A long line is cut into
// pieces of at least minCustomParaRunes (except the last), and a short trailing
// piece is carried into the next line so a line one rune over the limit does not
// become a 450-rune paragraph plus a one-rune paragraph. The second result
// reports whether later text was left out.
func customParagraphs(text string) ([]string, bool) {
	var out []string
	carry := ""
	appendPiece := func(piece string) bool {
		if piece == "" {
			return true
		}
		if len(out) >= maxCustomParas {
			return false
		}
		out = append(out, piece)
		return true
	}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			// A blank line is the user's explicit paragraph break: settle any
			// carried tail here instead of gluing it onto the next paragraph.
			if carry != "" {
				if !appendPiece(carry) {
					return out, true
				}
				carry = ""
			}
			continue
		}
		if carry != "" {
			line = carry + "\n" + line
			carry = ""
		}
		if utf8.RuneCountInString(line) <= maxCustomParaRunes {
			if !appendPiece(line) {
				return out, true
			}
			continue
		}
		pieces := splitParagraph(line)
		if len(pieces) > 0 && utf8.RuneCountInString(pieces[len(pieces)-1]) < minCustomParaRunes {
			carry = pieces[len(pieces)-1]
			pieces = pieces[:len(pieces)-1]
		}
		for _, piece := range pieces {
			if !appendPiece(piece) {
				return out, true
			}
		}
	}
	if carry != "" && !appendPiece(carry) {
		return out, true
	}
	return out, false
}

// splitParagraph cuts one line into pieces of at most maxCustomParaRunes runes,
// preferring a sentence end, then whitespace, so words are not split when the
// text offers a break. Every piece but the last is at least minCustomParaRunes,
// which lets twenty pieces cover an 8000-rune passage.
func splitParagraph(line string) []string {
	runes := []rune(line)
	var out []string
	for len(runes) > maxCustomParaRunes {
		cut := maxCustomParaRunes
		bestSentence := -1
		bestSpace := -1
		for i := maxCustomParaRunes; i >= minCustomParaRunes; i-- {
			if i >= len(runes) {
				continue
			}
			if bestSentence < 0 && (runes[i-1] == '.' || runes[i-1] == '!' || runes[i-1] == '?' || runes[i-1] == ';') && unicode.IsSpace(runes[i]) {
				bestSentence = i
			}
			if bestSpace < 0 && unicode.IsSpace(runes[i-1]) {
				bestSpace = i
			}
		}
		if bestSentence >= 0 {
			cut = bestSentence
		} else if bestSpace >= 0 {
			cut = bestSpace
		}
		piece := strings.TrimSpace(string(runes[:cut]))
		if piece != "" {
			out = append(out, piece)
		}
		runes = []rune(strings.TrimSpace(string(runes[cut:])))
	}
	if rest := strings.TrimSpace(string(runes)); rest != "" {
		out = append(out, rest)
	}
	return out
}

// customArticleHTML renders a cleaned passage as safe article markup. Every
// paragraph is escaped, so pasted text is always shown as text.
func customArticleHTML(text string) (string, bool) {
	paras, truncated := customParagraphs(text)
	if len(paras) == 0 {
		return "", truncated
	}
	var b strings.Builder
	b.WriteString("<article>\n")
	for _, para := range paras {
		b.WriteString("<p>")
		b.WriteString(html.EscapeString(para))
		b.WriteString("</p>\n")
	}
	b.WriteString("</article>")
	return b.String(), truncated
}

// articleFor returns the article markup for the state: the saved custom passage
// when one is present, otherwise the built-in sample. The flags say whether the
// custom passage is in use and whether it was cut to the paragraph cap.
func articleFor(snap readingState) (src string, custom, truncated bool) {
	if strings.TrimSpace(snap.CustomText) != "" {
		if markup, cut := customArticleHTML(snap.CustomText); markup != "" {
			return markup, true, cut
		}
	}
	return articleSource(snap.More), false, false
}
