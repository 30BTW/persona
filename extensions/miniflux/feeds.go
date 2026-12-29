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
	maxFeedFilterChars   = 120
	maxFeedListLimit     = 100
	defaultFeedLimit     = 50
	maxPopularFeeds      = 4
	segmentedMaxRunes    = 12
	maxOPMLChars         = 2000
	maxOPMLBytes         = 2000
	opmlHeaderPrefix     = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<opml version=\"2.0\">\n<head><title>"
	opmlHeaderSuffix     = "</title></head>\n<body>\n"
	opmlFooter           = "</body>\n</opml>"
	defaultOPMLTitle     = "Miniflux subscriptions"
	defaultUncategorized = "Uncategorized"
)

func isNonCharacter(r rune) bool {
	if r == 0xFFFE || r == 0xFFFF {
		return true
	}
	if r >= 0xFDD0 && r <= 0xFDEF {
		return true
	}
	return r >= 0x10000 && (r&0xFFFF == 0xFFFE || r&0xFFFF == 0xFFFF)
}

// cleanDisplayText removes invalid UTF-8 bytes, XML 1.0 illegal control
// characters, noncharacters and bidi formatting controls, turns
// tab/newline/CR into spaces, and trims the result.
func cleanDisplayText(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRuneInString(raw[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteByte(' ')
		case unicode.IsControl(r) || isBidiControl(r) || isNonCharacter(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func xmlEscapeAttr(raw string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&apos;").Replace(cleanDisplayText(raw))
}

// safeHTTPSLink returns raw when it is a clean https URL with a host and no
// userinfo. Any other value, including credentials, non-https schemes,
// whitespace, controls, bidi or invalid UTF-8, is dropped so it can never be
// shown or exported or silently changed by XML cleaning.
func safeHTTPSLink(raw string) string {
	if raw == "" || len(raw) > 2048 || !strings.HasPrefix(raw, "https://") || strings.TrimSpace(raw) != raw || !utf8.ValidString(raw) {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || isBidiControl(r) || unicode.IsSpace(r) || r == '\\' || isNonCharacter(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return raw
}

func redactFeedMeta(f feed, token string) feed {
	f.Title = redactSecrets(f.Title, token)
	f.Category.Title = redactSecrets(f.Category.Title, token)
	f.SiteURL = redactSecrets(f.SiteURL, token)
	f.FeedURL = redactSecrets(f.FeedURL, token)
	return f
}

func redactFeedList(feeds []feed, token string) []feed {
	out := make([]feed, len(feeds))
	for i, f := range feeds {
		out[i] = redactFeedMeta(f, token)
	}
	return out
}

func redactEntryMeta(item entry, token string) entry {
	item.Title = redactSecrets(item.Title, token)
	item.Author = redactSecrets(item.Author, token)
	item.Feed.Title = redactSecrets(item.Feed.Title, token)
	item.Feed.SiteURL = redactSecrets(item.Feed.SiteURL, token)
	item.URL = redactSecrets(item.URL, token)
	return item
}

func redactEntryList(entries []entry, token string) []entry {
	out := make([]entry, len(entries))
	for i, item := range entries {
		out[i] = redactEntryMeta(item, token)
	}
	return out
}

func counterFor(counts map[string]int, id int64) int64 {
	if counts == nil || id <= 0 {
		return 0
	}
	value := counts[strconv.FormatInt(id, 10)]
	if value < 0 {
		return 0
	}
	return int64(value)
}

func saturatingAddInt64(a, b int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	if b > 0 && a > maxInt64-b {
		return maxInt64
	}
	return a + b
}

type opmlExport struct {
	XML       string
	Exported  int
	Total     int
	Skipped   int
	Truncated bool
}

func opmlFits(s string) bool {
	return utf8.RuneCountInString(s) <= maxOPMLChars && len(s) <= maxOPMLBytes
}

// buildOPML groups feeds by category into a valid OPML 2.0 document. Feeds
// without a valid https feed URL are skipped and counted. Whole outlines are
// added only while the complete document fits both the character and byte
// limits, so truncation never cuts a tag.
func buildOPML(feeds []feed) opmlExport {
	return buildOPMLWith(feeds, defaultOPMLTitle, defaultUncategorized)
}

func buildOPMLWith(feeds []feed, docTitle, uncategorized string) opmlExport {
	docTitle = cleanDisplayText(docTitle)
	if docTitle == "" {
		docTitle = defaultOPMLTitle
	}
	uncategorized = cleanDisplayText(uncategorized)
	if uncategorized == "" {
		uncategorized = defaultUncategorized
	}
	header := opmlHeaderPrefix + xmlEscapeAttr(docTitle) + opmlHeaderSuffix
	byCat := make(map[string][]feed)
	skipped, total := 0, 0
	for _, f := range feeds {
		if safeHTTPSLink(f.FeedURL) == "" {
			skipped++
			continue
		}
		total++
		cat := cleanDisplayText(f.Category.Title)
		if cat == "" {
			cat = uncategorized
		}
		byCat[cat] = append(byCat[cat], f)
	}
	catTitles := make([]string, 0, len(byCat))
	for title := range byCat {
		catTitles = append(catTitles, title)
	}
	sort.Slice(catTitles, func(i, j int) bool {
		li, lj := strings.ToLower(catTitles[i]), strings.ToLower(catTitles[j])
		if li != lj {
			return li < lj
		}
		return catTitles[i] < catTitles[j]
	})
	feedTitle := func(f feed) string {
		title := cleanDisplayText(f.Title)
		if title == "" {
			if f.ID > 0 {
				return fmt.Sprintf("#%d", f.ID)
			}
			return safeHTTPSLink(f.FeedURL)
		}
		return title
	}
	for _, catTitle := range catTitles {
		list := byCat[catTitle]
		sort.SliceStable(list, func(i, j int) bool {
			ti, tj := strings.ToLower(cleanDisplayText(list[i].Title)), strings.ToLower(cleanDisplayText(list[j].Title))
			if ti != tj {
				return ti < tj
			}
			ai, aj := feedTitle(list[i]), feedTitle(list[j])
			if ai != aj {
				return ai < aj
			}
			return list[i].ID < list[j].ID
		})
	}

	var content strings.Builder
	content.WriteString(header)
	openCat := ""
	render := func(extra string) string {
		var s strings.Builder
		s.WriteString(content.String())
		s.WriteString(extra)
		if openCat != "" {
			s.WriteString("</outline>\n")
		}
		s.WriteString(opmlFooter)
		return s.String()
	}
	exported := 0
	truncated := false
	stopped := false
	for _, catTitle := range catTitles {
		if stopped {
			break
		}
		escapedCat := xmlEscapeAttr(catTitle)
		catOpen := `<outline text="` + escapedCat + `" title="` + escapedCat + "\">\n"
		catCommitted := false
		for _, f := range byCat[catTitle] {
			link := safeHTTPSLink(f.FeedURL)
			title := feedTitle(f)
			outline := `<outline type="rss" text="` + xmlEscapeAttr(title) + `" title="` + xmlEscapeAttr(title) + `" xmlUrl="` + xmlEscapeAttr(link) + `"`
			if site := safeHTTPSLink(f.SiteURL); site != "" {
				outline += ` htmlUrl="` + xmlEscapeAttr(site) + `"`
			}
			outline += "/>\n"
			extra := outline
			if !catCommitted {
				extra = catOpen + outline
				openCat = catTitle
			}
			candidate := render(extra)
			if !opmlFits(candidate) {
				if !catCommitted {
					openCat = ""
				}
				truncated = true
				stopped = true
				break
			}
			content.WriteString(extra)
			catCommitted = true
			exported++
		}
		if catCommitted {
			content.WriteString("</outline>\n")
			openCat = ""
		}
	}
	xml := content.String()
	if openCat != "" {
		xml += "</outline>\n"
	}
	xml += opmlFooter
	return opmlExport{
		XML:       xml,
		Exported:  exported,
		Total:     total,
		Skipped:   skipped,
		Truncated: truncated || exported < total,
	}
}

type popularFeed struct {
	ID    int64
	Title string
	Count int
}

// popularFeedsFromEntries counts the renderable loaded entries per valid feed
// and returns at most maxPopularFeeds feeds ordered by count, title and ID.
func popularFeedsFromEntries(entries []entry) []popularFeed {
	counts := map[int64]int{}
	titles := map[int64]string{}
	for _, item := range entries {
		if item.ID <= 0 || item.Title == "" || item.Feed.ID <= 0 {
			continue
		}
		counts[item.Feed.ID]++
		if _, ok := titles[item.Feed.ID]; !ok {
			title := cleanDisplayText(item.Feed.Title)
			if title == "" {
				title = fmt.Sprintf("#%d", item.Feed.ID)
			}
			titles[item.Feed.ID] = title
		}
	}
	out := make([]popularFeed, 0, len(counts))
	for id, count := range counts {
		out = append(out, popularFeed{ID: id, Title: titles[id], Count: count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		li, lj := strings.ToLower(out[i].Title), strings.ToLower(out[j].Title)
		if li != lj {
			return li < lj
		}
		if out[i].Title != out[j].Title {
			return out[i].Title < out[j].Title
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > maxPopularFeeds {
		out = out[:maxPopularFeeds]
	}
	return out
}

func feedTitleForID(entries []entry, popular []popularFeed, id int64) string {
	for _, p := range popular {
		if p.ID == id {
			return p.Title
		}
	}
	for _, item := range entries {
		if item.Feed.ID == id && item.Feed.ID > 0 {
			title := cleanDisplayText(item.Feed.Title)
			if title != "" {
				return title
			}
			break
		}
	}
	return fmt.Sprintf("#%d", id)
}

func filterEntriesByFeed(entries []entry, feedID int64) []entry {
	if feedID <= 0 {
		return entries
	}
	out := make([]entry, 0, len(entries))
	for _, item := range entries {
		if item.Feed.ID == feedID {
			out = append(out, item)
		}
	}
	return out
}
