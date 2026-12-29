package main

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxLabelRunes bounds a label filter argument and the labels accepted in
	// page state, matching the readeck_labels input schema.
	maxLabelRunes = 64
	// maxLabelScanPages bounds how many bookmark pages readeck_labels may read.
	maxLabelScanPages     = 5
	defaultLabelScanPages = 2
	maxLabelLimit         = 50
	defaultLabelLimit     = 20
	maxLabelOutputRunes   = 90000
	maxLabelOutputBytes   = 90000
	maxLabelURLLen        = 1000
	maxLabelDisplayRunes  = 200
	maxLabelTitleRunes    = 500
	maxLabelIDRunes       = 200
)

// labelStat is one label's counts across the scanned bookmarks. Name is the
// deterministic canonical spelling chosen from the observed variants.
type labelStat struct {
	Name      string
	Count     int
	Unread    int
	Archived  int
	Favorites int
}

// labelScan is the bounded result of reading up to pages bookmark pages from
// one reading view.
type labelScan struct {
	View    string
	Items   []bookmark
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

// labelHasVisibleRune reports whether a cleaned label contains a rune a person
// can see, rejecting labels made only of whitespace, controls or invisible
// formats.
func labelHasVisibleRune(s string) bool {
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

// cleanLibraryLabel normalizes a label returned by Readeck for display and
// matching. Control characters, BiDi overrides and invisible format characters
// are dropped.
func cleanLibraryLabel(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// normalizeLabelFilter validates and cleans a caller-provided label. The raw
// value must fit maxLabelRunes runes, and after cleaning and trimming the label
// must be non-empty and still within maxLabelRunes runes.
func normalizeLabelFilter(raw string) (string, bool) {
	if len([]rune(raw)) > maxLabelRunes {
		return "", false
	}
	clean := strings.TrimSpace(cleanInlineText(raw))
	if clean == "" || len([]rune(clean)) > maxLabelRunes || !labelHasVisibleRune(clean) {
		return "", false
	}
	return clean, true
}

// cleanDisplayLabel cleans a stored label and, when a token is configured,
// redacts secrets after cleaning so an invisible character cannot split a
// secret past redaction and then be removed by cleaning.
func cleanDisplayLabel(raw, token string) string {
	name := cleanLibraryLabel(raw)
	if token != "" {
		name = redactSecrets(name, token)
	}
	return strings.TrimSpace(name)
}

// bookmarkHasLabelWithToken reports whether item carries label, matching
// case-insensitively and exactly after cleaning control characters, BiDi
// overrides and invisible format characters and redacting secrets first.
func bookmarkHasLabelWithToken(item bookmark, label, token string) bool {
	want := foldJSONKey(label)
	if token != "" {
		want = foldJSONKey(strings.TrimSpace(redactSecrets(cleanInlineText(label), token)))
	}
	for _, raw := range item.Labels {
		if name := cleanDisplayLabel(raw, token); name != "" && foldJSONKey(name) == want {
			return true
		}
	}
	return false
}

// bookmarkHasLabel reports whether item carries label without secret redaction.
func bookmarkHasLabel(item bookmark, label string) bool {
	return bookmarkHasLabelWithToken(item, label, "")
}

// filterBookmarksByLabelWithToken keeps the bookmarks that carry label,
// preserving scan order.
func filterBookmarksByLabelWithToken(items []bookmark, label, token string) []bookmark {
	var out []bookmark
	for _, item := range items {
		if bookmarkHasLabelWithToken(item, label, token) {
			out = append(out, item)
		}
	}
	return out
}

// filterBookmarksByLabel keeps the bookmarks that carry label without secret
// redaction.
func filterBookmarksByLabel(items []bookmark, label string) []bookmark {
	return filterBookmarksByLabelWithToken(items, label, "")
}

func bookmarkIsUnread(item bookmark) bool {
	return item.ReadProgress == 0
}

// aggregateLabels counts each label once per bookmark without secret
// redaction.
func aggregateLabels(items []bookmark) []labelStat {
	return aggregateLabelsWithToken(items, "")
}

// aggregateLabelsWithToken counts each label once per bookmark after cleaning
// and redacting secrets. Labels that differ only by case are grouped under the
// lexicographically smallest observed spelling. The result is sorted by count
// descending and then label name ascending.
func aggregateLabelsWithToken(items []bookmark, token string) []labelStat {
	byKey := map[string]*labelStat{}
	for _, item := range items {
		seen := map[string]bool{}
		unread := bookmarkIsUnread(item)
		for _, raw := range item.Labels {
			name := cleanDisplayLabel(raw, token)
			if name == "" || !labelHasVisibleRune(name) {
				continue
			}
			key := foldJSONKey(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &labelStat{Name: name}
				byKey[key] = st
			} else if name < st.Name {
				st.Name = name
			}
			st.Count++
			if unread {
				st.Unread++
			}
			if item.IsArchived {
				st.Archived++
			}
			if item.IsMarked {
				st.Favorites++
			}
		}
	}
	out := make([]labelStat, 0, len(byKey))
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

// scanLabelBookmarks reads up to pages pages from view, deduplicating bookmark
// IDs across pages. The next offset advances by the number of items actually
// returned, so a sparse page does not skip bookmarks. It stops on the first
// empty page even when the server reports more, and records whether the last
// scanned page reported more pages.
func scanLabelBookmarks(ctx context.Context, c *client, view string, pages int) (labelScan, error) {
	out := labelScan{View: view}
	seen := map[string]bool{}
	offset := 0
	for page := 0; page < pages; page++ {
		batch, err := c.bookmarks(ctx, view, "", offset)
		if err != nil {
			return labelScan{}, err
		}
		out.Pages++
		if len(batch.Items) == 0 {
			out.HasMore = false
			break
		}
		for _, item := range batch.Items {
			if !validBookmarkID(item.ID) || item.IsDeleted || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			out.Items = append(out.Items, item)
		}
		offset += len(batch.Items)
		out.HasMore = batch.HasMore
		if !batch.HasMore {
			break
		}
	}
	return out, nil
}

func scanLabelCounts(items []bookmark) (total, unread, archived, favorites int) {
	for _, item := range items {
		total++
		if bookmarkIsUnread(item) {
			unread++
		}
		if item.IsArchived {
			archived++
		}
		if item.IsMarked {
			favorites++
		}
	}
	return total, unread, archived, favorites
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatLabelsSummary renders the deterministic label ranking for
// readeck_labels.
func formatLabelsSummary(scan labelScan, labels []labelStat, limit int, token string) string {
	total, unread, archived, favorites := scanLabelCounts(scan.Items)
	var b strings.Builder
	fmt.Fprintf(&b, "Readeck labels | view: %s | pages scanned: %d | bookmarks scanned: %d | unread: %d | archived: %d | favorite: %d | more pages: %s\n",
		scan.View, scan.Pages, total, unread, archived, favorites, yesNo(scan.HasMore))
	if len(labels) == 0 {
		b.WriteString("No labels found in the scanned bookmarks.\n")
		return b.String()
	}
	shown := labels
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, ls := range shown {
		name := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(ls.Name), token)), maxLabelDisplayRunes)
		fmt.Fprintf(&b, "- %s: %d bookmarks (unread: %d, archived: %d, favorite: %d)\n",
			name, ls.Count, ls.Unread, ls.Archived, ls.Favorites)
	}
	if len(labels) > len(shown) {
		fmt.Fprintf(&b, "Showing top %d of %d labels; raise limit to see more.\n", len(shown), len(labels))
	}
	return b.String()
}

// formatLabelBookmarks renders the bookmarks that carry one label for
// readeck_labels.
func formatLabelBookmarks(scan labelScan, label string, limit int, token string) string {
	matched := filterBookmarksByLabelWithToken(scan.Items, label, token)
	total, unread, archived, favorites := scanLabelCounts(scan.Items)
	displayLabel := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(label), token)), maxLabelRunes)
	var b strings.Builder
	fmt.Fprintf(&b, "Readeck label %q | view: %s | pages scanned: %d | bookmarks scanned: %d | unread: %d | archived: %d | favorite: %d | matched: %d | more pages: %s\n",
		displayLabel, scan.View, scan.Pages, total, unread, archived, favorites, len(matched), yesNo(scan.HasMore))
	if len(matched) == 0 {
		fmt.Fprintf(&b, "No bookmarks with label %q in the scanned bookmarks.\n", displayLabel)
		return b.String()
	}
	shown := matched
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, item := range shown {
		id := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(item.ID), token)), maxLabelIDRunes)
		title := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(item.Title), token)), maxLabelTitleRunes)
		if title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(&b, "- Bookmark %s: %s\n", id, title)
		url := safeArticleURL(item.URL)
		if url != "" && redactSecrets(url, token) != url {
			url = ""
		}
		if url == "" || len(url) > maxLabelURLLen {
			url = "none"
		}
		fmt.Fprintf(&b, "  progress: %d%% | favorite: %v | url: %s\n", item.ReadProgress, item.IsMarked, url)
		var labels []string
		for _, raw := range item.Labels {
			name := clipText(cleanDisplayLabel(raw, token), maxLabelDisplayRunes)
			if name != "" {
				labels = append(labels, name)
			}
		}
		fmt.Fprintf(&b, "  Labels: %s\n", clipText(strings.Join(labels, ", "), 1000))
	}
	if len(matched) > len(shown) {
		fmt.Fprintf(&b, "Showing first %d of %d matched bookmarks; raise limit to see more.\n", len(shown), len(matched))
	}
	return b.String()
}

// safeArticleURL trims and rejects whitespace, control characters, BiDi
// overrides and invisible format characters before applying the https-only
// article link check and port bounds.
func safeArticleURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !utf8.ValidString(raw) || hasUnsafeRune(raw) || hasAnyFormatChar(raw) {
		return ""
	}
	if safeArticleLink(raw) == "" {
		return ""
	}
	// The wire's link pattern requires the lowercase https scheme; normalize a
	// case-variant scheme before the remaining checks.
	if !strings.HasPrefix(raw, "https://") {
		if len(raw) < len("https://") || !strings.EqualFold(raw[:len("https://")], "https://") {
			return ""
		}
		raw = "https://" + raw[len("https://"):]
	}
	u, err := url.Parse(raw)
	if err != nil || strings.Trim(u.Hostname(), ".") == "" || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	return raw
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
