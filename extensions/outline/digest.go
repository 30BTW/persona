package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxDigestQueryRunes      = 200
	maxDigestCollectionRunes = 128
	maxDigestPages           = 5
	defaultDigestPages       = 2
	maxDigestLimit           = 50
	defaultDigestLimit       = 20
	maxDigestOutputRunes     = 90000
	maxDigestOutputBytes     = 90000
	maxDigestTitleRunes      = 500
	maxDigestSnippetRunes    = 2000
)

type digestArgs struct {
	Query        string
	CollectionID string
	Status       string
	Pages        int
	Limit        int
}

type digestScan struct {
	Results      []searchResult
	Pages        int
	HasMorePages bool
}

func validStatusFilter(status string) bool {
	return status == "" || status == "published" || status == "draft"
}

// documentIsPublished uses the real publishedAt value, after removing controls
// and invisible format characters, so a blank or spoofed timestamp is a draft.
func documentIsPublished(item document) bool {
	return strings.TrimSpace(cleanInlineText(item.PublishedAt)) != ""
}

// scanDigest reads at most pages search pages through the documented offset
// pagination, deduplicating documents by ID across pages.
func scanDigest(ctx context.Context, c *client, query string, pages int) (digestScan, error) {
	var out digestScan
	if pages < 1 {
		pages = 1
	}
	seenOffsets := map[int]bool{}
	seenIDs := map[string]bool{}
	pos := 0
	for out.Pages < pages {
		if seenOffsets[pos] {
			out.HasMorePages = false
			break
		}
		seenOffsets[pos] = true
		page, err := c.search(ctx, query, pos)
		if err != nil {
			return digestScan{}, err
		}
		out.Pages++
		for _, result := range page.Data {
			item := result.Document
			if !validDocumentID(item.ID) || seenIDs[item.ID] {
				continue
			}
			seenIDs[item.ID] = true
			out.Results = append(out.Results, result)
		}
		next, more, err := nextOffset(page.Pagination, pos)
		if err != nil {
			return digestScan{}, err
		}
		out.HasMorePages = more
		if !more {
			break
		}
		if out.Pages >= pages {
			break
		}
		if seenOffsets[next] {
			out.HasMorePages = false
			break
		}
		pos = next
	}
	return out, nil
}

func parseUpdatedAt(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(cleanInlineText(raw))
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// sortDigestResults orders matched documents by updatedAt descending and then
// by document ID ascending, deterministically for any input order.
func sortDigestResults(results []searchResult) {
	type keyed struct {
		result searchResult
		parsed time.Time
		valid  bool
	}
	items := make([]keyed, len(results))
	for i, result := range results {
		t, ok := parseUpdatedAt(result.Document.UpdatedAt)
		items[i] = keyed{result: result, parsed: t, valid: ok}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		switch {
		case a.valid && b.valid:
			if !a.parsed.Equal(b.parsed) {
				return a.parsed.After(b.parsed)
			}
		case a.valid != b.valid:
			return a.valid
		default:
			if a.result.Document.UpdatedAt != b.result.Document.UpdatedAt {
				return a.result.Document.UpdatedAt > b.result.Document.UpdatedAt
			}
		}
		return a.result.Document.ID < b.result.Document.ID
	})
	for i := range items {
		results[i] = items[i].result
	}
}

// collectionMatches compares a requested collection ID with a document's
// collection. UUIDs are hexadecimal and case-insensitive; personal is exact.
func collectionMatches(docCollection, requested string) bool {
	if requested == "personal" {
		return docCollection == "personal"
	}
	return strings.EqualFold(docCollection, requested)
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatDigest renders the deterministic outline_digest summary. All document
// fields are normalized and redacted before display, and the whole output is
// clipped to both the rune and byte caps.
func formatDigest(scan digestScan, args digestArgs, token string) string {
	totalScanned := len(scan.Results)
	scope := make([]searchResult, 0, len(scan.Results))
	published, draft := 0, 0
	for _, result := range scan.Results {
		if args.CollectionID != "" && !collectionMatches(result.Document.CollectionID, args.CollectionID) {
			continue
		}
		scope = append(scope, result)
		if documentIsPublished(result.Document) {
			published++
		} else {
			draft++
		}
	}
	matched := make([]searchResult, 0, len(scope))
	for _, result := range scope {
		isPublished := documentIsPublished(result.Document)
		switch args.Status {
		case "published":
			if !isPublished {
				continue
			}
		case "draft":
			if isPublished {
				continue
			}
		}
		matched = append(matched, result)
	}
	sortDigestResults(matched)
	shown := matched
	if len(shown) > args.Limit {
		shown = shown[:args.Limit]
	}
	collection := args.CollectionID
	if collection == "" {
		collection = "all"
	}
	status := args.Status
	if status == "" {
		status = "all"
	}
	header := fmt.Sprintf("Outline digest | collection: %s | status: %s | pages scanned: %d | documents scanned: %d | in scope: %d | published: %d | draft: %d | matched: %d | more pages: %s\n",
		collection, status, scan.Pages, totalScanned, len(scope), published, draft, len(matched), yesNo(scan.HasMorePages))
	if len(matched) == 0 {
		var b strings.Builder
		b.WriteString(header)
		b.WriteString("No documents matched in the scanned pages.\n")
		if scan.HasMorePages {
			if args.Pages < maxDigestPages {
				b.WriteString("More pages remain; increase pages to scan further.\n")
			} else {
				b.WriteString("More pages remain; narrow query, collection_id or status to scan a smaller result set.\n")
			}
		}
		return clipOutput(b.String(), maxDigestOutputRunes, maxDigestOutputBytes)
	}
	var docs strings.Builder
	for _, result := range shown {
		item := result.Document
		id := clipText(redactInline(item.ID, token), 128)
		title := clipText(redactInline(item.Title, token), maxDigestTitleRunes)
		if title == "" {
			title = id
		}
		collectionID := clipText(redactInline(item.CollectionID, token), 128)
		updated := clipText(redactInline(item.UpdatedAt, token), 100)
		publishedText := "no"
		if documentIsPublished(item) {
			publishedText = "yes"
		}
		fmt.Fprintf(&docs, "- Document %s: %s\n", id, title)
		fmt.Fprintf(&docs, "  Collection: %s | updated: %s | published: %s\n", collectionID, updated, publishedText)
		snippet := clipText(redactInline(result.Context, token), maxDigestSnippetRunes)
		fmt.Fprintf(&docs, "  Snippet: %s\n", snippet)
	}
	hint := ""
	if len(matched) > len(shown) {
		if args.Limit < maxDigestLimit {
			hint = fmt.Sprintf("Showing first %d of %d matched documents; raise limit to see more.\n", len(shown), len(matched))
		} else {
			hint = fmt.Sprintf("Showing first %d of %d matched documents; narrow query, collection_id or status to see fewer results.\n", len(shown), len(matched))
		}
	}
	if hint == "" {
		return clipOutput(header+docs.String(), maxDigestOutputRunes, maxDigestOutputBytes)
	}
	availRunes := maxDigestOutputRunes - utf8.RuneCountInString(header) - utf8.RuneCountInString(hint)
	availBytes := maxDigestOutputBytes - len(header) - len(hint)
	if availRunes < 0 {
		availRunes = 0
	}
	if availBytes < 0 {
		availBytes = 0
	}
	return header + clipOutput(docs.String(), availRunes, availBytes) + hint
}
