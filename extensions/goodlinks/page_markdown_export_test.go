package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

func strPtr(s string) *string { return &s }

func TestDetailMarkdownExportToggleAndContent(t *testing.T) {
	req := uiRequest("en", 6)
	item := link{ID: "link-1", Title: "Reading context", URL: "https://articles.example.com/context"}
	hs := []highlight{
		{ID: "h1", Content: "Keep the source context.", Note: strPtr("Keep this for the next review.")},
		{ID: "h2", Content: "Second line one\nSecond line two"},
	}

	closed := detailView(req, pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1"}, item, "Article body", hs)
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := findComponent(closed, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Show Markdown highlights" {
		t.Fatalf("closed markdown button = %+v", btn)
	}
	if markdownSection(closed) != nil {
		t.Fatal("markdown export shown before toggling")
	}

	open := detailView(req, pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1", ShowMarkdown: true}, item, "Article body", hs)
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	btn = findComponent(open, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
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
	none := detailView(req, pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1", ShowMarkdown: true}, item, "Article body", nil)
	if findComponent(none, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSection(none) != nil {
		t.Fatalf("no-highlight detail exposed markdown export: %+v", none.Sections)
	}
}

func TestDetailMarkdownExportActionTogglesThroughApp(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	f.highlights["link-1"] = []highlight{{ID: "h1", Content: "Keep the source context.", Note: strPtr("Review later.")}}
	a := f.app()
	r := uiRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if markdownSection(v) != nil {
		t.Fatal("markdown export open before action")
	}
	btn := findComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
	if btn == nil || btn.Title != "Show Markdown highlights" {
		t.Fatalf("detail toggle missing: %+v", v.Sections)
	}
	st := decodeActionState(t, v)
	if st.ShowMarkdown {
		t.Fatalf("initial detail state = %+v", st)
	}

	act := withAction(r, "markdown", st)
	res, err := a.action(t.Context(), act)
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
	if !st.ShowMarkdown || st.Mode != "detail" || st.LinkID != "link-1" {
		t.Fatalf("state after open = %+v", st)
	}

	res, err = a.action(t.Context(), withAction(r, "markdown", st))
	if err != nil || res.View == nil {
		t.Fatalf("markdown close: %v", err)
	}
	if markdownSection(res.View) != nil {
		t.Fatal("markdown export still shown after collapse")
	}
	if decodeActionState(t, res.View).ShowMarkdown {
		t.Fatal("state still open after collapse")
	}

	// Entering detail again resets the toggle; toggling in list mode is refused.
	entered := withAction(r, "detail", pageState{View: "unread", ShowMarkdown: true})
	entered.Values = map[string]string{"id": "link-1"}
	res, err = a.action(t.Context(), entered)
	if err != nil || decodeActionState(t, res.View).ShowMarkdown {
		t.Fatalf("detail did not reset markdown toggle: %+v %v", res, err)
	}
	if _, err := a.action(t.Context(), withAction(r, "markdown", pageState{View: "unread"})); err == nil {
		t.Fatal("markdown action accepted in list mode")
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
			md := buildMarkdownExport(link{ID: "link-1", Title: "Title", URL: tc.url}, []highlight{{Content: "Quote"}}, textsFor("en"))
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

	item := link{ID: "link-1", Title: "Ti\x00tle\u202e\u202c\x07\u200b\ufeff", URL: "https://articles.example.com/clean"}
	hs := []highlight{{
		ID:      "h1",
		Content: "line\u202e one\x07\n\nline two\u200e\u200b\ufeff",
		Note:    strPtr("note\u202e text\x01\ufeff"),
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
	empty := buildMarkdownExport(item, []highlight{{Content: "\u202e\x00 \n"}, {Content: ""}}, textsFor("en"))
	if empty.Total != 0 || empty.Truncated {
		t.Fatalf("empty highlights = %+v", empty)
	}

	// ZWJ and ZWNJ are part of legitimate emoji and Persian text and stay.
	joined := buildMarkdownExport(item, []highlight{{Content: "\U0001F468\u200d\U0001F469\u200d\U0001F467 family"}, {Content: "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"}}, textsFor("en"))
	for _, want := range []string{"> \U0001F468\u200d\U0001F469\u200d\U0001F467 family", "> \u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"} {
		if !strings.Contains(joined.Text, want) {
			t.Fatalf("export lost legitimate joiner text %q:\n%s", want, joined.Text)
		}
	}
}

func TestDetailMarkdownExportTruncatesAtWholeHighlightBoundary(t *testing.T) {
	req := uiRequest("en", 6)
	item := link{ID: "link-1", Title: "Reading context", URL: "https://articles.example.com/context"}
	var hs []highlight
	for i := range 40 {
		hs = append(hs, highlight{
			ID:      fmt.Sprintf("h%02d", i),
			Content: fmt.Sprintf("H%02d %s", i, strings.Repeat("a", 60)),
			Note:    strPtr(fmt.Sprintf("N%02d", i)),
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
	next := highlightBlock(strings.TrimSpace(cleanMultilineText(hs[md.Shown].Content)), hs[md.Shown].Note)
	if len(md.Text)+2+len(next) <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+2+utf8.RuneCountInString(next) <= maxMarkdownRunes {
		t.Fatalf("next whole block (%d bytes) would still fit after %d bytes", len(next), len(md.Text))
	}

	v := detailView(req, pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1", ShowMarkdown: true}, item, "", hs)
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
	huge := buildMarkdownExport(item, []highlight{{Content: strings.Repeat("x", 2500)}}, textsFor("en"))
	if huge.Shown != 0 || huge.Total != 1 || !huge.Truncated || len(huge.Text) > maxMarkdownBytes {
		t.Fatalf("oversized single highlight = %+v", huge)
	}
	if strings.Contains(huge.Text, "xxx") {
		t.Fatalf("partial oversized highlight exported:\n%s", huge.Text)
	}
	v = detailView(req, pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1", ShowMarkdown: true}, item, "", []highlight{{Content: strings.Repeat("x", 2500)}})
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice = findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "0 of 1") })
	if notice == nil {
		t.Fatalf("zero-shown notice missing: %+v", v.Sections)
	}

	// Long titles and URLs stay within the byte cap.
	longItem := link{
		ID:    "link-2",
		Title: strings.Repeat("字", 3000),
		URL:   "https://articles.example.com/" + strings.Repeat("a", 1200),
	}
	long := buildMarkdownExport(longItem, []highlight{{Content: "short"}}, textsFor("en"))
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
	item := link{ID: "link-1", Title: "Reading context", URL: "https://articles.example.com/context"}
	hs := []highlight{{Content: "Keep the source context.", Note: strPtr("Review.")}}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiRequest(locale, version)
			v := detailView(r, pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1", ShowMarkdown: true}, item, "Article", hs)
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if n := viewComponentCount(v); n > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, n)
			}
			code := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode })
			if version >= 4 {
				if code == nil || code.Language != "markdown" {
					t.Fatalf("%s v%d: markdown code component missing: %+v", locale, version, v.Sections)
				}
				if styled != nil {
					t.Fatalf("%s v%d: code-styled text used on modern UI", locale, version)
				}
			} else {
				if code != nil {
					t.Fatalf("%s v%d: code component used below UI version 4", locale, version)
				}
				if styled == nil || !strings.Contains(styled.Text, "> Keep the source context.") {
					t.Fatalf("%s v%d: code-styled text missing: %+v", locale, version, v.Sections)
				}
			}
			if version < 3 {
				if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
					t.Fatalf("%s v%d: empty component used below UI version 3", locale, version)
				}
			}
		}
	}
}

func TestDetailMarkdownExportStaysWithinViewBudget(t *testing.T) {
	req := uiRequest("en", 6)
	item := link{ID: "link-1", Title: "Reading context", URL: "https://articles.example.com/context"}
	var hs []highlight
	for i := range 100 {
		hs = append(hs, highlight{
			ID:      fmt.Sprintf("h%d", i),
			Content: strings.Repeat(fmt.Sprintf("highlight %d line\n", i), 10),
			Note:    strPtr(strings.Repeat("note ", 300)),
		})
	}
	article := strings.Repeat("article line\n", 3000)
	for _, show := range []bool{false, true} {
		v := detailView(req, pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1", ShowMarkdown: show}, item, article, hs)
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
	item := link{ID: "link-1", Title: "Upper", URL: "HTTPS://articles.example.com/upper"}
	v := detailView(uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1"}, item, "", nil)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("uppercase https link rejected by CheckView: %v", err)
	}
	lnk := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentLink })
	if lnk == nil || lnk.URL != "https://articles.example.com/upper" {
		t.Fatalf("normalized link = %+v", lnk)
	}
}

func TestDetailControlOnlyHighlightsResetMarkdownState(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	f.highlights["link-1"] = []highlight{{ID: "h1", Content: "\u202e\x00\u200b"}, {ID: "h2", Content: ""}}
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if st := decodeActionState(t, v); st.ShowMarkdown {
		t.Fatalf("control-only highlights kept ShowMarkdown set: %+v", st)
	}
	if findComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSection(v) != nil {
		t.Fatalf("control-only highlights exposed markdown export: %+v", v.Sections)
	}
}

func highlightRequests(f *taggedGoodLinks) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.paths {
		if strings.HasPrefix(p, "/api/v1/highlights") {
			out = append(out, p)
		}
	}
	return out
}

func resetPaths(f *taggedGoodLinks) {
	f.mu.Lock()
	f.paths = nil
	f.mu.Unlock()
}

func makeHighlights(n int, content func(i int) string) []highlight {
	out := make([]highlight, n)
	for i := range out {
		out[i] = highlight{ID: fmt.Sprintf("h%03d", i), Content: content(i)}
	}
	return out
}

func TestDetailMarkdownExportLoadsMoreHighlightPagesWhenOpen(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	f.highlights["link-1"] = makeHighlights(70, func(i int) string { return fmt.Sprintf("short-%02d", i) })
	v, err := f.app().page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(v)
	if comp == nil || comp.Type != wire.ComponentCode {
		t.Fatalf("markdown component = %+v", comp)
	}
	if got := strings.Count(text, "> short-"); got != 70 {
		t.Fatalf("export contains %d highlights, want 70 across both pages:\n%s", got, text)
	}
	if !strings.Contains(text, "> short-00") || !strings.Contains(text, "> short-69") {
		t.Fatalf("export missed first or second page highlight:\n%s", text)
	}
	if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") }) != nil {
		t.Fatalf("complete export showed a truncation notice: %+v", v.Sections)
	}
	reqs := highlightRequests(f)
	if len(reqs) != 2 || !strings.Contains(reqs[0], "offset=0") || !strings.Contains(reqs[1], "offset=50") {
		t.Fatalf("highlight requests = %v", reqs)
	}

	// A closed export only reads the first page.
	resetPaths(f)
	v, err = f.app().page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1"})
	if err != nil {
		t.Fatal(err)
	}
	if markdownSection(v) != nil {
		t.Fatal("closed export rendered markdown section")
	}
	if reqs := highlightRequests(f); len(reqs) != 1 || !strings.Contains(reqs[0], "offset=0") {
		t.Fatalf("closed export requests = %v", reqs)
	}

	// Sparse pages advance the offset by the returned count, not by 50.
	sf := newTaggedGoodLinks(t, sampleTaggedLinks())
	sf.highlightPageSize = 30
	sf.highlights["link-1"] = makeHighlights(60, func(i int) string { return fmt.Sprintf("sparse-%02d", i) })
	sv, err := sf.app().page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(sv); err != nil {
		t.Fatal(err)
	}
	stext, _ := markdownExportText(sv)
	if got := strings.Count(stext, "> sparse-"); got != 60 || !strings.Contains(stext, "> sparse-59") {
		t.Fatalf("sparse export contains %d highlights:\n%s", got, stext)
	}
	sreqs := highlightRequests(sf)
	if len(sreqs) != 2 || !strings.Contains(sreqs[0], "offset=0") || !strings.Contains(sreqs[1], "offset=30") {
		t.Fatalf("sparse highlight requests = %v", sreqs)
	}
}

func TestDetailMarkdownExportStopsWhenFullWithHonestNotice(t *testing.T) {
	item := sampleTaggedLinks()[0]
	long := strings.Repeat("A", 80)

	// First page already fills the export: no second page is requested.
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	f.highlights["link-1"] = makeHighlights(120, func(int) string { return long })
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		resetPaths(f)
		v, err := f.app().page(t.Context(), uiRequest(locale, 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if reqs := highlightRequests(f); len(reqs) != 1 || !strings.Contains(reqs[0], "offset=0") {
			t.Fatalf("%s: full first page made extra requests: %v", locale, reqs)
		}
		md := buildMarkdownExportWithMore(item, f.highlights["link-1"][:50], textsFor(locale), true)
		if !md.More || !md.Truncated || md.Total != 0 || md.Loaded == 0 {
			t.Fatalf("%s: md = %+v", locale, md)
		}
		notice := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") })
		want := fmt.Sprintf(textsFor(locale).markdownMore, md.Shown)
		if notice == nil || notice.Text != want {
			t.Fatalf("%s: notice = %+v, want %q", locale, notice, want)
		}
		if strings.Contains(notice.Text, "of 50") || strings.Contains(notice.Text, "/50") {
			t.Fatalf("%s: honest notice claimed an exact total: %q", locale, notice.Text)
		}
	}

	// Capacity fills on page two while page three remains: stop after page two.
	f2 := newTaggedGoodLinks(t, sampleTaggedLinks())
	hs := makeHighlights(150, func(i int) string {
		switch {
		case i < 50:
			return fmt.Sprintf("s%02d", i)
		case i < 100:
			return long
		default:
			return fmt.Sprintf("t%02d", i)
		}
	})
	f2.highlights["link-1"] = hs
	v, err := f2.app().page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if reqs := highlightRequests(f2); len(reqs) != 2 || !strings.Contains(reqs[0], "offset=0") || !strings.Contains(reqs[1], "offset=50") {
		t.Fatalf("page two fill requests = %v", reqs)
	}
	md := buildMarkdownExportWithMore(item, hs[:100], textsFor("en"), true)
	notice := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") })
	if notice == nil || notice.Text != fmt.Sprintf(textsFor("en").markdownMore, md.Shown) {
		t.Fatalf("page two notice = %+v, want %q", notice, fmt.Sprintf(textsFor("en").markdownMore, md.Shown))
	}
}

func TestDetailMarkdownExportCapsAtFiveHighlightPagesWithHonestNotice(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	f.highlights["link-1"] = makeHighlights(300, func(int) string { return "x" })
	v, err := f.app().page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	reqs := highlightRequests(f)
	if len(reqs) != maxHighlightPages {
		t.Fatalf("requests = %d want %d: %v", len(reqs), maxHighlightPages, reqs)
	}
	for i, req := range reqs {
		if !strings.Contains(req, fmt.Sprintf("offset=%d", i*50)) {
			t.Fatalf("request %d = %s", i, req)
		}
	}
	text, _ := markdownExportText(v)
	if got := strings.Count(text, "> x"); got != 250 {
		t.Fatalf("export contains %d highlights, want 250 from five pages", got)
	}
	notice := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") })
	want := fmt.Sprintf(textsFor("en").markdownMore, 250)
	if notice == nil || notice.Text != want {
		t.Fatalf("notice = %+v, want %q", notice, want)
	}
	if strings.Contains(notice.Text, " of ") || strings.Contains(notice.Text, "/250") {
		t.Fatalf("notice claimed an exact total: %q", notice.Text)
	}
}

func TestDetailMarkdownExportDeduplicatesHighlightPages(t *testing.T) {
	page1 := makeHighlights(50, func(int) string { return "x" })
	page2 := make([]highlight, 0, 50)
	for i := 40; i < 50; i++ {
		page2 = append(page2, highlight{ID: fmt.Sprintf("h%03d", i), Content: "x"})
	}
	for i := 50; i < 90; i++ {
		page2 = append(page2, highlight{ID: fmt.Sprintf("h%03d", i), Content: "x"})
	}
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	f.highlights["link-1"] = append(page1, page2...)
	v, err := f.app().page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, _ := markdownExportText(v)
	if got := strings.Count(text, "> x"); got != 90 {
		t.Fatalf("export contains %d unique highlights, want 90", got)
	}
	if reqs := highlightRequests(f); len(reqs) != 2 || !strings.Contains(reqs[1], "offset=50") {
		t.Fatalf("dedup requests = %v", reqs)
	}
	if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000") }) != nil {
		t.Fatalf("deduped complete export showed a notice: %+v", v.Sections)
	}
}

func TestDetailHighlightPaginationIgnoresStaleClientAfterReinit(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/links/link-1":
			_ = json.NewEncoder(w).Encode(sampleTaggedLinks()[0])
		case "/api/v1/links/link-1/content":
			fmt.Fprint(w, "body")
		case "/api/v1/highlights":
			if r.URL.Query().Get("offset") == "0" {
				_ = json.NewEncoder(w).Encode(highlightPage{Data: makeHighlights(50, func(int) string { return "x" }), HasMore: true})
				return
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	done := make(chan error, 1)
	go func() {
		_, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", ShowMarkdown: true})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("second highlights page was not requested")
	}
	a.install(newClient("http://127.0.0.1:1", "new-token"), nil, nil)
	close(release)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected the stale client error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("page did not finish")
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("stale pagination error polluted the new client status: %v", st)
	}
}

func TestDetailViewUsesEmptyComponentOnlyFromUIVersion3(t *testing.T) {
	item := link{ID: "link-1", Title: "No highlights", URL: "https://articles.example.com/context"}
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		v := detailView(uiRequest("en", version), pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1"}, item, "", nil)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		empty := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if version >= 3 {
			if empty == nil || empty.Title != "No highlights." {
				t.Fatalf("v%d: empty component missing: %+v", version, v.Sections)
			}
		} else {
			if empty != nil {
				t.Fatalf("v%d: empty component used below UI version 3", version)
			}
			if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Text == "No highlights." }) == nil {
				t.Fatalf("v%d: degraded no-highlights text missing", version)
			}
		}
	}
}
