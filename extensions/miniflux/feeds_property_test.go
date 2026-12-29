package main

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func propertyRandomFeed(rng *rand.Rand, id int64, index int) feed {
	titles := []string{
		"A & B <tag> \"q\" 's'",
		"Control\x00\x1f‮Title\nLine",
		"読書メモ " + fmt.Sprint(index),
		"Plain feed " + fmt.Sprint(index),
		"",
		strings.Repeat("長", 20+index%10),
	}
	cats := []string{"Tech", "Home & Life", "分類", "", "News\x07‫", "tech"}
	sites := []string{
		"https://site.example.com",
		"https://site.example.com/?a=1&b=2",
		"http://insecure.example.com",
		"https://user:pass@site.example.com",
		"",
		"HTTPS://upper.example.com",
	}
	feeds := []string{
		fmt.Sprintf("https://feed.example.com/rss/%d?a=1&b=2", id),
		"https://feed2.example.com/rss",
		"http://insecure.example.com/rss",
		"https://user:pass@feed.example.com/rss",
		"",
		"HTTPS://upper.example.com/rss",
		"javascript:alert(1)",
	}
	f := feed{
		ID:                id,
		Title:             titles[rng.IntN(len(titles))],
		SiteURL:           sites[rng.IntN(len(sites))],
		FeedURL:           feeds[rng.IntN(len(feeds))],
		ParsingErrorCount: rng.IntN(4) - 1,
		CheckedAt:         "2026-11-10T10:00:00Z",
		Disabled:          rng.IntN(2) == 0,
	}
	f.Category.ID = id + 1000
	f.Category.Title = cats[rng.IntN(len(cats))]
	return f
}

func propertyCounterMap(rng *rand.Rand, feeds []feed) (map[string]int, map[string]int) {
	reads := map[string]int{}
	unreads := map[string]int{}
	for _, f := range feeds {
		if rng.IntN(5) != 0 {
			reads[fmt.Sprint(f.ID)] = rng.IntN(6) - 1
		}
		if rng.IntN(5) != 0 {
			unreads[fmt.Sprint(f.ID)] = rng.IntN(8) - 1
		}
	}
	if len(feeds) > 0 && rng.IntN(3) == 0 {
		unreads["999999"] = 7
	}
	return reads, unreads
}

func TestFeedsAndOPMLDeterministicBoundedProperty(t *testing.T) {
	const numSeeds = 24
	var (
		feedRowsWithUnread  int
		feedRowsWithRead    int
		feedRowsDisabled    int
		feedRowsParsingErr  int
		categoryFilterHits  int
		queryFilterHits     int
		unreadOnlyHits      int
		limitTruncatedHits  int
		emptySelectionHits  int
		opmlExportedFeeds   int
		opmlSkippedFeeds    int
		opmlTruncatedCases  int
		opmlFullCases       int
		opmlEmptyCases      int
		opmlEscapedEntities int
		opmlByteLimitCases  int
		popularCases        int
		popularCapped       int
		filteredEntryCases  int
		stateNormalCases    int
		stateDegradedCases  int
	)

	checkSelection := func(feeds []feed, reads, unreads map[string]int, opts feedFilterOptions) {
		sel := selectFeeds(feeds, reads, unreads, opts)
		again := selectFeeds(feeds, reads, unreads, opts)
		if len(sel.Rows) != len(again.Rows) || sel.TotalFeeds != again.TotalFeeds || sel.MatchedFeeds != again.MatchedFeeds || sel.TotalUnread != again.TotalUnread || sel.Abnormal != again.Abnormal {
			t.Fatalf("selectFeeds not deterministic: %+v vs %+v", sel, again)
		}
		text := formatFeeds(feeds, reads, unreads, opts, "")
		if text != formatFeeds(feeds, reads, unreads, opts, "") {
			t.Fatal("formatFeeds not deterministic")
		}
		if strings.ContainsAny(text, "\x00\x1f‮‫\x07") {
			t.Fatalf("output contains control or bidi characters: %q", text)
		}
		if strings.Contains(text, "user:pass@") || strings.Contains(text, "http://") {
			t.Fatalf("output leaked unsafe URL: %s", text)
		}
		if len(sel.Rows) > opts.Limit && opts.Limit > 0 {
			t.Fatalf("rows %d exceed limit %d", len(sel.Rows), opts.Limit)
		}
		var totalUnread int64
		abnormal := 0
		for _, f := range feeds {
			if f.ID <= 0 {
				continue
			}
			totalUnread = saturatingAddInt64(totalUnread, counterFor(unreads, f.ID))
			if f.ParsingErrorCount > 0 {
				abnormal++
			}
		}
		if sel.TotalUnread != totalUnread || sel.Abnormal != abnormal {
			t.Fatalf("summary mismatch: got unread=%d abnormal=%d want %d %d", sel.TotalUnread, sel.Abnormal, totalUnread, abnormal)
		}
		for i, row := range sel.Rows {
			if row.Unread > 0 {
				feedRowsWithUnread++
			}
			if row.Read > 0 {
				feedRowsWithRead++
			}
			if row.Disabled {
				feedRowsDisabled++
			}
			if row.ParsingErrors > 0 {
				feedRowsParsingErr++
			}
			if opts.Category != "" && !strings.EqualFold(row.Category, opts.Category) {
				t.Fatalf("category filter violated: %q vs %q", row.Category, opts.Category)
			}
			if opts.Query != "" {
				q := strings.ToLower(opts.Query)
				if !strings.Contains(strings.ToLower(row.Title), q) && !strings.Contains(strings.ToLower(row.Category), q) {
					t.Fatalf("query filter violated: %+v query %q", row, opts.Query)
				}
			}
			if opts.UnreadOnly && row.Unread <= 0 {
				t.Fatalf("unread_only filter violated: %+v", row)
			}
			if row.SiteURL != "" && !strings.HasPrefix(row.SiteURL, "https://") {
				t.Fatalf("non-https site URL in row: %q", row.SiteURL)
			}
			if row.FeedURL != "" && (!strings.HasPrefix(row.FeedURL, "https://") || strings.Contains(row.FeedURL, "@")) {
				t.Fatalf("unsafe feed URL in row: %q", row.FeedURL)
			}
			if i > 0 {
				prev := sel.Rows[i-1]
				if prev.Unread < row.Unread {
					t.Fatalf("unread order violated: %+v before %+v", prev, row)
				}
				if prev.Unread == row.Unread {
					pl, rl := strings.ToLower(prev.Title), strings.ToLower(row.Title)
					if pl > rl || (pl == rl && (prev.Title > row.Title || (prev.Title == row.Title && prev.ID >= row.ID))) {
						t.Fatalf("tie order violated: %+v before %+v", prev, row)
					}
				}
			}
		}
		if opts.Category != "" && len(sel.Rows) > 0 {
			categoryFilterHits++
		}
		if opts.Query != "" && len(sel.Rows) > 0 {
			queryFilterHits++
		}
		if opts.UnreadOnly && len(sel.Rows) > 0 {
			unreadOnlyHits++
		}
		if sel.MatchedFeeds > len(sel.Rows) {
			limitTruncatedHits++
		}
		if sel.MatchedFeeds == 0 {
			emptySelectionHits++
		}
	}

	checkOPML := func(feeds []feed) {
		exp := buildOPML(feeds)
		again := buildOPML(feeds)
		if exp != again {
			t.Fatalf("buildOPML not deterministic: %+v vs %+v", exp, again)
		}
		if len(exp.XML) > maxOPMLBytes || utf8.RuneCountInString(exp.XML) > maxOPMLChars {
			t.Fatalf("OPML exceeds limits: runes=%d bytes=%d", utf8.RuneCountInString(exp.XML), len(exp.XML))
		}
		var doc parsedOPML
		if err := xml.Unmarshal([]byte(exp.XML), &doc); err != nil {
			t.Fatalf("OPML invalid XML: %v\n%s", err, exp.XML)
		}
		if doc.Version != "2.0" {
			t.Fatalf("OPML version = %q", doc.Version)
		}
		valid, skipped := 0, 0
		for _, f := range feeds {
			if safeHTTPSLink(f.FeedURL) == "" {
				skipped++
			} else {
				valid++
			}
		}
		if exp.Total != valid || exp.Skipped != skipped {
			t.Fatalf("OPML counts total=%d skipped=%d want %d %d", exp.Total, exp.Skipped, valid, skipped)
		}
		if got := countOPMLFeeds(doc.Body.Outlines); got != exp.Exported {
			t.Fatalf("OPML parsed outlines=%d exported=%d", got, exp.Exported)
		}
		if exp.Truncated != (exp.Exported < exp.Total) {
			t.Fatalf("OPML truncated=%v exported=%d total=%d", exp.Truncated, exp.Exported, exp.Total)
		}
		var walk func([]parsedOutline)
		walk = func(outlines []parsedOutline) {
			for _, o := range outlines {
				if o.Type == "rss" {
					if !strings.HasPrefix(o.XMLURL, "https://") || strings.Contains(o.XMLURL, "@") {
						t.Fatalf("unsafe xmlUrl: %q", o.XMLURL)
					}
					if o.HTMLURL != "" && (!strings.HasPrefix(o.HTMLURL, "https://") || strings.Contains(o.HTMLURL, "@")) {
						t.Fatalf("unsafe htmlUrl: %q", o.HTMLURL)
					}
					if o.Text == "" || o.Title == "" {
						t.Fatalf("empty outline title: %+v", o)
					}
				}
				if strings.ContainsAny(o.Text+o.Title, "\x00\x1f‮‫\x07") {
					t.Fatalf("control/bidi in outline: %+v", o)
				}
				walk(o.Children)
			}
		}
		walk(doc.Body.Outlines)
		if exp.Total == 0 {
			opmlEmptyCases++
		} else if exp.Truncated {
			opmlTruncatedCases++
		} else {
			opmlFullCases++
		}
		if exp.Skipped > 0 {
			opmlSkippedFeeds += exp.Skipped
		}
		opmlExportedFeeds += exp.Exported
		if strings.Contains(exp.XML, "&amp;") || strings.Contains(exp.XML, "&lt;") || strings.Contains(exp.XML, "&quot;") || strings.Contains(exp.XML, "&apos;") {
			opmlEscapedEntities++
		}
		if exp.Truncated && len(exp.XML) <= maxOPMLBytes && utf8.RuneCountInString(exp.XML) < maxOPMLChars {
			opmlByteLimitCases++
		}
	}

	for seed := range numSeeds {
		rng := rand.New(rand.NewPCG(uint64(seed+1000), uint64(seed*7919+17)))
		var feeds []feed
		var reads, unreads map[string]int
		var optList []feedFilterOptions

		switch seed {
		case 0:
			feeds = nil
			reads, unreads = map[string]int{}, map[string]int{}
			optList = []feedFilterOptions{{Limit: 50}}
		case 1:
			feeds = []feed{
				syntheticFeed(1, `A & B <tag> "q" 's'`, "Tech", "https://site.example.com/?a=1&b=2", "https://feed.example.com/rss?a=1&b=2", 0, 0, 1, true),
				syntheticFeed(2, "Control\x00‮Title\nLine", "Tech", "http://insecure.example.com", "https://feed2.example.com/rss", 0, 0, 0, false),
				syntheticFeed(3, "Credential feed", "Home", "https://ok.example.com", "https://user:pass@bad.example.com/rss", 0, 0, 0, false),
				syntheticFeed(4, "HTTP feed", "Home", "https://http.example.com", "http://example.com/rss", 0, 0, 0, false),
				syntheticFeed(5, "Valid", "Home", "https://valid.example.com", "https://valid.example.com/rss", 0, 0, 0, false),
			}
			reads = map[string]int{"1": 2, "2": 3, "5": 1, "3": -2}
			unreads = map[string]int{"1": 5, "2": 0, "3": 2, "5": 5}
			optList = []feedFilterOptions{
				{Category: "tech", Limit: 50},
				{Query: "control", Limit: 50},
				{UnreadOnly: true, Limit: 50},
				{Category: "missing", Limit: 50},
				{Limit: 2},
				{Query: "HOME", UnreadOnly: true, Limit: 50},
			}
		case 2:
			for i := 1; i <= 40; i++ {
				feeds = append(feeds, syntheticFeed(int64(i), strings.Repeat("読", 30)+fmt.Sprintf("-%02d", i), "分類", "https://site.example.com", fmt.Sprintf("https://feed.example.com/rss/%02d", i), 0, 0, 0, false))
			}
			reads, unreads = propertyCounterMap(rng, feeds)
			optList = []feedFilterOptions{{Query: "読", Limit: 50}, {Category: "分類", Limit: 50}}
		default:
			n := rng.IntN(26)
			for i := 0; i < n; i++ {
				feeds = append(feeds, propertyRandomFeed(rng, int64(seed*1000+i+1), i))
			}
			reads, unreads = propertyCounterMap(rng, feeds)
			cats := []string{"", "Tech", "tech", "Home & Life", "分類", "missing"}
			queries := []string{"", "a", "feed", "読", "missing", "line", "home"}
			optList = []feedFilterOptions{{
				Category:   cats[rng.IntN(len(cats))],
				Query:      queries[rng.IntN(len(queries))],
				UnreadOnly: rng.IntN(2) == 0,
				Limit:      1 + rng.IntN(maxFeedListLimit),
			}}
		}

		for _, opts := range optList {
			checkSelection(feeds, reads, unreads, opts)
		}
		checkOPML(feeds)

		// Page state encoding property.
		st := pageState{View: "unread", FeedID: int64(rng.IntN(5)), OPML: rng.IntN(2) == 0, Offset: rng.IntN(3) * 50}
		raw := encodeState(st)
		if len(raw) > wire.StateMost {
			t.Fatalf("state too large: %d", len(raw))
		}
		var decoded pageState
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil || decoded != st {
			t.Fatalf("normal state roundtrip = %+v err=%v", decoded, err)
		}
		stateNormalCases++
		oversized := pageState{View: "search", Query: strings.Repeat("q", 20000+rng.IntN(5000)), FeedID: int64(1 + rng.IntN(4)), OPML: true, Mode: "detail", EntryID: 42, DraftID: strings.Repeat("d", 120)}
		raw = encodeState(oversized)
		if len(raw) > wire.StateMost {
			t.Fatalf("degraded state too large: %d", len(raw))
		}
		decoded = pageState{}
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil || decoded.Query != "" || decoded.View != "unread" || decoded.FeedID != oversized.FeedID || decoded.Mode != "detail" {
			t.Fatalf("degraded state = %+v err=%v", decoded, err)
		}
		stateDegradedCases++

		// Popular feed extraction and local filter property.
		var entries []entry
		for i, f := range feeds {
			entries = append(entries, entryForFeed(int64(seed*1000+i+1), f.ID, cleanDisplayText(f.Title), fmt.Sprintf("Entry %d", i)))
		}
		if seed == 1 {
			entries = append(entries, entryForFeed(9001, 6, "Extra", "extra"))
		}
		pop := popularFeedsFromEntries(entries)
		if len(pop) > maxPopularFeeds {
			t.Fatalf("popular feeds over cap: %d", len(pop))
		}
		for i := 1; i < len(pop); i++ {
			if pop[i-1].Count < pop[i].Count {
				t.Fatalf("popular order violated: %+v", pop)
			}
		}
		popularCases++
		if len(pop) == maxPopularFeeds && len(entries) > maxPopularFeeds {
			popularCapped++
		}
		if len(feeds) > 0 {
			filtered := filterEntriesByFeed(entries, feeds[0].ID)
			for _, item := range filtered {
				if item.Feed.ID != feeds[0].ID {
					t.Fatalf("filterEntriesByFeed kept wrong feed %d", item.Feed.ID)
				}
			}
			filteredEntryCases++
		}
	}

	coverage := map[string]int{
		"feedRowsWithUnread":  feedRowsWithUnread,
		"feedRowsWithRead":    feedRowsWithRead,
		"feedRowsDisabled":    feedRowsDisabled,
		"feedRowsParsingErr":  feedRowsParsingErr,
		"categoryFilterHits":  categoryFilterHits,
		"queryFilterHits":     queryFilterHits,
		"unreadOnlyHits":      unreadOnlyHits,
		"limitTruncatedHits":  limitTruncatedHits,
		"emptySelectionHits":  emptySelectionHits,
		"opmlExportedFeeds":   opmlExportedFeeds,
		"opmlSkippedFeeds":    opmlSkippedFeeds,
		"opmlTruncatedCases":  opmlTruncatedCases,
		"opmlFullCases":       opmlFullCases,
		"opmlEmptyCases":      opmlEmptyCases,
		"opmlEscapedEntities": opmlEscapedEntities,
		"opmlByteLimitCases":  opmlByteLimitCases,
		"popularCases":        popularCases,
		"popularCapped":       popularCapped,
		"filteredEntryCases":  filteredEntryCases,
		"stateNormalCases":    stateNormalCases,
		"stateDegradedCases":  stateDegradedCases,
	}
	keys := make([]string, 0, len(coverage))
	for k := range coverage {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if coverage[key] <= 0 {
			t.Fatalf("property coverage counter %s was zero (vacuous test): %v", key, coverage)
		}
	}
}
