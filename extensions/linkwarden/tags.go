package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxTagRunes bounds a tag filter argument and the tags accepted in page
	// state, matching the linkwarden_tags input schema.
	maxTagRunes = 64
	// maxTagScanPages bounds how many cursor pages linkwarden_tags may read.
	maxTagScanPages       = 5
	defaultTagScanPages   = 2
	maxTagLimit           = 50
	defaultTagLimit       = 20
	maxTagOutputRunes     = 90000
	maxTagOutputBytes     = 90000
	maxTagURLLen          = 1000
	maxTagDisplayRunes    = 200
	maxTagTitleRunes      = 500
	maxTagCollectionRunes = 200
	maxTagSummaryRunes    = 500
	maxTagNoteRunes       = 500
	// maxQuickTags bounds the popular tag controls on the list page so the
	// view stays well inside the 300-component limit.
	maxQuickTags = 4
	// tagAllValue is the non-empty sentinel for the "all tags" segmented
	// choice, because the wire omits an empty segmented value. Its trailing
	// space cannot occur in a normalized tag, so no real tag collides with it.
	tagAllValue = "__all__ "
	// tagActionPrefix and detailActionPrefix carry values in action ids for
	// apps before UI version 4, which drop Action.Values.
	tagActionPrefix    = "tag:"
	detailActionPrefix = "detail:"
	// minActionValuesUIVersion is the first UI version that sends Action.Values.
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion, minEmptyUIVersion and minCodeUIVersion are the
	// first UI versions that know the segmented, empty and code components.
	// Older apps get buttons, secondary text, or code-styled text instead.
	minSegmentedUIVersion = 2
	minEmptyUIVersion     = 3
	minCodeUIVersion      = 4
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown highlight
	// export to the view's per-string limit in both bytes and characters.
	maxMarkdownBytes      = 2000
	maxMarkdownRunes      = 2000
	maxMarkdownTitleRunes = 200
	maxMarkdownTitleBytes = 400
	maxMarkdownURLBytes   = 1000
	maxMarkdownNoteRunes  = 250
	maxMarkdownNoteBytes  = 500
)

// tagStat is one tag's bookmark count across the scanned bookmarks. Name is
// the deterministic canonical spelling chosen from the observed variants.
type tagStat struct {
	Name  string
	Count int
}

// tagScan is the bounded result of reading up to pages pages through
// Linkwarden's cursor pagination.
type tagScan struct {
	Bookmarks []link
	Pages     int
	HasMore   bool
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

// cleanTagName normalizes a bookmark tag for display and matching.
func cleanTagName(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// redactTagName cleans and redacts a bookmark tag before aggregation, matching
// or rendering.
func redactTagName(raw, token string) string {
	return strings.TrimSpace(redactSecrets(cleanInlineText(raw), token))
}

// tagContainsSecret reports whether redacting a tag would change it, meaning
// it carries the API key, a proxy credential, an auth header or URL userinfo.
func tagContainsSecret(tag, token string) bool {
	clean := cleanTagName(tag)
	return clean != "" && redactSecrets(clean, token) != clean
}

type linkTag struct {
	ID   json.RawMessage `json:"id"`
	Name string          `json:"name"`
}

// linkTagNames decodes the tags Linkwarden returns on a bookmark, accepting
// both tag objects and plain strings. Malformed entries are ignored so one bad
// tag never fails a bounded scan.
func linkTagNames(item link) []string {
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
			var tag linkTag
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
// and exactly after cleaning and redaction.
func bookmarkHasTag(item link, tag, token string) bool {
	want := foldKey(tag)
	for _, raw := range linkTagNames(item) {
		if name := redactTagName(raw, token); name != "" && foldKey(name) == want {
			return true
		}
	}
	return false
}

// filterBookmarksByTag keeps the bookmarks that carry tag, preserving scan order.
func filterBookmarksByTag(bookmarks []link, tag, token string) []link {
	var out []link
	for _, item := range bookmarks {
		if bookmarkHasTag(item, tag, token) {
			out = append(out, item)
		}
	}
	return out
}

// aggregateTags counts each redacted tag once per bookmark. Tags that differ
// only by case are grouped under the lexicographically smallest observed
// spelling. The result is sorted by count descending, lowercase name ascending
// and finally the exact spelling.
func aggregateTags(bookmarks []link, token string) []tagStat {
	byKey := map[string]*tagStat{}
	for _, item := range bookmarks {
		seen := map[string]bool{}
		for _, raw := range linkTagNames(item) {
			name := redactTagName(raw, token)
			if name == "" || !tagHasVisibleRune(name) {
				continue
			}
			key := foldKey(name)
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
		}
	}
	return sortedTagStats(byKey)
}

// aggregateSafeTags counts only tags that are unchanged by redaction and fit
// maxTagRunes. The list page quick filter skips secret-bearing or oversized
// tags instead of putting them in state or action values.
func aggregateSafeTags(bookmarks []link, token string) []tagStat {
	byKey := map[string]*tagStat{}
	for _, item := range bookmarks {
		seen := map[string]bool{}
		for _, raw := range linkTagNames(item) {
			cleaned := cleanTagName(raw)
			if cleaned == "" || !tagHasVisibleRune(cleaned) || utf8.RuneCountInString(cleaned) > maxTagRunes {
				continue
			}
			redacted := redactSecrets(cleaned, token)
			if redacted != cleaned {
				continue
			}
			key := foldKey(cleaned)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &tagStat{Name: cleaned}
				byKey[key] = st
			} else if cleaned < st.Name {
				st.Name = cleaned
			}
			st.Count++
		}
	}
	return sortedTagStats(byKey)
}

func sortedTagStats(byKey map[string]*tagStat) []tagStat {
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

// scanTagBookmarks reuses collectSearch's bounded cursor pagination and
// deduplicates bookmark IDs across pages.
func scanTagBookmarks(ctx context.Context, c *client, collectionID int64, pages int) (tagScan, error) {
	items, serverMore, scanned, err := collectSearchPages(ctx, c, "", collectionID, pages)
	if err != nil {
		return tagScan{}, err
	}
	out := tagScan{Pages: scanned, HasMore: serverMore}
	seen := map[int64]bool{}
	for _, item := range items {
		if item.ID <= 0 || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out.Bookmarks = append(out.Bookmarks, item)
	}
	return out, nil
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatTagsSummary renders the deterministic tag ranking for linkwarden_tags.
func formatTagsSummary(scan tagScan, limit int, token string) string {
	tags := aggregateTags(scan.Bookmarks, token)
	var b strings.Builder
	fmt.Fprintf(&b, "Linkwarden tags | pages scanned: %d | bookmarks scanned: %d | more pages: %s\n",
		scan.Pages, len(scan.Bookmarks), yesNo(scan.HasMore))
	if len(tags) == 0 {
		b.WriteString("No tags found in the scanned bookmarks.\n")
		return b.String()
	}
	shown := tags
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, ts := range shown {
		fmt.Fprintf(&b, "- %s: %d bookmarks\n", clipText(ts.Name, maxTagDisplayRunes), ts.Count)
	}
	if len(tags) > len(shown) {
		fmt.Fprintf(&b, "Showing top %d of %d tags; raise limit to see more.\n", len(shown), len(tags))
	}
	return b.String()
}

// formatTagBookmarks renders the bookmarks that carry one tag for linkwarden_tags.
func formatTagBookmarks(scan tagScan, tag string, limit int, token string) string {
	matched := filterBookmarksByTag(scan.Bookmarks, tag, token)
	displayTag := clipText(tag, maxTagRunes)
	var b strings.Builder
	fmt.Fprintf(&b, "Linkwarden tag %q | pages scanned: %d | bookmarks scanned: %d | matched: %d | more pages: %s\n",
		displayTag, scan.Pages, len(scan.Bookmarks), len(matched), yesNo(scan.HasMore))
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
// notes and descriptions are redacted, and only safe https URLs without
// credentials are emitted; otherwise the URL is reported as none.
func writeTagBookmark(b *strings.Builder, item link, token string) {
	title := clipText(linkTitleFor(item, token), maxTagTitleRunes)
	if title == "" {
		title = "(untitled)"
	}
	fmt.Fprintf(b, "- %s\n", title)
	fmt.Fprintf(b, "  ID: %d", item.ID)
	if item.Collection != nil {
		if name := clipText(redactInline(item.Collection.Name, token), maxTagCollectionRunes); name != "" {
			b.WriteString(" | collection: " + name)
		}
	}
	b.WriteString("\n")
	url := "none"
	if safe, ok := safeHTTPSURL(item.URL, token); ok && len(safe) <= maxTagURLLen {
		url = safe
	}
	fmt.Fprintf(b, "  URL: %s\n", url)
	if summary := clipText(redactInline(item.Description, token), maxTagSummaryRunes); summary != "" {
		fmt.Fprintf(b, "  Summary: %s\n", summary)
	}
	if note := clipText(redactInline(item.Note, token), maxTagNoteRunes); note != "" {
		fmt.Fprintf(b, "  Note: %s\n", note)
	}
}
