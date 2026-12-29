package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	tagsPropertySeeds = 20
	viewPropertySeeds = 20
)

type propTagStat struct {
	name    string
	count   int
	unread  int
	starred int
}

func propAggregate(links []link) []propTagStat {
	byKey := map[string]*propTagStat{}
	for _, item := range links {
		seen := map[string]bool{}
		unread := item.ReadAt == nil || *item.ReadAt == ""
		for _, raw := range item.Tags {
			name := strings.TrimSpace(cleanInlineText(raw))
			if name == "" || !tagHasVisibleRune(name) {
				continue
			}
			key := foldJSONKey(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &propTagStat{name: name}
				byKey[key] = st
			} else if name < st.name {
				st.name = name
			}
			st.count++
			if unread {
				st.unread++
			}
			if item.Starred {
				st.starred++
			}
		}
	}
	out := make([]propTagStat, 0, len(byKey))
	for _, st := range byKey {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].count != out[j].count {
			return out[i].count > out[j].count
		}
		return out[i].name < out[j].name
	})
	return out
}

func TestTagsToolPropertyBoundedAndDeterministic(t *testing.T) {
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	tagPool := []string{"Reading", "reading", "later", "news", "work", "ideas", "科技", "読書", "ſtring", "string", "Kelvin", "Kelvin"}

	for seed := range tagsPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 7)))
		nLinks := rng.Intn(40)
		if seed%2 == 0 {
			nLinks = 60 + rng.Intn(61)
		}
		if nLinks == 0 {
			note("empty_library")
		}
		lib := make([]link, nLinks)
		for i := range lib {
			item := link{
				ID:          fmt.Sprintf("s%02d-link-%03d", seed, i),
				Title:       fmt.Sprintf("Title %d", i),
				Author:      fmt.Sprintf("Author %d", i),
				URL:         fmt.Sprintf("https://articles.example.com/s%02d/%d", seed, i),
				Starred:     rng.Intn(10) < 4,
				Highlighted: rng.Intn(10) < 3,
			}
			if i%17 == 0 {
				item.URL = "http://articles.example.com/insecure"
			}
			if i%19 == 0 {
				item.URL = "https://user:pass@articles.example.com/private"
			}
			if i%23 == 0 {
				item.URL = "https://articles.example.com/\u202epath"
			}
			if i%29 == 0 {
				item.URL = "https://articles.example.com/\u200bpath"
			}
			if i%31 == 0 {
				item.URL = "https://articles.example.com/" + strings.Repeat("u", 1001)
			}
			if i%37 == 0 {
				item.URL = "HTTPS://articles.example.com/upper"
			}
			if rng.Intn(2) == 0 {
				at := "2026-11-10T10:00:00Z"
				item.ReadAt = &at
			}
			switch {
			case i == 0:
				item.Tags = []string{"reading", "later"}
			case i%3 == 0:
				item.Tags = []string{"Reading", "news"}
			case i%5 == 0:
				item.Tags = []string{"\u202elater\x00", "科技"}
			case i%13 == 0:
				item.Tags = []string{"\u200d"}
			default:
				k := rng.Intn(4)
				for range k {
					item.Tags = append(item.Tags, tagPool[rng.Intn(len(tagPool))])
				}
			}
			lib[i] = item
		}
		dedup := seed%4 == 0 && len(lib) > 1
		if dedup {
			lib[1] = lib[0]
		}
		pages := map[string]linkPage{}
		for offset := 0; offset < len(lib); offset += 50 {
			end := min(offset+50, len(lib))
			pages[strconv.Itoa(offset)] = linkPage{Data: lib[offset:end], HasMore: end < len(lib)}
		}
		if len(lib) == 0 {
			pages["0"] = linkPage{}
		}

		list := []string{"all", "unread", "starred"}[rng.Intn(3)]
		pagesReq := 1 + rng.Intn(maxTagScanPages)
		limit := 1 + rng.Intn(maxTagLimit)
		if seed%4 == 0 {
			pagesReq = 1
		} else if seed%2 == 0 && pagesReq < 2 {
			pagesReq = 2
		}
		if seed%5 == 0 {
			limit = 1
		}
		var tag string
		if seed%3 == 0 {
			note("summary")
		} else {
			note("tag_mode")
			switch {
			case seed%6 == 1:
				tag = "no-such-tag"
			case seed%6 == 2:
				tag = "READING"
				limit = 1
			case seed%5 == 1:
				tag = " \u202ereading\x00 "
				note("sanitized_tag")
			default:
				tag = strings.ToUpper(tagPool[rng.Intn(len(tagPool))])
			}
		}
		args := map[string]any{"list": list, "pages": pagesReq, "limit": limit}
		if tag != "" {
			args["tag"] = tag
		}
		raw, _ := json.Marshal(args)

		f := newTagsServer(t, pages)
		a := f.app()
		out1, err := a.callTool(t.Context(), "goodlinks_tags", raw)
		if err != nil {
			t.Fatalf("seed %d: %v (args %s)", seed, err, raw)
		}
		out2, err := a.callTool(t.Context(), "goodlinks_tags", raw)
		if err != nil {
			t.Fatalf("seed %d second call: %v", seed, err)
		}
		if out1 != out2 {
			t.Fatalf("seed %d: output not deterministic:\n%s\n---\n%s", seed, out1, out2)
		}
		if len(out1) > maxTagOutputBytes || utf8.RuneCountInString(out1) > maxTagOutputRunes {
			t.Fatalf("seed %d: output too long: %d bytes", seed, len(out1))
		}

		// Oracle scan over the same bounded pages.
		seenIDs := map[string]bool{}
		var scanned []link
		pagesScanned := 0
		hasMore := false
		rawItems := 0
		var offsets []int
		offset := 0
		for page := 0; page < pagesReq; page++ {
			offsets = append(offsets, offset)
			batch := pages[strconv.Itoa(offset)]
			pagesScanned++
			if len(batch.Data) == 0 {
				hasMore = false
				break
			}
			for _, item := range batch.Data {
				rawItems++
				if item.ID == "" || seenIDs[item.ID] {
					continue
				}
				seenIDs[item.ID] = true
				scanned = append(scanned, item)
			}
			offset += len(batch.Data)
			hasMore = batch.HasMore
			if !hasMore {
				break
			}
		}
		if rawItems > len(scanned) {
			note("dedup")
		}
		total, unread, starred, highlighted := scanCounts(scanned)
		header := fmt.Sprintf("list: %s | pages scanned: %d | articles scanned: %d | unread: %d | starred: %d | highlighted: %d",
			list, pagesScanned, total, unread, starred, highlighted)
		if !strings.Contains(out1, header) {
			t.Fatalf("seed %d: header missing %q:\n%s", seed, header, out1)
		}
		if !strings.Contains(out1, "more pages: "+yesNo(hasMore)) {
			t.Fatalf("seed %d: has_more wrong (want %v):\n%s", seed, hasMore, out1)
		}
		if pagesScanned > 1 {
			note("multi_page")
		}
		if hasMore {
			note("has_more")
		} else {
			note("no_more")
		}

		reqs := f.recorded()
		if len(reqs) != 2*pagesScanned {
			t.Fatalf("seed %d: requests = %d want %d: %v", seed, len(reqs), 2*pagesScanned, reqs)
		}
		for i, req := range reqs {
			wantOffset := fmt.Sprintf("offset=%d", offsets[i%pagesScanned])
			if !strings.HasPrefix(req, "/api/v1/lists/"+list+"?") || !strings.Contains(req, "limit=50") || !strings.Contains(req, wantOffset) {
				t.Fatalf("seed %d: unexpected request %s", seed, req)
			}
		}

		if tag == "" {
			tags := propAggregate(scanned)
			shown := min(limit, len(tags))
			var gotLines []string
			for _, line := range strings.Split(out1, "\n") {
				if strings.HasPrefix(line, "- ") {
					gotLines = append(gotLines, line)
				}
			}
			if len(gotLines) != shown {
				t.Fatalf("seed %d: %d tag lines want %d:\n%s", seed, len(gotLines), shown, out1)
			}
			for i, ts := range tags[:shown] {
				want := fmt.Sprintf("- %s: %d articles (unread: %d, starred: %d)", clipText(ts.name, maxTagDisplayRunes), ts.count, ts.unread, ts.starred)
				if gotLines[i] != want {
					t.Fatalf("seed %d: tag line %d = %q want %q:\n%s", seed, i, gotLines[i], want, out1)
				}
			}
			if len(tags) > shown {
				note("limit_trim")
				if !strings.Contains(out1, fmt.Sprintf("Showing top %d of %d tags", shown, len(tags))) {
					t.Fatalf("seed %d: limit disclosure missing:\n%s", seed, out1)
				}
			}
		} else {
			cleaned, ok := normalizeTagFilter(tag)
			if !ok {
				t.Fatalf("seed %d: generated tag invalid: %q", seed, tag)
			}
			var matched []link
			for _, item := range scanned {
				if linkHasTag(item, cleaned) {
					matched = append(matched, item)
				}
			}
			if !strings.Contains(out1, fmt.Sprintf("matched: %d", len(matched))) {
				t.Fatalf("seed %d: matched count wrong (want %d):\n%s", seed, len(matched), out1)
			}
			shown := min(limit, len(matched))
			if len(matched) > 0 {
				note("matched")
			} else {
				note("no_match")
			}
			var gotLinks []string
			for _, line := range strings.Split(out1, "\n") {
				if strings.HasPrefix(line, "- Link ") {
					gotLinks = append(gotLinks, line)
				}
			}
			if len(gotLinks) != shown {
				t.Fatalf("seed %d: %d link lines want %d:\n%s", seed, len(gotLinks), shown, out1)
			}
			for i, item := range matched[:shown] {
				want := "- Link " + item.ID + ": " + clipText(strings.TrimSpace(cleanInlineText(item.Title)), maxTagTitleRunes)
				if item.Title == "" {
					want = "- Link " + item.ID + ": (untitled)"
				}
				if gotLinks[i] != want {
					t.Fatalf("seed %d: link line %d = %q want %q", seed, i, gotLinks[i], want)
				}
				url := safeArticleURL(item.URL)
				if url == "" || len(url) > maxTagURLLen {
					url = "none"
				}
				wantLine := fmt.Sprintf("  Author: %s | read: %s | starred: %s | highlighted: %s | url: %s",
					clipText(strings.TrimSpace(cleanInlineText(item.Author)), maxTagAuthorRunes),
					yesNo(linkIsRead(item)), yesNo(item.Starred), yesNo(item.Highlighted), url)
				if !strings.Contains(out1, wantLine) {
					t.Fatalf("seed %d: link %s summary missing %q:\n%s", seed, item.ID, wantLine, out1)
				}
			}
			for _, item := range matched[shown:] {
				if strings.Contains(out1, "- Link "+item.ID+": ") {
					t.Fatalf("seed %d: excluded link %s leaked:\n%s", seed, item.ID, out1)
				}
			}
			if len(matched) > shown {
				note("limit_trim")
				if !strings.Contains(out1, fmt.Sprintf("Showing first %d of %d matched links", shown, len(matched))) {
					t.Fatalf("seed %d: link limit disclosure missing:\n%s", seed, out1)
				}
			}
		}
	}

	for _, key := range []string{
		"summary", "tag_mode", "matched", "no_match", "multi_page", "has_more", "no_more",
		"limit_trim", "dedup", "sanitized_tag",
	} {
		if seen[key] == 0 {
			t.Fatalf("property coverage missing %q: %v", key, seen)
		}
	}
}

func TestViewsPropertyVersionedAndBounded(t *testing.T) {
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	localesList := []string{"en", "zh-Hans", "ja"}
	tagPool := []string{"reading", "later", "news", "work"}

	for seed := range viewPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*7919 + 13)))
		locale := localesList[seed%3]
		version := 1 + seed%6
		note(fmt.Sprintf("version-%d", version))
		note("locale-" + locale)

		var links []link
		switch {
		case seed%10 == 5:
			// Empty library exercises empty states.
		case seed%7 == 0:
			for i := range maxViewLinks {
				links = append(links, link{
					ID:          fmt.Sprintf("s%02d-link-%03d", seed, i),
					Title:       fmt.Sprintf("Long list %d", i),
					Author:      "Author",
					URL:         fmt.Sprintf("https://articles.example.com/s%02d/%d", seed, i),
					Tags:        []string{"reading", "later"},
					Starred:     i%2 == 0,
					Highlighted: i%3 == 0,
				})
			}
			note("list_250")
		default:
			n := 1 + rng.Intn(20)
			links = make([]link, n)
			for i := range n {
				item := link{
					ID:          fmt.Sprintf("s%02d-link-%03d", seed, i),
					Title:       fmt.Sprintf("Title %d", i),
					Author:      fmt.Sprintf("Author %d", i),
					URL:         fmt.Sprintf("https://articles.example.com/s%02d/%d", seed, i),
					Starred:     rng.Intn(2) == 0,
					Highlighted: rng.Intn(3) == 0,
				}
				if i == 0 {
					item.Tags = []string{"reading", "later"}
				} else if i%2 == 0 {
					item.Tags = []string{tagPool[rng.Intn(len(tagPool))]}
				}
				if i%4 == 0 {
					item.URL = "http://articles.example.com/insecure"
				}
				if i%7 == 0 {
					item.URL = "https://user:pass@articles.example.com/private"
				}
				if rng.Intn(2) == 0 {
					at := "2026-11-10T10:00:00Z"
					item.ReadAt = &at
				}
				links[i] = item
			}
		}

		f := newTaggedGoodLinks(t, links)
		a := f.app()
		r := uiRequest(locale, version)
		st := pageState{View: "unread"}
		if seed%2 == 0 && len(links) > 0 {
			st.Tag = "reading"
			note("active_filter")
		} else if len(links) == 0 {
			note("zero_links")
		} else {
			note("no_filter")
		}
		v1, err := a.page(t.Context(), r, st)
		if err != nil {
			t.Fatalf("seed %d list: %v", seed, err)
		}
		v2, err := a.page(t.Context(), r, st)
		if err != nil {
			t.Fatalf("seed %d list second render: %v", seed, err)
		}
		if !reflect.DeepEqual(v1, v2) {
			t.Fatalf("seed %d: list render not deterministic", seed)
		}
		if err := wire.CheckView(v1); err != nil {
			t.Fatalf("seed %d list CheckView: %v", seed, err)
		}
		if n := viewComponentCount(v1); n > 300 {
			t.Fatalf("seed %d list: %d components", seed, n)
		}
		hasSeg := findComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil
		hasEmpty := findComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil
		hasTagButtons := findComponent(v1, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "tag"
		}) != nil
		if version < minSegmentedUIVersion && hasSeg {
			t.Fatalf("seed %d v%d: segmented used below version %d", seed, version, minSegmentedUIVersion)
		}
		if version >= minSegmentedUIVersion && hasSeg {
			note("segmented")
		}
		if version < minSegmentedUIVersion && hasTagButtons {
			note("tag_buttons")
		}
		if version < minEmptyUIVersion && hasEmpty {
			t.Fatalf("seed %d v%d: empty component used below version %d", seed, version, minEmptyUIVersion)
		}
		if version >= minEmptyUIVersion && hasEmpty {
			note("empty_component")
		}
		if version < minEmptyUIVersion && findComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary }) != nil {
			note("empty_text_candidate")
		}

		// Detail view: deterministic direct render with fixed draft id.
		if len(links) > 0 {
			item := links[0]
			hsCount := 0
			switch seed % 4 {
			case 1:
				hsCount = 2
			case 3:
				hsCount = 40
			}
			var hs []highlight
			for i := range hsCount {
				content := fmt.Sprintf("Short quote %d.", i)
				if hsCount == 40 {
					content = fmt.Sprintf("H%02d %s", i, strings.Repeat("q", 80))
				}
				notePtr := "Keep this note."
				hs = append(hs, highlight{ID: fmt.Sprintf("h%d", i), Content: content, Note: &notePtr})
			}
			article := "Article body"
			if seed%3 == 0 {
				article = strings.Repeat("article line\n", 2000)
			}
			showMD := seed%2 == 1
			dst := pageState{Mode: "detail", LinkID: item.ID, DraftID: "draft-1", ShowMarkdown: showMD}
			d1 := detailView(r, dst, item, article, hs)
			d2 := detailView(r, dst, item, article, hs)
			if !reflect.DeepEqual(d1, d2) {
				t.Fatalf("seed %d: detail render not deterministic", seed)
			}
			if err := wire.CheckView(d1); err != nil {
				t.Fatalf("seed %d detail CheckView: %v", seed, err)
			}
			if n := viewComponentCount(d1); n > 300 {
				t.Fatalf("seed %d detail: %d components", seed, n)
			}
			hasCode := findComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil
			hasStyled := findComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode }) != nil
			if version < minCodeUIVersion && hasCode {
				t.Fatalf("seed %d v%d: code component used below version %d", seed, version, minCodeUIVersion)
			}
			if version < minEmptyUIVersion && findComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				t.Fatalf("seed %d v%d: detail used empty below version %d", seed, version, minEmptyUIVersion)
			}
			if version < minEmptyUIVersion && findComponent(d1, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Text == textsFor(locale).noHighlights
			}) != nil {
				note("empty_text")
			}
			if version >= minEmptyUIVersion && findComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				note("empty_component")
			}
			if showMD && hsCount > 0 {
				text, comp := markdownExportText(d1)
				if text == "" || comp == nil {
					t.Fatalf("seed %d: markdown export missing", seed)
				}
				if len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes {
					t.Fatalf("seed %d: markdown export %d bytes %d runes", seed, len(text), utf8.RuneCountInString(text))
				}
				if version >= minCodeUIVersion {
					if comp.Type != wire.ComponentCode || comp.Language != "markdown" {
						t.Fatalf("seed %d v%d: markdown component = %+v", seed, version, comp)
					}
					note("code_component")
				} else {
					if comp.Type != wire.ComponentText || comp.Style != wire.TextStyleCode {
						t.Fatalf("seed %d v%d: markdown fallback = %+v", seed, version, comp)
					}
					note("code_style_text")
				}
				if findComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") }) != nil {
					note("markdown_truncated")
				} else {
					note("markdown_full")
				}
				if hasCode && version < minCodeUIVersion {
					t.Fatalf("seed %d: code below version", seed)
				}
				if hasStyled && version >= minCodeUIVersion {
					t.Fatalf("seed %d v%d: code-styled text on modern UI", seed, version)
				}
			}
		}
	}

	for _, key := range []string{
		"version-1", "version-2", "version-3", "version-4", "version-5", "version-6",
		"locale-en", "locale-zh-Hans", "locale-ja",
		"segmented", "tag_buttons", "empty_component", "empty_text", "active_filter", "no_filter",
		"code_component", "code_style_text", "markdown_truncated", "markdown_full",
	} {
		if seen[key] == 0 {
			t.Fatalf("view property coverage missing %q: %v", key, seen)
		}
	}
}
