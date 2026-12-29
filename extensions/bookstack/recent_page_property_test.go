package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const propertySeeds = 20

func comparablePageView(v *wire.View) *wire.View {
	cp := *v
	cp.Sections = make([]wire.Section, len(v.Sections))
	for i, s := range v.Sections {
		cp.Sections[i] = s
		cp.Sections[i].Items = append([]wire.Component(nil), s.Items...)
		for j := range cp.Sections[i].Items {
			it := cp.Sections[i].Items[j]
			if it.Action != nil && it.Action.Push != nil {
				push := *it.Action.Push
				push.State = ""
				act := *it.Action
				act.Push = &push
				it.Action = &act
				cp.Sections[i].Items[j] = it
			}
		}
	}
	return &cp
}

func oracleRecentSort(pages []page) {
	sort.SliceStable(pages, func(i, j int) bool {
		ti, ei := time.Parse(time.RFC3339Nano, strings.TrimSpace(pages[i].UpdatedAt))
		tj, ej := time.Parse(time.RFC3339Nano, strings.TrimSpace(pages[j].UpdatedAt))
		if ei == nil && ej == nil {
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
		} else if (ei == nil) != (ej == nil) {
			return ei == nil
		} else {
			ai, aj := strings.TrimSpace(pages[i].UpdatedAt), strings.TrimSpace(pages[j].UpdatedAt)
			if ai != aj {
				return ai > aj
			}
		}
		return pages[i].ID < pages[j].ID
	})
}

func TestRecentToolPropertyDeterministicBounded(t *testing.T) {
	seen := map[string]int{}
	note := func(key string) { seen[key]++ }

	for seed := range propertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 17)))
		f := newRecentFixture(t, nil)
		base := f.srv.URL

		var pages []page
		switch {
		case seed == 0:
		case seed == 1:
			for i := range 60 {
				pages = append(pages, page{ID: int64(i + 1), BookID: 8, Name: fmt.Sprintf("Page %d", i+1), UpdatedAt: fmt.Sprintf("2026-11-%02dT10:%02d:00Z", 1+i%28, i%60)})
			}
		case seed == 2:
			for i := range 260 {
				pages = append(pages, page{ID: int64(i + 1), BookID: 7, Name: fmt.Sprintf("Page %d", i+1), UpdatedAt: fmt.Sprintf("2026-11-%02dT10:%02d:00Z", 1+i%28, i%60)})
			}
		case seed == 3:
			for i := range 30 {
				pages = append(pages, page{ID: int64(1 + i%12), BookID: 8, Name: fmt.Sprintf("Dup %d", i), UpdatedAt: fmt.Sprintf("2026-11-%02dT10:00:00Z", 1+i%28), Draft: i%4 == 0, Template: i%7 == 0})
			}
		case seed == 5:
			for i := range 12 {
				pages = append(pages, page{ID: int64(i + 1), BookID: 8, Name: fmt.Sprintf("Draft %d", i), UpdatedAt: fmt.Sprintf("2026-11-%02dT10:00:00Z", 1+i), Draft: true})
			}
		default:
			n := 8 + rng.Intn(18)
			for i := range n {
				item := page{
					ID:        int64(i + 1),
					BookID:    int64(7 + i%2),
					Name:      fmt.Sprintf("Page %d %s", i+1, []string{"plain", "with \u202e bidi\x07", "with " + testTokenID, "with " + testTokenSecret}[i%4]),
					UpdatedAt: fmt.Sprintf("2026-11-%02dT%02d:00:00Z", 1+i%28, i%24),
					Draft:     i%3 == 0,
					Template:  i%4 == 0,
				}
				switch i % 5 {
				case 1:
					item.URL = base + fmt.Sprintf("/books/%d/page/%d", item.BookID, item.ID)
				case 2:
					item.URL = "https://user:pass@docs.example.com/secret"
				case 3:
					item.URL = "http://docs.example.com/insecure"
				case 4:
					item.URL = base + fmt.Sprintf("/books/%d/page/%d?key=%s", item.BookID, item.ID, testTokenID)
				}
				pages = append(pages, item)
			}
			if seed%5 == 1 && len(pages) > 0 {
				pages = append(pages, page{ID: 9000 + int64(seed), BookID: 7, Name: "Invalid timestamp", UpdatedAt: "not-a-time"})
			}
			if len(pages) > 0 && !(seed == 5) {
				pages[0].UpdatedAt = "2026-12-31T23:59:59Z"
				pages[0].Draft, pages[0].Template = false, false
				pages[0].Name = "Newest " + testTokenID + " Authorization: Bearer bearer-secret"
				if seed%6 == 0 {
					pages[0].URL = "https://user:pass@docs.example.com/secret"
				} else if seed%6 == 1 {
					pages[0].URL = base + "/books/7/page/newest"
				}
			}
		}
		f.mu.Lock()
		f.pages = pages
		f.mu.Unlock()

		args := recentArgs{Limit: defaultRecentLimit}
		switch seed % 4 {
		case 1:
			args.BookID = 8
		case 3:
			args.BookID = 7
		}
		switch seed % 5 {
		case 2:
			args.IncludeDrafts = true
		case 3:
			args.IncludeTemplates = true
		}
		switch seed % 3 {
		case 0:
			args.Limit = 3
		case 1:
			args.Limit = 20
		default:
			args.Limit = 50
		}
		argMap := map[string]any{}
		if args.BookID > 0 {
			argMap["book_id"] = args.BookID
		}
		if args.IncludeDrafts {
			argMap["include_drafts"] = true
		}
		if args.IncludeTemplates {
			argMap["include_templates"] = true
		}
		if args.Limit != defaultRecentLimit {
			argMap["limit"] = args.Limit
		}
		raw, err := json.Marshal(argMap)
		if err != nil {
			t.Fatal(err)
		}
		a := f.app()
		out1, err := a.callTool(t.Context(), "bookstack_recent", raw)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		out2, err := a.callTool(t.Context(), "bookstack_recent", raw)
		if err != nil || out1 != out2 {
			t.Fatalf("seed %d: output not deterministic: %v", seed, err)
		}
		if utf8.RuneCountInString(out1) > maxRecentOutputRunes || len(out1) > maxRecentOutputBytes {
			t.Fatalf("seed %d: output bounds exceeded", seed)
		}
		for _, r := range out1 {
			if r != '\n' && (unicode.IsControl(r) || isBiDiRune(r) || isInvisibleFormatRune(r)) {
				t.Fatalf("seed %d: output contains unsafe rune %U", seed, r)
			}
		}
		for _, secret := range []string{testTokenID, testTokenSecret, "bearer-secret", "user:pass"} {
			if strings.Contains(out1, secret) {
				t.Fatalf("seed %d: output leaked %q:\n%s", seed, secret, out1)
			}
		}
		methods, requests := f.snapshotRequests()
		for _, m := range methods {
			if m != "GET" {
				t.Fatalf("seed %d: non-GET request %s", seed, m)
			}
		}
		for _, req := range requests {
			if !strings.Contains(req, "count=50") || !strings.Contains(req, "sort=-updated_at") {
				t.Fatalf("seed %d: request %q missing documented params", seed, req)
			}
			if args.BookID > 0 && !strings.Contains(req, fmt.Sprintf("filter%%5Bbook_id%%5D=%d", args.BookID)) {
				t.Fatalf("seed %d: request %q missing book filter", seed, req)
			}
			if args.BookID == 0 && strings.Contains(req, "filter") {
				t.Fatalf("seed %d: all-books request filtered by book: %q", seed, req)
			}
		}

		// Oracle: server filters by book before pagination; then deduplicate by first seen ID, filter drafts/templates,
		// sort and limit.
		serverPages := pages
		if args.BookID > 0 {
			serverPages = nil
			for _, item := range pages {
				if item.BookID == args.BookID {
					serverPages = append(serverPages, item)
				}
			}
		}
		unique := map[int64]bool{}
		var scanned []page
		limitRaw := min(len(serverPages), maxRecentScanPages*recentPageSize)
		for _, item := range serverPages[:limitRaw] {
			if item.ID <= 0 || unique[item.ID] {
				continue
			}
			unique[item.ID] = true
			scanned = append(scanned, item)
		}
		var matched []page
		filteredDraft, filteredTemplate := false, false
		for _, item := range scanned {
			if !args.IncludeDrafts && item.Draft {
				filteredDraft = true
				continue
			}
			if !args.IncludeTemplates && item.Template {
				filteredTemplate = true
				continue
			}
			matched = append(matched, item)
		}
		oracleRecentSort(matched)
		shown := matched
		if len(shown) > args.Limit {
			shown = shown[:args.Limit]
		}
		expectedPagesScanned := 1
		if len(serverPages) > 0 {
			expectedPagesScanned = min(maxRecentScanPages, (len(serverPages)+recentPageSize-1)/recentPageSize)
		}
		expectedMore := len(serverPages) > maxRecentScanPages*recentPageSize
		scope := "all books"
		if args.BookID > 0 {
			scope = fmt.Sprintf("book #%d (book_id=%d)", args.BookID, args.BookID)
		}
		expectedHeader := fmt.Sprintf("BookStack recent pages | scope: %s | drafts included: %s | templates included: %s | pages scanned: %d | scanned: %d | matched: %d | more pages: %s",
			scope, yesNo(args.IncludeDrafts), yesNo(args.IncludeTemplates), expectedPagesScanned, len(scanned), len(matched), yesNo(expectedMore))
		if !strings.HasPrefix(out1, expectedHeader+"\n") {
			t.Fatalf("seed %d: header mismatch\ngot:  %s\nwant: %s", seed, strings.SplitN(out1, "\n", 2)[0], expectedHeader)
		}
		var wantIDs []string
		for _, item := range shown {
			wantIDs = append(wantIDs, fmt.Sprint(item.ID))
		}
		if gotIDs := recentOrder(out1); strings.Join(gotIDs, ",") != strings.Join(wantIDs, ",") {
			t.Fatalf("seed %d: order = %v, want %v:\n%s", seed, gotIDs, wantIDs, out1)
		}
		if len(matched) > len(shown) {
			if !strings.Contains(out1, fmt.Sprintf("Showing first %d of %d matched pages", len(shown), len(matched))) {
				t.Fatalf("seed %d: limit disclosure missing:\n%s", seed, out1)
			}
			note("limit_trim")
		}
		for _, line := range strings.Split(out1, "\n") {
			if !strings.HasPrefix(line, "  URL: ") {
				continue
			}
			u := strings.TrimPrefix(line, "  URL: ")
			if u == "none" {
				continue
			}
			if safeLink(u, testTokenID, testTokenSecret) != u {
				t.Fatalf("seed %d: unsafe URL emitted %q", seed, u)
			}
		}

		if len(pages) == 0 {
			note("empty_library")
		}
		if expectedPagesScanned > 1 {
			note("multi_page")
		}
		if expectedMore {
			note("more_pages")
		}
		if args.BookID > 0 {
			note("book_scope")
		} else {
			note("all_scope")
		}
		if args.IncludeDrafts {
			note("include_drafts")
		} else {
			note("exclude_drafts")
		}
		if args.IncludeTemplates {
			note("include_templates")
		} else {
			note("exclude_templates")
		}
		if filteredDraft {
			note("filtered_draft")
		}
		if filteredTemplate {
			note("filtered_template")
		}
		if len(unique) < len(pages) {
			note("dedup")
		}
		for _, item := range matched {
			if _, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.UpdatedAt)); err != nil {
				note("invalid_timestamp")
				break
			}
		}
		if strings.Contains(out1, "[REDACTED]") {
			note("redacted_secret")
		}
		if strings.Contains(out1, "URL: none") {
			note("credential_url_none")
		}
		if strings.Contains(out1, "URL: https://") {
			note("safe_url")
		}
		if len(matched) == 0 && len(scanned) > 0 {
			note("empty_result")
		}
		if args.IncludeDrafts {
			for _, item := range matched {
				if item.Draft {
					note("included_drafts")
					break
				}
			}
		}
		if args.IncludeTemplates {
			for _, item := range matched {
				if item.Template {
					note("included_templates")
					break
				}
			}
		}
	}

	for _, key := range []string{
		"empty_library", "multi_page", "more_pages", "book_scope", "all_scope",
		"include_drafts", "exclude_drafts", "include_templates", "exclude_templates",
		"filtered_draft", "filtered_template", "included_drafts", "included_templates",
		"dedup", "limit_trim", "invalid_timestamp", "redacted_secret",
		"credential_url_none", "safe_url", "empty_result",
	} {
		if seen[key] == 0 {
			t.Fatalf("property coverage missing %q: %v", key, seen)
		}
	}
}

func propertyPageBody(seed, index int) string {
	switch (seed + index) % 5 {
	case 0:
		return "\u202e\x00 \n\u200b"
	case 1:
		return fmt.Sprintf("S%02dL%02dN0 Authorization: Bearer bearer-secret\nS%02dL%02dN1 %s\nS%02dL%02dN2 normal line", seed, index, seed, index, testTokenSecret, seed, index)
	case 2:
		var lines []string
		for i := range 60 {
			lines = append(lines, fmt.Sprintf("S%02dL%02dB%02d %s", seed, index, i, strings.Repeat("字", 80)))
		}
		return strings.Join(lines, "\n")
	case 3:
		return fmt.Sprintf("S%02dL%02dH %s", seed, index, strings.Repeat("x", 2500))
	default:
		return fmt.Sprintf("S%02dL%02dN0 first line\nS%02dL%02dN1 second line", seed, index, seed, index)
	}
}

func TestPageViewsPropertyVersionedAndBounded(t *testing.T) {
	seen := map[string]int{}
	note := func(key string) { seen[key]++ }
	localesList := []string{"en", "zh-Hans", "ja"}
	filters := []string{"", "published", "draft"}
	filterNames := []string{"filter_all", "filter_published", "filter_draft"}

	for seed := range propertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*7919 + 29)))
		locale := localesList[seed%3]
		version := 1 + seed%6
		tx := textsFor(locale)
		note("locale-" + locale)
		note(fmt.Sprintf("version-%d", version))

		var pages []page
		switch {
		case seed%10 == 0:
		case seed%10 == 1:
			for i := range 250 {
				pages = append(pages, propertyPage(seed, i, false))
			}
		case seed%10 == 2:
			for i := range 60 {
				pages = append(pages, propertyPage(seed, i, i%2 == 0))
			}
		case seed%10 == 5:
			for i := range 6 {
				pages = append(pages, propertyPage(seed, i, false))
			}
		default:
			n := 1 + rng.Intn(20)
			for i := range n {
				pages = append(pages, propertyPage(seed, i, i%3 == 0))
			}
		}
		f := newPageViewFixture(t, pages)
		a := f.app()
		filter := filters[seed%3]
		note(filterNames[seed%3])
		offset := 0
		if seed%10 == 1 {
			offset = 200
		}
		st := pageState{Mode: "pages", BookID: 7, BookName: "Reading", Offset: offset, PageFilter: filter}
		r := testUIRequest(locale, version)
		v1, err := a.page(t.Context(), r, st)
		if err != nil {
			t.Fatalf("seed %d pages: %v", seed, err)
		}
		v2, err := a.page(t.Context(), r, st)
		if err != nil {
			t.Fatalf("seed %d pages second render: %v", seed, err)
		}
		if !reflect.DeepEqual(comparablePageView(v1), comparablePageView(v2)) {
			t.Fatalf("seed %d: pages render not deterministic", seed)
		}
		if err := wire.CheckView(v1); err != nil {
			t.Fatalf("seed %d pages CheckView: %v", seed, err)
		}
		if n := viewItemCount(v1); n > 300 {
			t.Fatalf("seed %d: %d page components", seed, n)
		}
		if len(v1.State) > wire.StateMost {
			t.Fatalf("seed %d: pages state %d bytes", seed, len(v1.State))
		}
		var decoded pageState
		if err := json.Unmarshal([]byte(v1.State), &decoded); err != nil {
			t.Fatalf("seed %d: pages state decode: %v", seed, err)
		}
		if decoded.Mode != "pages" || decoded.BookID != 7 || decoded.PageFilter != filter || decoded.Offset != offset {
			t.Fatalf("seed %d: pages state = %+v", seed, decoded)
		}

		// Oracle rows for the loaded batch window.
		var loaded []page
		if offset == 0 {
			loaded = append(loaded, pages[:min(len(pages), 50)]...)
		} else {
			loaded = append(loaded, pages...)
		}
		var wantKeys []string
		seenIDs := map[int64]bool{}
		for _, item := range loaded {
			if seenIDs[item.ID] {
				continue
			}
			seenIDs[item.ID] = true
			if filter == "published" && item.Draft {
				continue
			}
			if filter == "draft" && !item.Draft {
				continue
			}
			wantKeys = append(wantKeys, "page-"+fmt.Sprint(item.ID))
		}
		gotKeys := pageRowKeys(v1.Sections[0])
		if len(wantKeys) == 0 {
			if len(gotKeys) != 0 || len(v1.Sections[0].Items) != 1 {
				t.Fatalf("seed %d: empty filtered rows = %v / %+v", seed, gotKeys, v1.Sections[0].Items)
			}
			if version >= minEmptyUIVersion {
				if v1.Sections[0].Items[0].Type != wire.ComponentEmpty {
					t.Fatalf("seed %d v%d: expected ComponentEmpty, got %+v", seed, version, v1.Sections[0].Items[0])
				}
				note("empty_component")
			} else {
				if v1.Sections[0].Items[0].Type != wire.ComponentText || v1.Sections[0].Items[0].Style != wire.TextStyleSecondary {
					t.Fatalf("seed %d v%d: expected secondary text, got %+v", seed, version, v1.Sections[0].Items[0])
				}
				note("degraded_empty_text")
			}
			note("empty_page_list")
		} else {
			if strings.Join(gotKeys, ",") != strings.Join(wantKeys, ",") {
				t.Fatalf("seed %d: rows = %v, want %v", seed, gotKeys, wantKeys)
			}
			if v1.Sections[0].Title != fmt.Sprintf(tx.pages, len(wantKeys)) {
				t.Fatalf("seed %d: section title = %q", seed, v1.Sections[0].Title)
			}
			active := findViewComponent(v1, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}[locale])
			})
			if active == nil {
				t.Fatalf("seed %d: active filter text missing: %+v", seed, v1.Sections[1].Items)
			}
		}
		seg := findViewComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
		if version >= minSegmentedUIVersion {
			if seg == nil || seg.Name != "status" {
				t.Fatalf("seed %d v%d: segmented filter missing", seed, version)
			}
			note("segmented_filter")
		} else {
			if seg != nil {
				t.Fatalf("seed %d v%d: segmented below version %d", seed, version, minSegmentedUIVersion)
			}
			note("button_filter")
		}
		wantMore := len(pages) > 50 && offset == 0
		if wantMore {
			if v1.Sections[0].More == nil {
				t.Fatalf("seed %d: More missing for %d pages at offset 0", seed, len(pages))
			}
			note("more_pages")
		} else if v1.Sections[0].More != nil {
			t.Fatalf("seed %d: More mounted unexpectedly for %d pages at offset %d", seed, len(pages), offset)
		}

		// Detail view and Markdown export.
		item := page{ID: 1000 + int64(seed), BookID: 7, Name: fmt.Sprintf("Title %d %s", seed, []string{"plain", "with \u202e bidi\x07", "with " + testTokenID, strings.Repeat("字", 300)}[seed%4])}
		switch seed % 4 {
		case 0:
			item.URL = "https://user:pass@docs.example.com/page"
		case 1:
			item.URL = fmt.Sprintf("https://example.com/page/%d", item.ID)
		case 2:
			item.URL = "http://example.com/page"
		}
		body := propertyPageBody(seed, 0)
		item.Markdown = body
		show := seed%2 == 0
		detailState := pageState{Mode: "detail", BookID: 7, BookName: "Reading", PageID: item.ID, PageFilter: filter, ShowMarkdown: show}
		d1 := detailViewWithTokens(r, detailState, item, body, testTokenID, testTokenSecret)
		d2 := detailViewWithTokens(r, detailState, item, body, testTokenID, testTokenSecret)
		if !reflect.DeepEqual(comparablePageView(d1), comparablePageView(d2)) {
			t.Fatalf("seed %d: detail render not deterministic", seed)
		}
		if err := wire.CheckView(d1); err != nil {
			t.Fatalf("seed %d detail CheckView: %v", seed, err)
		}
		if n := viewItemCount(d1); n > 300 {
			t.Fatalf("seed %d: %d detail components", seed, n)
		}
		if len(d1.State) > wire.StateMost {
			t.Fatalf("seed %d: detail state %d bytes", seed, len(d1.State))
		}
		md := buildMarkdownExport(item, body, tx, testTokenID, testTokenSecret)
		if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
			t.Fatalf("seed %d: export bounds %d bytes %d runes", seed, len(md.Text), utf8.RuneCountInString(md.Text))
		}
		for _, r := range md.Text {
			if r != '\n' && (unicode.IsControl(r) || isBiDiRune(r) || isInvisibleFormatRune(r)) {
				t.Fatalf("seed %d: export unsafe rune %U", seed, r)
			}
		}
		for _, secret := range []string{testTokenID, testTokenSecret, "bearer-secret", "user:pass"} {
			if strings.Contains(md.Text, secret) || strings.Contains(d1.Title, secret) {
				t.Fatalf("seed %d: detail leaked %q:\n%s", seed, secret, md.Text)
			}
		}
		toggle := findViewComponent(d1, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
		mdSec := markdownSectionView(d1, locale)
		if md.HasContent {
			if toggle == nil {
				t.Fatalf("seed %d: markdown toggle missing for visible body", seed)
			}
			note("toggle_shown")
			if show {
				if mdSec == nil {
					t.Fatalf("seed %d: export section missing while shown", seed)
				}
				code := findViewComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
				styled := findViewComponent(d1, func(c wire.Component) bool {
					return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
				})
				if version >= minCodeUIVersion {
					if code == nil || code.Language != "markdown" || styled != nil {
						t.Fatalf("seed %d v%d: code component gate failed: %+v / %+v", seed, version, code, styled)
					}
					note("code_component")
				} else {
					if code != nil || styled == nil {
						t.Fatalf("seed %d v%d: code fallback failed: %+v / %+v", seed, version, code, styled)
					}
					note("code_style_text")
				}
				note("export_shown")
				if md.Truncated {
					note("export_truncated")
					notice := findViewComponent(d1, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && c.Text == fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
					})
					if notice == nil {
						t.Fatalf("seed %d: truncation notice missing for shown %d total %d", seed, md.Shown, md.Total)
					}
				} else {
					note("export_full")
					if findViewComponent(d1, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
					}) != nil {
						t.Fatalf("seed %d: untruncated export showed a notice", seed)
					}
				}
			} else if mdSec != nil {
				t.Fatalf("seed %d: export section shown while collapsed", seed)
			}
			cleanBody := strings.Trim(cleanMultilineRedacted(body, testTokenID, testTokenSecret), "\n")
			lines := strings.Split(cleanBody, "\n")
			if md.Total != len(lines) || md.Shown < 0 || md.Shown > md.Total || md.Truncated != (md.Shown < md.Total) {
				t.Fatalf("seed %d: export line accounting = %+v total lines %d", seed, md, len(lines))
			}
			for i, line := range lines {
				marker := strings.SplitN(line, " ", 2)[0]
				if marker == "" {
					continue
				}
				if i < md.Shown {
					if !strings.Contains(md.Text, line) {
						t.Fatalf("seed %d: included line %d missing:\n%s", seed, i, md.Text)
					}
				} else if strings.Contains(md.Text, marker) {
					t.Fatalf("seed %d: excluded line %d leaked:\n%s", seed, i, md.Text)
				}
			}
			if md.Truncated {
				next := lines[md.Shown] + "\n"
				if len(md.Text)+len(next) <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+utf8.RuneCountInString(next) <= maxMarkdownRunes {
					t.Fatalf("seed %d: next whole line would still fit after %d bytes", seed, len(md.Text))
				}
			}
		} else {
			if toggle != nil || mdSec != nil {
				t.Fatalf("seed %d: invisible body exposed export: %+v", seed, d1.Sections)
			}
			note("empty_body_no_toggle")
			content := d1.Sections[len(d1.Sections)-1]
			if version >= minEmptyUIVersion {
				if content.Items[0].Type != wire.ComponentEmpty {
					t.Fatalf("seed %d v%d: detail empty content = %+v", seed, version, content.Items[0])
				}
			} else if content.Items[0].Type != wire.ComponentText || content.Items[0].Style != wire.TextStyleSecondary {
				t.Fatalf("seed %d v%d: detail degraded content = %+v", seed, version, content.Items[0])
			}
		}
		if strings.Contains(md.Text, "[REDACTED]") {
			note("redacted_export")
		}
		link := findViewComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentLink })
		if item.URL != "" && strings.Contains(item.URL, "user:pass") {
			if link != nil || strings.Contains(md.Text, "user:pass") || strings.Contains(md.Text, "docs.example.com") {
				t.Fatalf("seed %d: credential link leaked: %+v / %s", seed, link, md.Text)
			}
			note("credential_link_omitted")
		}
		if item.URL != "" && strings.HasPrefix(item.URL, "https://example.com/") {
			if link == nil || !strings.Contains(md.Text, item.URL) {
				t.Fatalf("seed %d: safe link missing: %+v / %s", seed, link, md.Text)
			}
			note("safe_link_export")
		}
	}

	for _, key := range []string{
		"locale-en", "locale-zh-Hans", "locale-ja",
		"version-1", "version-2", "version-3", "version-4", "version-5", "version-6",
		"filter_all", "filter_published", "filter_draft",
		"empty_component", "degraded_empty_text", "empty_page_list",
		"segmented_filter", "button_filter", "more_pages",
		"toggle_shown", "export_shown", "export_full", "export_truncated",
		"code_component", "code_style_text", "empty_body_no_toggle",
		"redacted_export", "credential_link_omitted", "safe_link_export",
	} {
		if seen[key] == 0 {
			t.Fatalf("property coverage missing %q: %v", key, seen)
		}
	}
}

func propertyPage(seed, index int, draft bool) page {
	return page{
		ID:        int64(index + 1),
		BookID:    7,
		Name:      fmt.Sprintf("Page %d %s", index+1, []string{"plain", "with \u202e bidi\x07", "with " + testTokenID}[index%3]),
		UpdatedAt: fmt.Sprintf("2026-11-%02dT10:00:00Z", 1+index%28),
		Draft:     draft,
		Markdown:  propertyPageBody(seed, index),
	}
}
