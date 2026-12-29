package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"reflect"
	"sort"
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
	name       string
	count      int
	favourited int
	archived   int
}

func propAggregateBookmarks(bookmarks []bookmark) []propTagStat {
	byKey := map[string]*propTagStat{}
	for _, item := range bookmarks {
		seen := map[string]bool{}
		for _, raw := range bookmarkTagNames(item) {
			name := cleanBookmarkTag(raw)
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
			if item.Favourited {
				st.favourited++
			}
			if item.Archived {
				st.archived++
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

func propBookmarkHasTag(item bookmark, tag string) bool {
	want := foldJSONKey(tag)
	for _, raw := range bookmarkTagNames(item) {
		if name := cleanBookmarkTag(raw); name != "" && foldJSONKey(name) == want {
			return true
		}
	}
	return false
}

func propFilterByTag(bookmarks []bookmark, tag string) []bookmark {
	var out []bookmark
	for _, item := range bookmarks {
		if propBookmarkHasTag(item, tag) {
			out = append(out, item)
		}
	}
	return out
}

func TestTagsToolPropertyBoundedAndDeterministic(t *testing.T) {
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	tagPool := []string{"Reading", "reading", "later", "news", "work", "ideas", "科技", "読書", "ſtring", "string", "Kelvin", "Kelvin"}

	for seed := range tagsPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 7)))
		nBookmarks := rng.Intn(40)
		if seed%2 == 0 && seed != 0 {
			nBookmarks = 60 + rng.Intn(61)
		}
		if seed == 0 {
			nBookmarks = 0
		}
		if nBookmarks == 0 {
			note("empty_library")
		}
		lib := make([]bookmark, nBookmarks)
		for i := range lib {
			item := pageTestBookmark(fmt.Sprintf("s%02d-bm-%03d", seed, i), nil, rng.Intn(10) < 4, rng.Intn(10) < 3)
			item.Summary = fmt.Sprintf("Summary %d", i)
			item.Note = fmt.Sprintf("Note %d", i)
			if i == 0 {
				item.Title = "Title " + testKey
			}
			if i%17 == 0 {
				item.Content.URL = "http://articles.example.com/insecure"
			}
			if i%19 == 0 {
				item.Content.URL = "https://user:pass@articles.example.com/private"
			}
			if i%23 == 0 {
				item.Content.URL = "https://articles.example.com/\u202epath"
			}
			if i%29 == 0 {
				item.Content.URL = "https://articles.example.com/\u200bpath"
			}
			if i%31 == 0 {
				item.Content.URL = "https://articles.example.com/" + strings.Repeat("u", 1001)
			}
			if i%37 == 0 {
				item.Content.URL = "HTTPS://articles.example.com/upper"
			}
			switch {
			case i == 0:
				item.Tags = bookmarkTagsJSON("reading", "later")
			case i%3 == 0:
				item.Tags = bookmarkTagsJSON("Reading", "news")
			case i%5 == 0:
				item.Tags = bookmarkTagsJSON("\u202elater\x00", "科技")
			case i%13 == 0:
				item.Tags = bookmarkTagsJSON("\u200d")
			default:
				k := rng.Intn(4)
				names := make([]string, 0, k)
				for range k {
					names = append(names, tagPool[rng.Intn(len(tagPool))])
				}
				item.Tags = bookmarkTagsJSON(names...)
			}
			lib[i] = item
		}
		if seed%4 == 0 && len(lib) > 1 {
			lib[1] = lib[0]
		}
		if seed == 2 || seed == 8 || seed == 14 {
			lib[0].Archived = false
			lib[0].Favourited = false
			lib[0].Tags = bookmarkTagsJSON("reading", "later")
			if len(lib) > 3 {
				lib[3].Archived = false
				lib[3].Favourited = false
				lib[3].Tags = bookmarkTagsJSON("Reading", "news")
				lib[3].Content.URL = "https://articles.example.com/safe"
			}
			if len(lib) > 17 {
				lib[17].Archived = false
				lib[17].Favourited = false
				lib[17].Tags = bookmarkTagsJSON("reading")
				lib[17].Content.URL = "http://articles.example.com/insecure"
			}
		}

		pages := map[string]bookmarkPage{}
		var keys []string
		for offset := 0; offset < len(lib); offset += 50 {
			key := ""
			if offset > 0 {
				key = fmt.Sprintf("s%02d-c%d", seed, offset)
			}
			keys = append(keys, key)
		}
		if len(keys) == 0 {
			keys = []string{""}
		}
		for i, key := range keys {
			start := i * 50
			end := min(start+50, len(lib))
			var batch []bookmark
			if start < len(lib) {
				batch = lib[start:end]
			}
			var next *string
			if i+1 < len(keys) {
				next = nextCursor(keys[i+1])
			}
			pages[key] = bookmarkPage{Bookmarks: batch, NextCursor: next}
		}
		if seed == 6 {
			loopKey := fmt.Sprintf("s%02d-loop", seed)
			first := pages[""]
			first.NextCursor = nextCursor(loopKey)
			pages[""] = first
			pages[loopKey] = bookmarkPage{
				Bookmarks:  lib[50:min(100, len(lib))],
				NextCursor: nextCursor(loopKey),
			}
		}
		if seed == 10 {
			emptyKey := fmt.Sprintf("s%02d-empty", seed)
			afterKey := fmt.Sprintf("s%02d-empty-next", seed)
			lastKey := keys[len(keys)-1]
			last := pages[lastKey]
			last.NextCursor = nextCursor(emptyKey)
			pages[lastKey] = last
			pages[emptyKey] = bookmarkPage{NextCursor: nextCursor(afterKey)}
		}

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
		favouritedOnly := seed%7 == 0
		includeArchived := seed%3 == 0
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
		if seed == 2 || seed == 14 {
			tag = "READING"
			favouritedOnly = false
			includeArchived = false
			if seed == 2 {
				limit = 1
			} else {
				limit = 50
			}
		}
		if seed == 8 {
			tag = "READING"
			limit = 50
			favouritedOnly = false
			includeArchived = false
			pagesReq = 5
		}
		if favouritedOnly {
			note("favourited_only")
		}
		if includeArchived {
			note("include_archived")
		}
		args := map[string]any{"pages": pagesReq, "limit": limit, "favourited_only": favouritedOnly, "include_archived": includeArchived}
		if tag != "" {
			args["tag"] = tag
		}
		raw, _ := json.Marshal(args)

		// Oracle scan over the same bounded cursor pages.
		var scanned []bookmark
		seenIDs := map[string]bool{}
		seenCursors := map[string]bool{}
		var requestCursors []string
		pagesScanned := 0
		hasMore := false
		rawItems := 0
		cursor := ""
		for page := 0; page < pagesReq; page++ {
			requestCursors = append(requestCursors, cursor)
			batch := pages[cursor]
			pagesScanned++
			if len(batch.Bookmarks) == 0 {
				if batch.NextCursor != nil && *batch.NextCursor != "" {
					note("empty_page_cursor")
				}
				hasMore = false
				break
			}
			for _, item := range batch.Bookmarks {
				rawItems++
				if validID(item.ID) != nil || seenIDs[item.ID] {
					continue
				}
				seenIDs[item.ID] = true
				scanned = append(scanned, item)
			}
			next := ""
			if batch.NextCursor != nil {
				next = *batch.NextCursor
			}
			if next == "" || validCursor(next) != nil {
				hasMore = false
				break
			}
			if next == cursor || seenCursors[next] {
				note("cursor_loop")
				hasMore = false
				break
			}
			seenCursors[next] = true
			hasMore = true
			cursor = next
		}
		if rawItems > len(scanned) {
			note("dedup")
		}
		if pagesScanned > 1 {
			note("multi_page")
		}
		if hasMore {
			note("has_more")
		} else {
			note("no_more")
		}

		f := newTagScanServer(t, pages)
		a := f.app()
		out1, err := a.callTool(t.Context(), "karakeep_tags", raw)
		if err != nil {
			t.Fatalf("seed %d: %v (args %s)", seed, err, raw)
		}
		out2, err := a.callTool(t.Context(), "karakeep_tags", raw)
		if err != nil {
			t.Fatalf("seed %d second call: %v", seed, err)
		}
		if out1 != out2 {
			t.Fatalf("seed %d: output not deterministic:\n%s\n---\n%s", seed, out1, out2)
		}
		if len(out1) > maxTagOutputBytes || utf8.RuneCountInString(out1) > maxTagOutputRunes {
			t.Fatalf("seed %d: output too long: %d bytes", seed, len(out1))
		}
		if strings.Contains(out1, testKey) {
			t.Fatalf("seed %d: output leaks the API key:\n%s", seed, out1)
		}
		for _, leak := range []string{f.srv.URL, "127.0.0.1"} {
			if strings.Contains(out1, leak) {
				t.Fatalf("seed %d: output leaks %q:\n%s", seed, leak, out1)
			}
		}

		reqs := f.recorded()
		if len(reqs) != 2*pagesScanned {
			t.Fatalf("seed %d: requests = %d want %d: %v", seed, len(reqs), 2*pagesScanned, reqs)
		}
		for i, req := range reqs {
			want := "/api/v1/bookmarks?limit=50"
			if c := requestCursors[i%pagesScanned]; c != "" {
				want = "/api/v1/bookmarks?cursor=" + url.QueryEscape(c) + "&limit=50"
			}
			if req != want {
				t.Fatalf("seed %d: request %d = %s, want %s", seed, i, req, want)
			}
		}
		for _, m := range f.recordedMethods() {
			if m != "GET" {
				t.Fatalf("seed %d: non-GET method %s", seed, m)
			}
		}

		var counted []bookmark
		for _, item := range scanned {
			if !includeArchived && item.Archived {
				continue
			}
			if favouritedOnly && !item.Favourited {
				continue
			}
			counted = append(counted, item)
		}

		if tag == "" {
			header := fmt.Sprintf("Karakeep tags | pages scanned: %d | bookmarks scanned: %d | counted: %d | favourited only: %s | archived included: %s | more pages: %s",
				pagesScanned, len(scanned), len(counted), yesNo(favouritedOnly), yesNo(includeArchived), yesNo(hasMore))
			if !strings.Contains(out1, header) {
				t.Fatalf("seed %d: header missing %q:\n%s", seed, header, out1)
			}
			tags := propAggregateBookmarks(counted)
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
				want := fmt.Sprintf("- %s: %d bookmarks (favourite: %d, archived: %d)",
					clipText(redactSecrets(ts.name, testKey), maxTagDisplayRunes), ts.count, ts.favourited, ts.archived)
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
			displayTag := clipText(redactSecrets(cleaned, testKey), maxTagRunes)
			header := fmt.Sprintf("Karakeep tag %q | pages scanned: %d | bookmarks scanned: %d | counted: %d | matched: %d | favourited only: %s | archived included: %s | more pages: %s",
				displayTag, pagesScanned, len(scanned), len(counted), len(propFilterByTag(counted, cleaned)), yesNo(favouritedOnly), yesNo(includeArchived), yesNo(hasMore))
			if !strings.Contains(out1, header) {
				t.Fatalf("seed %d: header missing %q:\n%s", seed, header, out1)
			}
			matched := propFilterByTag(counted, cleaned)
			if len(matched) > 0 {
				note("matched")
			} else {
				note("no_match")
			}
			shown := min(limit, len(matched))
			var gotLines []string
			for _, line := range strings.Split(out1, "\n") {
				if strings.HasPrefix(line, "- ") {
					gotLines = append(gotLines, line)
				}
			}
			if len(gotLines) != shown {
				t.Fatalf("seed %d: %d bookmark lines want %d:\n%s", seed, len(gotLines), shown, out1)
			}
			for i, item := range matched[:shown] {
				title := clipText(redactSecrets(cleanInlineText(item.displayTitle()), testKey), maxTagTitleRunes)
				wantLine := "- " + title
				if gotLines[i] != wantLine {
					t.Fatalf("seed %d: bookmark line %d = %q want %q:\n%s", seed, i, gotLines[i], wantLine, out1)
				}
				idLine := fmt.Sprintf("  ID: %s | type: link | favourite: %s | archived: %s", item.ID, yesNo(item.Favourited), yesNo(item.Archived))
				if !strings.Contains(out1, idLine) {
					t.Fatalf("seed %d: bookmark %s summary missing %q:\n%s", seed, item.ID, idLine, out1)
				}
				wantURL := "none"
				if safe, ok := safeHTTPSURL(item.link()); ok && len(safe) <= maxTagURLLen {
					wantURL = safe
				}
				if !strings.Contains(out1, "  URL: "+wantURL+"\n") {
					t.Fatalf("seed %d: bookmark %s URL line missing %q:\n%s", seed, item.ID, wantURL, out1)
				}
			}
			for _, item := range matched[shown:] {
				if strings.Contains(out1, "  ID: "+item.ID+" |") {
					t.Fatalf("seed %d: excluded bookmark %s leaked:\n%s", seed, item.ID, out1)
				}
			}
			if len(matched) > shown {
				note("limit_trim")
				if !strings.Contains(out1, fmt.Sprintf("Showing first %d of %d matched bookmarks", shown, len(matched))) {
					t.Fatalf("seed %d: bookmark limit disclosure missing:\n%s", seed, out1)
				}
			}
			if strings.Contains(out1, "[REDACTED]") {
				note("token_redacted")
			}
			if strings.Contains(out1, "  URL: none\n") {
				note("unsafe_url")
			}
			if strings.Contains(out1, "  URL: https://") {
				note("safe_url")
			}
		}
	}

	for _, key := range []string{
		"summary", "tag_mode", "matched", "no_match", "multi_page", "has_more", "no_more",
		"limit_trim", "dedup", "sanitized_tag", "favourited_only", "include_archived",
		"cursor_loop", "empty_page_cursor", "token_redacted", "unsafe_url", "safe_url", "empty_library",
	} {
		if seen[key] == 0 {
			t.Fatalf("property coverage missing %q: %v", key, seen)
		}
	}
}

// comparableListView copies v with the save button's random draft push state
// cleared so two renders of the same list can be compared deterministically.
func comparableListView(v *wire.View) *wire.View {
	cp := *v
	cp.Sections = make([]wire.Section, len(v.Sections))
	for i, s := range v.Sections {
		cp.Sections[i] = s
		cp.Sections[i].Items = append([]wire.Component(nil), s.Items...)
	}
	if len(cp.Sections) > 0 && len(cp.Sections[0].Items) > 0 {
		it := cp.Sections[0].Items[0]
		if it.Action != nil && it.Action.Push != nil {
			push := *it.Action.Push
			push.State = ""
			act := *it.Action
			act.Push = &push
			it.Action = &act
			cp.Sections[0].Items[0] = it
		}
	}
	return &cp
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
		tx := textsFor(locale)

		var bookmarks []bookmark
		switch {
		case seed%10 == 5:
			// Empty library exercises empty states.
		case seed%7 == 0:
			for i := range maxViewItems {
				bookmarks = append(bookmarks, pageTestBookmark(fmt.Sprintf("s%02d-bm-%03d", seed, i), []string{"reading", "later"}, i%2 == 0, i%3 == 0))
			}
			note("list_250")
		default:
			n := 1 + rng.Intn(20)
			bookmarks = make([]bookmark, n)
			for i := range n {
				item := pageTestBookmark(fmt.Sprintf("s%02d-bm-%03d", seed, i), nil, rng.Intn(2) == 0, rng.Intn(5) == 0)
				item.Note = ""
				item.Summary = ""
				if i == 0 {
					item.Tags = bookmarkTagsJSON("reading", "later")
				} else if i%2 == 0 {
					item.Tags = bookmarkTagsJSON(tagPool[rng.Intn(len(tagPool))])
				}
				if i%4 == 0 {
					item.Content.URL = "http://articles.example.com/insecure"
				}
				if i%7 == 0 {
					item.Content.URL = "https://user:pass@articles.example.com/private"
				}
				bookmarks[i] = item
			}
		}

		var hs []highlight
		switch seed % 5 {
		case 1, 4:
			hs = []highlight{
				{ID: "h1", Text: "Short quote.", Note: "Keep this note."},
				{ID: "h2", Text: "Second quote line one\nline two"},
			}
		case 3:
			for i := range 40 {
				hs = append(hs, highlight{ID: fmt.Sprintf("h%02d", i), Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("q", 80)), Note: "note"})
			}
		}
		if len(bookmarks) > 0 && seed%2 == 0 {
			bookmarks[0].Note = fmt.Sprintf("Personal note for seed %d.", seed)
		}
		f := newTaggedKarakeep(t, map[string]bookmarkPage{"": {Bookmarks: bookmarks}})
		if len(bookmarks) > 0 {
			firstID := bookmarks[0].ID
			for i := range hs {
				hs[i].BookmarkID = firstID
			}
			f.setHighlights(firstID, hs)
		}
		a := f.app()
		r := uiRequest(locale, version)

		st := pageState{Mode: "list"}
		if seed%2 == 0 && len(bookmarks) > 0 {
			st.Tag = "reading"
			note("active_filter")
		} else if len(bookmarks) == 0 {
			note("zero_bookmarks")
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
		if !reflect.DeepEqual(comparableListView(v1), comparableListView(v2)) {
			t.Fatalf("seed %d: list render not deterministic", seed)
		}
		if err := wire.CheckView(v1); err != nil {
			t.Fatalf("seed %d list CheckView: %v", seed, err)
		}
		if n := viewComponentCount(v1); n > 300 {
			t.Fatalf("seed %d list: %d components", seed, n)
		}
		if v1.Sections[0].Title != fmt.Sprintf(tx.results, len(rowKeys(v1.Sections[0]))) {
			t.Fatalf("seed %d list title = %q", seed, v1.Sections[0].Title)
		}
		if st.Tag != "" {
			active := findComponent(v1, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, st.Tag)
			})
			if active == nil || !strings.Contains(active.Text, fmt.Sprintf("%d", len(rowKeys(v1.Sections[0])))) {
				t.Fatalf("seed %d active tag text missing: %+v", seed, v1.Sections)
			}
		}
		hasSeg := findComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil
		if version < minSegmentedUIVersion && hasSeg {
			t.Fatalf("seed %d v%d: segmented used below version %d", seed, version, minSegmentedUIVersion)
		}
		if version >= minSegmentedUIVersion && hasSeg {
			note("segmented")
		}
		hasTagButtons := findComponent(v1, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, tagActionPrefix)
		}) != nil
		if version < minSegmentedUIVersion && hasTagButtons {
			note("tag_buttons")
		}
		if version >= minSegmentedUIVersion && hasTagButtons {
			t.Fatalf("seed %d v%d: tag buttons used on modern UI", seed, version)
		}
		hasEmpty := findComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil
		if version < minEmptyUIVersion && hasEmpty {
			t.Fatalf("seed %d v%d: empty component used below version %d", seed, version, minEmptyUIVersion)
		}

		// Missing tag state exercises empty states on every version.
		mv, err := a.page(t.Context(), r, pageState{Mode: "list", Tag: "missing"})
		if err != nil {
			t.Fatalf("seed %d missing-tag list: %v", seed, err)
		}
		if err := wire.CheckView(mv); err != nil {
			t.Fatalf("seed %d missing-tag CheckView: %v", seed, err)
		}
		if n := viewComponentCount(mv); n > 300 {
			t.Fatalf("seed %d missing-tag: %d components", seed, n)
		}
		empty := findComponent(mv, func(c wire.Component) bool {
			return (c.Type == wire.ComponentEmpty && c.Title == tx.noTagBookmarks) ||
				(c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, tx.noTagBookmarks))
		})
		if empty == nil {
			t.Fatalf("seed %d v%d: no-tag empty state missing: %+v", seed, version, mv.Sections)
		}
		if version < minEmptyUIVersion {
			if empty.Type != wire.ComponentText {
				t.Fatalf("seed %d v%d: empty state used %q below version %d", seed, version, empty.Type, minEmptyUIVersion)
			}
			note("empty_text")
		} else {
			if empty.Type != wire.ComponentEmpty {
				t.Fatalf("seed %d v%d: empty state used %q on modern UI", seed, version, empty.Type)
			}
			note("empty_component")
		}

		// Detail view: deterministic direct render with fixed draft id.
		if len(bookmarks) > 0 {
			item := bookmarks[0]
			showMD := seed%3 != 0
			dst := pageState{Mode: "detail", BookmarkID: item.ID, DraftID: "draft-1", ShowMarkdown: showMD}
			d1, err := a.page(t.Context(), r, dst)
			if err != nil {
				t.Fatalf("seed %d detail: %v", seed, err)
			}
			d2, err := a.page(t.Context(), r, dst)
			if err != nil {
				t.Fatalf("seed %d detail second render: %v", seed, err)
			}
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
			if version >= minCodeUIVersion && hasStyled {
				t.Fatalf("seed %d v%d: code-styled text used on modern UI", seed, version)
			}
			if version < minEmptyUIVersion && findComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				t.Fatalf("seed %d v%d: detail used empty below version %d", seed, version, minEmptyUIVersion)
			}
			hasContent := item.Note != "" || len(hs) > 0
			toggle := findComponent(d1, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if hasContent != (toggle != nil) {
				t.Fatalf("seed %d: markdown toggle present=%v want %v", seed, toggle != nil, hasContent)
			}
			mdSec := markdownSection(d1)
			if showMD && hasContent {
				text, comp := markdownExportText(d1)
				if mdSec == nil || comp == nil || text == "" {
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
				notice := findComponent(d1, func(c wire.Component) bool {
					return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
				})
				if notice != nil {
					note("markdown_truncated")
				} else {
					note("markdown_full")
				}
				if len(hs) == 0 && item.Note != "" {
					note("markdown_note_only")
				}
			} else if showMD && !hasContent {
				if mdSec != nil || toggle != nil {
					t.Fatalf("seed %d: markdown export exposed without content: %+v", seed, d1.Sections)
				}
				note("no_markdown")
			}
			if showMD && hasContent && mdSec != nil && len(hs) > 0 {
				// Truncation notice must match the actual export count when present.
				if findComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") }) != nil {
					if len(hs) != 40 {
						t.Fatalf("seed %d: unexpected truncation with %d highlights", seed, len(hs))
					}
				}
			}

			// Detail and back preserve an active list tag filter.
			if st.Tag != "" {
				detailReq := withAction(uiRequest(locale, version), "detail", st)
				detailReq.Values = map[string]string{"id": item.ID}
				res, err := a.action(t.Context(), detailReq)
				if err != nil || res.View == nil {
					t.Fatalf("seed %d detail action: %v", seed, err)
				}
				if err := wire.CheckView(res.View); err != nil {
					t.Fatalf("seed %d detail action CheckView: %v", seed, err)
				}
				dstState := decodeActionState(t, res.View)
				if dstState.Tag != st.Tag || dstState.Mode != "detail" {
					t.Fatalf("seed %d detail state = %+v", seed, dstState)
				}
				backReq := withAction(uiRequest(locale, version), "back", dstState)
				res, err = a.action(t.Context(), backReq)
				if err != nil || res.View == nil {
					t.Fatalf("seed %d back action: %v", seed, err)
				}
				if err := wire.CheckView(res.View); err != nil {
					t.Fatalf("seed %d back CheckView: %v", seed, err)
				}
				backState := decodeActionState(t, res.View)
				if backState.Tag != st.Tag || backState.Mode != "list" {
					t.Fatalf("seed %d back state = %+v", seed, backState)
				}
				note("detail_back_tag_preserved")
			}
		}
	}

	for _, key := range []string{
		"version-1", "version-2", "version-3", "version-4", "version-5", "version-6",
		"locale-en", "locale-zh-Hans", "locale-ja",
		"segmented", "tag_buttons", "empty_component", "empty_text", "active_filter", "no_filter",
		"code_component", "code_style_text", "markdown_truncated", "markdown_full", "markdown_note_only",
		"no_markdown", "list_250", "zero_bookmarks", "detail_back_tag_preserved",
	} {
		if seen[key] == 0 {
			t.Fatalf("view property coverage missing %q: %v", key, seen)
		}
	}
}
