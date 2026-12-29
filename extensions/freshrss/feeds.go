package main

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxFeedFilterRunes bounds the category and query arguments, matching the
	// freshrss_feeds input schema.
	maxFeedFilterRunes = 120
	// maxFeedLimit and defaultFeedLimit bound how many matched feeds are printed.
	maxFeedLimit     = 100
	defaultFeedLimit = 50
	// maxFeedsOutputRunes and maxFeedsOutputBytes bound the whole tool answer.
	maxFeedsOutputRunes = 90000
	maxFeedsOutputBytes = 90000
	// Per-field bounds keep every line and the whole answer predictable.
	maxFeedIDRunes       = 200
	maxFeedTitleRunes    = 500
	maxFeedMatchRunes    = 2000
	maxFeedCategoryRunes = 120
	maxFeedURLLen        = 1000
	// maxFeedStreamIDBytes bounds a feed stream ID accepted in page state and
	// carried in action ids.
	maxFeedStreamIDBytes = 512
)

// isBiDiControl reports whether r is a Unicode bidirectional control character.
func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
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

// isKeptJoiner reports whether r is ZWNJ or ZWJ, which are valid Unicode
// format characters used by legitimate Persian, Indic and emoji text.
func isKeptJoiner(r rune) bool { return r == 0x200C || r == 0x200D }

// cleanInlineText removes control characters, BiDi overrides and invisible
// format characters (all Unicode Cf except the legitimate joiners ZWNJ and
// ZWJ), turning line breaks and tabs into spaces so a value stays on one line.
func cleanInlineText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.IsControl(r) || isInvisibleFormat(r) || (unicode.Is(unicode.Cf, r) && !isKeptJoiner(r)):
			return -1
		default:
			return r
		}
	}, s)
}

// cleanFeedStreamID normalizes a feed stream ID for comparison and display.
func cleanFeedStreamID(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// hasVisibleRune reports whether s contains a rune a person can see, rejecting
// values made only of whitespace, controls or invisible formats.
func hasVisibleRune(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) && !isInvisibleFormat(r) && !unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// cleanFeedTitle normalizes a feed title for display and matching.
func cleanFeedTitle(raw string) string {
	return strings.TrimSpace(cleanInlineText(raw))
}

// normalizeFeedFilter validates and cleans a caller-provided category or query
// argument. The raw value must fit 1..maxFeedFilterRunes runes, and after
// cleaning and trimming it must still be non-empty and within the bound.
func normalizeFeedFilter(raw string) (string, bool) {
	if !utf8.ValidString(raw) {
		return "", false
	}
	if n := utf8.RuneCountInString(raw); n < 1 || n > maxFeedFilterRunes {
		return "", false
	}
	clean := strings.TrimSpace(cleanInlineText(raw))
	if clean == "" || !hasVisibleRune(clean) || utf8.RuneCountInString(clean) > maxFeedFilterRunes {
		return "", false
	}
	return clean, true
}

// validFeedStreamID reports whether id can name a FreshRSS feed stream in page
// state or action ids: bounded, valid UTF-8, no whitespace, controls, BiDi or
// invisible format characters.
func validFeedStreamID(id string) bool {
	if id == "" || len(id) > maxFeedStreamIDBytes || !utf8.ValidString(id) || strings.TrimSpace(id) != id {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isInvisibleFormat(r) || unicode.Is(unicode.Cf, r)
	})
}

// safeHTTPSURL trims and validates an https link with a host and without
// credentials, whitespace, controls, BiDi overrides or invisible format
// characters. It normalizes an uppercase scheme to lowercase and returns "" for
// anything unsafe or longer than maxFeedURLLen.
func safeHTTPSURL(raw string) string { return safeHTTPSURLMax(raw, maxFeedURLLen) }

// safeHTTPSURLMax is safeHTTPSURL with an explicit length bound.
func safeHTTPSURLMax(raw string, maxLen int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxLen || !utf8.ValidString(raw) || strings.Contains(raw, "\\") {
		return ""
	}
	if strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) || unicode.Is(unicode.Cf, r)
	}) {
		return ""
	}
	if len(raw) < len("https://") || !strings.EqualFold(raw[:len("https://")], "https://") {
		return ""
	}
	raw = "https://" + raw[len("https://"):]
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Hostname() == "" {
		return ""
	}
	if strings.Trim(u.Hostname(), ".") == "" || strings.HasSuffix(u.Host, ":") {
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

// hostnameOf returns the lowercase hostname of a safe https URL, or "".
func hostnameOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.Trim(u.Hostname(), "."))
}

// hostnameFromRawURL extracts only the hostname for query matching, even when
// the URL itself is not a safe https link to display. It never returns
// credentials or paths.
func hostnameFromRawURL(raw string) string {
	raw = strings.TrimSpace(cleanInlineText(raw))
	if raw == "" || len(raw) > maxFeedURLLen || strings.Contains(raw, "\\") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	h := strings.ToLower(strings.Trim(u.Hostname(), "."))
	if h == "" || strings.ContainsFunc(h, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) || unicode.Is(unicode.Cf, r)
	}) {
		return ""
	}
	return h
}

// clipRunes returns at most limit runes of s without an ellipsis.
func clipRunes(s string, limit int) string {
	r := []rune(s)
	if limit <= 0 {
		return ""
	}
	if len(r) > limit {
		return string(r[:limit])
	}
	return s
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

// subscriptionCategoryLabels returns the cleaned, case-insensitively
// deduplicated and sorted category labels of one subscription.
func subscriptionCategoryLabels(item subscription) []string {
	seen := map[string]bool{}
	var labels []string
	for _, cat := range item.Categories {
		label := strings.TrimSpace(cleanInlineText(cat.Label))
		if label == "" && strings.HasPrefix(cat.ID, "user/-/label/") {
			label = strings.TrimSpace(cleanInlineText(strings.TrimPrefix(cat.ID, "user/-/label/")))
		}
		if label == "" || !hasVisibleRune(label) {
			continue
		}
		label = clipRunes(label, maxFeedCategoryRunes)
		key := strings.ToLower(label)
		if seen[key] {
			continue
		}
		seen[key] = true
		labels = append(labels, label)
	}
	sort.Slice(labels, func(i, j int) bool {
		li, lj := strings.ToLower(labels[i]), strings.ToLower(labels[j])
		if li != lj {
			return li < lj
		}
		return labels[i] < labels[j]
	})
	return labels
}

// feedsQuery is the validated filter and bound of one freshrss_feeds call.
type feedsQuery struct {
	Category string
	Query    string
	Limit    int
}

// feedRow is one normalized subscription used for filtering, sorting and
// rendering by freshrss_feeds.
type feedRow struct {
	id          string
	title       string
	categories  []string
	categoryKey string
	feedURL     string
	siteURL     string
	hostnames   []string
}

func appendUnique(list []string, value string) []string {
	for _, existing := range list {
		if existing == value {
			return list
		}
	}
	return append(list, value)
}

func buildFeedRow(item subscription) feedRow {
	id := clipText(strings.TrimSpace(cleanInlineText(item.ID)), maxFeedIDRunes)
	if id == "" {
		id = "(none)"
	}
	feedURL := safeHTTPSURL(item.URL)
	siteURL := safeHTTPSURL(item.HTMLURL)
	title := clipRunes(cleanFeedTitle(item.Title), maxFeedMatchRunes)
	if title == "" {
		if h := hostnameOf(feedURL); h != "" {
			title = h
		} else if h := hostnameOf(siteURL); h != "" {
			title = h
		} else {
			title = "(untitled)"
		}
	}
	categories := subscriptionCategoryLabels(item)
	categoryKey := ""
	if len(categories) > 0 {
		categoryKey = strings.ToLower(categories[0])
	}
	var hostnames []string
	for _, safe := range []string{feedURL, siteURL} {
		if safe == "" {
			continue
		}
		if h := hostnameOf(safe); h != "" {
			hostnames = appendUnique(hostnames, h)
		}
	}
	// Query matching uses the hostname of every subscription link, including a
	// link whose scheme or credentials keep it out of the displayed output.
	for _, raw := range []string{item.URL, item.HTMLURL} {
		if h := hostnameFromRawURL(raw); h != "" {
			hostnames = appendUnique(hostnames, h)
		}
	}
	return feedRow{id: id, title: title, categories: categories, categoryKey: categoryKey, feedURL: feedURL, siteURL: siteURL, hostnames: hostnames}
}

func matchFeedRow(row feedRow, q feedsQuery) bool {
	if q.Category != "" {
		matched := false
		for _, label := range row.categories {
			if strings.EqualFold(label, q.Category) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if q.Query != "" {
		needle := strings.ToLower(q.Query)
		matched := strings.Contains(strings.ToLower(row.title), needle)
		if !matched {
			for _, label := range row.categories {
				if strings.Contains(strings.ToLower(label), needle) {
					matched = true
					break
				}
			}
		}
		if !matched {
			for _, host := range row.hostnames {
				if strings.Contains(host, needle) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// sortFeedRows orders rows by category name (lowercase, lexicographic, feeds
// without a category last), then feed title (lowercase, lexicographic), then
// exact ID.
func sortFeedRows(rows []feedRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if (a.categoryKey == "") != (b.categoryKey == "") {
			return a.categoryKey != ""
		}
		if a.categoryKey != b.categoryKey {
			return a.categoryKey < b.categoryKey
		}
		la, lb := strings.ToLower(a.title), strings.ToLower(b.title)
		if la != lb {
			return la < lb
		}
		return a.id < b.id
	})
}

// formatFeeds renders the deterministic freshrss_feeds answer: a summary line
// with total, category and matched counts, then one block per matched feed in
// sorted order, bounded by the query limit and the output size limits. redact,
// when non-nil, is applied to display text (titles and categories) only.
func formatFeeds(items []subscription, q feedsQuery, redact func(string) string) string {
	display := func(s string) string {
		if redact != nil {
			return redact(s)
		}
		return s
	}
	rows := make([]feedRow, 0, len(items))
	categories := map[string]bool{}
	for _, item := range items {
		row := buildFeedRow(item)
		rows = append(rows, row)
		for _, label := range row.categories {
			categories[strings.ToLower(label)] = true
		}
	}
	matched := make([]feedRow, 0, len(rows))
	for _, row := range rows {
		if matchFeedRow(row, q) {
			matched = append(matched, row)
		}
	}
	sortFeedRows(matched)
	limit := q.Limit
	if limit < 1 || limit > maxFeedLimit {
		limit = defaultFeedLimit
	}
	var b strings.Builder
	fmt.Fprintf(&b, "FreshRSS feeds | total subscriptions: %d | categories: %d | matched: %d\n", len(items), len(categories), len(matched))
	if len(matched) == 0 {
		if len(items) == 0 {
			b.WriteString("No subscriptions found.\n")
		} else {
			b.WriteString("No subscriptions match the current filter.\n")
		}
		return b.String()
	}
	shown := matched
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, row := range shown {
		cats := "none"
		if len(row.categories) > 0 {
			parts := make([]string, len(row.categories))
			for i, label := range row.categories {
				parts[i] = clipText(display(label), maxFeedCategoryRunes)
			}
			cats = strings.Join(parts, ", ")
		}
		feedURL := row.feedURL
		if feedURL == "" {
			feedURL = "none"
		}
		siteURL := row.siteURL
		if siteURL == "" {
			siteURL = "none"
		}
		fmt.Fprintf(&b, "- Feed %s: %s\n  Categories: %s | feed: %s | site: %s\n", row.id, clipText(display(row.title), maxFeedTitleRunes), cats, feedURL, siteURL)
	}
	if len(matched) > len(shown) {
		fmt.Fprintf(&b, "Showing first %d of %d matched subscriptions; raise limit to see more.\n", len(shown), len(matched))
	}
	return b.String()
}
