package kb

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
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
func SearchAgentBackground(ctx context.Context, archive, scope, query string) (matches []agentBackground, truncated bool, err error) {
	if ctx.Err() != nil {
		return nil, false, searchFailure(ctx)
	}
	defer func() {
		if ctx.Err() != nil {
			matches, truncated, err = nil, false, searchFailure(ctx)
		}
	}()
	root, err := os.OpenRoot(archive)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, ErrSearchIncomplete
	}
	defer root.Close()
	query = strings.ToLower(strings.TrimSpace(query))
	for _, kind := range []string{KindProject, KindTopic} {
		if scope != "" && scope != kind {
			continue
		}
		category, err := openAgentNoteDir(root, kind)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, ErrSearchIncomplete
		}
		entries, capped, scanErr := searchAgentBackgroundCategory(ctx, category, kind, query, agentNoteMatches-len(matches))
		category.Close()
		if scanErr != nil {
			return nil, false, scanErr
		}
		matches = append(matches, entries...)
		truncated = truncated || capped
	}
	slices.SortFunc(matches, func(a, b agentBackground) int { return strings.Compare(a.Path, b.Path) })
	remaining := agentBackgroundTotalBytes
	for i, match := range matches {
		limit := min(remaining, agentBackgroundSnippetBytes)
		if len(match.Text) > limit {
			truncated = true
			matches[i].Text = agentBackgroundSnippet(match.Text, query, limit)
			if matches[i].Text == "" {
				return matches[:i], true, nil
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

func searchAgentBackgroundCategory(ctx context.Context, category *os.Root, kind, query string, left int) ([]agentBackground, bool, error) {
	dir, err := category.Open(".")
	if err != nil {
		return nil, false, ErrSearchIncomplete
	}
	defer dir.Close()
	entries, err := dir.ReadDir(agentNoteEntries + 1)
	if err != nil && err != io.EOF {
		return nil, false, ErrSearchIncomplete
	}
	if len(entries) > agentNoteEntries {
		return nil, false, ErrSearchIncomplete
	}
	truncated := false
	var matches []agentBackground
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil, false, searchFailure(ctx)
		}
		slug := entry.Name()
		if !entry.IsDir() || !agentNoteID(slug) {
			continue
		}
		const file = "summary.md"
		body, updated, ok, err := readAgentBackground(category, kind, slug)
		if err != nil {
			return nil, false, err
		}
		if !ok || (!strings.Contains(strings.ToLower(slug), query) && !strings.Contains(strings.ToLower(body), query)) {
			continue
		}
		if len(matches) == left {
			truncated = true
			continue
		}
		matches = append(matches, agentBackground{Path: kind + "/" + slug + "/" + file, Text: body, UpdatedAt: updated})
	}
	return matches, truncated, nil
}

func readAgentBackground(category *os.Root, kind, slug string) (string, time.Time, bool, error) {
	// Pin both reads to the same directory even if the slug is replaced.
	dir, err := openAgentNoteDir(category, slug)
	if err != nil {
		return "", time.Time{}, false, ErrSearchIncomplete
	}
	defer dir.Close()
	meta, _, err := readAgentPublication(dir, ".", "meta.json")
	if errors.Is(err, ErrSearchIncomplete) {
		return "", time.Time{}, false, err
	}
	if err != nil {
		return "", time.Time{}, false, nil
	}
	var tags Tagging
	switch kind {
	case KindProject:
		var p Project
		if json.Unmarshal([]byte(meta), &p) != nil || p.Slug != slug {
			return "", time.Time{}, false, nil
		}
		tags = p.Tagging
	case KindTopic:
		var t Topic
		if json.Unmarshal([]byte(meta), &t) != nil || t.Slug != slug {
			return "", time.Time{}, false, nil
		}
		tags = t.Tagging
	default:
		return "", time.Time{}, false, nil
	}
	// Unknown category names must also fail closed.
	if len(tags.SensitiveCategories) != 0 {
		return "", time.Time{}, false, nil
	}
	body, updated, err := readAgentPublication(dir, ".", "summary.md")
	if errors.Is(err, ErrSearchIncomplete) {
		return "", time.Time{}, false, err
	}
	return body, updated, err == nil, nil
}
