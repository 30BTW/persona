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
	labelsPropertySeeds = 20
	viewPropertySeeds   = 20
)

type propLabelStat struct {
	name      string
	count     int
	unread    int
	archived  int
	favorites int
}

func propAggregateLabels(items []bookmark) []propLabelStat {
	byKey := map[string]*propLabelStat{}
	for _, item := range items {
		seen := map[string]bool{}
		unread := item.ReadProgress == 0
		for _, raw := range item.Labels {
			name := cleanDisplayLabel(raw, testToken)
			if name == "" || !labelHasVisibleRune(name) {
				continue
			}
			key := foldJSONKey(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			st := byKey[key]
			if st == nil {
				st = &propLabelStat{name: name}
				byKey[key] = st
			} else if name < st.name {
				st.name = name
			}
			st.count++
			if unread {
				st.unread++
			}
			if item.IsArchived {
				st.archived++
			}
			if item.IsMarked {
				st.favorites++
			}
		}
	}
	out := make([]propLabelStat, 0, len(byKey))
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

func TestLabelsToolPropertyBoundedAndDeterministic(t *testing.T) {
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	labelPool := []string{"Reading", "reading", "later", "news", "work", "ideas", "科技", "読書", "ſtring", "string", "Kelvin", "\u212aelvin"}

	for seed := range labelsPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 7)))
		nBookmarks := rng.Intn(40)
		if seed%2 == 0 {
			nBookmarks = 60 + rng.Intn(61)
		}
		if nBookmarks == 0 {
			note("empty_library")
		}
		lib := make([]bookmark, nBookmarks)
		for i := range lib {
			item := bookmark{
				ID:         fmt.Sprintf("s%02d-bm-%03d", seed, i),
				Title:      fmt.Sprintf("Title %d", i),
				SiteName:   "Example",
				URL:        fmt.Sprintf("https://articles.example.com/s%02d/%d", seed, i),
				IsMarked:   rng.Intn(10) < 4,
				IsArchived: rng.Intn(10) < 3,
			}
			if rng.Intn(2) == 0 {
				item.ReadProgress = 0
			} else {
				item.ReadProgress = 1 + rng.Intn(100)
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
			switch {
			case i == 0:
				item.Labels = []string{"reading", "later"}
			case i%3 == 0:
				item.Labels = []string{"Reading", "news"}
			case i%5 == 0:
				item.Labels = []string{"\u202elater\x00", "科技"}
			case i%13 == 0:
				item.Labels = []string{"\u200d"}
			default:
				k := rng.Intn(4)
				for range k {
					item.Labels = append(item.Labels, labelPool[rng.Intn(len(labelPool))])
				}
			}
			lib[i] = item
		}
		dedup := seed%4 == 0 && len(lib) > 1
		if dedup {
			lib[1] = lib[0]
		}
		pages := map[string][]bookmark{}
		hasMore := map[string]bool{}
		for offset := 0; offset < len(lib); offset += 30 {
			end := min(offset+30, len(lib))
			pages[strconv.Itoa(offset)] = lib[offset:end]
			hasMore[strconv.Itoa(offset)] = end < len(lib)
		}
		if len(lib) == 0 {
			pages["0"] = []bookmark{}
		}

		view := []string{"unread", "favorites"}[rng.Intn(2)]
		pagesReq := 1 + rng.Intn(maxLabelScanPages)
		limit := 1 + rng.Intn(maxLabelLimit)
		if seed%4 == 0 {
			pagesReq = 1
		} else if seed%2 == 0 && pagesReq < 2 {
			pagesReq = 2
		}
		if seed%5 == 0 {
			limit = 1
		}
		var label string
		if seed%3 == 0 {
			note("summary")
		} else {
			note("label_mode")
			switch {
			case seed%6 == 1:
				label = "no-such-label"
			case seed%6 == 2:
				label = "READING"
				limit = 1
			case seed%5 == 1:
				label = " \u202ereading\x00 "
				note("sanitized_label")
			default:
				label = strings.ToUpper(labelPool[rng.Intn(len(labelPool))])
			}
		}
		args := map[string]any{"view": view, "pages": pagesReq, "limit": limit}
		if label != "" {
			args["label"] = label
		}
		raw, _ := json.Marshal(args)

		f := newLabelsServer(t, pages, hasMore)
		a := f.app()
		out1, err := a.callTool(t.Context(), "readeck_labels", raw)
		if err != nil {
			t.Fatalf("seed %d: %v (args %s)", seed, err, raw)
		}
		out2, err := a.callTool(t.Context(), "readeck_labels", raw)
		if err != nil {
			t.Fatalf("seed %d second call: %v", seed, err)
		}
		if out1 != out2 {
			t.Fatalf("seed %d: output not deterministic:\n%s\n---\n%s", seed, out1, out2)
		}
		if len(out1) > maxLabelOutputBytes || utf8.RuneCountInString(out1) > maxLabelOutputRunes {
			t.Fatalf("seed %d: output too long: %d bytes", seed, len(out1))
		}

		// Oracle scan over the same bounded pages.
		seenIDs := map[string]bool{}
		var scanned []bookmark
		pagesScanned := 0
		more := false
		rawItems := 0
		var offsets []int
		offset := 0
		for page := 0; page < pagesReq; page++ {
			offsets = append(offsets, offset)
			batch := pages[strconv.Itoa(offset)]
			pagesScanned++
			if len(batch) == 0 {
				more = false
				break
			}
			for _, item := range batch {
				rawItems++
				if !validBookmarkID(item.ID) || item.IsDeleted || seenIDs[item.ID] {
					continue
				}
				seenIDs[item.ID] = true
				scanned = append(scanned, item)
			}
			offset += len(batch)
			more = hasMore[strconv.Itoa(offset-len(batch))]
			if !more {
				break
			}
		}
		if rawItems > len(scanned) {
			note("dedup")
		}
		total, unread, archived, favorites := scanLabelCounts(scanned)
		header := fmt.Sprintf("Readeck labels | view: %s | pages scanned: %d | bookmarks scanned: %d | unread: %d | archived: %d | favorite: %d",
			view, pagesScanned, total, unread, archived, favorites)
		if label == "" {
			if !strings.Contains(out1, header) {
				t.Fatalf("seed %d: header missing %q:\n%s", seed, header, out1)
			}
		} else {
			cleaned, ok := normalizeLabelFilter(label)
			if !ok {
				t.Fatalf("seed %d: generated label invalid: %q", seed, label)
			}
			header = fmt.Sprintf("Readeck label %q | view: %s | pages scanned: %d | bookmarks scanned: %d | unread: %d | archived: %d | favorite: %d",
				clipText(cleaned, maxLabelRunes), view, pagesScanned, total, unread, archived, favorites)
			if !strings.Contains(out1, header) {
				t.Fatalf("seed %d: label header missing %q:\n%s", seed, header, out1)
			}
		}
		if !strings.Contains(out1, "more pages: "+yesNo(more)) {
			t.Fatalf("seed %d: has_more wrong (want %v):\n%s", seed, more, out1)
		}
		if pagesScanned > 1 {
			note("multi_page")
		}
		if more {
			note("has_more")
		} else {
			note("no_more")
		}

		reqs := f.recorded()
		if len(reqs) != 2*pagesScanned {
			t.Fatalf("seed %d: requests = %d want %d: %v", seed, len(reqs), 2*pagesScanned, reqs)
		}
		viewParam := "read_status=unread"
		if view == "favorites" {
			viewParam = "is_marked=true"
		}
		for i, req := range reqs {
			wantOffset := fmt.Sprintf("offset=%d", offsets[i%pagesScanned])
			if !strings.Contains(req, "/api/bookmarks?") || !strings.Contains(req, "limit=30") ||
				!strings.Contains(req, "sort=-created") || !strings.Contains(req, "is_archived=false") ||
				!strings.Contains(req, viewParam) || !strings.Contains(req, wantOffset) {
				t.Fatalf("seed %d: unexpected request %s", seed, req)
			}
		}

		if label == "" {
			labels := propAggregateLabels(scanned)
			shown := min(limit, len(labels))
			var gotLines []string
			for _, line := range strings.Split(out1, "\n") {
				if strings.HasPrefix(line, "- ") {
					gotLines = append(gotLines, line)
				}
			}
			if len(gotLines) != shown {
				t.Fatalf("seed %d: %d label lines want %d:\n%s", seed, len(gotLines), shown, out1)
			}
			for i, ls := range labels[:shown] {
				name := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(ls.name), testToken)), maxLabelDisplayRunes)
				want := fmt.Sprintf("- %s: %d bookmarks (unread: %d, archived: %d, favorite: %d)", name, ls.count, ls.unread, ls.archived, ls.favorites)
				if gotLines[i] != want {
					t.Fatalf("seed %d: label line %d = %q want %q:\n%s", seed, i, gotLines[i], want, out1)
				}
			}
			if len(labels) > shown {
				note("limit_trim")
				if !strings.Contains(out1, fmt.Sprintf("Showing top %d of %d labels", shown, len(labels))) {
					t.Fatalf("seed %d: limit disclosure missing:\n%s", seed, out1)
				}
			}
		} else {
			cleaned, _ := normalizeLabelFilter(label)
			var matched []bookmark
			for _, item := range scanned {
				if bookmarkHasLabelWithToken(item, cleaned, testToken) {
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
			var gotLines []string
			for _, line := range strings.Split(out1, "\n") {
				if strings.HasPrefix(line, "- Bookmark ") {
					gotLines = append(gotLines, line)
				}
			}
			if len(gotLines) != shown {
				t.Fatalf("seed %d: %d bookmark lines want %d:\n%s", seed, len(gotLines), shown, out1)
			}
			for i, item := range matched[:shown] {
				id := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(item.ID), testToken)), maxLabelIDRunes)
				title := clipText(strings.TrimSpace(redactSecrets(cleanInlineText(item.Title), testToken)), maxLabelTitleRunes)
				if title == "" {
					title = "(untitled)"
				}
				want := "- Bookmark " + id + ": " + title
				if gotLines[i] != want {
					t.Fatalf("seed %d: bookmark line %d = %q want %q", seed, i, gotLines[i], want)
				}
				url := safeArticleURL(item.URL)
				if url != "" && redactSecrets(url, testToken) != url {
					url = ""
				}
				if url == "" || len(url) > maxLabelURLLen {
					url = "none"
				}
				wantLine := fmt.Sprintf("  progress: %d%% | favorite: %v | url: %s",
					item.ReadProgress, item.IsMarked, url)
				if !strings.Contains(out1, wantLine) {
					t.Fatalf("seed %d: bookmark %s summary missing %q:\n%s", seed, item.ID, wantLine, out1)
				}
			}
			for _, item := range matched[shown:] {
				if strings.Contains(out1, "- Bookmark "+item.ID+": ") {
					t.Fatalf("seed %d: excluded bookmark %s leaked:\n%s", seed, item.ID, out1)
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
		"summary", "label_mode", "matched", "no_match", "multi_page", "has_more", "no_more",
		"limit_trim", "dedup", "sanitized_label",
	} {
		if seen[key] == 0 {
			t.Fatalf("property coverage missing %q: %v", key, seen)
		}
	}
}

// viewWithoutDraftState copies v and blanks any push state, which carries a
// fresh random save draft id on every render, so two renders compare equal.
func viewWithoutDraftState(v *wire.View) *wire.View {
	if v == nil {
		return nil
	}
	c := *v
	c.Sections = make([]wire.Section, len(v.Sections))
	for si := range v.Sections {
		c.Sections[si] = v.Sections[si]
		c.Sections[si].Items = make([]wire.Component, len(v.Sections[si].Items))
		for ii := range v.Sections[si].Items {
			item := v.Sections[si].Items[ii]
			if item.Action != nil && item.Action.Push != nil {
				action := *item.Action
				push := *action.Push
				push.State = ""
				action.Push = &push
				item.Action = &action
			}
			c.Sections[si].Items[ii] = item
		}
	}
	return &c
}

func TestViewsPropertyVersionedAndBounded(t *testing.T) {
	seen := map[string]int{}
	note := func(k string) { seen[k]++ }
	localesList := []string{"en", "zh-Hans", "ja"}
	labelPool := []string{"reading", "later", "news", "work"}

	for seed := range viewPropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*7919 + 13)))
		locale := localesList[seed%3]
		version := 1 + seed%6
		note(fmt.Sprintf("version-%d", version))
		note("locale-" + locale)

		var items []bookmark
		switch {
		case seed%10 == 5:
			// Empty library exercises empty states.
			note("zero_items")
		case seed%7 == 0:
			for i := range maxViewRecords {
				items = append(items, bookmark{
					ID:       fmt.Sprintf("s%02d-bm-%03d", seed, i),
					Title:    fmt.Sprintf("Long list %d", i),
					SiteName: "Example",
					URL:      fmt.Sprintf("https://articles.example.com/s%02d/%d", seed, i),
					Labels:   []string{"reading", "later"},
					IsMarked: i%2 == 0,
				})
			}
			note("list_250")
		default:
			n := 1 + rng.Intn(20)
			items = make([]bookmark, n)
			for i := range n {
				item := bookmark{
					ID:       fmt.Sprintf("s%02d-bm-%03d", seed, i),
					Title:    fmt.Sprintf("Title %d", i),
					SiteName: "Example",
					URL:      fmt.Sprintf("https://articles.example.com/s%02d/%d", seed, i),
					IsMarked: rng.Intn(2) == 0,
				}
				if i == 0 {
					item.Labels = []string{"reading", "later"}
				} else if i%2 == 0 {
					item.Labels = []string{labelPool[rng.Intn(len(labelPool))]}
				}
				if i%4 == 0 {
					item.URL = "http://articles.example.com/insecure"
				}
				if i%7 == 0 {
					item.URL = "https://user:pass@articles.example.com/private"
				}
				if rng.Intn(2) == 0 {
					item.ReadProgress = 0
				} else {
					item.ReadProgress = 50
				}
				items[i] = item
			}
		}

		f := newTaggedReadeck(t, items)
		a := f.app()
		r := uiRequest(locale, version)
		st := pageState{View: "unread"}
		if seed%2 == 0 && len(items) > 0 {
			st.Label = "reading"
			note("active_filter")
		} else if len(items) == 0 {
			note("zero_items")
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
		// The save button carries a fresh random draft id on every render, so
		// blank only that push state before comparing the whole view.
		if !reflect.DeepEqual(viewWithoutDraftState(v1), viewWithoutDraftState(v2)) {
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
		hasLabelButtons := findComponent(v1, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil &&
				(c.Action.ID == "label" || strings.HasPrefix(c.Action.ID, labelActionPrefix))
		}) != nil
		if version < minSegmentedUIVersion && hasSeg {
			t.Fatalf("seed %d v%d: segmented used below version %d", seed, version, minSegmentedUIVersion)
		}
		if version >= minSegmentedUIVersion && hasSeg {
			note("segmented")
		}
		if version < minSegmentedUIVersion && hasLabelButtons {
			note("label_buttons")
		}
		if version < minEmptyUIVersion && hasEmpty {
			t.Fatalf("seed %d v%d: empty component used below version %d", seed, version, minEmptyUIVersion)
		}
		if version >= minEmptyUIVersion && hasEmpty {
			note("empty_component")
		}

		// Detail view: deterministic direct render with fixed draft id.
		if len(items) > 0 {
			item := items[0]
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
				hs = append(hs, highlight{ID: fmt.Sprintf("h%d", i), Text: content, Note: "Keep this note."})
			}
			article := "Article body"
			if seed%3 == 0 {
				article = strings.Repeat("article line\n", 2000)
			}
			showMD := seed%2 == 1
			dst := pageState{Mode: "detail", ID: item.ID, DraftID: "draft-1", ShowMarkdown: showMD, Label: st.Label}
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
		"segmented", "label_buttons", "empty_component", "empty_text", "active_filter", "no_filter",
		"code_component", "code_style_text", "markdown_truncated", "markdown_full",
	} {
		if seen[key] == 0 {
			t.Fatalf("view property coverage missing %q: %v", key, seen)
		}
	}
}
