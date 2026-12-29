package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxTagRunes bounds a tag filter argument and the tags accepted in page
	// state, matching the karakeep_tags input schema.
	maxTagRunes = 64
	// maxTagScanPages bounds how many 50-bookmark pages karakeep_tags may read.
	maxTagScanPages     = 5
	defaultTagScanPages = 2
	// tagScanPageSize reuses the existing Karakeep page limit.
	tagScanPageSize    = maxBookmarkLimit
	maxTagLimit        = 50
	defaultTagLimit    = 20
	maxTagOutputRunes  = 90000
	maxTagOutputBytes  = 90000
	maxTagURLLen       = 1000
	maxTagDisplayRunes = 200
	maxTagTitleRunes   = 500
	maxTagNoteRunes    = 500
	maxTagSummaryRunes = 500
	maxTagIDRunes      = maxBookmarkIDBytes
)

// tagStat is one tag's counts across the scanned bookmarks. Name is the
// deterministic canonical spelling chosen from the observed variants.
type tagStat struct {
	Name       string
	Count      int
	Favourited int
	Archived   int
}

// tagScan is the bounded result of reading up to pages pages of 50 bookmarks
// through Karakeep's cursor pagination.
type tagScan struct {
	Bookmarks []bookmark
	Pages     int
	HasMore   bool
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
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029' || r == '\u0085':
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
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\u2028' || r == '\u2029' || r == '\u0085':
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

// cleanBookmarkTag normalizes a tag returned by Karakeep for display and
// matching. Control characters, BiDi overrides and invisible format characters
// are dropped.
func cleanBookmarkTag(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// normalizeTagFilter validates and cleans a caller-provided tag. The raw value
// must fit maxTagRunes runes, and after cleaning and trimming the tag must be
// non-empty and still within maxTagRunes runes with at least one visible rune.
func normalizeTagFilter(raw string) (string, bool) {
	if !utf8.ValidString(raw) || len([]rune(raw)) > maxTagRunes {
		return "", false
	}
	clean := strings.TrimSpace(cleanInlineText(raw))
	if clean == "" || len([]rune(clean)) > maxTagRunes || !tagHasVisibleRune(clean) {
		return "", false
	}
	return clean, true
}

type karakeepTag struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// bookmarkTagNames decodes the tag objects Karakeep returns on each bookmark.
// Malformed entries are ignored so one bad tag never fails a bounded scan.
func bookmarkTagNames(item bookmark) []string {
	raw := bytes.TrimSpace(item.Tags)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		trimmed := bytes.TrimSpace(entry)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		var name string
		if trimmed[0] == '"' {
			if err := json.Unmarshal(trimmed, &name); err != nil {
				continue
			}
		} else {
			var tag karakeepTag
			if err := json.Unmarshal(trimmed, &tag); err != nil {
				continue
			}
			name = tag.Name
		}
		names = append(names, name)
	}
	return names
}

// bookmarkHasTag reports whether item carries tag, matching case-insensitively
// and exactly after cleaning control characters, BiDi overrides and invisible
// format characters.
func bookmarkHasTag(item bookmark, tag string) bool {
	want := foldJSONKey(tag)
	for _, raw := range bookmarkTagNames(item) {
		if name := cleanBookmarkTag(raw); name != "" && foldJSONKey(name) == want {
			return true
		}
	}
	return false
}

// filterBookmarksByTag keeps the bookmarks that carry tag, preserving scan order.
func filterBookmarksByTag(bookmarks []bookmark, tag string) []bookmark {
	var out []bookmark
	for _, item := range bookmarks {
		if bookmarkHasTag(item, tag) {
			out = append(out, item)
		}
	}
	return out
}

// filterScanBookmarks applies the archive and favourite filters to the scanned
// bookmarks. Archived bookmarks stay included only when includeArchived is true;
// favouritedOnly keeps only favourite bookmarks.
func filterScanBookmarks(bookmarks []bookmark, favouritedOnly, includeArchived bool) []bookmark {
	out := make([]bookmark, 0, len(bookmarks))
	for _, item := range bookmarks {
		if !includeArchived && item.Archived {
			continue
		}
		if favouritedOnly && !item.Favourited {
			continue
		}
		out = append(out, item)
	}
	return out
}

// aggregateTags counts each tag once per bookmark. Tags that differ only by case
// are grouped under the lexicographically smallest observed spelling. The
// result is sorted by count descending and then lowercase name ascending with
// the exact spelling as the final tie-breaker.
func aggregateTags(bookmarks []bookmark) []tagStat {
	byKey := map[string]*tagStat{}
	for _, item := range bookmarks {
		seen := map[string]bool{}
		for _, raw := range bookmarkTagNames(item) {
			name := cleanBookmarkTag(raw)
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
			if item.Favourited {
				st.Favourited++
			}
			if item.Archived {
				st.Archived++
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
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// scanTagBookmarks reads up to pages pages of 50 bookmarks through Karakeep's
// cursor pagination, deduplicating bookmark IDs across pages. An empty page
// stops the scan even when the server reports a cursor, an invalid or repeated
// cursor stops it without looping, and HasMore reports whether the last scanned
// page offered a valid next cursor.
func scanTagBookmarks(ctx context.Context, c *client, pages int) (tagScan, error) {
	out := tagScan{}
	seenIDs := map[string]bool{}
	seenCursors := map[string]bool{}
	cursor := ""
	for page := 0; page < pages; page++ {
		batch, err := c.bookmarks(ctx, "", cursor, tagScanPageSize)
		if err != nil {
			return tagScan{}, err
		}
		out.Pages++
		if len(batch.Bookmarks) == 0 {
			out.HasMore = false
			break
		}
		for _, item := range batch.Bookmarks {
			if validID(item.ID) != nil || seenIDs[item.ID] {
				continue
			}
			seenIDs[item.ID] = true
			out.Bookmarks = append(out.Bookmarks, item)
		}
		next := ""
		if batch.NextCursor != nil {
			next = *batch.NextCursor
		}
		if next == "" || validCursor(next) != nil {
			out.HasMore = false
			break
		}
		if next == cursor || seenCursors[next] {
			out.HasMore = false
			break
		}
		seenCursors[next] = true
		out.HasMore = true
		cursor = next
	}
	return out, nil
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatTagsSummary renders the deterministic tag ranking for karakeep_tags.
func formatTagsSummary(scan tagScan, counted []bookmark, favouritedOnly, includeArchived bool, limit int, token string) string {
	tags := aggregateTags(counted)
	var b strings.Builder
	fmt.Fprintf(&b, "Karakeep tags | pages scanned: %d | bookmarks scanned: %d | counted: %d | favourited only: %s | archived included: %s | more pages: %s\n",
		scan.Pages, len(scan.Bookmarks), len(counted), yesNo(favouritedOnly), yesNo(includeArchived), yesNo(scan.HasMore))
	if len(tags) == 0 {
		b.WriteString("No tags found in the scanned bookmarks.\n")
		return b.String()
	}
	shown := tags
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, ts := range shown {
		fmt.Fprintf(&b, "- %s: %d bookmarks (favourite: %d, archived: %d)\n",
			clipText(redactSecrets(ts.Name, token), maxTagDisplayRunes), ts.Count, ts.Favourited, ts.Archived)
	}
	if len(tags) > len(shown) {
		fmt.Fprintf(&b, "Showing top %d of %d tags; raise limit to see more.\n", len(shown), len(tags))
	}
	return b.String()
}

// formatTagBookmarks renders the bookmarks that carry one tag for karakeep_tags.
func formatTagBookmarks(scan tagScan, counted []bookmark, tag string, favouritedOnly, includeArchived bool, limit int, token string) string {
	matched := filterBookmarksByTag(counted, tag)
	displayTag := clipText(redactSecrets(tag, token), maxTagRunes)
	var b strings.Builder
	fmt.Fprintf(&b, "Karakeep tag %q | pages scanned: %d | bookmarks scanned: %d | counted: %d | matched: %d | favourited only: %s | archived included: %s | more pages: %s\n",
		displayTag, scan.Pages, len(scan.Bookmarks), len(counted), len(matched), yesNo(favouritedOnly), yesNo(includeArchived), yesNo(scan.HasMore))
	if len(matched) == 0 {
		fmt.Fprintf(&b, "No bookmarks with tag %q in the scanned bookmarks.\n", displayTag)
		return b.String()
	}
	shown := matched
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, item := range shown {
		writeTagBookmark(&b, item, token)
	}
	if len(matched) > len(shown) {
		fmt.Fprintf(&b, "Showing first %d of %d matched bookmarks; raise limit to see more.\n", len(shown), len(matched))
	}
	return b.String()
}

// writeTagBookmark writes one bounded, sanitized bookmark summary. Titles,
// notes and summaries are cleaned to single lines, secrets are redacted, and
// only https URLs without credentials are emitted.
func writeTagBookmark(b *strings.Builder, item bookmark, token string) {
	title := clipText(redactSecrets(cleanInlineText(item.displayTitle()), token), maxTagTitleRunes)
	if title == "" {
		title = "(untitled)"
	}
	fmt.Fprintf(b, "- %s\n", title)
	kind := clipText(redactSecrets(cleanInlineText(item.kind()), token), 100)
	if kind == "" {
		kind = "unknown"
	}
	fmt.Fprintf(b, "  ID: %s | type: %s | favourite: %s | archived: %s\n",
		clipText(redactSecrets(sanitizeSingleLine(item.ID), token), maxTagIDRunes), kind, yesNo(item.Favourited), yesNo(item.Archived))
	url := "none"
	if safe, ok := safeHTTPSURL(item.link()); ok && len(safe) <= maxTagURLLen {
		if redacted := clipText(redactSecrets(safe, token), maxTagURLLen); redacted != "" {
			url = redacted
		}
	}
	fmt.Fprintf(b, "  URL: %s\n", url)
	if summary := clipText(redactSecrets(cleanInlineText(item.Summary), token), maxTagSummaryRunes); summary != "" {
		fmt.Fprintf(b, "  Summary: %s\n", summary)
	}
	if note := clipText(redactSecrets(cleanInlineText(item.Note), token), maxTagNoteRunes); note != "" {
		fmt.Fprintf(b, "  Note: %s\n", note)
	}
}

// safeHTTPSURL returns a normalized https URL without credentials, control,
// BiDi or invisible format characters.
func safeHTTPSURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || hasAnyFormatChar(trimmed) {
		return "", false
	}
	out, ok := normalizedHTTPSLink(trimmed)
	if !ok {
		return "", false
	}
	u, err := url.Parse(out)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "." || host == ".." || strings.Contains(host, "%") {
		return "", false
	}
	return out, true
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
