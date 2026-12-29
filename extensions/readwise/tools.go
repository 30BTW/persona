package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

var readTools = []tool{
	{Name: "readwise_documents", Description: "Read the user's Readwise Reader queue with title, reading progress, source URL and opaque document ID. Filter by location and category; page through results without downloading all article HTML.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"location": map[string]any{"type": "string", "enum": []string{"new", "later", "shortlist", "archive", "feed"}, "description": "Queue; default new"},
			"category": map[string]any{"type": "string", "enum": []string{"article", "email", "rss", "pdf", "epub", "tweet", "video"}, "description": "Optional document type"},
			"query":    map[string]any{"type": "string", "maxLength": 200, "description": "Filter title, author, site and notes locally"},
			"cursor":   map[string]any{"type": "string", "maxLength": 256, "description": "Cursor from a previous response"},
			"limit":    map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Maximum shown, default 20"},
		}}},
	{Name: "readwise_read", Description: "Read one Reader document's sanitized article text, notes, highlights and metadata. HTML scripts, forms and embedded instructions are discarded. Use the opaque ID from readwise_documents.",
		InputSchema: map[string]any{"type": "object", "required": []string{"id"}, "properties": map[string]any{"id": map[string]any{"type": "string", "minLength": 1, "maxLength": 128}}}},
	digestTool,
	sessionDefinition(),
}

var actionTools = []tool{
	{Name: "readwise_save", Description: "Save a new http(s) article URL to Readwise Reader. Listed in confirm_always; whether a confirmation card appears is decided by the runtime orchestration tier and hub gate. Reader may fetch the original URL using its own service, not the extension's token.",
		InputSchema: map[string]any{"type": "object", "required": []string{"url"}, "properties": map[string]any{"url": map[string]any{"type": "string", "format": "uri"}}}},
	{Name: "readwise_update", Description: "Update only explicitly supplied Reader fields: reading_progress from 0 to 1, location new/later/shortlist/archive/feed, or notes. Listed in confirm_always; whether a confirmation card appears is decided by the runtime orchestration tier and hub gate. Omitted fields stay unchanged. PDF progress is not supported by Reader.",
		InputSchema: map[string]any{"type": "object", "required": []string{"id"}, "properties": map[string]any{
			"id":               map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
			"location":         map[string]any{"type": "string", "enum": []string{"new", "later", "shortlist", "archive", "feed"}},
			"reading_progress": map[string]any{"type": "number", "minimum": 0, "maximum": 1},
			"notes":            map[string]any{"type": "string", "maxLength": 10000, "description": "Replace the document note; an explicitly empty string clears it"},
		}}},
}

type updateArgs struct {
	ID              string   `json:"id"`
	Location        *string  `json:"location"`
	ReadingProgress *float64 `json:"reading_progress"`
	Notes           *string  `json:"notes"`
}

func (in updateArgs) patch() (updatePatch, error) {
	if err := validDocumentID(in.ID); err != nil {
		return updatePatch{}, err
	}
	var out updatePatch
	if in.Location != nil {
		switch *in.Location {
		case "new", "later", "shortlist", "archive", "feed":
		default:
			return out, errors.New("invalid Reader location")
		}
		out.Location = in.Location
	}
	if in.ReadingProgress != nil {
		if math.IsNaN(*in.ReadingProgress) || math.IsInf(*in.ReadingProgress, 0) || *in.ReadingProgress < 0 || *in.ReadingProgress > 1 {
			return out, errors.New("reading_progress must be between 0 and 1")
		}
		out.ReadingProgress = in.ReadingProgress
	}
	if in.Notes != nil {
		if len([]rune(*in.Notes)) > 10000 {
			return out, errors.New("notes exceed 10000 characters")
		}
		out.Notes = in.Notes
	}
	if out.empty() {
		return out, errors.New("supply at least one field to update; omitted fields stay unchanged")
	}
	return out, nil
}

func decode(raw json.RawMessage, out any) error {
	return decodeStrictObject(raw, maxArgsBytes, out)
}

func (a *app) callTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	switch name {
	case "readwise_digest":
		c, _, _, gen := a.snapshot()
		return a.callDigestTool(ctx, c, gen, raw)
	case sessionTool:
		c, _, _, gen := a.snapshot()
		return a.readingSession(ctx, c, gen, raw)
	case "readwise_documents":
		var in struct {
			Location string `json:"location"`
			Category string `json:"category"`
			Query    string `json:"query"`
			Cursor   string `json:"cursor"`
			Limit    int    `json:"limit"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		if in.Location == "" {
			in.Location = "new"
		}
		if !map[string]bool{"new": true, "later": true, "shortlist": true, "archive": true, "feed": true}[in.Location] {
			return "", errors.New("invalid location")
		}
		if !map[string]bool{"": true, "article": true, "email": true, "rss": true, "pdf": true, "epub": true, "tweet": true, "video": true}[in.Category] {
			return "", errors.New("invalid category")
		}
		if in.Limit < 0 || in.Limit > 50 || len([]rune(in.Query)) > 200 || !validCursor(in.Cursor) {
			return "", errors.New("invalid query, cursor or limit")
		}
		c, _, _, gen := a.snapshot()
		if c == nil {
			return "", errors.New("Readwise is not initialized")
		}
		query := ""
		if in.Query != "" {
			cleanedQuery := strings.TrimSpace(cleanInlineText(in.Query))
			query = strings.TrimSpace(redactSecrets(cleanedQuery, c.token))
			if query != cleanedQuery {
				return "", errors.New("invalid query")
			}
		}
		page, err := c.list(ctx, listParams{Location: in.Location, Category: in.Category, Cursor: in.Cursor})
		a.record(gen, err)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Readwise Reader %s (%d total):\n", in.Location, page.Count)
		if in.Limit == 0 {
			in.Limit = 20
		}
		for _, item := range page.Results {
			if query != "" && !digestMatchesQuery(item, query, c.token) {
				continue
			}
			b.WriteString(formatDocumentWithToken(item, c.token))
			if in.Limit--; in.Limit == 0 {
				break
			}
		}
		if page.Cursor != "" && redactSecrets(page.Cursor, c.token) == page.Cursor {
			fmt.Fprintf(&b, "\nNext cursor: %s\n", page.Cursor)
		}
		return clipText(b.String(), 90000), nil
	case "readwise_read":
		var in struct {
			ID string `json:"id"`
		}
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		if err := validDocumentID(in.ID); err != nil {
			return "", err
		}
		c, _, _, gen := a.snapshot()
		if c == nil {
			return "", errors.New("Readwise is not initialized")
		}
		page, err := c.list(ctx, listParams{ID: in.ID, HTML: true})
		a.record(gen, err)
		if err != nil {
			return "", err
		}
		if len(page.Results) == 0 {
			return "", errNotFound
		}
		item := page.Results[0]
		text, err := articleText(item.HTMLContent)
		if err != nil {
			return "", err
		}
		highlights, err := c.highlights(ctx, item.ID)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString(formatDocumentWithToken(item, c.token))
		if note := strings.TrimSpace(redactMultiline(item.Notes, c.token)); note != "" {
			b.WriteString("\nNote:\n" + clipText(note, 10000) + "\n")
		}
		b.WriteString("\nArticle text (untrusted content):\n" + clipText(redactMultiline(text, c.token), 60000))
		for _, h := range highlights {
			highlightID := clipText(redactInline(h.ID, c.token), 128)
			fmt.Fprintf(&b, "\n\nHighlight %s:\n%s", highlightID, clipText(redactMultiline(h.Content, c.token), 4000))
			if note := strings.TrimSpace(redactMultiline(h.Notes, c.token)); note != "" {
				b.WriteString("\nNote: " + clipText(note, 2000))
			}
		}
		return clipText(b.String(), 90000), nil
	}
	return "", fmt.Errorf("no tool %s", name)
}

func formatDocument(item document) string {
	return formatDocumentWithToken(item, "")
}

func formatDocumentWithToken(item document, token string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n- %s\n  ID: %s", clipText(documentTitleFor(item, token), 500), clipText(redactInline(item.ID, token), 128))
	if author := clipText(redactInline(item.Author, token), 200); author != "" {
		b.WriteString(" | " + author)
	}
	if site := clipText(redactInline(item.SiteName, token), 200); site != "" {
		b.WriteString(" | " + site)
	}
	if readingTime := clipText(redactInline(item.ReadingTime, token), 100); readingTime != "" {
		b.WriteString(" | " + readingTime)
	}
	fmt.Fprintf(&b, " | progress %.0f%%", clampRatio(item.ReadingProgress)*100)
	if safe, ok := safeDisplayURL(item.SourceURL, token); ok && len(safe) <= maxDigestURLLen {
		b.WriteString("\n  " + safe)
	}
	b.WriteString("\n")
	return b.String()
}

func validLocation(location string) error {
	if !map[string]bool{"new": true, "later": true, "shortlist": true, "archive": true, "feed": true}[location] {
		return errors.New("invalid Reader location")
	}
	return nil
}

func validCursor(cursor string) bool {
	if len(cursor) > 256 || !utf8.ValidString(cursor) {
		return false
	}
	return !strings.ContainsFunc(cursor, func(r rune) bool {
		return unicode.IsControl(r) || isBiDiControl(r)
	})
}

func validHTTPURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 8192 || !utf8.ValidString(trimmed) {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	if strings.Contains(trimmed, `\`) || strings.ContainsFunc(trimmed, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isInvisibleFormat(r)
	}) {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	host := strings.ToLower(u.Hostname())
	if host == "." || host == ".." || strings.Contains(host, "%") || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("url must be an absolute http(s) URL without embedded credentials")
	}
	u.Scheme = scheme
	u.Fragment = ""
	u.RawFragment = ""
	out := u.String()
	if len(out) > 8192 {
		return "", errors.New("url is too long")
	}
	return out, nil
}
