package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	maxRecentScanPages  = 5
	defaultRecentPages  = 2
	maxRecentLimit      = 50
	defaultRecentLimit  = 20
	maxRecentQueryRunes = 200
	maxRecentDays       = 365

	maxRecentOutputRunes = 90000
	maxRecentOutputBytes = 90000
	maxRecentTitleRunes  = 500
	maxRecentTimeRunes   = 100
	maxRecentURLRunes    = 1000
	maxRecentIDRunes     = 128
)

// recentScan is the bounded result of reading up to pages pages of search
// results through Notion's cursor pagination.
type recentScan struct {
	Pages   int
	Seen    int
	Items   []notionPage
	HasMore bool
}

// scanRecentPages reads up to pages pages of shared pages through cl.search,
// deduplicating page IDs across pages. An empty page stops the scan even when
// the server reports a cursor, and an invalid, empty or repeated cursor stops
// it without looping. HasMore reports whether the last scanned page offered a
// valid next cursor that was not followed.
func scanRecentPages(ctx context.Context, cl *client, query string, pages int) (recentScan, error) {
	out := recentScan{}
	seenIDs := map[string]bool{}
	seenCursors := map[string]bool{}
	cursor := ""
	for page := 0; page < pages; page++ {
		batch, err := cl.search(ctx, query, cursor)
		if err != nil {
			return recentScan{}, err
		}
		out.Pages++
		out.Seen += len(batch.Results)
		if len(batch.Results) == 0 {
			out.HasMore = false
			break
		}
		for _, item := range batch.Results {
			if validNotionID(item.ID) != nil || seenIDs[item.ID] {
				continue
			}
			seenIDs[item.ID] = true
			out.Items = append(out.Items, item)
		}
		if !batch.HasMore {
			out.HasMore = false
			break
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

// parseNotionTime parses a normalized Notion last_edited_time as RFC3339 in
// UTC. Unparseable values return false.
func parseNotionTime(raw string) (time.Time, bool) {
	cleaned := strings.TrimSpace(cleanInlineText(raw))
	if cleaned == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, cleaned)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

type recentEntry struct {
	page      notionPage
	edited    string
	rawEdited string
	parsed    bool
	at        time.Time
}

// recentEntries filters scanned pages by the optional day window and sorts them
// deterministically: parseable RFC3339 edit times first in descending order,
// then unparseable times by descending normalized string, with page ID
// ascending as the final tie-breaker.
func recentEntries(items []notionPage, days int, now time.Time) []recentEntry {
	var cutoff time.Time
	if days > 0 {
		cutoff = now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
	}
	entries := make([]recentEntry, 0, len(items))
	for _, item := range items {
		edited := cleanInlineText(item.LastEditedTime)
		at, ok := parseNotionTime(edited)
		if days > 0 && (!ok || !at.After(cutoff)) {
			continue
		}
		entries = append(entries, recentEntry{page: item, edited: edited, rawEdited: item.LastEditedTime, parsed: ok, at: at})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.parsed != b.parsed {
			return a.parsed
		}
		if a.parsed {
			if !a.at.Equal(b.at) {
				return a.at.After(b.at)
			}
		} else if a.rawEdited != b.rawEdited {
			return a.rawEdited > b.rawEdited
		}
		return a.page.ID < b.page.ID
	})
	return entries
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatRecentScan renders the bounded recent-pages listing with an honest
// header of the filters, scanned pages, seen and matched counts and whether
// more pages remain. Every field is normalized and redacted before output and
// credentialed URLs are shown as none.
func formatRecentScan(scan recentScan, entries []recentEntry, query string, days, limit int, token string) string {
	var b strings.Builder
	queryDisplay := "none"
	if query != "" {
		queryDisplay = fmt.Sprintf("%q", clipText(redactSecrets(query, token), maxRecentQueryRunes))
	}
	daysDisplay := "any"
	if days > 0 {
		daysDisplay = fmt.Sprintf("%d", days)
	}
	fmt.Fprintf(&b, "Notion recent pages | query: %s | days: %s | limit: %d | pages scanned: %d | pages seen: %d | matched: %d | more pages: %s\n",
		queryDisplay, daysDisplay, limit, scan.Pages, scan.Seen, len(entries), yesNo(scan.HasMore))
	if len(entries) == 0 {
		b.WriteString("No shared Notion pages match.\n")
		return redactSecretsMultiline(b.String(), token)
	}
	shown := entries
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, entry := range shown {
		writeRecentEntry(&b, entry, token)
	}
	if len(entries) > len(shown) {
		hint := "raise limit to see more."
		if limit >= maxRecentLimit {
			hint = "narrow query or days to see more."
		}
		fmt.Fprintf(&b, "Showing first %d of %d matched pages; %s\n", len(shown), len(entries), hint)
	}
	return redactSecretsMultiline(b.String(), token)
}

func writeRecentEntry(b *strings.Builder, entry recentEntry, token string) {
	title := clipText(redactSecrets(pageTitle(entry.page), token), maxRecentTitleRunes)
	if strings.TrimSpace(title) == "" {
		title = "Untitled"
	}
	fmt.Fprintf(b, "- %s\n", title)
	fmt.Fprintf(b, "  ID: %s\n", clipText(redactSecrets(entry.page.ID, token), maxRecentIDRunes))
	url := "none"
	if safe, ok := safeNotionURL(entry.page.URL, token); ok {
		if clipped := clipText(safe, maxRecentURLRunes); clipped != "" {
			url = clipped
		}
	}
	fmt.Fprintf(b, "  URL: %s\n", url)
	fmt.Fprintf(b, "  edited %s\n", clipText(redactSecrets(entry.edited, token), maxRecentTimeRunes))
}
