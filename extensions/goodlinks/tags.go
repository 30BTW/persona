package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxTagRunes bounds a tag filter argument and the tags accepted in page
	// state, matching the goodlinks_tags input schema.
	maxTagRunes = 64
	// maxTagScanPages bounds how many 50-link pages goodlinks_tags may read.
	maxTagScanPages     = 5
	defaultTagScanPages = 2
	tagScanPageSize     = 50
	maxTagLimit         = 50
	defaultTagLimit     = 20
	maxTagOutputRunes   = 90000
	maxTagOutputBytes   = 90000
	maxTagURLLen        = 1000
	maxTagDisplayRunes  = 200
	maxTagTitleRunes    = 500
	maxTagAuthorRunes   = 200
	maxTagIDRunes       = 200
)

// tagStat is one tag's count across the scanned links. Name is the
// deterministic canonical spelling chosen from the observed variants.
type tagStat struct {
	Name    string
	Count   int
	Unread  int
	Starred int
}

// tagScan is the bounded result of reading up to pages 50-link pages from one list.
type tagScan struct {
	List    string
	Links   []link
	Pages   int
	HasMore bool
}

// isInvisibleFormat reports whether r is a BiDi override or a character that
// renders as nothing on its own (zero-width space, BOM, word joiner, soft
// hyphen, invisible math operators). ZWNJ and ZWJ stay because they are part
// of legitimate Persian, Indic and emoji text.
func isInvisibleFormat(r rune) bool {
	switch {
	case isBiDiControl(r):
		return true
	case r == 0x00AD, r == 0x180E, r == 0x200B, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x2061 && r <= 0x2064:
		return true
	default:
		return false
	}
}

// hasAnyFormatChar reports whether s contains any Unicode format character,
// including joiners. URLs never carry format characters, so they fail closed.
func hasAnyFormatChar(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return isBiDiControl(r) || unicode.Is(unicode.Cf, r)
	})
}

// tagHasVisibleRune reports whether a cleaned tag contains a rune a person can
// see, rejecting tags made only of whitespace, controls or invisible formats.
func tagHasVisibleRune(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) && !isInvisibleFormat(r) && !unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// cleanInlineText removes control characters, BiDi overrides and invisible
// format characters, turning line breaks and tabs into spaces so a value stays
// on one line.
func cleanInlineText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// cleanMultilineText removes control characters, BiDi overrides and invisible
// format characters while keeping line breaks for blockquoted Markdown export.
func cleanMultilineText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\u2028' || r == '\u2029':
			return '\n'
		case r == '\t':
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r):
			return -1
		default:
			return r
		}
	}, s)
}

// cleanLibraryTag normalizes a tag returned by GoodLinks for display and
// matching. Control characters, BiDi overrides and invisible format characters
// are dropped.
func cleanLibraryTag(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// normalizeTagFilter validates and cleans a caller-provided tag. The raw value
// must fit maxTagRunes runes, and after cleaning and trimming the tag must be
// non-empty and still within maxTagRunes runes.
func normalizeTagFilter(raw string) (string, bool) {
	if len([]rune(raw)) > maxTagRunes {
		return "", false
	}
	clean := strings.TrimSpace(cleanInlineText(raw))
	if clean == "" || len([]rune(clean)) > maxTagRunes || !tagHasVisibleRune(clean) {
		return "", false
	}
	return clean, true
}

// linkHasTag reports whether item carries tag, matching case-insensitively and
// exactly after cleaning control characters, BiDi overrides and invisible
// format characters.
func linkHasTag(item link, tag string) bool {
	want := foldJSONKey(tag)
	for _, raw := range item.Tags {
		if name := cleanLibraryTag(raw); name != "" && foldJSONKey(name) == want {
			return true
		}
	}
	return false
}

// filterLinksByTag keeps the links that carry tag, preserving scan order.
func filterLinksByTag(links []link, tag string) []link {
	var out []link
	for _, item := range links {
		if linkHasTag(item, tag) {
			out = append(out, item)
		}
	}
	return out
}

// aggregateTags counts each tag once per link. Tags that differ only by case
// are grouped under the lexicographically smallest observed spelling. The
// result is sorted by count descending and then tag name ascending.
func aggregateTags(links []link) []tagStat {
	byKey := map[string]*tagStat{}
	for _, item := range links {
		seen := map[string]bool{}
		unread := !linkIsRead(item)
		for _, raw := range item.Tags {
			name := cleanLibraryTag(raw)
			if name == "" || !tagHasVisibleRune(name) {
				continue
			}
			key := foldJSONKey(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &tagStat{Name: name}
				byKey[key] = st
			} else if name < st.Name {
				st.Name = name
			}
			st.Count++
			if unread {
				st.Unread++
			}
			if item.Starred {
				st.Starred++
			}
		}
	}
	out := make([]tagStat, 0, len(byKey))
	for _, st := range byKey {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func linkIsRead(item link) bool {
	return item.ReadAt != nil && *item.ReadAt != ""
}

// scanTagLinks reads up to pages pages of at most 50 links from list,
// deduplicating link IDs across pages. The next offset advances by the number
// of items actually returned, so a sparse page does not skip links. It stops
// on the first empty page even when the server reports more, and records
// whether the last scanned page reported more pages.
func scanTagLinks(ctx context.Context, c *client, list string, pages int) (tagScan, error) {
	out := tagScan{List: list}
	seen := map[string]bool{}
	offset := 0
	for page := 0; page < pages; page++ {
		batch, err := c.listLinks(ctx, list, offset, tagScanPageSize)
		if err != nil {
			return tagScan{}, err
		}
		out.Pages++
		if len(batch.Data) == 0 {
			out.HasMore = false
			break
		}
		for _, item := range batch.Data {
			if item.ID == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			out.Links = append(out.Links, item)
		}
		offset += len(batch.Data)
		out.HasMore = batch.HasMore
		if !batch.HasMore {
			break
		}
	}
	return out, nil
}

func scanCounts(links []link) (total, unread, starred, highlighted int) {
	for _, item := range links {
		total++
		if !linkIsRead(item) {
			unread++
		}
		if item.Starred {
			starred++
		}
		if item.Highlighted {
			highlighted++
		}
	}
	return total, unread, starred, highlighted
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatTagsSummary renders the deterministic tag ranking for goodlinks_tags.
func formatTagsSummary(scan tagScan, tags []tagStat, limit int) string {
	total, unread, starred, highlighted := scanCounts(scan.Links)
	var b strings.Builder
	fmt.Fprintf(&b, "GoodLinks tags | list: %s | pages scanned: %d | articles scanned: %d | unread: %d | starred: %d | highlighted: %d | more pages: %s\n",
		scan.List, scan.Pages, total, unread, starred, highlighted, yesNo(scan.HasMore))
	if len(tags) == 0 {
		b.WriteString("No tags found in the scanned articles.\n")
		return b.String()
	}
	shown := tags
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, ts := range shown {
		fmt.Fprintf(&b, "- %s: %d articles (unread: %d, starred: %d)\n",
			clipText(ts.Name, maxTagDisplayRunes), ts.Count, ts.Unread, ts.Starred)
	}
	if len(tags) > len(shown) {
		fmt.Fprintf(&b, "Showing top %d of %d tags; raise limit to see more.\n", len(shown), len(tags))
	}
	return b.String()
}

// formatTagLinks renders the articles that carry one tag for goodlinks_tags.
func formatTagLinks(scan tagScan, tag string, limit int) string {
	matched := filterLinksByTag(scan.Links, tag)
	total, unread, starred, highlighted := scanCounts(scan.Links)
	var b strings.Builder
	fmt.Fprintf(&b, "GoodLinks tag %q | list: %s | pages scanned: %d | articles scanned: %d | unread: %d | starred: %d | highlighted: %d | matched: %d | more pages: %s\n",
		clipText(tag, maxTagRunes), scan.List, scan.Pages, total, unread, starred, highlighted, len(matched), yesNo(scan.HasMore))
	if len(matched) == 0 {
		fmt.Fprintf(&b, "No links with tag %q in the scanned articles.\n", clipText(tag, maxTagRunes))
		return b.String()
	}
	shown := matched
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, item := range shown {
		id := clipText(strings.TrimSpace(cleanInlineText(item.ID)), maxTagIDRunes)
		title := clipText(strings.TrimSpace(cleanInlineText(item.Title)), maxTagTitleRunes)
		if title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(&b, "- Link %s: %s\n", id, title)
		author := clipText(strings.TrimSpace(cleanInlineText(item.Author)), maxTagAuthorRunes)
		if author == "" {
			author = "unknown"
		}
		url := safeArticleURL(item.URL)
		if url == "" || len(url) > maxTagURLLen {
			url = "none"
		}
		fmt.Fprintf(&b, "  Author: %s | read: %s | starred: %s | highlighted: %s | url: %s\n",
			author, yesNo(linkIsRead(item)), yesNo(item.Starred), yesNo(item.Highlighted), url)
	}
	if len(matched) > len(shown) {
		fmt.Fprintf(&b, "Showing first %d of %d matched links; raise limit to see more.\n", len(shown), len(matched))
	}
	return b.String()
}

// clipRunesBytes clips s to at most maxRunes runes and maxBytes UTF-8 bytes.
func clipRunesBytes(s string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = utf8.RuneLen(utf8.RuneError)
		}
		if b.Len()+size > maxBytes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// clipOutput bounds text to both maxRunes characters and maxBytes UTF-8 bytes,
// appending an ellipsis when anything is cut.
func clipOutput(text string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	limitRunes := maxRunes - utf8.RuneCountInString(ellipsis)
	limitBytes := maxBytes - len(ellipsis)
	if limitRunes < 0 || limitBytes < 0 {
		return clipRunesBytes(text, maxRunes, maxBytes)
	}
	return clipRunesBytes(text, limitRunes, limitBytes) + ellipsis
}
