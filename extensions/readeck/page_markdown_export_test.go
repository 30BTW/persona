package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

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
	item := bookmark{ID: "bm_1", Title: "Reading context", URL: "https://articles.example.com/context"}
	hs := []highlight{
		{ID: "h1", Text: "Keep the source context.", Note: "Keep this for the next review."},
		{ID: "h2", Text: "Second line one\nSecond line two"},
	}

	closed := detailView(req, pageState{Mode: "detail", ID: "bm_1", DraftID: "d1"}, item, "Article body", hs)
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := findComponent(closed, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "md"
	})
	if btn == nil || btn.Title != "Show Markdown highlights" {
		t.Fatalf("closed markdown button = %+v", btn)
	}
	if markdownSection(closed) != nil {
		t.Fatal("markdown export shown before toggling")
	}

	open := detailView(req, pageState{Mode: "detail", ID: "bm_1", DraftID: "d1", ShowMarkdown: true}, item, "Article body", hs)
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	btn = findComponent(open, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "md"
	})
	if btn == nil || btn.Title != "Hide Markdown highlights" {
		t.Fatalf("open markdown button = %+v", btn)
	}
	sec := markdownSection(open)
	if sec == nil || sec.Title != "Markdown highlights" {
		t.Fatalf("markdown section missing: %+v", open.Sections)
	}
	code := sec.Items[0]
	if code.Type != wire.ComponentCode || code.Language != "markdown" {
		t.Fatalf("markdown component = %+v", code)
	}
	for _, want := range []string{
		"# Reading context",
		"https://articles.example.com/context",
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
		t.Fatalf("markdown export included cached article text:\n%s", code.Text)
	}

	// No highlights means no toggle and no export even if the state asks for it.
	none := detailView(req, pageState{Mode: "detail", ID: "bm_1", DraftID: "d1", ShowMarkdown: true}, item, "Article body", nil)
	if findComponent(none, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "md" }) != nil || markdownSection(none) != nil {
		t.Fatalf("no-highlight detail exposed markdown export: %+v", none.Sections)
	}
}

func TestDetailMarkdownExportActionTogglesThroughApp(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	f.highlights["bm_1"] = []highlight{{ID: "h1", Text: "Keep the source context.", Note: "Review later."}}
	a := f.app()
	r := uiRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{Mode: "detail", ID: "bm_1", DraftID: "draft-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if markdownSection(v) != nil {
		t.Fatal("markdown export open before action")
	}
	btn := findComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "md" })
	if btn == nil || btn.Title != "Show Markdown highlights" {
		t.Fatalf("detail toggle missing: %+v", v.Sections)
	}
	st := decodeActionState(t, v)
	if st.ShowMarkdown {
		t.Fatalf("initial detail state = %+v", st)
	}

	act := withAction(r, "md", st)
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("md action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if markdownSection(res.View) == nil {
		t.Fatal("markdown export missing after toggle")
	}
	st = decodeActionState(t, res.View)
	if !st.ShowMarkdown || st.Mode != "detail" || st.ID != "bm_1" {
		t.Fatalf("state after open = %+v", st)
	}

	res, err = a.action(t.Context(), withAction(r, "md", st))
	if err != nil || res.View == nil {
		t.Fatalf("md close: %v", err)
	}
	if markdownSection(res.View) != nil {
		t.Fatal("markdown export still shown after collapse")
	}
	if decodeActionState(t, res.View).ShowMarkdown {
		t.Fatal("state still open after collapse")
	}

	// Entering detail again resets the toggle; toggling in list mode is refused.
	entered := withAction(r, "detail", pageState{View: "unread", ShowMarkdown: true})
	entered.Values = map[string]string{"id": "bm_1"}
	res, err = a.action(t.Context(), entered)
	if err != nil || decodeActionState(t, res.View).ShowMarkdown {
		t.Fatalf("detail did not reset markdown toggle: %+v %v", res, err)
	}
	if _, err := a.action(t.Context(), withAction(r, "md", pageState{View: "unread"})); err == nil {
		t.Fatal("md action accepted in list mode")
	}
	if _, err := a.action(t.Context(), withAction(r, "md", pageState{Mode: "detail", ID: "", DraftID: "d"})); err == nil {
		t.Fatal("md action accepted without a bookmark ID")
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
		{"javascript rejected", "javascript:alert(1)", false},
		{"empty rejected", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			md := buildMarkdownExport(bookmark{ID: "bm_1", Title: "Title", URL: tc.url}, []highlight{{Text: "Quote"}}, textsFor("en"))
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
		})
	}

	item := bookmark{ID: "bm_1", Title: "Ti\x00tle\u202e\u202c\x07\u200b\ufeff", URL: "https://articles.example.com/clean"}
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

	// Highlights whose cleaned content is empty do not count.
	empty := buildMarkdownExport(item, []highlight{{Text: "\u202e\x00 \n"}, {Text: ""}}, textsFor("en"))
	if empty.Total != 0 || empty.Truncated {
		t.Fatalf("empty highlights = %+v", empty)
	}

	// ZWJ and ZWNJ are part of legitimate emoji and Persian text and stay.
	joined := buildMarkdownExport(item, []highlight{{Text: "\U0001F468\u200d\U0001F469\u200d\U0001F467 family"}, {Text: "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"}}, textsFor("en"))
	for _, want := range []string{"> \U0001F468\u200d\U0001F469\u200d\U0001F467 family", "> \u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"} {
		if !strings.Contains(joined.Text, want) {
			t.Fatalf("export lost legitimate joiner text %q:\n%s", want, joined.Text)
		}
	}
}

func TestDetailMarkdownExportTruncatesAtWholeHighlightBoundary(t *testing.T) {
	req := uiRequest("en", 6)
	item := bookmark{ID: "bm_1", Title: "Reading context", URL: "https://articles.example.com/context"}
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
	next := highlightBlock(strings.TrimSpace(cleanMultilineText(hs[md.Shown].Text)), hs[md.Shown].Note)
	if len(md.Text)+2+len(next) <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+2+utf8.RuneCountInString(next) <= maxMarkdownRunes {
		t.Fatalf("next whole block (%d bytes) would still fit after %d bytes", len(next), len(md.Text))
	}

	v := detailView(req, pageState{Mode: "detail", ID: "bm_1", DraftID: "d1", ShowMarkdown: true}, item, "", hs)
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
	v = detailView(req, pageState{Mode: "detail", ID: "bm_1", DraftID: "d1", ShowMarkdown: true}, item, "", []highlight{{Text: strings.Repeat("x", 2500)}})
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice = findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "0 of 1") })
	if notice == nil {
		t.Fatalf("zero-shown notice missing: %+v", v.Sections)
	}

	// Multibyte highlights respect the byte cap as well as the rune cap.
	multibyte := buildMarkdownExport(item, []highlight{{Text: strings.Repeat("汉", 500)}, {Text: strings.Repeat("汉", 500)}}, textsFor("en"))
	if len(multibyte.Text) > maxMarkdownBytes || utf8.RuneCountInString(multibyte.Text) > maxMarkdownRunes || multibyte.Shown != 1 || multibyte.Total != 2 || !multibyte.Truncated {
		t.Fatalf("multibyte export = %d bytes, %d runes, shown %d/%d", len(multibyte.Text), utf8.RuneCountInString(multibyte.Text), multibyte.Shown, multibyte.Total)
	}

	// Long titles and URLs stay within the byte cap.
	longItem := bookmark{
		ID:    "bm_2",
		Title: strings.Repeat("字", 3000),
		URL:   "https://articles.example.com/" + strings.Repeat("a", 1200),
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
}

func TestDetailMarkdownExportUsesCodeOnlyOnUIVersion4Plus(t *testing.T) {
	item := bookmark{ID: "bm_1", Title: "Reading context", URL: "https://articles.example.com/context"}
	hs := []highlight{{Text: "Keep the source context.", Note: "Review."}}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiRequest(locale, version)
			v := detailView(r, pageState{Mode: "detail", ID: "bm_1", DraftID: "d1", ShowMarkdown: true}, item, "Article", hs)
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
	item := bookmark{ID: "bm_1", Title: "Reading context", URL: "https://articles.example.com/context"}
	var hs []highlight
	for i := range 100 {
		hs = append(hs, highlight{
			ID:   fmt.Sprintf("h%d", i),
			Text: strings.Repeat(fmt.Sprintf("highlight %d line\n", i), 10),
			Note: strings.Repeat("note ", 300),
		})
	}
	article := strings.Repeat("article line\n", 3000)
	for _, show := range []bool{false, true} {
		v := detailView(req, pageState{Mode: "detail", ID: "bm_1", DraftID: "d1", ShowMarkdown: show}, item, article, hs)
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
			if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") }) == nil {
				t.Fatal("truncation notice missing for huge highlights")
			}
		}
	}
}

func TestDetailUppercaseHTTPSLinkPassesCheckView(t *testing.T) {
	item := bookmark{ID: "bm_1", Title: "Upper", URL: "HTTPS://articles.example.com/upper"}
	v := detailView(uiRequest("en", 6), pageState{Mode: "detail", ID: "bm_1", DraftID: "d1"}, item, "", nil)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("uppercase https link rejected by CheckView: %v", err)
	}
	lnk := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentLink })
	if lnk == nil || lnk.URL != "https://articles.example.com/upper" {
		t.Fatalf("normalized link = %+v", lnk)
	}
}

func TestDetailControlOnlyHighlightsResetMarkdownState(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	f.highlights["bm_1"] = []highlight{{ID: "h1", Text: "\u202e\x00\u200b"}, {ID: "h2", Text: ""}}
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", ID: "bm_1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if st := decodeActionState(t, v); st.ShowMarkdown {
		t.Fatalf("control-only highlights kept ShowMarkdown set: %+v", st)
	}
	if findComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "md" }) != nil || markdownSection(v) != nil {
		t.Fatalf("control-only highlights exposed markdown export: %+v", v.Sections)
	}
}

func TestDetailViewUsesEmptyComponentOnlyFromUIVersion3(t *testing.T) {
	item := bookmark{ID: "bm_1", Title: "No highlights", URL: "https://articles.example.com/context"}
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		v := detailView(uiRequest("en", version), pageState{Mode: "detail", ID: "bm_1", DraftID: "d1"}, item, "", nil)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		empty := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if version >= minEmptyUIVersion {
			if empty == nil || empty.Title != "No highlights." {
				t.Fatalf("v%d: empty component missing: %+v", version, v.Sections)
			}
		} else {
			if empty != nil {
				t.Fatalf("v%d: empty component used below UI version %d", version, minEmptyUIVersion)
			}
			if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Text == "No highlights." }) == nil {
				t.Fatalf("v%d: degraded no-highlights text missing", version)
			}
		}
	}
}
