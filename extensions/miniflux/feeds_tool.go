package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

type feedsArgs struct {
	Category   *string `json:"category"`
	Query      *string `json:"query"`
	UnreadOnly *bool   `json:"unread_only"`
	Limit      *int    `json:"limit"`
}

type feedFilterOptions struct {
	Category   string
	Query      string
	UnreadOnly bool
	Limit      int
}

func decodeFeedsArgs(raw json.RawMessage) (feedsArgs, error) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return feedsArgs{}, errors.New("invalid arguments: expected a JSON object")
	}
	var in feedsArgs
	if err := decode(raw, &in); err != nil {
		return feedsArgs{}, err
	}
	if err := rejectNullFields(trimmed, "category", "query", "unread_only", "limit"); err != nil {
		return feedsArgs{}, fmt.Errorf("invalid arguments: %w", err)
	}
	return in, nil
}

func cleanFilterText(raw, name string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("%s must be valid UTF-8", name)
	}
	if n := utf8.RuneCountInString(raw); n < 1 || n > maxFeedFilterChars {
		return "", fmt.Errorf("%s must be 1 to %d characters", name, maxFeedFilterChars)
	}
	cleaned := cleanDisplayText(raw)
	if cleaned == "" {
		return "", fmt.Errorf("%s must not be empty", name)
	}
	return cleaned, nil
}

func (in *feedsArgs) validate() (feedFilterOptions, error) {
	opts := feedFilterOptions{Limit: defaultFeedLimit}
	var err error
	if in.Category != nil {
		if opts.Category, err = cleanFilterText(*in.Category, "category"); err != nil {
			return feedFilterOptions{}, err
		}
	}
	if in.Query != nil {
		if opts.Query, err = cleanFilterText(*in.Query, "query"); err != nil {
			return feedFilterOptions{}, err
		}
	}
	if in.UnreadOnly != nil {
		opts.UnreadOnly = *in.UnreadOnly
	}
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > maxFeedListLimit {
			return feedFilterOptions{}, fmt.Errorf("limit must be between 1 and %d", maxFeedListLimit)
		}
		opts.Limit = *in.Limit
	}
	return opts, nil
}

type feedRow struct {
	ID            int64
	Title         string
	Category      string
	Unread        int64
	Read          int64
	Disabled      bool
	ParsingErrors int
	SiteURL       string
	FeedURL       string
}

type feedSelection struct {
	Rows         []feedRow
	TotalFeeds   int
	MatchedFeeds int
	TotalUnread  int64
	Abnormal     int
}

func selectFeeds(feeds []feed, reads, unreads map[string]int, opts feedFilterOptions) feedSelection {
	valid := make([]feed, 0, len(feeds))
	var totalUnread int64
	abnormal := 0
	for _, f := range feeds {
		if f.ID <= 0 {
			continue
		}
		valid = append(valid, f)
		totalUnread = saturatingAddInt64(totalUnread, counterFor(unreads, f.ID))
		if f.ParsingErrorCount > 0 {
			abnormal++
		}
	}
	qLower := strings.ToLower(opts.Query)
	rows := make([]feedRow, 0, len(valid))
	for _, f := range valid {
		title := cleanDisplayText(f.Title)
		cat := cleanDisplayText(f.Category.Title)
		if cat == "" {
			cat = defaultUncategorized
		}
		if opts.Category != "" && !strings.EqualFold(cat, opts.Category) {
			continue
		}
		if opts.Query != "" {
			if !strings.Contains(strings.ToLower(title), qLower) && !strings.Contains(strings.ToLower(cat), qLower) {
				continue
			}
		}
		unread := counterFor(unreads, f.ID)
		if opts.UnreadOnly && unread == 0 {
			continue
		}
		parsingErrors := f.ParsingErrorCount
		if parsingErrors < 0 {
			parsingErrors = 0
		}
		rows = append(rows, feedRow{
			ID:            f.ID,
			Title:         title,
			Category:      cat,
			Unread:        unread,
			Read:          counterFor(reads, f.ID),
			Disabled:      f.Disabled,
			ParsingErrors: parsingErrors,
			SiteURL:       safeHTTPSLink(f.SiteURL),
			FeedURL:       safeHTTPSLink(f.FeedURL),
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Unread != rows[j].Unread {
			return rows[i].Unread > rows[j].Unread
		}
		li, lj := strings.ToLower(rows[i].Title), strings.ToLower(rows[j].Title)
		if li != lj {
			return li < lj
		}
		if rows[i].Title != rows[j].Title {
			return rows[i].Title < rows[j].Title
		}
		return rows[i].ID < rows[j].ID
	})
	sel := feedSelection{
		TotalFeeds:   len(valid),
		MatchedFeeds: len(rows),
		TotalUnread:  totalUnread,
		Abnormal:     abnormal,
	}
	limit := opts.Limit
	if limit < 1 || limit > maxFeedListLimit {
		limit = defaultFeedLimit
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	sel.Rows = rows
	return sel
}

func formatFeeds(feeds []feed, reads, unreads map[string]int, opts feedFilterOptions, token string) string {
	sel := selectFeeds(feeds, reads, unreads, opts)
	var b strings.Builder
	fmt.Fprintf(&b, "Feeds: %d shown of %d total | Total unread: %d | Parsing errors: %d\n", len(sel.Rows), sel.TotalFeeds, sel.TotalUnread, sel.Abnormal)
	if sel.MatchedFeeds > len(sel.Rows) {
		fmt.Fprintf(&b, "%d more feeds match; increase limit to see them.\n", sel.MatchedFeeds-len(sel.Rows))
	}
	if len(sel.Rows) == 0 {
		b.WriteString("No feeds match this filter.\n")
		return b.String()
	}
	for _, row := range sel.Rows {
		title := redactSecrets(row.Title, token)
		if title == "" {
			title = fmt.Sprintf("#%d", row.ID)
		}
		cat := redactSecrets(row.Category, token)
		if cat == "" {
			cat = defaultUncategorized
		}
		fmt.Fprintf(&b, "- Feed #%d: %s\n  Category: %s | unread: %d | read: %d | disabled: %t | parsing errors: %d\n",
			row.ID, clipText(title, 300), clipText(cat, 120), row.Unread, row.Read, row.Disabled, row.ParsingErrors)
		if row.SiteURL != "" {
			fmt.Fprintf(&b, "  Site: %s\n", clipText(redactSecrets(row.SiteURL, token), 500))
		}
		if row.FeedURL != "" {
			fmt.Fprintf(&b, "  Feed URL: %s\n", clipText(redactSecrets(row.FeedURL, token), 500))
		}
	}
	return b.String()
}
