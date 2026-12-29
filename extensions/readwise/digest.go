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

// documentStatus classifies a document's reading progress. A missing or null
// reading_progress is unknown, never unread.
func documentStatus(item document) string {
	if item.ReadingProgressUnknown {
		return "unknown"
	}
	return digestClass(item.ReadingProgress)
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
	progressText := "unknown"
	if !item.ReadingProgressUnknown {
		progressText = fmt.Sprintf("%.0f%%", clampRatio(item.ReadingProgress)*100)
	}
	fmt.Fprintf(b, " | progress: %s | status: %s | notes: %s\n",
		progressText, documentStatus(item), digestYesNo(digestHasNotes(item)))
	if safe, ok := safeDisplayURL(item.SourceURL, token); ok && len(safe) <= maxDigestURLLen {
		fmt.Fprintf(b, "  %s\n", safe)
	}
}

func digestHeaderLine(req digestRequest, queryDisplay, categoryDisplay string, pages, scanned, scoped, unread, inProgress, finished, unknown, withNotes, matched, showing int, hasMore bool) string {
	return fmt.Sprintf("Readwise digest | location: %s | category: %s | query: %s | status: %s | pages scanned: %d | documents scanned: %d | in scope: %d | progress: unread %d, in progress %d, finished %d, unknown %d | with notes: %d | matched: %d | showing: %d | more pages: %s\n",
		req.Location, categoryDisplay, queryDisplay, req.Status, pages, scanned, scoped,
		unread, inProgress, finished, unknown, withNotes, matched, showing, digestYesNo(hasMore))
}

func digestMoreFooter(pages int, hasMore bool) string {
	if !hasMore {
		return ""
	}
	if pages < maxDigestPages {
		return "More pages remain unscanned; increase pages (up to 5) or narrow the filters.\n"
	}
	return "More pages remain unscanned at the 5-page scan limit; narrow the filters to see more.\n"
}

func digestLimitFooter(req digestRequest, shown, matched int) string {
	if matched <= shown {
		return ""
	}
	if req.Limit >= maxDigestLimit {
		return fmt.Sprintf("Showing first %d of %d matched documents; narrow the filters (location, category, query or status) to see more.\n", shown, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched documents; raise limit (up to %d) or narrow the filters to see more.\n", shown, matched, maxDigestLimit)
}

func digestCapFooter(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched documents (output cap reached); narrow the filters to see the rest.\n", emitted, matched)
}

// formatDigest reports the filters, scanned pages, scanned total, in-scope
// count, real progress distribution, matched count, showing count and
// remaining pages before listing matched documents. Counts are computed after
// the query scope filter and before the status filter.
func formatDigest(scan digestScan, req digestRequest, token string) string {
	return formatDigestBudget(scan, req, token, maxDigestOutputRunes, maxDigestOutputBytes)
}

// formatDigestBudget assembles the digest within both the rune and byte
// budgets. It reserves space for the header (including showing: %d) and the
// worst-case tail notice, appends whole documents one by one, and reports the
// exact emitted count. When the output cap stops before every matched document
// (even when matched <= limit), the tail says how many were emitted and why.
func formatDigestBudget(scan digestScan, req digestRequest, token string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	var scoped []document
	for _, doc := range scan.Docs {
		if !digestMatchesQuery(doc, req.Query, token) {
			continue
		}
		scoped = append(scoped, doc)
	}
	unread, inProgress, finished, unknown, withNotes := 0, 0, 0, 0, 0
	for _, doc := range scoped {
		switch documentStatus(doc) {
		case "unread":
			unread++
		case "in_progress":
			inProgress++
		case "finished":
			finished++
		case "unknown":
			unknown++
		}
		if digestHasNotes(doc) {
			withNotes++
		}
	}
	var matched []document
	for _, doc := range scoped {
		if req.Status == "all" || documentStatus(doc) == req.Status {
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
	if len(matched) == 0 {
		var b strings.Builder
		b.WriteString(digestHeaderLine(req, queryDisplay, categoryDisplay, scan.Pages, len(scan.Docs), len(scoped),
			unread, inProgress, finished, unknown, withNotes, 0, 0, scan.HasMore))
		b.WriteString("No documents match the filters in the scanned pages.\n")
		b.WriteString(digestMoreFooter(req.Pages, scan.HasMore))
		return clipDigestOutput(b.String(), maxRunes, maxBytes)
	}
	candidates := matched
	if len(candidates) > req.Limit {
		candidates = candidates[:req.Limit]
	}
	docTexts := make([]string, len(candidates))
	for i, item := range candidates {
		var db strings.Builder
		writeDigestDocument(&db, item, token)
		docTexts[i] = db.String()
	}
	worstHeader := digestHeaderLine(req, queryDisplay, categoryDisplay, scan.Pages, len(scan.Docs), len(scoped),
		unread, inProgress, finished, unknown, withNotes, len(matched), len(matched), scan.HasMore)
	worstCap := digestCapFooter(len(matched), len(matched))
	worstLimit := ""
	if len(matched) > req.Limit {
		worstLimit = digestLimitFooter(req, len(candidates), len(matched))
	}
	worstLimitMore := worstLimit + digestMoreFooter(req.Pages, scan.HasMore)
	worstTailRunes := max(utf8.RuneCountInString(worstCap), utf8.RuneCountInString(worstLimitMore))
	worstTailBytes := max(len(worstCap), len(worstLimitMore))
	budgetRunes := maxRunes - utf8.RuneCountInString(worstHeader) - worstTailRunes
	budgetBytes := maxBytes - len(worstHeader) - worstTailBytes
	emitted, usedRunes, usedBytes := 0, 0, 0
	capReached := false
	if budgetRunes < 0 || budgetBytes < 0 {
		capReached = len(docTexts) > 0
	} else {
		for _, docText := range docTexts {
			r := utf8.RuneCountInString(docText)
			if usedRunes+r > budgetRunes || usedBytes+len(docText) > budgetBytes {
				capReached = true
				break
			}
			usedRunes += r
			usedBytes += len(docText)
			emitted++
		}
	}
	var b strings.Builder
	b.WriteString(digestHeaderLine(req, queryDisplay, categoryDisplay, scan.Pages, len(scan.Docs), len(scoped),
		unread, inProgress, finished, unknown, withNotes, len(matched), emitted, scan.HasMore))
	for i := 0; i < emitted; i++ {
		b.WriteString(docTexts[i])
	}
	if capReached {
		b.WriteString(digestCapFooter(emitted, len(matched)))
	} else {
		b.WriteString(digestLimitFooter(req, emitted, len(matched)))
		b.WriteString(digestMoreFooter(req.Pages, scan.HasMore))
	}
	out := b.String()
	if utf8.RuneCountInString(out) > maxRunes || len(out) > maxBytes {
		return clipDigestOutput(out, maxRunes, maxBytes)
	}
	return out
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
