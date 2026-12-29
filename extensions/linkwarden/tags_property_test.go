package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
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
	name  string
	count int
}

type propPage struct {
	links []link
	next  int64
}

func propAggregateTags(scannedTags [][]string, token string) []propTagStat {
	byKey := map[string]*propTagStat{}
	for _, tags := range scannedTags {
		seen := map[string]bool{}
		for _, raw := range tags {
			name := strings.TrimSpace(redactSecrets(cleanInlineText(raw), token))
			if name == "" || !tagHasVisibleRune(name) {
				continue
			}
			key := foldKey(name)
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

func propMatchTag(item link, scannedTags []string, tag, token string) bool {
	want := foldKey(tag)
	for _, raw := range scannedTags {
		name := strings.TrimSpace(redactSecrets(cleanInlineText(raw), token))
		if name != "" && foldKey(name) == want {
			return true
		}
	}
	return false
}

func TestTagsToolPropertyBoundedAndDeterministic(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	tagPool := []string{"Reading", "reading", "later", "news", "work", "ideas", "科技", "読書", "ſtring", "string", "Kelvin", "\u212aelvin"}

	for seed := range tagsPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 17)))
		collectionID := int64(0)
		if seed == 10 {
			collectionID = 5
			note("collection_filter")
		}
		colKey := ""
		if collectionID > 0 {
			colKey = strconv.FormatInt(collectionID, 10)
		}

		nLinks := rng.Intn(40)
		switch {
		case seed == 0:
			nLinks = 0
			note("empty_library")
		case seed == 3:
			nLinks = 70
		case seed >= 1 && seed <= 12:
			nLinks = 8 + rng.Intn(12)
		case seed%2 == 0:
			nLinks = 55 + rng.Intn(26)
		}

		var fixtures []link
		firstTags := map[int64][]string{}
		for i := 0; i < nLinks; i++ {
			id := int64(seed*1000 + i + 1)
			if seed == 4 && i == 1 {
				// Duplicate the previous link's ID on a later page.
				id = fixtures[0].ID
			}
			asStrings := (seed == 11 && i%2 == 1) || (seed != 11 && i%3 == 1)
			var names []string
			switch {
			case seed == 1 || seed == 7 || seed == 9 || seed == 12:
				names = []string{"reading", "later"}
			case seed == 2:
				names = []string{"other", "news"}
			case seed == 8 && i == 0:
				names = []string{"secret-" + testKey, "reading"}
			case i == 0:
				names = []string{"reading", "later"}
			case i%5 == 0:
				names = []string{"\u202elater\x00", "科技"}
			case i%13 == 0:
				names = []string{"\u200d"}
			default:
				k := rng.Intn(4)
				names = make([]string, 0, k)
				for range k {
					names = append(names, tagPool[rng.Intn(len(tagPool))])
				}
			}
			if seed == 11 {
				names = append(names, "科技")
			}
			var tagsRaw json.RawMessage
			if asStrings {
				tagsRaw = tagsStrings(names...)
			} else {
				tagsRaw = tagsObjects(names...)
			}
			item := tagTestLink(id, fmt.Sprintf("Bookmark %d", id), tagsRaw)
			if i == 0 {
				item.Name = "Title " + testKey
				item.Note = "Note " + testKey + " proxyuser:proxypass"
			}
			if seed == 8 && i == 0 {
				item.Description = "Description " + testKey
			}
			if seed == 4 && i == 1 {
				// Same ID, different tags; the first occurrence wins.
				item = tagTestLink(id, "Duplicate", tagsObjects("duplicate-tag"))
				item.Name = "Duplicate " + strconv.FormatInt(id, 10)
			}
			switch {
			case i%17 == 0 && i != 0:
				item.URL = "http://example.com/insecure"
			case i%19 == 0 && i != 0:
				item.URL = "https://user:pass@example.com/private"
			case i%23 == 0 && i != 0:
				item.URL = "https://example.com/\u202epath"
			case i%29 == 0 && i != 0:
				item.URL = "https://example.com/\u200bpath"
			case i%31 == 0 && i != 0:
				item.URL = "https://example.com/" + strings.Repeat("u", 1001)
			case i%37 == 0 && i != 0:
				item.URL = "HTTPS://example.com/upper"
			}
			if seed == 9 {
				if i%2 == 0 {
					item.URL = "https://user:pass@example.com/private"
				} else {
					item.URL = "https://example.com/safe-" + strconv.Itoa(i)
				}
			}
			if len(names) > 0 {
				if asStrings {
					note("string_tags")
				} else {
					note("object_tags")
				}
			}
			fixtures = append(fixtures, item)
			if _, ok := firstTags[id]; !ok {
				firstTags[id] = names
			}
		}
		if seed == 4 && len(fixtures) > 1 {
			fixtures[1].ID = fixtures[0].ID
		}
		if seed == 4 {
			// Duplicate ID across pages: fixture index 0 and 1 share an ID.
			fixtures[1] = tagTestLink(fixtures[0].ID, "Duplicate", tagsObjects("duplicate-tag"))
			fixtures[1].URL = "https://example.com/dup"
		}

		pageByCursor := map[int64]propPage{}
		if seed == 5 {
			// Repeated cursor ends pagination without a false truncation.
			pageByCursor[0] = propPage{links: []link{fixtures[0]}, next: 50}
			if len(fixtures) > 1 {
				pageByCursor[50] = propPage{links: fixtures[1:], next: 50}
			} else {
				pageByCursor[50] = propPage{links: nil, next: 50}
			}
		} else if seed == 6 {
			// Empty first page with a fresh positive cursor still advances.
			pageByCursor[0] = propPage{next: 50}
			pageByCursor[50] = propPage{links: fixtures}
		} else {
			const pageSize = 50
			if len(fixtures) == 0 {
				pageByCursor[0] = propPage{}
			}
			for start := 0; start < len(fixtures); start += pageSize {
				end := min(start+pageSize, len(fixtures))
				cursor := int64(start)
				var next int64
				if end < len(fixtures) {
					next = int64(end)
				} else if seed == 3 && start > 0 {
					next = int64(end) + 50
				}
				pageByCursor[cursor] = propPage{links: fixtures[start:end], next: next}
			}
			if seed == 3 && len(fixtures) > 50 {
				// Keep the last scanned page advertising another cursor.
				pageByCursor[0] = propPage{links: fixtures[:50], next: 50}
				pageByCursor[50] = propPage{links: fixtures[50:], next: 100}
			}
		}

		pages := map[string]string{}
		for cursor, page := range pageByCursor {
			var next *int64
			if page.next > 0 {
				next = &page.next
			}
			cursorKey := ""
			if cursor > 0 {
				cursorKey = strconv.FormatInt(cursor, 10)
			}
			pages[colKey+"|"+cursorKey] = searchPageBody(page.links, next)
		}

		pagesReq := 1 + rng.Intn(maxTagScanPages)
		limit := 1 + rng.Intn(maxTagLimit)
		var rawTag string
		tagMode := seed%2 == 1
		switch seed {
		case 0:
			pagesReq = 2
			limit = 20
			tagMode = false
		case 1:
			pagesReq, limit, rawTag, tagMode = 1, 20, "READING", true
		case 2:
			pagesReq, limit, rawTag, tagMode = 1, 20, "missing-tag", true
		case 3:
			pagesReq, limit, tagMode = 2, 1, false
		case 4:
			pagesReq, limit, tagMode = 2, 20, false
		case 5:
			pagesReq, limit, tagMode = 3, 20, false
		case 6:
			pagesReq, limit, tagMode = 2, 20, false
		case 7:
			pagesReq, limit, rawTag, tagMode = 2, 20, " \u202ereading\x00 ", true
			note("sanitized_tag")
		case 8:
			pagesReq, limit, tagMode = 1, 50, false
		case 9:
			pagesReq, limit, rawTag, tagMode = 2, 20, "reading", true
		case 10:
			pagesReq, limit, tagMode = 2, 20, false
		case 11:
			pagesReq, limit, tagMode = 2, 20, false
		case 12:
			pagesReq, limit, rawTag, tagMode = 1, 1, "reading", true
		default:
			if tagMode {
				switch seed % 6 {
				case 1:
					rawTag = "no-such-tag"
				case 2:
					rawTag = "READING"
				case 3:
					rawTag = strings.ToUpper(tagPool[rng.Intn(len(tagPool))])
				case 4:
					rawTag = " \u202ereading\x00 "
					note("sanitized_tag")
				default:
					rawTag = tagPool[rng.Intn(len(tagPool))]
				}
			}
		}
		if tagMode {
			note("tag_mode")
		} else {
			note("summary")
		}
		if limit < 5 {
			note("small_limit")
		}
		args := map[string]any{"pages": pagesReq, "limit": limit}
		if collectionID > 0 {
			args["collection_id"] = collectionID
		}
		if tagMode {
			args["tag"] = rawTag
		}
		rawArgs, _ := json.Marshal(args)

		// Oracle scan over the same bounded cursor pages.
		cursor := int64(0)
		seenCursors := map[int64]bool{0: true}
		scannedPages := 0
		var requestCursors []int64
		var rawLinks []link
		serverMore := false
		for page := 0; page < pagesReq; page++ {
			requestCursors = append(requestCursors, cursor)
			body, ok := pageByCursor[cursor]
			if !ok {
				body = propPage{}
			}
			scannedPages++
			if len(body.links) == 0 && body.next > 0 {
				note("empty_page_cursor")
			}
			rawLinks = append(rawLinks, body.links...)
			if body.next <= 0 || seenCursors[body.next] {
				if body.next > 0 && seenCursors[body.next] {
					note("cursor_loop")
				}
				serverMore = false
				break
			}
			seenCursors[body.next] = true
			cursor = body.next
			if page == pagesReq-1 {
				serverMore = true
			}
		}
		if serverMore {
			note("has_more")
		} else {
			note("no_more")
		}
		if scannedPages > 1 {
			note("multi_page")
		}
		seenIDs := map[int64]bool{}
		var scanned []link
		var scannedTags [][]string
		rawCount := 0
		for _, item := range rawLinks {
			rawCount++
			if item.ID <= 0 || seenIDs[item.ID] {
				continue
			}
			seenIDs[item.ID] = true
			scanned = append(scanned, item)
			tags := firstTags[item.ID]
			scannedTags = append(scannedTags, tags)
			if len(tags) > 0 && tags[0] == "reading" {
				// count below via aggregated view
			}
		}
		if rawCount > len(scanned) {
			note("dedup")
		}
		for _, tags := range scannedTags {
			for _, raw := range tags {
				if strings.Contains(raw, testKey) || strings.Contains(raw, "Authorization:") {
					note("token_tag")
				}
				if strings.HasPrefix(raw, "reading") || raw == "reading" || raw == "READING" {
					note("reading_tag")
				}
			}
		}
		if len(scannedTags) > 0 {
			for _, tags := range scannedTags {
				if len(tags) > 0 {
					note("object_or_string_tags")
				}
			}
		}

		f := newTagToolServer(t, pages)
		a := f.app()
		out1, err := a.callTool(t.Context(), "linkwarden_tags", rawArgs)
		if err != nil {
			t.Fatalf("seed %d: %v (args %s)", seed, err, rawArgs)
		}
		out2, err := a.callTool(t.Context(), "linkwarden_tags", rawArgs)
		if err != nil {
			t.Fatalf("seed %d second call: %v", seed, err)
		}
		if out1 != out2 {
			t.Fatalf("seed %d: output not deterministic:\n%s\n---\n%s", seed, out1, out2)
		}
		if len(out1) > maxTagOutputBytes || utf8.RuneCountInString(out1) > maxTagOutputRunes {
			t.Fatalf("seed %d: output too long: %d bytes", seed, len(out1))
		}
		for _, leak := range []string{testKey, f.srv.URL, "127.0.0.1", "proxypass", "proxyuser"} {
			if strings.Contains(out1, leak) {
				t.Fatalf("seed %d: output leaks %q:\n%s", seed, leak, out1)
			}
		}

		reqs := f.recorded()
		if len(reqs) != 2*scannedPages {
			t.Fatalf("seed %d: requests = %d want %d: %v", seed, len(reqs), 2*scannedPages, reqs)
		}
		for i, req := range reqs {
			c := requestCursors[i%scannedPages]
			q := url.Values{}
			if collectionID > 0 {
				q.Set("collectionId", strconv.FormatInt(collectionID, 10))
			}
			if c > 0 {
				q.Set("cursor", strconv.FormatInt(c, 10))
			}
			want := "/search"
			if enc := q.Encode(); enc != "" {
				want += "?" + enc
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

		// Build the exact expected output and compare after clipping.
		var expected string
		if !tagMode {
			tags := propAggregateTags(scannedTags, testKey)
			var b strings.Builder
			fmt.Fprintf(&b, "Linkwarden tags | pages scanned: %d | bookmarks scanned: %d | more pages: %s\n",
				scannedPages, len(scanned), yesNo(serverMore))
			if len(tags) == 0 {
				b.WriteString("No tags found in the scanned bookmarks.\n")
			} else {
				shown := min(limit, len(tags))
				for _, ts := range tags[:shown] {
					fmt.Fprintf(&b, "- %s: %d bookmarks\n", clipText(ts.name, maxTagDisplayRunes), ts.count)
				}
				if len(tags) > shown {
					note("limit_trim")
					fmt.Fprintf(&b, "Showing top %d of %d tags; raise limit to see more.\n", shown, len(tags))
				}
			}
			expected = clipOutput(b.String(), maxTagOutputRunes, maxTagOutputBytes)
		} else {
			cleaned, ok := normalizeTagFilter(rawTag)
			if !ok {
				t.Fatalf("seed %d: generated tag invalid: %q", seed, rawTag)
			}
			redactedTag := strings.TrimSpace(redactSecrets(cleaned, testKey))
			var matched []int
			for i := range scanned {
				if propMatchTag(scanned[i], scannedTags[i], redactedTag, testKey) {
					matched = append(matched, i)
				}
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Linkwarden tag %q | pages scanned: %d | bookmarks scanned: %d | matched: %d | more pages: %s\n",
				clipText(redactedTag, maxTagRunes), scannedPages, len(scanned), len(matched), yesNo(serverMore))
			if len(matched) == 0 {
				note("no_match")
				fmt.Fprintf(&b, "No bookmarks with tag %q in the scanned bookmarks.\n", clipText(redactedTag, maxTagRunes))
			} else {
				note("matched")
				shown := min(limit, len(matched))
				for _, idx := range matched[:shown] {
					item := scanned[idx]
					title := clipText(linkTitleFor(item, testKey), maxTagTitleRunes)
					if title == "" {
						title = "(untitled)"
					}
					fmt.Fprintf(&b, "- %s\n", title)
					fmt.Fprintf(&b, "  ID: %d", item.ID)
					if item.Collection != nil {
						if name := clipText(redactInline(item.Collection.Name, testKey), maxTagCollectionRunes); name != "" {
							b.WriteString(" | collection: " + name)
						}
					}
					b.WriteString("\n")
					u := "none"
					if safe, ok := safeHTTPSURL(item.URL, testKey); ok && len(safe) <= maxTagURLLen {
						u = safe
					}
					if u == "none" {
						note("unsafe_url")
					} else {
						note("safe_url")
					}
					fmt.Fprintf(&b, "  URL: %s\n", u)
					if summary := clipText(redactInline(item.Description, testKey), maxTagSummaryRunes); summary != "" {
						fmt.Fprintf(&b, "  Summary: %s\n", summary)
					}
					if itemNote := clipText(redactInline(item.Note, testKey), maxTagNoteRunes); itemNote != "" {
						fmt.Fprintf(&b, "  Note: %s\n", itemNote)
					}
				}
				if len(matched) > shown {
					note("limit_trim")
					fmt.Fprintf(&b, "Showing first %d of %d matched bookmarks; raise limit to see more.\n", shown, len(matched))
				}
			}
			expected = clipOutput(b.String(), maxTagOutputRunes, maxTagOutputBytes)
		}
		if out1 != expected {
			t.Fatalf("seed %d: output mismatch:\nGOT:\n%s\nWANT:\n%s", seed, out1, expected)
		}
		if strings.Contains(out1, "[REDACTED]") {
			note("token_redacted")
		}
		if strings.Contains(out1, "secret-[REDACTED]") {
			note("secret_tag_redacted")
		}
		if strings.Contains(out1, "科技") || strings.Contains(out1, "読書") || strings.Contains(out1, "ſtring") {
			note("unicode_tag")
		}
	}

	for _, key := range []string{
		"summary", "tag_mode", "matched", "no_match", "multi_page", "has_more", "no_more",
		"limit_trim", "dedup", "sanitized_tag", "cursor_loop", "empty_page_cursor", "token_redacted",
		"unsafe_url", "safe_url", "empty_library", "collection_filter", "token_tag",
		"string_tags", "object_tags", "secret_tag_redacted", "unicode_tag",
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
		rng := rand.New(rand.NewSource(int64(seed*7919 + 29)))
		locale := localesList[seed%3]
		version := 1 + seed%6
		note(fmt.Sprintf("version-%d", version))
		note("locale-" + locale)
		tx := textsFor(locale)

		var links []link
		switch {
		case seed == 0:
			// Empty library exercises empty states.
		case seed == 10:
			for i := 1; i <= maxViewLinks; i++ {
				links = append(links, tagTestLink(int64(i), fmt.Sprintf("Bookmark %d", i), tagsObjects("reading", "later")))
			}
			note("list_250")
		default:
			n := 1 + rng.Intn(20)
			for i := 0; i < n; i++ {
				var names []string
				switch {
				case i == 0:
					names = []string{"reading", "later"}
				case i%2 == 0:
					names = []string{tagPool[rng.Intn(len(tagPool))]}
				}
				item := tagTestLink(int64(i+1), fmt.Sprintf("Bookmark %d", i+1), tagsObjects(names...))
				item.Note = ""
				item.Description = ""
				if i == 0 {
					item.Description = "Description " + testKey
					if seed%3 == 0 {
						names = append(names, "secret-"+testKey)
						item.Tags = tagsObjects(names...)
					}
				}
				if seed%9 == 3 || seed%9 == 7 {
					names = []string{"programming_language_tag"}
					item.Tags = tagsObjects(names...)
				}
				if i%4 == 0 {
					item.URL = "http://example.com/insecure"
				}
				if i%7 == 0 {
					item.URL = "https://user:pass@example.com/private"
				}
				links = append(links, item)
			}
		}

		var hs []highlight
		switch seed % 6 {
		case 1:
			links0Note := "Personal note only."
			if len(links) > 0 {
				links[0].Note = links0Note
			}
			note("markdown_note_only")
		case 2, 4:
			hs = []highlight{
				{ID: 1, LinkID: 1, Text: "Short quote.", Note: "Keep this note."},
				{ID: 2, LinkID: 1, Text: "Second quote line one\nline two"},
			}
			note("markdown_full")
		case 3, 5:
			for i := 0; i < 40; i++ {
				hs = append(hs, highlight{ID: int64(i + 1), LinkID: 1, Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("q", 80)), Note: "note"})
			}
			note("markdown_truncated")
		}
		if len(links) > 0 && seed%2 == 0 && seed%6 != 1 {
			links[0].Note = fmt.Sprintf("Personal note for seed %d.", seed)
		}
		if len(links) > 0 && seed%6 == 0 {
			links[0].Note = ""
			hs = nil
			note("no_markdown")
		}

		f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: links}})
		if len(links) > 0 {
			f.setHighlights(1, hs)
		}
		a := f.app()
		r := uiRequest(locale, version)

		st := pageState{Mode: "list"}
		if seed%2 == 0 && len(links) > 0 {
			st.Tag = "reading"
			note("active_filter")
		} else if len(links) == 0 {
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
		if n := countViewComponents(v1); n > 300 {
			t.Fatalf("seed %d list: %d components", seed, n)
		}
		if len(v1.State) > wire.StateMost {
			t.Fatalf("seed %d list state too large: %d", seed, len(v1.State))
		}
		rows := len(listRowKeys(v1.Sections[0]))
		wantTitle := fmt.Sprintf(tx.results, rows)
		if v1.Sections[0].Title != wantTitle {
			t.Fatalf("seed %d list title = %q, want %q", seed, v1.Sections[0].Title, wantTitle)
		}
		if st.Tag != "" {
			active := findViewComponent(v1, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, st.Tag)
			})
			scope := map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}[locale]
			if active == nil || !strings.Contains(active.Text, fmt.Sprintf("%d", rows)) || !strings.Contains(active.Text, scope) {
				t.Fatalf("seed %d active tag text missing: %+v", seed, v1.Sections)
			}
		}
		hasSeg := findViewComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil
		if version < minSegmentedUIVersion && hasSeg {
			t.Fatalf("seed %d v%d: segmented used below version %d", seed, version, minSegmentedUIVersion)
		}
		if version >= minSegmentedUIVersion && hasSeg {
			note("segmented")
		}
		hasTagButtons := findViewComponent(v1, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, tagActionPrefix)
		}) != nil
		if version < minSegmentedUIVersion && hasTagButtons {
			note("tag_buttons")
		}
		if version >= minSegmentedUIVersion && hasTagButtons {
			note("long_tag_buttons")
		}
		if seed%9 == 3 || seed%9 == 7 {
			if hasSeg {
				t.Fatalf("seed %d: segmented used with long tag titles", seed)
			}
			if hasTagButtons {
				note("long_tag_buttons")
			}
		}
		if seed%3 == 0 {
			raw, _ := json.Marshal(v1)
			for _, leak := range []string{testKey, "secret-" + testKey} {
				if strings.Contains(string(raw), leak) {
					t.Fatalf("seed %d: view leaked %q", seed, leak)
				}
			}
			if findViewComponent(v1, func(c wire.Component) bool {
				return c.Action != nil && strings.Contains(c.Action.ID, "secret")
			}) != nil {
				t.Fatalf("seed %d: secret tag reached controls", seed)
			}
			note("secret_tag_skipped")
		}
		hasEmpty := findViewComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil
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
		if n := countViewComponents(mv); n > 300 {
			t.Fatalf("seed %d missing-tag: %d components", seed, n)
		}
		empty := findViewComponent(mv, func(c wire.Component) bool {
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
		if len(links) > 0 {
			item := links[0]
			showMD := seed%6 != 0
			dst := pageState{Mode: "detail", LinkID: item.ID, DraftID: "draft-1", ShowMarkdown: showMD}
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
			if n := countViewComponents(d1); n > 300 {
				t.Fatalf("seed %d detail: %d components", seed, n)
			}
			hasCode := findViewComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil
			hasStyled := findViewComponent(d1, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
			}) != nil
			if version < minCodeUIVersion && hasCode {
				t.Fatalf("seed %d v%d: code component used below version %d", seed, version, minCodeUIVersion)
			}
			if version >= minCodeUIVersion && hasStyled {
				t.Fatalf("seed %d v%d: code-styled text used on modern UI", seed, version)
			}
			if version < minEmptyUIVersion && findViewComponent(d1, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				t.Fatalf("seed %d v%d: detail used empty below version %d", seed, version, minEmptyUIVersion)
			}
			hasContent := hasMarkdownContent(item, hs)
			toggle := findViewComponent(d1, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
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
				notice := findViewComponent(d1, func(c wire.Component) bool {
					return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
				})
				if notice != nil {
					note("markdown_truncated")
				} else {
					note("markdown_full")
				}
			} else if showMD && !hasContent {
				if mdSec != nil || toggle != nil {
					t.Fatalf("seed %d: markdown export exposed without content: %+v", seed, d1.Sections)
				}
			}
			if seed%6 == 1 && hasContent {
				note("markdown_note_only")
			}
			if seed%6 == 0 && !hasContent {
				note("no_markdown")
			}

			// Detail and back preserve an active list tag filter.
			if st.Tag != "" {
				detailReq := withPageAction(uiRequest(locale, version), "detail", st)
				detailReq.Values = map[string]string{"id": strconv.FormatInt(item.ID, 10)}
				res, err := a.action(t.Context(), detailReq)
				if err != nil || res.View == nil {
					t.Fatalf("seed %d detail action: %v", seed, err)
				}
				if err := wire.CheckView(res.View); err != nil {
					t.Fatalf("seed %d detail action CheckView: %v", seed, err)
				}
				dstState := decodeViewState(t, res.View)
				if dstState.Tag != st.Tag || dstState.Mode != "detail" {
					t.Fatalf("seed %d detail state = %+v", seed, dstState)
				}
				backReq := withPageAction(uiRequest(locale, version), "back", dstState)
				res, err = a.action(t.Context(), backReq)
				if err != nil || res.View == nil {
					t.Fatalf("seed %d back action: %v", seed, err)
				}
				if err := wire.CheckView(res.View); err != nil {
					t.Fatalf("seed %d back CheckView: %v", seed, err)
				}
				backState := decodeViewState(t, res.View)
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
		"segmented", "tag_buttons", "long_tag_buttons", "empty_component", "empty_text",
		"active_filter", "no_filter",
		"code_component", "code_style_text", "markdown_truncated", "markdown_full", "markdown_note_only",
		"no_markdown", "list_250", "zero_bookmarks", "detail_back_tag_preserved", "secret_tag_skipped",
	} {
		if seen[key] == 0 {
			t.Fatalf("view property coverage missing %q: %v", key, seen)
		}
	}
}
