package main

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxOPMLBytes and maxOPMLRunes bound the complete OPML document in both
	// bytes and characters.
	maxOPMLBytes = 2000
	maxOPMLRunes = 2000
	// Per-attribute bounds keep one outline small enough that any single valid
	// subscription fits inside the document limit on its own.
	maxOPMLTitleRunes   = 200
	maxOPMLTitleBytes   = 400
	maxOPMLGroupRunes   = 60
	maxOPMLGroupBytes   = 120
	maxOPMLURLLen       = 700
	maxOPMLEscapedTitle = 250
	maxOPMLEscapedGroup = 100
	maxOPMLEscapedURL   = 600
	maxOPMLEscapedHTML  = 250

	opmlHeader = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<opml version=\"2.0\">\n<head><title>FreshRSS subscriptions</title></head>\n<body>\n"
	opmlFooter = "</body>\n</opml>"
)

// cleanXMLText strips XML 1.0 illegal control characters, BiDi overrides and
// invisible format characters (all Unicode Cf except the legitimate joiners
// ZWNJ and ZWJ), turning tabs and line breaks into spaces so an attribute
// value stays on one line.
func cleanXMLText(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r) || (unicode.Is(unicode.Cf, r) && !isKeptJoiner(r)):
			return -1
		case r == 0xFFFE || r == 0xFFFF:
			return -1
		default:
			return r
		}
	}, s)
}

// escapeXMLAttr escapes the five XML attribute characters strictly.
func escapeXMLAttr(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// clipForXML cleans and collapses a raw attribute value, clips it to maxRunes
// and maxBytes with an ellipsis when shortened, and then trims further until
// its escaped form fits maxEscBytes without cutting an entity in half.
func clipForXML(raw string, maxRunes, maxBytes, maxEscBytes int) string {
	cleaned := strings.Join(strings.Fields(cleanXMLText(raw)), " ")
	if cleaned == "" {
		return ""
	}
	clipped := cleaned
	if utf8.RuneCountInString(clipped) > maxRunes || len(clipped) > maxBytes {
		if maxRunes > 1 && maxBytes > len("…") {
			clipped = strings.TrimSpace(clipRunesBytes(cleaned, maxRunes-1, maxBytes-len("…"))) + "…"
		} else {
			clipped = strings.TrimSpace(clipRunesBytes(cleaned, maxRunes, maxBytes))
		}
	}
	for clipped != "" && len(escapeXMLAttr(clipped)) > maxEscBytes {
		r := []rune(clipped)
		clipped = strings.TrimRight(string(r[:len(r)-1]), " ")
	}
	return clipped
}

type opmlEntry struct {
	title   string
	xmlURL  string
	htmlURL string
	group   string
	id      string
}

type opmlGroup struct {
	key     string
	name    string
	entries []opmlEntry
}

// opmlExport is one generated OPML document and the counts that describe it.
// Total is the number of exportable subscriptions (valid https xmlUrl), Skipped
// the number dropped for lacking one, Shown the outlines written to XML and
// Truncated whether Shown is below Total.
type opmlExport struct {
	XML       string
	Shown     int
	Total     int
	Skipped   int
	Truncated bool
}

func outlineXML(e opmlEntry) string {
	title := escapeXMLAttr(e.title)
	var b strings.Builder
	b.WriteString(`<outline type="rss" text="`)
	b.WriteString(title)
	b.WriteString(`" title="`)
	b.WriteString(title)
	b.WriteString(`" xmlUrl="`)
	b.WriteString(escapeXMLAttr(e.xmlURL))
	b.WriteString(`"`)
	if e.htmlURL != "" {
		b.WriteString(` htmlUrl="`)
		b.WriteString(escapeXMLAttr(e.htmlURL))
		b.WriteString(`"`)
	}
	b.WriteString("/>")
	return b.String()
}

func renderOPML(groups []opmlGroup, included []int) string {
	var b strings.Builder
	b.WriteString(opmlHeader)
	for gi := range groups {
		n := included[gi]
		if n <= 0 {
			continue
		}
		g := &groups[gi]
		if g.key == "" {
			for _, e := range g.entries[:n] {
				b.WriteString(outlineXML(e))
				b.WriteByte('\n')
			}
			continue
		}
		name := escapeXMLAttr(g.name)
		b.WriteString(`<outline text="`)
		b.WriteString(name)
		b.WriteString(`" title="`)
		b.WriteString(name)
		b.WriteString("\">\n")
		for _, e := range g.entries[:n] {
			b.WriteString(outlineXML(e))
			b.WriteByte('\n')
		}
		b.WriteString("</outline>\n")
	}
	b.WriteString(opmlFooter)
	return b.String()
}

// isXML10Char reports whether r is allowed by the XML 1.0 Char production.
// Surrogates, controls outside tab/newline/carriage return, U+FFFE and U+FFFF
// are not allowed.
func isXML10Char(r rune) bool {
	switch {
	case r == '\t' || r == '\n' || r == '\r':
		return true
	case r >= 0x20 && r <= 0xD7FF:
		return true
	case r >= 0xE000 && r <= 0xFFFD:
		return true
	case r >= 0x10000 && r <= 0x10FFFF:
		return true
	default:
		return false
	}
}

// validXML10String reports whether every rune of s is a legal XML 1.0
// character. A URL that is not legal XML 1.0 is rejected rather than rewritten.
func validXML10String(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !isXML10Char(r) {
			return false
		}
	}
	return true
}

// buildOPML renders subscriptions as a standard OPML 2.0 document grouped by
// category. Only validated https xmlUrl entries that are legal XML 1.0 are
// included (a safe https htmlUrl is optional and omitted when illegal), entries
// are sorted deterministically, attributes are strictly escaped, and whole
// outlines are added only while the complete document stays within maxOPMLRunes
// characters and maxOPMLBytes bytes.
func buildOPML(items []subscription) opmlExport {
	skipped := 0
	entries := make([]opmlEntry, 0, len(items))
	for _, item := range items {
		xmlURL := safeHTTPSURL(item.URL)
		if xmlURL == "" || !validXML10String(xmlURL) || len(xmlURL) > maxOPMLURLLen || len(escapeXMLAttr(xmlURL)) > maxOPMLEscapedURL {
			skipped++
			continue
		}
		htmlURL := safeHTTPSURL(item.HTMLURL)
		if htmlURL != "" && (!validXML10String(htmlURL) || len(htmlURL) > maxOPMLURLLen || len(escapeXMLAttr(htmlURL)) > maxOPMLEscapedHTML) {
			htmlURL = ""
		}
		title := clipForXML(item.Title, maxOPMLTitleRunes, maxOPMLTitleBytes, maxOPMLEscapedTitle)
		if title == "" {
			title = clipForXML(hostnameOf(xmlURL), maxOPMLTitleRunes, maxOPMLTitleBytes, maxOPMLEscapedTitle)
		}
		if title == "" {
			title = "(untitled)"
		}
		group := ""
		if labels := subscriptionCategoryLabels(item); len(labels) > 0 {
			group = clipForXML(labels[0], maxOPMLGroupRunes, maxOPMLGroupBytes, maxOPMLEscapedGroup)
		}
		entries = append(entries, opmlEntry{
			title:   title,
			xmlURL:  xmlURL,
			htmlURL: htmlURL,
			group:   group,
			id:      clipText(strings.TrimSpace(cleanInlineText(item.ID)), maxFeedIDRunes),
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		ga, gb := strings.ToLower(a.group), strings.ToLower(b.group)
		if (ga == "") != (gb == "") {
			return ga != ""
		}
		if ga != gb {
			return ga < gb
		}
		la, lb := strings.ToLower(a.title), strings.ToLower(b.title)
		if la != lb {
			return la < lb
		}
		return a.id < b.id
	})
	byKey := map[string]int{}
	var groups []opmlGroup
	for _, e := range entries {
		key := strings.ToLower(e.group)
		gi, ok := byKey[key]
		if !ok {
			gi = len(groups)
			byKey[key] = gi
			groups = append(groups, opmlGroup{key: key, name: e.group})
		}
		if e.group != "" && (groups[gi].name == "" || e.group < groups[gi].name) {
			groups[gi].name = e.group
		}
		groups[gi].entries = append(groups[gi].entries, e)
	}
	included := make([]int, len(groups))
	shown := 0
	total := len(entries)
	for gi := range groups {
		for range groups[gi].entries {
			included[gi]++
			xml := renderOPML(groups, included)
			if len(xml) > maxOPMLBytes || utf8.RuneCountInString(xml) > maxOPMLRunes {
				included[gi]--
				return opmlExport{
					XML:       renderOPML(groups, included),
					Shown:     shown,
					Total:     total,
					Skipped:   skipped,
					Truncated: shown < total,
				}
			}
			shown++
		}
	}
	return opmlExport{XML: renderOPML(groups, included), Shown: shown, Total: total, Skipped: skipped, Truncated: shown < total}
}
