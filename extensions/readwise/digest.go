package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxDigestPages       = 5
	defaultDigestPages   = 2
	maxDigestLimit       = 50
	defaultDigestLimit   = 20
	maxDigestQueryRunes  = 200
	digestPageSize       = 50
	maxDigestOutputRunes = 90000
	maxDigestOutputBytes = 90000
	maxDigestTitleRunes  = 500
	maxDigestAuthorRunes = 200
	maxDigestSiteRunes   = 200
	maxDigestIDRunes     = 128
	maxDigestURLLen      = 1000
	digestTruncatedNote  = "\n[output truncated: narrow the filters or lower limit to see the rest]"
)

type digestRequest struct {
	Location string
	Category string
	Query    string
	Status   string
	Pages    int
	Limit    int
}

type digestScan struct {
	Docs    []document
	Pages   int
	HasMore bool
}

func digestClass(progress float64) string {
	switch {
	case math.IsNaN(progress) || progress <= 0:
		return "unread"
	case progress >= 1:
		return "finished"
	default:
		return "in_progress"
	}
}

func digestHasNotes(item document) bool {
	return strings.TrimSpace(cleanMultilineText(item.Notes)) != ""
}

func digestUpdatedAt(item document) time.Time {
	for _, raw := range []string{item.LastMovedAt, item.SavedAt} {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

// digestOrder sorts deterministically: higher reading progress first, then
// newer update time (last_moved_at, else saved_at), then opaque document ID.
func digestOrder(a, b document) int {
	pa, pb := clampRatio(a.ReadingProgress), clampRatio(b.ReadingProgress)
	if pa != pb {
		if pa > pb {
			return -1
		}
		return 1
	}
	ta, tb := digestUpdatedAt(a), digestUpdatedAt(b)
	if !ta.Equal(tb) {
		if ta.After(tb) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func digestSearchText(item document, token string) string {
	parts := []string{
		redactInline(item.Title, token),
		redactInline(item.Author, token),
		redactInline(item.SiteName, token),
		redactMultiline(item.Notes, token),
	}
	return strings.ToLower(strings.Join(parts, "\n"))
}

func digestMatchesQuery(item document, query, token string) bool {
	if query == "" {
		return true
	}
	return strings.Contains(digestSearchText(item, token), strings.ToLower(query))
}

// scanDigest reuses the verified read-only /list/ cursor pagination with the
// same bounded limit=50 query as the session planner. It stops on an empty
// cursor or repeated cursor and never requests HTML.
func (a *app) scanDigest(ctx context.Context, c *client, location, category string, pages int) (digestScan, error) {
	var out digestScan
	cursor := ""
	seenCursors := map[string]bool{}
	seenIDs := map[string]bool{}
	for page := 0; page < pages; page++ {
		if err := ctx.Err(); err != nil {
			return digestScan{}, err
		}
		query := listQuery(listParams{Location: location, Category: category, Cursor: cursor})
		query.Set("limit", strconv.Itoa(digestPageSize))
		var batch listPage
		if err := c.do(ctx, http.MethodGet, "/list/", query, nil, &batch); err != nil {
			return digestScan{}, err
		}
		out.Pages++
		for _, item := range batch.Results {
			id := item.ID
			if strings.TrimSpace(id) == "" || seenIDs[id] || redactSecrets(id, c.token) != id {
				continue
			}
			seenIDs[id] = true
			out.Docs = append(out.Docs, item)
		}
		if batch.Cursor == "" {
			out.HasMore = false
			break
		}
		if !validCursor(batch.Cursor) || redactSecrets(batch.Cursor, c.token) != batch.Cursor {
			return digestScan{}, errors.New("Readwise returned an invalid pagination cursor")
		}
		if seenCursors[batch.Cursor] {
			return digestScan{}, errors.New("Readwise repeated its pagination cursor")
		}
		seenCursors[batch.Cursor] = true
		out.HasMore = true
		if len(batch.Results) == 0 {
			break
		}
		cursor = batch.Cursor
	}
	return out, nil
}

func digestYesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func digestTitle(item document, token string) string {
	if t := redactInline(item.Title, token); t != "" {
		return t
	}
	if u, ok := safeDisplayURL(item.SourceURL, token); ok {
		return u
	}
	if id := redactInline(item.ID, token); id != "" {
		return id
	}
	return "(untitled)"
}

func writeDigestDocument(b *strings.Builder, item document, token string) {
	title := clipText(digestTitle(item, token), maxDigestTitleRunes)
	if title == "" {
		title = "(untitled)"
	}
	fmt.Fprintf(b, "- %s\n", title)
	fmt.Fprintf(b, "  ID: %s", clipText(redactInline(item.ID, token), maxDigestIDRunes))
	if author := clipText(redactInline(item.Author, token), maxDigestAuthorRunes); author != "" {
		b.WriteString(" | author: " + author)
	}
	if site := clipText(redactInline(item.SiteName, token), maxDigestSiteRunes); site != "" {
		b.WriteString(" | site: " + site)
	}
	fmt.Fprintf(b, " | progress: %.0f%% | status: %s | notes: %s\n",
		clampRatio(item.ReadingProgress)*100, digestClass(item.ReadingProgress), digestYesNo(digestHasNotes(item)))
	if safe, ok := safeDisplayURL(item.SourceURL, token); ok && len(safe) <= maxDigestURLLen {
		fmt.Fprintf(b, "  %s\n", safe)
	}
}

// formatDigest reports the filters, scanned pages, scanned total, in-scope
// count, real progress distribution, matched count and remaining pages before
// listing matched documents. Counts are computed after the query scope filter
// and before the status filter.
func formatDigest(scan digestScan, req digestRequest, token string) string {
	var scoped []document
	for _, doc := range scan.Docs {
		if !digestMatchesQuery(doc, req.Query, token) {
			continue
		}
		scoped = append(scoped, doc)
	}
	unread, inProgress, finished, withNotes := 0, 0, 0, 0
	for _, doc := range scoped {
		switch digestClass(doc.ReadingProgress) {
		case "unread":
			unread++
		case "in_progress":
			inProgress++
		case "finished":
			finished++
		}
		if digestHasNotes(doc) {
			withNotes++
		}
	}
	var matched []document
	for _, doc := range scoped {
		if req.Status == "all" || digestClass(doc.ReadingProgress) == req.Status {
			matched = append(matched, doc)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		return digestOrder(matched[i], matched[j]) < 0
	})
	queryDisplay := "none"
	if req.Query != "" {
		queryDisplay = fmt.Sprintf("%q", clipText(req.Query, maxDigestQueryRunes))
	}
	categoryDisplay := req.Category
	if categoryDisplay == "" {
		categoryDisplay = "any"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Readwise digest | location: %s | category: %s | query: %s | status: %s | pages scanned: %d | documents scanned: %d | in scope: %d | progress: unread %d, in progress %d, finished %d | with notes: %d | matched: %d | more pages: %s\n",
		req.Location, categoryDisplay, queryDisplay, req.Status, scan.Pages, len(scan.Docs), len(scoped),
		unread, inProgress, finished, withNotes, len(matched), digestYesNo(scan.HasMore))
	if len(matched) == 0 {
		b.WriteString("No documents match the filters in the scanned pages.\n")
		if scan.HasMore {
			if req.Pages < maxDigestPages {
				b.WriteString("More pages remain unscanned; increase pages (up to 5) or narrow the filters.\n")
			} else {
				b.WriteString("More pages remain unscanned at the 5-page scan limit; narrow the filters to see more.\n")
			}
		}
		return b.String()
	}
	shown := matched
	if len(shown) > req.Limit {
		shown = shown[:req.Limit]
	}
	for _, item := range shown {
		writeDigestDocument(&b, item, token)
	}
	var footers []string
	if len(matched) > len(shown) {
		if req.Limit >= maxDigestLimit {
			footers = append(footers, fmt.Sprintf("Showing first %d of %d matched documents; narrow the filters (location, category, query or status) to see more.", len(shown), len(matched)))
		} else {
			footers = append(footers, fmt.Sprintf("Showing first %d of %d matched documents; raise limit (up to %d) or narrow the filters to see more.", len(shown), len(matched), maxDigestLimit))
		}
	}
	if scan.HasMore {
		if req.Pages < maxDigestPages {
			footers = append(footers, "More pages remain unscanned; increase pages (up to 5) or narrow the filters.")
		} else {
			footers = append(footers, "More pages remain unscanned at the 5-page scan limit; narrow the filters to see more.")
		}
	}
	for _, footer := range footers {
		b.WriteString(footer)
		b.WriteString("\n")
	}
	return b.String()
}

// clipDigestOutput bounds the digest to both the rune and byte limits while
// reserving room for the tail truncation notice.
func clipDigestOutput(text string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return text
	}
	noticeRunes := utf8.RuneCountInString(digestTruncatedNote)
	noticeBytes := len(digestTruncatedNote)
	if noticeRunes > maxRunes || noticeBytes > maxBytes {
		return clipRunesBytes(text, maxRunes, maxBytes)
	}
	return clipRunesBytes(text, maxRunes-noticeRunes, maxBytes-noticeBytes) + digestTruncatedNote
}
