package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// maxTagRunes bounds a tag filter argument and the tags accepted in page
	// state, matching the raindrop_tags input schema.
	maxTagRunes = 60
	// maxTagScanPages bounds how many 50-bookmark pages raindrop_tags may read.
	maxTagScanPages     = searchPagesMost
	defaultTagScanPages = 2
	tagScanPageSize     = 50
	maxTagLimit         = 50
	defaultTagLimit     = 20
	maxTagOutputRunes   = 90000
	maxTagOutputBytes   = 90000
	maxTagURLLen        = 1000
	maxTagDisplayRunes  = 200
	maxTagTitleRunes    = 500
	maxTagExcerptRunes  = 700
	maxTagNoteRunes     = 1000
	maxCollectionRunes  = 200
)

// tagStat is one tag's count across the scanned bookmarks. Name is the
// deterministic canonical spelling chosen from the observed variants.
type tagStat struct {
	Name    string
	Count   int
	Starred int
}

// tagBookmark is a bookmark after cleaning and credential redaction, so tag
// aggregation, tag matching and output all operate on already-redacted data.
type tagBookmark struct {
	ID        int64
	Title     string
	Important bool
	Link      string
	Tags      []string
	Excerpt   string
	Note      string
}

// tagScan is the bounded result of reading up to pages 50-bookmark pages from
// one collection.
type tagScan struct {
	CollectionID  int64
	Bookmarks     []tagBookmark
	Pages         int
	HasMore       bool
	ImportantOnly bool
}

// cleanLibraryTag normalizes a tag returned by Raindrop for display and
// matching. Control characters, BiDi overrides and invisible format characters
// are dropped.
func cleanLibraryTag(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// tagMatchKey folds a tag to a case-insensitive exact-match key. A single
// leading '#' is ignored, matching raindrop_search's tag matching.
func tagMatchKey(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimSpace(strings.TrimPrefix(name, "#"))
	return foldKey(name)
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
	if key := tagMatchKey(clean); key == "" || !tagHasVisibleRune(key) {
		return "", false
	}
	return clean, true
}

// redactBookmark builds the redacted view of one bookmark before aggregation,
// filtering or rendering. Credential-bearing URLs are cleared entirely.
func redactBookmark(item raindrop, token string) tagBookmark {
	out := tagBookmark{
		ID:        item.ID,
		Important: item.Important,
		Link:      safeDisplayLink(item.Link, token),
	}
	out.Title = strings.TrimSpace(cleanInlineText(redactSecrets(cleanInlineText(item.Title), token)))
	for _, raw := range item.Tags {
		name := strings.TrimSpace(redactSecrets(cleanInlineText(raw), token))
		if name == "" || !tagHasVisibleRune(name) || tagMatchKey(name) == "" {
			continue
		}
		out.Tags = append(out.Tags, name)
	}
	out.Excerpt = strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(item.Excerpt), token)))
	out.Note = strings.TrimSpace(cleanMultilineText(redactSecrets(cleanMultilineText(item.Note), token)))
	return out
}

// bookmarkTagNames returns the cleaned, redacted tag names of one bookmark.
func bookmarkTagNames(tags []string, token string) []string {
	var out []string
	for _, raw := range tags {
		name := strings.TrimSpace(redactSecrets(cleanInlineText(raw), token))
		if name == "" || !tagHasVisibleRune(name) || tagMatchKey(name) == "" {
			continue
		}
		out = append(out, name)
	}
	return out
}

// bookmarkHasTag reports whether item carries tag, matching case-insensitively
// and exactly against redacted tag names. Matching against redacted tags keeps
// a secret tag from being probed through the tag filter.
func bookmarkHasTag(item raindrop, tag, token string) bool {
	want := tagMatchKey(tag)
	if want == "" {
		return false
	}
	for _, name := range bookmarkTagNames(item.Tags, token) {
		if tagMatchKey(name) == want {
			return true
		}
	}
	return false
}

// filterBookmarksByTag keeps the bookmarks that carry tag, preserving scan order.
func filterBookmarksByTag(bookmarks []tagBookmark, tag string) []tagBookmark {
	want := tagMatchKey(tag)
	if want == "" {
		return nil
	}
	var out []tagBookmark
	for _, item := range bookmarks {
		for _, name := range item.Tags {
			if tagMatchKey(name) == want {
				out = append(out, item)
				break
			}
		}
	}
	return out
}

// filterImportantBookmarks keeps only starred bookmarks.
func filterImportantBookmarks(bookmarks []tagBookmark) []tagBookmark {
	out := make([]tagBookmark, 0, len(bookmarks))
	for _, item := range bookmarks {
		if item.Important {
			out = append(out, item)
		}
	}
	return out
}

// aggregateTags counts each tag once per bookmark. Tags that differ only by
// case are grouped under the lexicographically smallest observed spelling. The
// result is sorted by bookmark count descending, lowercase tag name ascending
// and original name ascending.
func aggregateTags(bookmarks []tagBookmark) []tagStat {
	byKey := map[string]*tagStat{}
	for _, item := range bookmarks {
		seen := map[string]bool{}
		for _, name := range item.Tags {
			key := tagMatchKey(name)
			if key == "" || seen[key] {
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
			if item.Important {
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
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// scanTagBookmarks reads up to pages pages of 50 bookmarks through the same
// bounded c.search path raindrop_search uses, deduplicates bookmark IDs across
// pages and redacts every field before it is aggregated or rendered.
func scanTagBookmarks(ctx context.Context, c *apiClient, collectionID int64, pages int) (tagScan, error) {
	result, err := c.search(ctx, collectionID, "", "", 0, pages)
	if err != nil {
		return tagScan{}, err
	}
	pagesScanned := result.Page + 1
	if pagesScanned < 1 {
		pagesScanned = 1
	}
	rawCount := len(result.Items)
	hasMore := false
	if result.Count > 0 {
		hasMore = rawCount < result.Count
	} else {
		hasMore = rawCount > 0 && rawCount == tagScanPageSize*pagesScanned
	}
	out := tagScan{CollectionID: collectionID, Pages: pagesScanned, HasMore: hasMore}
	seen := map[int64]bool{}
	for _, item := range result.Items {
		if item.ID <= 0 || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out.Bookmarks = append(out.Bookmarks, redactBookmark(item, c.token))
	}
	return out, nil
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatTagsSummary renders the deterministic tag ranking for raindrop_tags.
func formatTagsSummary(scan tagScan, tags []tagStat, limit int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Raindrop tags | collection: %d | pages scanned: %d | bookmarks scanned: %d | important only: %s | more pages: %s\n",
		scan.CollectionID, scan.Pages, len(scan.Bookmarks), yesNo(scan.ImportantOnly), yesNo(scan.HasMore))
	if len(tags) == 0 {
		b.WriteString("No tags found in the scanned bookmarks.\n")
		return b.String()
	}
	shown := tags
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, ts := range shown {
		fmt.Fprintf(&b, "- %s: %d bookmarks (starred: %d)\n",
			clipText(ts.Name, maxTagDisplayRunes), ts.Count, ts.Starred)
	}
	if len(tags) > len(shown) {
		fmt.Fprintf(&b, "Showing top %d of %d tags; raise limit to see more.\n", len(shown), len(tags))
	}
	return b.String()
}

// formatTagBookmarks renders the bookmarks that carry one tag for raindrop_tags.
func formatTagBookmarks(scan tagScan, tag, displayTag string, limit int) string {
	matched := filterBookmarksByTag(scan.Bookmarks, tag)
	var b strings.Builder
	fmt.Fprintf(&b, "Raindrop tag %q | collection: %d | pages scanned: %d | bookmarks scanned: %d | important only: %s | matched: %d | more pages: %s\n",
		clipText(displayTag, maxTagRunes), scan.CollectionID, scan.Pages, len(scan.Bookmarks), yesNo(scan.ImportantOnly), len(matched), yesNo(scan.HasMore))
	if len(matched) == 0 {
		fmt.Fprintf(&b, "No bookmarks with tag %q in the scanned bookmarks.\n", clipText(displayTag, maxTagRunes))
		return b.String()
	}
	shown := matched
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, item := range shown {
		title := clipText(item.Title, maxTagTitleRunes)
		if title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(&b, "- Bookmark %d: %s\n", item.ID, title)
		link := item.Link
		if link == "" || len(link) > maxTagURLLen {
			link = "none"
		}
		fmt.Fprintf(&b, "  starred: %s | link: %s", yesNo(item.Important), link)
		if len(item.Tags) > 0 {
			fmt.Fprintf(&b, " | tags: %s", clipText(strings.Join(item.Tags, ", "), maxTagDisplayRunes))
		}
		b.WriteString("\n")
		if item.Excerpt != "" {
			fmt.Fprintf(&b, "  excerpt: %s\n", clipText(item.Excerpt, maxTagExcerptRunes))
		}
		if item.Note != "" {
			fmt.Fprintf(&b, "  note: %s\n", clipText(item.Note, maxTagNoteRunes))
		}
	}
	if len(matched) > len(shown) {
		fmt.Fprintf(&b, "Showing first %d of %d matched bookmarks; raise limit to see more.\n", len(shown), len(matched))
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
