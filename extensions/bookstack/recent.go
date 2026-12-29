package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	recentPageSize       = 50
	maxRecentScanPages   = 5
	defaultRecentLimit   = 20
	maxRecentLimit       = 50
	maxRecentOutputRunes = 90000
	maxRecentOutputBytes = 90000
	maxRecentTitleRunes  = 500
)

type recentScan struct {
	Pages        []page
	PagesScanned int
	HasMore      bool
}

// recentPages reads one bounded batch of pages ordered by BookStack's updated_at descending. It reuses the verified
// read-only GET /api/pages route and only adds the documented count, offset, sort and optional book filter parameters.
func (c *client) recentPages(ctx context.Context, bookID int64, offset int) (listPage[page], error) {
	if bookID < 0 {
		return listPage[page]{}, errors.New("book ID must be positive")
	}
	if err := validOffset(offset); err != nil {
		return listPage[page]{}, err
	}
	q := url.Values{
		"count":  {strconv.Itoa(recentPageSize)},
		"offset": {strconv.Itoa(offset)},
		"sort":   {"-updated_at"},
	}
	if bookID > 0 {
		q.Set("filter[book_id]", strconv.FormatInt(bookID, 10))
	}
	var out listPage[page]
	err := c.do(ctx, http.MethodGet, "/api/pages", q, nil, &out)
	return out, err
}

func scanRecentPages(ctx context.Context, c *client, bookID int64) (recentScan, error) {
	var scan recentScan
	seen := map[int64]bool{}
	for pageIndex := 0; pageIndex < maxRecentScanPages; pageIndex++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return recentScan{}, classifyTransportError(ctx, err)
			}
		}
		batch, err := c.recentPages(ctx, bookID, pageIndex*recentPageSize)
		if err != nil {
			return recentScan{}, err
		}
		scan.PagesScanned++
		added := 0
		for _, item := range batch.Data {
			if item.ID <= 0 || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			scan.Pages = append(scan.Pages, item)
			added++
		}
		if len(batch.Data) < recentPageSize || added == 0 {
			scan.HasMore = false
			return scan, nil
		}
		if batch.Total > 0 && pageIndex*recentPageSize+len(batch.Data) >= batch.Total {
			scan.HasMore = false
			return scan, nil
		}
		scan.HasMore = true
	}
	return scan, nil
}

func filterRecentPages(pages []page, includeDrafts, includeTemplates bool) []page {
	out := make([]page, 0, len(pages))
	for _, item := range pages {
		if !includeDrafts && item.Draft {
			continue
		}
		if !includeTemplates && item.Template {
			continue
		}
		out = append(out, item)
	}
	return out
}

func parseUpdatedAt(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// sortRecentPages orders pages by updated_at descending, then by ID ascending. Pages without a parseable timestamp
// follow pages with a valid timestamp, ordered by their raw updated_at descending and ID ascending, so the result is
// deterministic.
func sortRecentPages(pages []page) {
	sort.SliceStable(pages, func(i, j int) bool {
		ti, oki := parseUpdatedAt(pages[i].UpdatedAt)
		tj, okj := parseUpdatedAt(pages[j].UpdatedAt)
		switch {
		case oki && okj:
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
		case oki != okj:
			return oki
		default:
			ai := strings.TrimSpace(pages[i].UpdatedAt)
			aj := strings.TrimSpace(pages[j].UpdatedAt)
			if ai != aj {
				return ai > aj
			}
		}
		return pages[i].ID < pages[j].ID
	})
}

func recentPageLink(base string, item page, tokenID, tokenSecret string) string {
	if raw := strings.TrimSpace(item.URL); raw != "" {
		return safeLinkForBase(base, raw, tokenID, tokenSecret)
	}
	return safeLink(pageLink(base, item.ID), tokenID, tokenSecret)
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func formatRecentPages(scan recentScan, matched []page, bookID int64, includeDrafts, includeTemplates bool, limit int, base, tokenID, tokenSecret string) string {
	scope := "all books"
	if bookID > 0 {
		scope = fmt.Sprintf("book #%d (book_id=%d)", bookID, bookID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "BookStack recent pages | scope: %s | drafts included: %s | templates included: %s | pages scanned: %d | scanned: %d | matched: %d | more pages: %s\n",
		scope, yesNo(includeDrafts), yesNo(includeTemplates), scan.PagesScanned, len(scan.Pages), len(matched), yesNo(scan.HasMore))
	if len(matched) == 0 {
		if len(scan.Pages) == 0 {
			b.WriteString("No visible pages.\n")
		} else {
			b.WriteString("No pages match the filters.\n")
		}
		return clipOutput(b.String(), maxRecentOutputRunes, maxRecentOutputBytes)
	}
	shown := matched
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, item := range shown {
		title := clipText(redactSecrets(sanitizeSingleLine(item.Name), tokenID, tokenSecret), maxRecentTitleRunes)
		if title == "" {
			title = "(untitled)"
		}
		updated := clipText(redactSecrets(sanitizeSingleLine(item.UpdatedAt), tokenID, tokenSecret), 100)
		if updated == "" {
			updated = "unknown"
		}
		link := recentPageLink(base, item, tokenID, tokenSecret)
		if link == "" {
			link = "none"
		}
		fmt.Fprintf(&b, "- Page #%d: %s\n  Book ID: %d | draft: %s | template: %s | updated: %s\n  URL: %s\n",
			item.ID, title, item.BookID, yesNo(item.Draft), yesNo(item.Template), updated, link)
	}
	if len(matched) > len(shown) {
		if limit < maxRecentLimit {
			fmt.Fprintf(&b, "Showing first %d of %d matched pages; raise limit to see more.\n", len(shown), len(matched))
		} else {
			fmt.Fprintf(&b, "Showing first %d of %d matched pages; narrow book_id or filters to see more.\n", len(shown), len(matched))
		}
	}
	return clipOutput(b.String(), maxRecentOutputRunes, maxRecentOutputBytes)
}
