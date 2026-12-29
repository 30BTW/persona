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
	viewPropertySeeds = 24
)

type propTagStat struct {
	name    string
	count   int
	starred int
}

func propAggregate(bookmarks []tagBookmark) []propTagStat {
	byKey := map[string]*propTagStat{}
	for _, item := range bookmarks {
		seen := map[string]bool{}
		for _, raw := range item.Tags {
			name := strings.TrimSpace(cleanInlineText(raw))
			if name == "" || !tagHasVisibleRune(name) || tagMatchKey(name) == "" {
				continue
			}
			key := tagMatchKey(name)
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
			if item.Important {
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
		li, lj := strings.ToLower(out[i].name), strings.ToLower(out[j].name)
		if li != lj {
			return li < lj
		}
		return out[i].name < out[j].name
	})
	return out
}

// comparableView clears the random save-draft id inside a push action so two
// renders of the same page compare equal.
func comparableView(v *wire.View) *wire.View {
	cp := *v
	cp.Sections = make([]wire.Section, len(v.Sections))
	for i, s := range v.Sections {
		s.Items = append([]wire.Component(nil), s.Items...)
		for j := range s.Items {
			if s.Items[j].Action != nil && s.Items[j].Action.Push != nil {
				a := *s.Items[j].Action
				p := *a.Push
				p.State = ""
				a.Push = &p
				s.Items[j].Action = &a
			}
		}
		cp.Sections[i] = s
	}
	return &cp
}

func propSearchPages(items []raindrop, pagesToRead int) (fetched []raindrop, pagesScanned, rawCount int) {
	for n := 0; n < pagesToRead; n++ {
		start := n * 50
		if start >= len(items) {
			pagesScanned++
			break
		}
		end := min(start+50, len(items))
		batch := items[start:end]
		pagesScanned++
		fetched = append(fetched, batch...)
		rawCount += len(batch)
		if len(batch) < 50 {
			break
		}
	}
	return fetched, pagesScanned, rawCount
}

func propSplitPages(f *tagFakeServer, collectionID int64, items []raindrop, count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[strconv.FormatInt(collectionID, 10)] = count
	for start := 0; start < len(items); start += 50 {
		end := min(start+50, len(items))
		page := start / 50
		f.pages[fmt.Sprintf("%d:%d", collectionID, page)] = append([]raindrop(nil), items[start:end]...)
	}
}

func TestTagsToolPropertyBoundedAndDeterministic(t *testing.T) {
	clearProxyEnv(t)
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	tagPool := []string{"Reading", "reading", "later", "news", "work", "ideas", "科技", "読書", "ſtring", "string", "Kelvin", "Kelvin"}

	for seed := range tagsPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 7)))
		nLinks := 0
		switch {
		case seed%4 == 0:
			nLinks = 0
			note("empty_library")
		case seed%2 == 0:
			nLinks = 60 + rng.Intn(100)
		default:
			nLinks = 1 + rng.Intn(40)
		}
		items := make([]raindrop, nLinks)
		for i := range items {
			item := raindrop{
				ID:        int64(seed*1000 + i + 1),
				Title:     fmt.Sprintf("Title %d", i),
				Link:      fmt.Sprintf("https://example.com/s%02d/%d", seed, i),
				Domain:    "example.com",
				Excerpt:   "Synthetic excerpt",
				Note:      "Synthetic note",
				Important: rng.Intn(2) == 0,
			}
			switch {
			case i%17 == 0:
				item.Link = "http://example.com/insecure"
			case i%19 == 0:
				item.Link = "https://user:pass@example.com/private"
			case i%23 == 0:
				item.Link = "https://example.com/\u202epath"
			case i%29 == 0:
				item.Link = "https://example.com/\u200bpath"
			case i%31 == 0:
				item.Link = "https://example.com/" + strings.Repeat("u", 1001)
			case i%37 == 0:
				item.Link = "HTTPS://example.com/upper"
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
			items[i] = item
		}
		dedup := seed%6 == 0 && nLinks > 50
		if dedup {
			items[50] = items[0]
		}
		importantOnly := seed%7 == 0
		if importantOnly && len(items) > 0 {
			items[0].Important = true
			note("important_filter")
		}
		count := nLinks + 25 + rng.Intn(100)
		if seed%5 == 0 {
			count = nLinks
		}
		pagesReq := 1 + rng.Intn(maxTagScanPages)
		if nLinks == 0 {
			pagesReq = 1
		}
		limit := 1 + rng.Intn(maxTagLimit)
		if seed%5 == 0 {
			limit = 1
		}
		var tag string
		if seed%3 == 0 {
			note("summary")
		} else {
			note("tag_mode")
			switch seed % 6 {
			case 1:
				tag = "no-such-tag"
			case 2:
				tag = "READING"
				if limit > 2 {
					limit = 1
				}
			case 4:
				tag = " \u202ereading\x00 "
				note("sanitized_tag")
			default:
				tag = strings.ToUpper(tagPool[rng.Intn(len(tagPool))])
			}
		}
		args := map[string]any{"pages": pagesReq, "limit": limit, "important_only": importantOnly}
		if seed%2 == 0 {
			args["collection"] = "0"
		}
		if tag != "" {
			args["tag"] = tag
		}
		raw, _ := json.Marshal(args)

		f := newTagFakeServer(t)
		propSplitPages(f, 0, items, count)
		a := f.app(tagTestToken)
		out1, err := a.callTool(t.Context(), "raindrop_tags", raw)
		if err != nil {
			t.Fatalf("seed %d: %v (args %s)", seed, err, raw)
		}
		out2, err := a.callTool(t.Context(), "raindrop_tags", raw)
		if err != nil {
			t.Fatalf("seed %d second call: %v", seed, err)
		}
		if out1 != out2 {
			t.Fatalf("seed %d: output not deterministic:\n%s\n---\n%s", seed, out1, out2)
		}
		if len(out1) > maxTagOutputBytes || utf8.RuneCountInString(out1) > maxTagOutputRunes {
			t.Fatalf("seed %d: output too long: %d bytes, %d runes", seed, len(out1), utf8.RuneCountInString(out1))
		}
		for _, leaked := range []string{"user:pass", "example.com/private"} {
			if strings.Contains(out1, leaked) {
				t.Fatalf("seed %d: output leaked %q:\n%s", seed, leaked, out1)
			}
		}

		// Oracle scan over the same bounded pages.
		fetched, pagesScanned, rawItems := propSearchPages(items, pagesReq)
		seenIDs := map[int64]bool{}
		var scanned []raindrop
		for _, item := range fetched {
			if item.ID <= 0 || seenIDs[item.ID] {
				continue
			}
			seenIDs[item.ID] = true
			if importantOnly && !item.Important {
				continue
			}
			scanned = append(scanned, item)
		}
		if rawItems > len(seenIDs) {
			note("dedup")
		}
		hasMore := false
		if count > 0 {
			hasMore = rawItems < count
		} else {
			hasMore = rawItems > 0 && rawItems == 50*pagesScanned
		}
		header := fmt.Sprintf("collection: 0 | pages scanned: %d | bookmarks scanned: %d | important only: %s",
			pagesScanned, len(scanned), yesNo(importantOnly))
		if tag == "" {
			header += " | more pages: " + yesNo(hasMore)
		} else {
			header += " | matched: "
		}
		if !strings.Contains(out1, header) || (tag != "" && !strings.Contains(out1, " | more pages: "+yesNo(hasMore))) {
			t.Fatalf("seed %d: header missing %q:\n%s", seed, header, out1)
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
			want := fmt.Sprintf("/rest/v1/raindrops/0?page=%d&perpage=50", i%pagesScanned)
			if req != want {
				t.Fatalf("seed %d: request %q want %q", seed, req, want)
			}
		}

		if tag == "" {
			var bookmarks []tagBookmark
			for _, item := range scanned {
				bookmarks = append(bookmarks, redactBookmark(item, tagTestToken))
			}
			tags := propAggregate(bookmarks)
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
				want := fmt.Sprintf("- %s: %d bookmarks (starred: %d)", clipText(ts.name, maxTagDisplayRunes), ts.count, ts.starred)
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
			var matched []raindrop
			for _, item := range scanned {
				if bookmarkHasTag(item, cleaned, tagTestToken) {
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
				if strings.HasPrefix(line, "- Bookmark ") {
					gotLinks = append(gotLinks, line)
				}
			}
			if len(gotLinks) != shown {
				t.Fatalf("seed %d: %d bookmark lines want %d:\n%s", seed, len(gotLinks), shown, out1)
			}
			for i, item := range matched[:shown] {
				want := fmt.Sprintf("- Bookmark %d: %s", item.ID, clipText(strings.TrimSpace(cleanInlineText(item.Title)), maxTagTitleRunes))
				if gotLinks[i] != want {
					t.Fatalf("seed %d: bookmark line %d = %q want %q", seed, i, gotLinks[i], want)
				}
				link := safeHTTPSLink(item.Link)
				if link == "" || len(link) > maxTagURLLen {
					link = "none"
				}
				wantMeta := fmt.Sprintf("  starred: %s | link: %s", yesNo(item.Important), link)
				if !strings.Contains(out1, wantMeta) {
					t.Fatalf("seed %d: bookmark %d metadata missing %q:\n%s", seed, item.ID, wantMeta, out1)
				}
			}
			for _, item := range matched[shown:] {
				if strings.Contains(out1, fmt.Sprintf("- Bookmark %d: ", item.ID)) {
					t.Fatalf("seed %d: excluded bookmark %d leaked:\n%s", seed, item.ID, out1)
				}
			}
			if len(matched) > shown {
				note("limit_trim")
				if !strings.Contains(out1, fmt.Sprintf("Showing first %d of %d matched bookmarks", shown, len(matched))) {
					t.Fatalf("seed %d: bookmark limit disclosure missing:\n%s", seed, out1)
				}
			}
		}
	}

	for _, key := range []string{
		"summary", "tag_mode", "matched", "no_match", "multi_page", "has_more", "no_more",
		"limit_trim", "dedup", "sanitized_tag", "empty_library", "important_filter",
	} {
		if seen[key] == 0 {
			t.Fatalf("property coverage missing %q: %v", key, seen)
		}
	}
	if tagsPropertySeeds < 16 {
		t.Fatalf("too few seeds: %d", tagsPropertySeeds)
	}
}

func TestViewsPropertyVersionedAndBounded(t *testing.T) {
	clearProxyEnv(t)
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	localesList := []string{"en", "zh-Hans", "ja"}
	longTag := "long-tag-name-over-12"
	tagPool := []string{"reading", "later", "news", "work"}

	for seed := range viewPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*7919 + 13)))
		locale := localesList[seed%3]
		version := 1 + (seed/3)%6
		note(fmt.Sprintf("version-%d", version))
		note("locale-" + locale)

		var items []raindrop
		pageStatePages := 0
		count := 0
		switch {
		case seed%12 == 5:
			note("zero_links")
		case seed%12 == 0:
			count = 300
			for i := range 200 {
				items = append(items, raindrop{
					ID: int64(seed*1000 + i + 1), Title: fmt.Sprintf("Long list %d", i),
					Link: fmt.Sprintf("https://example.com/s%02d/%d", seed, i), Domain: "example.com",
					Tags: []string{"reading", "later"}, Excerpt: "excerpt", Note: "note",
				})
			}
			pageStatePages = 3
			note("list_cap")
		case seed%12 == 4:
			count = 80
			for i := range 60 {
				items = append(items, raindrop{
					ID: int64(seed*1000 + i + 1), Title: fmt.Sprintf("More %d", i),
					Link: fmt.Sprintf("https://example.com/s%02d/%d", seed, i), Domain: "example.com",
					Tags: []string{"reading", "later"}, Excerpt: "excerpt", Note: "note",
				})
			}
			note("more_case")
		default:
			n := 1 + rng.Intn(20)
			count = n
			items = make([]raindrop, n)
			for i := range n {
				item := raindrop{
					ID: int64(seed*1000 + i + 1), Title: fmt.Sprintf("Title %d", i),
					Link: fmt.Sprintf("https://example.com/s%02d/%d", seed, i), Domain: "example.com",
					Excerpt: "excerpt", Note: "note",
				}
				switch {
				case i == 0:
					item.Tags = []string{"reading"}
					if seed%4 == 1 {
						item.Tags = append(item.Tags, longTag)
					}
				case i%3 == 0:
					item.Tags = []string{"reading", "news"}
				default:
					k := rng.Intn(3)
					for range k {
						item.Tags = append(item.Tags, tagPool[rng.Intn(len(tagPool))])
					}
				}
				switch {
				case i%4 == 0:
					item.Link = "http://example.com/insecure"
				case i%7 == 0:
					item.Link = "https://user:pass@example.com/private"
				case i%5 == 0:
					item.Link = "HTTPS://example.com/upper"
				}
				items[i] = item
			}
		}

		f := newTagFakeServer(t)
		propSplitPages(f, 0, items, count)
		a := f.app(tagTestToken)
		r := uiReq(locale, version)
		tx := textsFor(locale)
		st := pageState{Mode: "list", Pages: pageStatePages}
		switch {
		case len(items) > 0 && seed%2 == 0:
			st.Tag = "reading"
			note("active_filter")
		case len(items) > 0 && seed%5 == 0:
			st.Tag = "missing"
			note("active_filter")
		default:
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
		if !reflect.DeepEqual(comparableView(v1), comparableView(v2)) {
			t.Fatalf("seed %d: list render not deterministic", seed)
		}
		if err := wire.CheckView(v1); err != nil {
			t.Fatalf("seed %d list CheckView: %v", seed, err)
		}
		if n := viewComponentCount(v1); n > 300 {
			t.Fatalf("seed %d list: %d components", seed, n)
		}
		if len(v1.State) > wire.StateMost {
			t.Fatalf("seed %d list: state %d bytes", seed, len(v1.State))
		}
		seg := findComp(v1, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
		hasLong := seed%4 == 1 && seed%12 != 0 && seed%12 != 4 && seed%12 != 5
		if version < minSegmentedUIVersion {
			if seg != nil {
				t.Fatalf("seed %d v%d: segmented used below version %d", seed, version, minSegmentedUIVersion)
			}
			if len(items) > 0 {
				if findComp(v1, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, tagActionPrefix)
				}) == nil {
					t.Fatalf("seed %d v%d: tag buttons missing", seed, version)
				}
				note("tag_buttons")
			}
		} else if len(items) > 0 {
			if hasLong {
				if seg != nil {
					t.Fatalf("seed %d v%d: segmented used with a long tag title", seed, version)
				}
				if findComp(v1, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Title == longTag
				}) == nil {
					t.Fatalf("seed %d v%d: long tag button missing", seed, version)
				}
				note("long_tag_fallback")
			} else if seg == nil || seg.Name != "tag" {
				t.Fatalf("seed %d v%d: segmented tag filter missing", seed, version)
			} else {
				note("segmented")
			}
		}
		for _, section := range v1.Sections {
			for _, item := range section.Items {
				if item.Action != nil && utf8.RuneCountInString(item.Action.ID) > 128 {
					t.Fatalf("seed %d v%d: action id over 128 runes", seed, version)
				}
			}
		}
		if version < minEmptyUIVersion {
			if findComp(v1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				t.Fatalf("seed %d v%d: empty component used below version %d", seed, version, minEmptyUIVersion)
			}
			if len(items) == 0 && findComp(v1, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Text == tx.none && c.Style == wire.TextStyleSecondary
			}) != nil {
				note("empty_text")
			}
		} else if len(items) == 0 && findComp(v1, func(c wire.Component) bool {
			return c.Type == wire.ComponentEmpty && c.Title == tx.none
		}) != nil {
			note("empty_component")
		}
		if v1.Sections[0].More != nil {
			note("more_offered")
			next := st
			next.Pages = min(st.Pages+1, searchPagesMost-1)
			if !stateFits(next) {
				t.Fatalf("seed %d: More mounted with an oversized next state", seed)
			}
		}
		fetched, _, _ := propSearchPages(items, st.Pages+1)
		seenIDs := map[int64]bool{}
		rendered := 0
		for _, item := range fetched {
			if item.ID <= 0 || seenIDs[item.ID] {
				continue
			}
			seenIDs[item.ID] = true
			if st.Tag != "" && !bookmarkHasTag(item, st.Tag, tagTestToken) {
				continue
			}
			rendered++
			if rendered >= maxViewBookmarks {
				break
			}
		}
		wantTitle := fmt.Sprintf(tx.results, count)
		if st.Tag != "" {
			wantTitle = fmt.Sprintf(tx.results, rendered)
		}
		if v1.Sections[0].Title != wantTitle {
			t.Fatalf("seed %d v%d: list title = %q want %q", seed, version, v1.Sections[0].Title, wantTitle)
		}
		if rendered > 0 {
			row := findComp(v1, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
			if row == nil || row.Action == nil {
				t.Fatalf("seed %d: list row missing", seed)
			}
			if version < minActionValuesUIVersion {
				if !strings.HasPrefix(row.Action.ID, detailActionPrefix) || len([]rune(row.Action.ID)) > 128 {
					t.Fatalf("seed %d v%d: legacy row action = %+v", seed, version, row.Action)
				}
				note("detail_action_prefix")
			} else {
				if row.Action.ID != "detail" || row.Action.Values["id"] == "" {
					t.Fatalf("seed %d v%d: modern row action = %+v", seed, version, row.Action)
				}
				note("detail_action_values")
			}
		}

		// Detail view: deterministic direct render with a fixed draft id.
		if len(items) > 0 {
			item := items[0]
			item.Note = ""
			item.Highlights = nil
			showMD := seed%2 == 0
			switch {
			case seed%11 == 0:
				item.Note = "Personal note line\nsecond line"
				note("note_only")
			case seed%4 == 0:
				// No note and no highlights.
			case seed%4 == 1:
				item.Note = "Personal note"
				item.Highlights = []highlight{
					{ID: "h1", Text: "Short quote 0.", Note: "Keep this note."},
					{ID: "h2", Text: "Short quote 1."},
				}
			case seed%4 == 2:
				item.Note = "Personal note"
				for i := range 40 {
					item.Highlights = append(item.Highlights, highlight{
						ID: fmt.Sprintf("h%02d", i), Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("字", 40)),
						Note: fmt.Sprintf("N%02d %s", i, strings.Repeat("注", 10)),
					})
				}
			default:
				item.Note = "Personal note"
				item.Highlights = []highlight{{ID: "h1", Text: strings.Repeat("x", 2500)}}
			}
			dst := pageState{Mode: "detail", Bookmark: item.ID, DraftID: "draft-1", ShowMarkdown: showMD}
			d1 := a.detailView(r, dst, item)
			d2 := a.detailView(r, dst, item)
			if !reflect.DeepEqual(d1, d2) {
				t.Fatalf("seed %d: detail render not deterministic", seed)
			}
			if err := wire.CheckView(d1); err != nil {
				t.Fatalf("seed %d detail CheckView: %v", seed, err)
			}
			if n := viewComponentCount(d1); n > 300 {
				t.Fatalf("seed %d detail: %d components", seed, n)
			}
			if len(d1.State) > wire.StateMost {
				t.Fatalf("seed %d detail: state %d bytes", seed, len(d1.State))
			}
			hasCode := findComp(d1, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil
			hasStyled := findComp(d1, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
			}) != nil
			if version < minCodeUIVersion && hasCode {
				t.Fatalf("seed %d v%d: code component used below version %d", seed, version, minCodeUIVersion)
			}
			if version < minEmptyUIVersion && findComp(d1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				t.Fatalf("seed %d v%d: detail used empty below version %d", seed, version, minEmptyUIVersion)
			}
			if findComp(d1, func(c wire.Component) bool {
				return (c.Type == wire.ComponentEmpty && c.Title == tx.noHighlights) ||
					(c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && c.Text == tx.noHighlights)
			}) != nil {
				if version < minEmptyUIVersion {
					note("empty_text")
				} else {
					note("empty_component")
				}
			}
			if showMD && (item.Note != "" || len(item.Highlights) > 0) {
				text, comp := markdownExportText(d1)
				if text == "" || comp == nil {
					t.Fatalf("seed %d: markdown export missing", seed)
				}
				if len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes || !utf8.ValidString(text) {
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
				if hasCode && version < minCodeUIVersion {
					t.Fatalf("seed %d: code below version", seed)
				}
				if hasStyled && version >= minCodeUIVersion {
					t.Fatalf("seed %d v%d: code-styled text on modern UI", seed, version)
				}
				if findComp(d1, func(c wire.Component) bool {
					return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
				}) != nil {
					note("markdown_truncated")
				} else {
					note("markdown_full")
				}
			} else if seed%11 != 0 && seed%4 == 0 && showMD {
				note("no_content")
			}
		}
	}

	for _, key := range []string{
		"version-1", "version-2", "version-3", "version-4", "version-5", "version-6",
		"locale-en", "locale-zh-Hans", "locale-ja",
		"segmented", "tag_buttons", "long_tag_fallback", "empty_component", "empty_text",
		"active_filter", "no_filter", "code_component", "code_style_text",
		"markdown_truncated", "markdown_full", "note_only", "no_content",
		"detail_action_prefix", "detail_action_values", "more_offered", "list_cap",
	} {
		if seen[key] == 0 {
			t.Fatalf("view property coverage missing %q: %v", key, seen)
		}
	}
	if viewPropertySeeds < 16 {
		t.Fatalf("too few seeds: %d", viewPropertySeeds)
	}
}
