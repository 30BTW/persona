package kb

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	agentBackgroundSnippetBytes = 1024
	agentBackgroundTotalBytes   = 8192
)

type agentBackground struct {
	Path      string
	Text      string
	UpdatedAt time.Time
}

// SearchAgentBackground returns bounded excerpts from known non-sensitive projects and topics.
// The caller has validated scope and query through SearchAgentNotes.
func SearchAgentBackground(ctx context.Context, archive, scope, query string) (matches []agentBackground, truncated bool) {
	root, err := os.OpenRoot(archive)
	if err != nil {
		return nil, false
	}
	defer root.Close()
	query = strings.ToLower(strings.TrimSpace(query))
	for _, kind := range []string{KindProject, KindTopic} {
		if scope != "" && scope != kind {
			continue
		}
		category, err := openAgentNoteDir(root, kind)
		if err != nil {
			continue
		}
		entries, capped := searchAgentBackgroundCategory(ctx, category, kind, query, agentNoteMatches-len(matches))
		category.Close()
		matches = append(matches, entries...)
		truncated = truncated || capped
		if len(matches) == agentNoteMatches {
			break
		}
	}
	slices.SortFunc(matches, func(a, b agentBackground) int { return strings.Compare(a.Path, b.Path) })
	remaining := agentBackgroundTotalBytes
	for i, match := range matches {
		limit := min(remaining, agentBackgroundSnippetBytes)
		if len(match.Text) > limit {
			truncated = true
			matches[i].Text = agentBackgroundSnippet(match.Text, query, limit)
			if matches[i].Text == "" {
				return matches[:i], true
			}
		}
		remaining -= len(matches[i].Text)
	}
	return
}

// Keep the hit in view even when lowercasing changes byte offsets. For a
// slug-only match, show the beginning of the summary.
func agentBackgroundSnippet(body, query string, limit int) string {
	start := 0
	if before, _, found := strings.Cut(strings.ToLower(body), query); found {
		runes := []rune(body)
		first := utf8.RuneCountInString(before)
		hit := len(string(runes[first : first+utf8.RuneCountInString(query)]))
		if hit > limit {
			return ""
		}
		offset := len(string(runes[:first]))
		start = min(len(body)-limit, max(0, offset-(limit-hit)/2))
	}
	end := start + limit
	for start < end && !utf8.RuneStart(body[start]) {
		start++
	}
	for end > start && end < len(body) && !utf8.RuneStart(body[end]) {
		end--
	}
	return body[start:end]
}

func searchAgentBackgroundCategory(ctx context.Context, category *os.Root, kind, query string, left int) ([]agentBackground, bool) {
	dir, err := category.Open(".")
	if err != nil {
		return nil, true
	}
	defer dir.Close()
	entries, err := dir.ReadDir(agentNoteEntries + 1)
	if err != nil && err != io.EOF {
		return nil, true
	}
	truncated := len(entries) > agentNoteEntries
	var matches []agentBackground
	for _, entry := range entries[:min(len(entries), agentNoteEntries)] {
		if ctx.Err() != nil {
			return matches, true
		}
		slug := entry.Name()
		if !entry.IsDir() || !agentNoteID(slug) {
			continue
		}
		const file = "summary.md"
		body, updated, ok := readAgentBackground(category, kind, slug)
		if !ok || (!strings.Contains(strings.ToLower(slug), query) && !strings.Contains(strings.ToLower(body), query)) {
			continue
		}
		matches = append(matches, agentBackground{Path: kind + "/" + slug + "/" + file, Text: body, UpdatedAt: updated})
		if len(matches) == left {
			return matches, true
		}
	}
	return matches, truncated
}

func readAgentBackground(category *os.Root, kind, slug string) (string, time.Time, bool) {
	// Pin both reads to the same directory even if the slug is replaced.
	dir, err := openAgentNoteDir(category, slug)
	if err != nil {
		return "", time.Time{}, false
	}
	defer dir.Close()
	meta, _, err := readAgentPublication(dir, ".", "meta.json")
	if err != nil {
		return "", time.Time{}, false
	}
	var tags Tagging
	switch kind {
	case KindProject:
		var p Project
		if json.Unmarshal([]byte(meta), &p) != nil || p.Slug != slug {
			return "", time.Time{}, false
		}
		tags = p.Tagging
	case KindTopic:
		var t Topic
		if json.Unmarshal([]byte(meta), &t) != nil || t.Slug != slug {
			return "", time.Time{}, false
		}
		tags = t.Tagging
	default:
		return "", time.Time{}, false
	}
	// Unknown category names must also fail closed.
	if len(tags.SensitiveCategories) != 0 {
		return "", time.Time{}, false
	}
	body, updated, err := readAgentPublication(dir, ".", "summary.md")
	return body, updated, err == nil
}
