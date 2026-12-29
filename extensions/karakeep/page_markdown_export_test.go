package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownSection(v *wire.View) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == textsFor("en").markdownTitle || v.Sections[i].Title == textsFor("ja").markdownTitle || v.Sections[i].Title == textsFor("zh-Hans").markdownTitle {
			return &v.Sections[i]
		}
	}
	return nil
}

func markdownExportText(v *wire.View) (string, *wire.Component) {
	sec := markdownSection(v)
	if sec == nil || len(sec.Items) == 0 {
		return "", nil
	}
	return sec.Items[0].Text, &sec.Items[0]
}

func TestDetailMarkdownExportToggleAndContent(t *testing.T) {
	req := uiRequest("en", 6)
	item := bookmark{
		ID:    "bm-1",
		Title: "Reading context",
		Note:  "Keep this personal note.",
		Content: bookmarkContent{
			Type: "link",
			URL:  "https://example.com/article",
			Text: "Article body",
		},
	}
	hs := []highlight{
		{ID: "h1", BookmarkID: "bm-1", Text: "Keep the source context.", Note: "Keep this for the next review."},
		{ID: "h2", BookmarkID: "bm-1", Text: "Second line one\nSecond line two"},
	}

	closed := detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1"}, item, hs)
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := findComponent(closed, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Show Markdown highlights and notes" {
		t.Fatalf("closed markdown button = %+v", btn)
	}
	if markdownSection(closed) != nil {
		t.Fatal("markdown export shown before toggling")
	}

	open := detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true}, item, hs)
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	btn = findComponent(open, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Hide Markdown highlights and notes" {
		t.Fatalf("open markdown button = %+v", btn)
	}
	sec := markdownSection(open)
	if sec == nil || sec.Title != "Markdown highlights and notes" {
		t.Fatalf("markdown section missing: %+v", open.Sections)
	}
	code := sec.Items[0]
	if code.Type != wire.ComponentCode || code.Language != "markdown" {
		t.Fatalf("markdown component = %+v", code)
	}
	for _, want := range []string{
		"# Reading context",
		"https://example.com/article",
		"Note: Keep this personal note.",
		"> Keep the source context.",
		"Note: Keep this for the next review.",
		"> Second line one",
		"> Second line two",
	} {
		if !strings.Contains(code.Text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, code.Text)
		}
	}
	if strings.Contains(code.Text, "Article body") {
		t.Fatalf("markdown export included bookmark text:\n%s", code.Text)
	}

	// No highlights and no note means no toggle and no export even if the state asks for it.
	none := detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true},
		bookmark{ID: "bm-1", Title: "Empty", Content: bookmarkContent{Type: "link", URL: "https://example.com/empty"}}, nil)
	if err := wire.CheckView(none); err != nil {
		t.Fatal(err)
	}
	if findComponent(none, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSection(none) != nil {
		t.Fatalf("no-content detail exposed markdown export: %+v", none.Sections)
	}

	// A personal note alone still offers the export without highlight blocks.
	noteOnly := detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true},
		bookmark{ID: "bm-1", Title: "Note only", Note: "Only a personal note", Content: bookmarkContent{Type: "link", URL: "https://example.com/note"}}, nil)
	if err := wire.CheckView(noteOnly); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(noteOnly)
	if comp == nil || !strings.Contains(text, "# Note only") || !strings.Contains(text, "Note: Only a personal note") {
		t.Fatalf("note-only export = %+v / %q", comp, text)
	}
	if strings.Contains(text, "> ") {
		t.Fatalf("note-only export has blockquote: %q", text)
	}
	if findComponent(noteOnly, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") }) != nil {
		t.Fatal("note-only export showed a highlight truncation notice")
	}

	// A highlight carrying only a note is still a visible highlight block.
	noteHighlight := detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true},
		bookmark{ID: "bm-1", Title: "Note highlight", Content: bookmarkContent{Type: "link", URL: "https://example.com/nh"}},
		[]highlight{{ID: "h1", BookmarkID: "bm-1", Note: "Only a highlight note"}})
	if err := wire.CheckView(noteHighlight); err != nil {
		t.Fatal(err)
	}
	text, comp = markdownExportText(noteHighlight)
	if comp == nil || !strings.Contains(text, "Note: Only a highlight note") {
		t.Fatalf("note-only highlight export = %+v / %q", comp, text)
	}

	// Foreign highlights are ignored for both the toggle and the export.
	foreign := detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true},
		bookmark{ID: "bm-1", Title: "Foreign", Content: bookmarkContent{Type: "link", URL: "https://example.com/f"}},
		[]highlight{{ID: "h1", BookmarkID: "other", Text: "Foreign quote"}})
	if findComponent(foreign, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSection(foreign) != nil {
		t.Fatalf("foreign highlight exposed markdown export: %+v", foreign.Sections)
	}
}

func TestDetailMarkdownExportActionTogglesThroughApp(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: sampleTaggedBookmarks()},
	})
	f.setHighlights("bm-1", []highlight{{ID: "h1", BookmarkID: "bm-1", Text: "Keep the source context.", Note: "Review later."}})
	a := f.app()
	r := uiRequest("en", 6)
	detail := withAction(r, "detail", pageState{})
	detail.Values = map[string]string{"id": "bm-1"}
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if markdownSection(res.View) != nil {
		t.Fatal("markdown export open before action")
	}
	btn := findComponent(res.View, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
	if btn == nil || btn.Title != "Show Markdown highlights and notes" {
		t.Fatalf("detail toggle missing: %+v", res.View.Sections)
	}
	st := decodeActionState(t, res.View)
	if st.ShowMarkdown || st.Mode != "detail" || st.BookmarkID != "bm-1" {
		t.Fatalf("initial detail state = %+v", st)
	}

	act := withAction(uiRequest("en", 6), "markdown", st)
	res, err = a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("markdown action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if markdownSection(res.View) == nil {
		t.Fatal("markdown export missing after toggle")
	}
	st = decodeActionState(t, res.View)
	if !st.ShowMarkdown || st.Mode != "detail" || st.BookmarkID != "bm-1" {
		t.Fatalf("state after open = %+v", st)
	}

	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", st))
	if err != nil || res.View == nil {
		t.Fatalf("markdown close: %v", err)
	}
	if markdownSection(res.View) != nil {
		t.Fatal("markdown export still shown after collapse")
	}
	if decodeActionState(t, res.View).ShowMarkdown {
		t.Fatal("state still open after collapse")
	}

	// The detail state keeps an active list tag filter while toggling Markdown.
	withTag := pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "draft-1", Tag: "reading"}
	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", withTag))
	if err != nil || res.View == nil {
		t.Fatalf("tagged markdown toggle: %v", err)
	}
	if st := decodeActionState(t, res.View); !st.ShowMarkdown || st.Tag != "reading" {
		t.Fatalf("tagged markdown state = %+v", st)
	}

	// Entering detail again resets the toggle; toggling in list mode is refused.
	entered := withAction(uiRequest("en", 6), "detail", pageState{Mode: "list", ShowMarkdown: true})
	entered.Values = map[string]string{"id": "bm-1"}
	res, err = a.action(t.Context(), entered)
	if err != nil || decodeActionState(t, res.View).ShowMarkdown {
		t.Fatalf("detail did not reset markdown toggle: %+v %v", res, err)
	}
	if _, err := a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", pageState{Mode: "list"})); err == nil {
		t.Fatal("markdown action accepted in list mode")
	}
	if _, err := a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", pageState{Mode: "detail"})); err == nil {
		t.Fatal("markdown action accepted without a bookmark")
	}
}

func TestDetailMarkdownExportOmitsUnsafeURLAndCleansControls(t *testing.T) {
	for _, tc := range []struct {
		name    string
		url     string
		wantURL bool
	}{
		{"safe https", "https://articles.example.com/a?b=1", true},
		{"uppercase scheme normalized", "HTTPS://articles.example.com/a?b=1", true},
		{"http rejected", "http://articles.example.com/a", false},
		{"userinfo rejected", "https://user:pass@articles.example.com/a", false},
		{"space rejected", "https://articles.example.com/a b", false},
		{"bidi rejected", "https://articles.example.com/\u202ea", false},
		{"zero width rejected", "https://articles.example.com/\u200ba", false},
		{"joiner rejected", "https://articles.example.com/\u200da", false},
		{"bom rejected", "https://articles.example.com/\ufeffa", false},
		{"bad port rejected", "https://articles.example.com:99999/a", false},
		{"dot host rejected", "https://./a", false},
		{"double dot host rejected", "https://../a", false},
		{"javascript rejected", "javascript:alert(1)", false},
		{"empty rejected", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			md := buildMarkdownExport(bookmark{ID: "bm-1", Title: "Title", Content: bookmarkContent{Type: "link", URL: tc.url}}, []highlight{{Text: "Quote"}}, textsFor("en"))
			got := strings.Contains(md.Text, tc.url) && tc.url != ""
			if tc.name == "uppercase scheme normalized" {
				got = strings.Contains(md.Text, "https://articles.example.com/a?b=1")
			}
			if got != tc.wantURL {
				t.Fatalf("url %q present=%v want %v:\n%s", tc.url, got, tc.wantURL, md.Text)
			}
			if tc.wantURL && !strings.Contains(md.Text, "https://articles.example.com/a?b=1") {
				t.Fatalf("safe URL missing:\n%s", md.Text)
			}
			if tc.name == "uppercase scheme normalized" && strings.Contains(md.Text, "HTTPS://") {
				t.Fatalf("uppercase scheme kept:\n%s", md.Text)
			}
			if !tc.wantURL && strings.Contains(md.Text, "https://") {
				t.Fatalf("rejected URL %q still emitted a link:\n%s", tc.url, md.Text)
			}
		})
	}

	item := bookmark{ID: "bm-1", Title: "Ti\x00tle\u202e\u202c\x07\u200b\ufeff", Content: bookmarkContent{Type: "link", URL: "https://articles.example.com/clean"}}
	hs := []highlight{{
		ID:   "h1",
		Text: "line\u202e one\x07\n\nline two\u200e\u200b\ufeff",
		Note: "note\u202e text\x01\ufeff",
	}}
	md := buildMarkdownExport(item, hs, textsFor("en"))
	for _, bad := range []string{"\x00", "\u202e", "\u202c", "\u200e", "\u200b", "\ufeff", "\x07", "\x01"} {
		if strings.Contains(md.Text, bad) {
			t.Fatalf("export kept control %q:\n%s", bad, md.Text)
		}
	}
	for _, want := range []string{"# Title", "> line one", "> line two", "Note: note text"} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("export missing %q:\n%s", want, md.Text)
		}
	}

	// Highlights whose cleaned content and note are empty do not count.
	empty := buildMarkdownExport(item, []highlight{{Text: "\u202e\x00 \n"}, {Text: ""}}, textsFor("en"))
	if empty.Total != 0 || empty.Truncated || empty.HasContent {
		t.Fatalf("empty highlights = %+v", empty)
	}

	// ZWJ and ZWNJ are part of legitimate emoji and Persian text and stay.
	joined := buildMarkdownExport(item, []highlight{
		{Text: "\U0001F468\u200d\U0001F469\u200d\U0001F467 family"},
		{Text: "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"},
	}, textsFor("en"))
	for _, want := range []string{"> \U0001F468\u200d\U0001F469\u200d\U0001F467 family", "> \u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"} {
		if !strings.Contains(joined.Text, want) {
			t.Fatalf("export lost legitimate joiner text %q:\n%s", want, joined.Text)
		}
	}
}

func TestDetailMarkdownExportTruncatesAtWholeHighlightBoundary(t *testing.T) {
	req := uiRequest("en", 6)
	item := bookmark{ID: "bm-1", Title: "Reading context", Content: bookmarkContent{Type: "link", URL: "https://example.com/context"}}
	var hs []highlight
	for i := range 40 {
		hs = append(hs, highlight{
			ID:   fmt.Sprintf("h%02d", i),
			Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("a", 60)),
			Note: fmt.Sprintf("N%02d", i),
		})
	}
	md := buildMarkdownExport(item, hs, textsFor("en"))
	if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
		t.Fatalf("export exceeds limit: %d bytes, %d runes", len(md.Text), utf8.RuneCountInString(md.Text))
	}
	if !md.Truncated || md.Shown == 0 || md.Shown >= md.Total || md.Total != len(hs) {
		t.Fatalf("truncation summary = shown %d total %d truncated %v", md.Shown, md.Total, md.Truncated)
	}
	for i := range hs {
		marker := fmt.Sprintf("H%02d ", i)
		if i < md.Shown {
			if !strings.Contains(md.Text, "> "+marker) {
				t.Fatalf("included highlight %d missing:\n%s", i, md.Text)
			}
		} else if strings.Contains(md.Text, marker) {
			t.Fatalf("excluded highlight %d leaked into export:\n%s", i, md.Text)
		}
	}
	// The first excluded highlight does not fit as a whole block.
	next := highlightBlock(strings.TrimSpace(cleanMultilineText(hs[md.Shown].Text)), strings.TrimSpace(cleanInlineText(hs[md.Shown].Note)))
	if len(md.Text)+2+len(next) <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+2+utf8.RuneCountInString(next) <= maxMarkdownRunes {
		t.Fatalf("next whole block (%d bytes) would still fit after %d bytes", len(next), len(md.Text))
	}

	v := detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true}, item, hs)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
	})
	if notice == nil || notice.Text != fmt.Sprintf(textsFor("en").markdownTruncated, md.Shown, md.Total) {
		t.Fatalf("truncation notice = %+v", notice)
	}

	// One oversized highlight cannot fit whole, so the export keeps zero.
	huge := buildMarkdownExport(item, []highlight{{Text: strings.Repeat("x", 2500)}}, textsFor("en"))
	if huge.Shown != 0 || huge.Total != 1 || !huge.Truncated || len(huge.Text) > maxMarkdownBytes {
		t.Fatalf("oversized single highlight = %+v", huge)
	}
	if strings.Contains(huge.Text, "xxx") {
		t.Fatalf("partial oversized highlight exported:\n%s", huge.Text)
	}
	v = detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true}, item, []highlight{{Text: strings.Repeat("x", 2500)}})
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice = findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "0 of 1") })
	if notice == nil {
		t.Fatalf("zero-shown notice missing: %+v", v.Sections)
	}

	// Long titles and URLs stay within the byte cap.
	longItem := bookmark{
		ID:    "bm-2",
		Title: strings.Repeat("字", 3000),
		Content: bookmarkContent{
			Type: "link",
			URL:  "https://example.com/" + strings.Repeat("a", 1200),
		},
	}
	long := buildMarkdownExport(longItem, []highlight{{Text: "short"}}, textsFor("en"))
	if len(long.Text) > maxMarkdownBytes || utf8.RuneCountInString(long.Text) > maxMarkdownRunes {
		t.Fatalf("long title export = %d bytes", len(long.Text))
	}
	if strings.Contains(long.Text, strings.Repeat("a", 1200)) {
		t.Fatal("overlong URL was included")
	}
	if !strings.Contains(long.Text, "> short") || long.Shown != 1 {
		t.Fatalf("short highlight lost with long title: %+v", long)
	}

	// Multi-byte highlights hit the byte cap before the rune cap and still stop
	// at a whole-highlight boundary.
	var cjkHighlights []highlight
	for i := range 40 {
		cjkHighlights = append(cjkHighlights, highlight{
			ID:   fmt.Sprintf("cjk%02d", i),
			Text: fmt.Sprintf("多%02d %s", i, strings.Repeat("字", 300)),
			Note: strings.Repeat("注", 50),
		})
	}
	cjkMD := buildMarkdownExport(item, cjkHighlights, textsFor("en"))
	if len(cjkMD.Text) > maxMarkdownBytes || utf8.RuneCountInString(cjkMD.Text) > maxMarkdownRunes {
		t.Fatalf("cjk export exceeds byte limit: %d bytes, %d runes", len(cjkMD.Text), utf8.RuneCountInString(cjkMD.Text))
	}
	if !cjkMD.Truncated || cjkMD.Shown == 0 || cjkMD.Shown >= cjkMD.Total || cjkMD.Total != len(cjkHighlights) {
		t.Fatalf("cjk truncation summary = shown %d total %d truncated %v", cjkMD.Shown, cjkMD.Total, cjkMD.Truncated)
	}
	for i := range cjkHighlights {
		marker := fmt.Sprintf("> 多%02d ", i)
		if i < cjkMD.Shown {
			if !strings.Contains(cjkMD.Text, marker) {
				t.Fatalf("cjk highlight %d missing:\n%s", i, cjkMD.Text)
			}
		} else if strings.Contains(cjkMD.Text, marker) {
			t.Fatalf("cjk highlight %d leaked into export:\n%s", i, cjkMD.Text)
		}
	}
	nextCJK := highlightBlock(strings.TrimSpace(cleanMultilineText(cjkHighlights[cjkMD.Shown].Text)), strings.TrimSpace(cleanInlineText(cjkHighlights[cjkMD.Shown].Note)))
	if len(cjkMD.Text)+2+len(nextCJK) <= maxMarkdownBytes {
		t.Fatalf("next cjk whole block (%d bytes) would still fit after %d bytes", len(nextCJK), len(cjkMD.Text))
	}

	// A huge personal note is clipped so the header stays within both caps and
	// a short highlight still fits.
	noteItem := bookmark{
		ID:    "bm-3",
		Title: strings.Repeat("字", 3000),
		Note:  strings.Repeat("注", 3000),
		Content: bookmarkContent{
			Type: "link",
			URL:  "https://example.com/" + strings.Repeat("a", 980),
		},
	}
	noted := buildMarkdownExport(noteItem, []highlight{{Text: "short"}}, textsFor("en"))
	if len(noted.Text) > maxMarkdownBytes || utf8.RuneCountInString(noted.Text) > maxMarkdownRunes {
		t.Fatalf("huge note export = %d bytes %d runes", len(noted.Text), utf8.RuneCountInString(noted.Text))
	}
	if !strings.Contains(noted.Text, "…") {
		t.Fatalf("clipped note lacks an ellipsis:\n%s", noted.Text)
	}
	if !strings.Contains(noted.Text, "> short") || noted.Shown != 1 {
		t.Fatalf("short highlight lost with huge note: %+v", noted)
	}
}

func TestDetailMarkdownExportUsesCodeOnlyOnUIVersion4Plus(t *testing.T) {
	item := bookmark{ID: "bm-1", Title: "Reading context", Content: bookmarkContent{Type: "link", URL: "https://example.com/context"}}
	hs := []highlight{{Text: "Keep the source context.", Note: "Review."}}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiRequest(locale, version)
			v := detailView(r, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true}, item, hs)
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if n := viewComponentCount(v); n > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, n)
			}
			code := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode })
			if version >= minCodeUIVersion {
				if code == nil || code.Language != "markdown" {
					t.Fatalf("%s v%d: markdown code component missing: %+v", locale, version, v.Sections)
				}
				if styled != nil {
					t.Fatalf("%s v%d: code-styled text used on modern UI", locale, version)
				}
			} else {
				if code != nil {
					t.Fatalf("%s v%d: code component used below UI version %d", locale, version, minCodeUIVersion)
				}
				if styled == nil || !strings.Contains(styled.Text, "> Keep the source context.") {
					t.Fatalf("%s v%d: code-styled text missing: %+v", locale, version, v.Sections)
				}
			}
			if version < minEmptyUIVersion {
				if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
					t.Fatalf("%s v%d: empty component used below UI version %d", locale, version, minEmptyUIVersion)
				}
			}
		}
	}
}

func TestDetailMarkdownExportStaysWithinViewBudget(t *testing.T) {
	req := uiRequest("en", 6)
	item := bookmark{
		ID:    "bm-1",
		Title: "Reading context",
		Note:  strings.Repeat("note ", 600),
		Content: bookmarkContent{
			Type: "link",
			URL:  "https://example.com/context",
			Text: strings.Repeat("bookmark text line\n", 3000),
		},
	}
	var hs []highlight
	for i := range 100 {
		hs = append(hs, highlight{
			ID:   fmt.Sprintf("h%d", i),
			Text: strings.Repeat(fmt.Sprintf("highlight %d line\n", i), 10),
			Note: strings.Repeat("note ", 300),
		})
	}
	for _, show := range []bool{false, true} {
		v := detailView(req, pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: show}, item, hs)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("show=%v: %v", show, err)
		}
		if n := viewComponentCount(v); n > 300 {
			t.Fatalf("show=%v: %d components", show, n)
		}
		if show {
			text, _ := markdownExportText(v)
			if text == "" || len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes {
				t.Fatalf("markdown export length = %d bytes", len(text))
			}
			if findComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
			}) == nil {
				t.Fatal("truncation notice missing for huge highlights")
			}
		}
	}
}

func TestDetailUppercaseHTTPSLinkPassesCheckView(t *testing.T) {
	item := bookmark{ID: "bm-1", Title: "Upper", Content: bookmarkContent{Type: "link", URL: "HTTPS://example.com/upper"}}
	v := detailView(uiRequest("en", 6), pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1"}, item, nil)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("uppercase https link rejected by CheckView: %v", err)
	}
	lnk := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentLink })
	if lnk == nil || lnk.URL != "https://example.com/upper" {
		t.Fatalf("normalized link = %+v", lnk)
	}
	open := detailView(uiRequest("en", 6), pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", ShowMarkdown: true},
		bookmark{ID: "bm-1", Title: "Upper", Note: "Keep", Content: bookmarkContent{Type: "link", URL: "HTTPS://example.com/upper"}},
		[]highlight{{Text: "Quote"}})
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	text, _ := markdownExportText(open)
	if !strings.Contains(text, "https://example.com/upper") || strings.Contains(text, "HTTPS://") {
		t.Fatalf("markdown export URL = %q", text)
	}
}

func TestDetailControlOnlyHighlightsResetMarkdownState(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: sampleTaggedBookmarks()},
	})
	f.setHighlights("bm-1", []highlight{
		{ID: "h1", BookmarkID: "bm-1", Text: "\u202e\x00\u200b"},
		{ID: "h2", BookmarkID: "bm-1", Text: "", Note: "\u202e\x00\ufeff"},
	})
	a := f.app()
	// Clear the bookmark's own note so only invisible highlight content remains.
	f.mu.Lock()
	bm := f.bookmarks["bm-1"]
	bm.Note = "\u202e\u200b\x00"
	f.bookmarks["bm-1"] = bm
	f.mu.Unlock()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if st := decodeActionState(t, v); st.ShowMarkdown {
		t.Fatalf("invisible highlights kept ShowMarkdown set: %+v", st)
	}
	if findComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSection(v) != nil {
		t.Fatalf("invisible highlights exposed markdown export: %+v", v.Sections)
	}
}

func TestDetailMarkdownExportRedactsSecretsAndKeepsLines(t *testing.T) {
	secret := bookmark{
		ID:    "bm-secret",
		Title: "",
		Note:  "Line one " + testKey + "\nLine two\nAuthorization: Bearer topsecret",
		Content: bookmarkContent{
			Type: "link",
			URL:  "https://user:pass@example.com/private",
			Text: "Body",
		},
	}
	hs := []highlight{{
		ID:         "h1",
		BookmarkID: "bm-secret",
		Text:       "Quote " + testKey + "\nSecond quote line https://user:other@example.com/x",
		Note:       "Highlight note Authorization: Basic dXNlcjpwYXNz",
	}}
	f := newTaggedKarakeep(t, map[string]bookmarkPage{"": {Bookmarks: []bookmark{secret}}})
	f.setHighlights("bm-secret", hs)
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", BookmarkID: "bm-secret", DraftID: "d1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(v)
	if comp == nil {
		t.Fatal("markdown export missing")
	}
	for _, leak := range []string{testKey, "user:pass", "user:other", "topsecret", "dXNlcjpwYXNz"} {
		if strings.Contains(text, leak) {
			t.Fatalf("markdown export leaks %q:\n%s", leak, text)
		}
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), leak) {
			t.Fatalf("detail view leaks %q: %s", leak, raw)
		}
	}
	for _, want := range []string{
		"# https://[REDACTED]@example.com/private",
		"Note: Line one [REDACTED]\nLine two\nAuthorization: [REDACTED]",
		"> Quote [REDACTED]",
		"> Second quote line https://[REDACTED]@example.com/x",
		"Note: Highlight note Authorization: [REDACTED]",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("redacted markdown export missing %q:\n%s", want, text)
		}
	}
}

func TestListTagDisplayRedactsSecrets(t *testing.T) {
	secretTag := "Bearer " + testKey
	shortSecret := testKey
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: []bookmark{
			pageTestBookmark("bm-1", []string{"reading", secretTag, shortSecret}, false, false),
			pageTestBookmark("bm-2", []string{"reading", secretTag, shortSecret}, false, false),
		}},
	})
	a := f.app()
	for _, version := range []int{1, 2, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{Mode: "list"})
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		// Secret tags are skipped from quick filters; only the safe tag remains.
		if findComponent(v, func(c wire.Component) bool {
			return strings.Contains(c.Title, "Bearer") || strings.Contains(c.Text, "Bearer")
		}) != nil {
			t.Fatalf("v%d secret tag rendered in quick filter: %+v", version, v.Sections)
		}
		if version == 1 {
			if findComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Title == "reading" && c.Action != nil && c.Action.ID == tagActionPrefix+"reading"
			}) == nil {
				t.Fatalf("v1 safe tag button missing: %+v", v.Sections)
			}
		} else {
			seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if seg == nil || len(seg.Choices) != 2 || seg.Choices[1].Title != "reading" || seg.Choices[1].Value != "reading" {
				t.Fatalf("v%d segmented choices = %+v", version, seg)
			}
		}
		for _, s := range v.Sections {
			for _, item := range s.Items {
				for _, field := range []string{item.Title, item.Text, item.Subtitle, item.Detail} {
					if strings.Contains(field, testKey) {
						t.Fatalf("v%d display leaks secret: %q", version, field)
					}
				}
				for _, ch := range item.Choices {
					if strings.Contains(ch.Title, testKey) || strings.Contains(ch.Value, testKey) {
						t.Fatalf("v%d choice leaks secret: %+v", version, ch)
					}
				}
			}
		}
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), testKey) {
			t.Fatalf("v%d list view leaks secret: %s", version, raw)
		}

		// An active tag carrying a secret shows redacted copy, omits the raw
		// value from state and offers no secret choice value.
		for _, activeTag := range []string{secretTag, shortSecret} {
			av, err := a.page(t.Context(), r, pageState{Mode: "list", Tag: activeTag})
			if err != nil {
				t.Fatalf("v%d active %q: %v", version, activeTag, err)
			}
			if err := wire.CheckView(av); err != nil {
				t.Fatalf("v%d active %q: %v", version, activeTag, err)
			}
			if got := len(rowKeys(av.Sections[0])); got != 2 {
				t.Fatalf("v%d active %q rows = %d, want 2", version, activeTag, got)
			}
			active := findComponent(av, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, "[REDACTED]") && strings.Contains(c.Text, "on this page")
			})
			if active == nil || strings.Contains(active.Text, testKey) {
				t.Fatalf("v%d active %q tag text not redacted: %+v", version, activeTag, av.Sections)
			}
			if findComponent(av, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
				t.Fatalf("v%d active %q used segmented with a secret tag: %+v", version, activeTag, av.Sections)
			}
			raw, err := json.Marshal(av)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), testKey) {
				t.Fatalf("v%d active %q view leaks secret: %s", version, activeTag, raw)
			}
			st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: av.State}})
			if err != nil {
				t.Fatalf("v%d active %q state: %v", version, activeTag, err)
			}
			if st.Tag != "" {
				t.Fatalf("v%d active %q wrote raw tag into state: %+v", version, activeTag, st)
			}
			// The dedicated clear action still clears the secret filter.
			res, err := a.action(t.Context(), withAction(uiRequest("en", version), "clear-tag", pageState{Mode: "list", Tag: activeTag}))
			if err != nil || res.View == nil {
				t.Fatalf("v%d clear secret tag: %v", version, err)
			}
			if err := wire.CheckView(res.View); err != nil {
				t.Fatal(err)
			}
			if got := len(rowKeys(res.View.Sections[0])); got != 2 {
				t.Fatalf("v%d clear secret tag rows = %d, want 2", version, got)
			}
			raw, err = json.Marshal(res.View)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), testKey) {
				t.Fatalf("v%d clear secret tag view leaks secret: %s", version, raw)
			}
		}
	}
}

func TestDetailAndMarkdownRedactSplitSecrets(t *testing.T) {
	splitToken := "synthetic-\u200bkarakeep-key"
	ctrlToken := "synthetic-\x07karakeep-key"
	bidiToken := "synthetic-\u202ekarakeep-key"
	item := bookmark{
		ID:    "bm-split",
		Title: "",
		Note:  "Line one " + splitToken + "\nLine two https://user:\u200bpass@example.com/private\nLine three " + ctrlToken,
		Content: bookmarkContent{
			Type: "link",
			URL:  "https://user:\u200bpass@example.com/private",
			Text: "Body one " + splitToken + "\nBody two " + bidiToken + " https://user\x07:pass@example.com/body",
		},
	}
	hs := []highlight{{
		ID:         "h1",
		BookmarkID: "bm-split",
		Text:       "Quote " + bidiToken + "\nSecond " + splitToken + " https://user\x07:pass@example.com/x",
		Note:       "Highlight note " + ctrlToken + " https://user:\u200bpass@example.com/y",
	}}
	f := newTaggedKarakeep(t, map[string]bookmarkPage{"": {Bookmarks: []bookmark{item}}})
	f.setHighlights("bm-split", hs)
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", BookmarkID: "bm-split", DraftID: "d1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	viewText := string(raw)
	for _, leak := range []string{testKey, "karakeep-key", "user:pass", "pass@example.com", "\u200b"} {
		if strings.Contains(viewText, leak) {
			t.Fatalf("detail view leaks %q: %s", leak, viewText)
		}
	}
	for _, want := range []string{
		"https://[REDACTED]@example.com/private",
		"Line one [REDACTED]",
		"Line three [REDACTED]",
		"Body one [REDACTED]",
		"Quote [REDACTED]",
		"Highlight note [REDACTED] https://[REDACTED]@example.com/y",
	} {
		if !strings.Contains(viewText, want) {
			t.Fatalf("detail view missing redacted %q: %s", want, viewText)
		}
	}
	text, comp := markdownExportText(v)
	if comp == nil {
		t.Fatal("markdown export missing")
	}
	for _, leak := range []string{testKey, "karakeep-key", "user:pass", "pass@example.com", "\u200b"} {
		if strings.Contains(text, leak) {
			t.Fatalf("markdown export leaks %q:\n%s", leak, text)
		}
	}
	for _, want := range []string{
		"# https://[REDACTED]@example.com/private",
		"Note: Line one [REDACTED]\nLine two https://[REDACTED]@example.com/private\nLine three [REDACTED]",
		"> Quote [REDACTED]",
		"> Second [REDACTED] https://[REDACTED]@example.com/x",
		"Note: Highlight note [REDACTED] https://[REDACTED]@example.com/y",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("markdown export missing redacted %q:\n%s", want, text)
		}
	}
}
