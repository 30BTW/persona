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
		for _, t := range locales {
			if v.Sections[i].Title == t.markdownTitle {
				return &v.Sections[i]
			}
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

func TestDetailMarkdownToggleAndContent(t *testing.T) {
	req := uiRequest("en", 6)
	item := tagTestLink(1, "Reading context", nil)
	item.Note = "Keep this personal note."
	item.Description = "Article description"
	hs := []highlight{
		{ID: 11, LinkID: 1, Text: "Keep the source context.", Note: "Keep this for the next review."},
		{ID: 12, LinkID: 1, Text: "Second line one\nSecond line two"},
	}

	closed := detailView(req, pageState{Mode: "detail", LinkID: 1, DraftID: "d1"}, item, hs)
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := findViewComponent(closed, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Show Markdown highlights and notes" {
		t.Fatalf("closed markdown button = %+v", btn)
	}
	if markdownSection(closed) != nil {
		t.Fatal("markdown export shown before toggling")
	}

	open := detailView(req, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}, item, hs)
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	btn = findViewComponent(open, func(c wire.Component) bool {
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
		"https://example.com/1",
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
	if strings.Contains(code.Text, "Article description") {
		t.Fatalf("markdown export included bookmark description:\n%s", code.Text)
	}

	// No highlights and no note means no toggle and no export even if state asks.
	empty := tagTestLink(1, "Empty", nil)
	empty.Note = ""
	empty.Description = ""
	none := detailView(req, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}, empty, nil)
	if err := wire.CheckView(none); err != nil {
		t.Fatal(err)
	}
	if findViewComponent(none, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSection(none) != nil {
		t.Fatalf("no-content detail exposed markdown export: %+v", none.Sections)
	}

	// A personal note alone still offers the export without highlight blocks.
	noteOnly := tagTestLink(1, "Note only", nil)
	noteOnly.Note = "Only a personal note"
	noteOnly.Description = ""
	noteView := detailView(req, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}, noteOnly, nil)
	if err := wire.CheckView(noteView); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(noteView)
	if comp == nil || !strings.Contains(text, "# Note only") || !strings.Contains(text, "Note: Only a personal note") {
		t.Fatalf("note-only export = %+v / %q", comp, text)
	}
	if strings.Contains(text, "> ") {
		t.Fatalf("note-only export has blockquote: %q", text)
	}
	if findViewComponent(noteView, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
	}) != nil {
		t.Fatal("note-only export showed a highlight truncation notice")
	}

	// A highlight carrying only a note is still a visible highlight block.
	noteOnlyItem := tagTestLink(1, "Note highlight", nil)
	noteOnlyItem.Note = ""
	noteOnlyItem.Description = ""
	noteHighlight := detailView(req, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}, noteOnlyItem,
		[]highlight{{ID: 1, LinkID: 1, Note: "Only a highlight note"}})
	if err := wire.CheckView(noteHighlight); err != nil {
		t.Fatal(err)
	}
	text, comp = markdownExportText(noteHighlight)
	if comp == nil || !strings.Contains(text, "Note: Only a highlight note") {
		t.Fatalf("note-only highlight export = %+v / %q", comp, text)
	}
}

func TestDetailMarkdownActionTogglesThroughApp(t *testing.T) {
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: sampleTaggedLinks()}})
	f.setHighlights(1, []highlight{{ID: 1, LinkID: 1, Text: "Keep the source context.", Note: "Review later."}})
	a := f.app()
	r := uiRequest("en", 6)
	detail := withPageAction(r, "detail", pageState{})
	detail.Values = map[string]string{"id": "1"}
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
	btn := findViewComponent(res.View, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
	if btn == nil || btn.Title != "Show Markdown highlights and notes" {
		t.Fatalf("detail toggle missing: %+v", res.View.Sections)
	}
	st := decodeViewState(t, res.View)
	if st.ShowMarkdown || st.Mode != "detail" || st.LinkID != 1 {
		t.Fatalf("initial detail state = %+v", st)
	}

	act := withPageAction(uiRequest("en", 6), "markdown", st)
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
	st = decodeViewState(t, res.View)
	if !st.ShowMarkdown || st.Mode != "detail" || st.LinkID != 1 {
		t.Fatalf("state after open = %+v", st)
	}

	res, err = a.action(t.Context(), withPageAction(uiRequest("en", 6), "markdown", st))
	if err != nil || res.View == nil {
		t.Fatalf("markdown close: %v", err)
	}
	if markdownSection(res.View) != nil {
		t.Fatal("markdown export still shown after collapse")
	}
	if decodeViewState(t, res.View).ShowMarkdown {
		t.Fatal("state still open after collapse")
	}

	// The detail state keeps an active list tag filter while toggling Markdown.
	withTag := pageState{Mode: "detail", LinkID: 1, DraftID: "draft-1", Tag: "reading"}
	res, err = a.action(t.Context(), withPageAction(uiRequest("en", 6), "markdown", withTag))
	if err != nil || res.View == nil {
		t.Fatalf("tagged markdown toggle: %v", err)
	}
	if st := decodeViewState(t, res.View); !st.ShowMarkdown || st.Tag != "reading" {
		t.Fatalf("tagged markdown state = %+v", st)
	}

	// Entering detail again resets the toggle; toggling in list mode is refused.
	entered := withPageAction(uiRequest("en", 6), "detail", pageState{Mode: "list", ShowMarkdown: true})
	entered.Values = map[string]string{"id": "1"}
	res, err = a.action(t.Context(), entered)
	if err != nil || decodeViewState(t, res.View).ShowMarkdown {
		t.Fatalf("detail did not reset markdown toggle: %+v %v", res, err)
	}
	if _, err := a.action(t.Context(), withPageAction(uiRequest("en", 6), "markdown", pageState{Mode: "list"})); err == nil {
		t.Fatal("markdown action accepted in list mode")
	}
	if _, err := a.action(t.Context(), withPageAction(uiRequest("en", 6), "markdown", pageState{Mode: "detail"})); err == nil {
		t.Fatal("markdown action accepted without a link")
	}
}

func TestDetailMarkdownExportRedactsSecretsAndPreservesNewlines(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	item := tagTestLink(1, "Title "+testKey+"\u202e\x07", nil)
	item.Description = ""
	item.Note = "line one " + testKey + "\nline two https://user:secretpass@example.com/a\nAuthorization: Bearer headersecret"
	item.URL = "https://example.com/article?key=" + testKey
	hs := []highlight{
		{
			ID:   1,
			Text: "quote " + testKey + "\nsecond\u200b line\u202e",
			Note: "note " + testKey + "\nBasic dXNlcjpwYXNz",
		},
		{ID: 2, Text: "Bearer abc123 and proxyuser:proxypass"},
		{ID: 3, Text: "\U0001F468\u200d\U0001F469\u200d\U0001F467 family"},
		{ID: 4, Text: "می\u200cخواهم"},
	}
	md := buildMarkdownExport(item, hs, textsFor("en"), testKey)
	if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
		t.Fatalf("export exceeds limit: %d bytes, %d runes", len(md.Text), utf8.RuneCountInString(md.Text))
	}
	for _, leak := range []string{testKey, "secretpass", "headersecret", "abc123", "dXNlcjpwYXNz", "proxypass", "proxyuser", "user:secretpass"} {
		if strings.Contains(md.Text, leak) {
			t.Fatalf("export leaks %q:\n%s", leak, md.Text)
		}
	}
	for _, bad := range []string{"\x00", "\x07", "\u202e", "\u200b"} {
		if strings.Contains(md.Text, bad) {
			t.Fatalf("export kept control %q:\n%s", bad, md.Text)
		}
	}
	for _, want := range []string{
		"# Title [REDACTED]",
		"Note: line one [REDACTED]\nline two https://[REDACTED]@example.com/a\nAuthorization: [REDACTED]",
		"> quote [REDACTED]",
		"> second line",
		"Note: note [REDACTED]\nBasic [REDACTED]",
		"> Bearer [REDACTED] and [REDACTED]",
		"> \U0001F468\u200d\U0001F469\u200d\U0001F467 family",
		"> می\u200cخواهم",
	} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("export missing %q:\n%s", want, md.Text)
		}
	}
	if strings.Contains(md.Text, "key=") || strings.Contains(md.Text, "https://example.com/article") {
		t.Fatalf("credential URL was included:\n%s", md.Text)
	}
	if md.HasContent != true || md.Total != 4 || md.Shown != 4 || md.Truncated {
		t.Fatalf("export summary = %+v", md)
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
			item := tagTestLink(1, "Title", nil)
			item.URL = tc.url
			md := buildMarkdownExport(item, []highlight{{Text: "Quote"}}, textsFor("en"), "")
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

	item := tagTestLink(1, "Ti\x00tle\u202e\u202c\x07\u200b\ufeff", nil)
	item.Description = ""
	item.Note = ""
	item.URL = "https://articles.example.com/clean"
	hs := []highlight{{
		ID:   1,
		Text: "line\u202e one\x07\n\nline two\u200e\u200b\ufeff",
		Note: "note\u202e text\x01\ufeff",
	}}
	md := buildMarkdownExport(item, hs, textsFor("en"), "")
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

	empty := buildMarkdownExport(item, []highlight{{Text: "\u202e\x00 \n"}, {Text: ""}}, textsFor("en"), "")
	if empty.Total != 0 || empty.Truncated || empty.HasContent {
		t.Fatalf("empty highlights = %+v", empty)
	}
}

func TestDetailMarkdownExportTruncatesAtWholeHighlightBoundary(t *testing.T) {
	req := uiRequest("en", 6)
	item := tagTestLink(1, "Reading context", nil)
	item.Description = ""
	var hs []highlight
	for i := range 40 {
		hs = append(hs, highlight{
			ID:   int64(i + 1),
			Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("a", 60)),
			Note: fmt.Sprintf("N%02d", i),
		})
	}
	md := buildMarkdownExport(item, hs, textsFor("en"), "")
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
	next := highlightBlock(strings.TrimSpace(redactMultiline(hs[md.Shown].Text, "")), strings.TrimSpace(redactMultiline(hs[md.Shown].Note, "")))
	if len(md.Text)+2+len(next) <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+utf8.RuneCountInString(next) <= maxMarkdownRunes {
		t.Fatalf("next whole block (%d bytes) would still fit after %d bytes", len(next), len(md.Text))
	}

	v := detailView(req, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}, item, hs)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice := findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
	})
	if notice == nil || notice.Text != fmt.Sprintf(textsFor("en").markdownTruncated, md.Shown, md.Total) {
		t.Fatalf("truncation notice = %+v", notice)
	}

	// One oversized highlight cannot fit whole, so the export keeps zero.
	huge := buildMarkdownExport(item, []highlight{{Text: strings.Repeat("x", 2500)}}, textsFor("en"), "")
	if huge.Shown != 0 || huge.Total != 1 || !huge.Truncated || len(huge.Text) > maxMarkdownBytes {
		t.Fatalf("oversized single highlight = %+v", huge)
	}
	if strings.Contains(huge.Text, "xxx") {
		t.Fatalf("partial oversized highlight exported:\n%s", huge.Text)
	}
	v = detailView(req, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}, item, []highlight{{Text: strings.Repeat("x", 2500)}})
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice = findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "0 of 1")
	})
	if notice == nil {
		t.Fatalf("zero-shown notice missing: %+v", v.Sections)
	}

	// Long titles and URLs stay within the byte cap.
	longItem := tagTestLink(2, strings.Repeat("字", 3000), nil)
	longItem.Description = ""
	longItem.URL = "https://example.com/" + strings.Repeat("a", 1200)
	long := buildMarkdownExport(longItem, []highlight{{Text: "short"}}, textsFor("en"), "")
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
			ID:   int64(i + 1),
			Text: fmt.Sprintf("多%02d %s", i, strings.Repeat("字", 300)),
			Note: strings.Repeat("注", 50),
		})
	}
	cjkMD := buildMarkdownExport(item, cjkHighlights, textsFor("en"), "")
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
	nextCJK := highlightBlock(strings.TrimSpace(redactMultiline(cjkHighlights[cjkMD.Shown].Text, "")), strings.TrimSpace(redactMultiline(cjkHighlights[cjkMD.Shown].Note, "")))
	if len(cjkMD.Text)+2+len(nextCJK) <= maxMarkdownBytes {
		t.Fatalf("next cjk whole block (%d bytes) would still fit after %d bytes", len(nextCJK), len(cjkMD.Text))
	}

	// A huge personal note is clipped so the header stays within both caps and
	// a short highlight still fits.
	noteItem := tagTestLink(3, strings.Repeat("字", 3000), nil)
	noteItem.Description = ""
	noteItem.Note = strings.Repeat("注", 3000)
	noteItem.URL = "https://example.com/" + strings.Repeat("a", 980)
	noted := buildMarkdownExport(noteItem, []highlight{{Text: "short"}}, textsFor("en"), "")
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
	item := tagTestLink(1, "Reading context", nil)
	item.Description = ""
	hs := []highlight{{ID: 1, Text: "Keep the source context.", Note: "Review."}}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiRequest(locale, version)
			v := detailView(r, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}, item, hs)
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if n := countViewComponents(v); n > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, n)
			}
			code := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findViewComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
			})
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
			if version < minEmptyUIVersion && findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				t.Fatalf("%s v%d: empty component used below UI version %d", locale, version, minEmptyUIVersion)
			}
		}
	}
}

func TestDetailMarkdownExportStaysWithinViewBudget(t *testing.T) {
	req := uiRequest("en", 6)
	item := tagTestLink(1, "Reading context", nil)
	item.Note = strings.Repeat("note ", 600)
	item.Description = strings.Repeat("description line\n", 500)
	var hs []highlight
	for i := range 100 {
		hs = append(hs, highlight{
			ID:   int64(i + 1),
			Text: strings.Repeat(fmt.Sprintf("highlight %d line\n", i), 10),
			Note: strings.Repeat("note ", 300),
		})
	}
	for _, show := range []bool{false, true} {
		v := detailView(req, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: show}, item, hs)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("show=%v: %v", show, err)
		}
		if n := countViewComponents(v); n > 300 {
			t.Fatalf("show=%v: %d components", show, n)
		}
		if show {
			text, _ := markdownExportText(v)
			if text == "" || len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes {
				t.Fatalf("markdown export length = %d bytes", len(text))
			}
			if findViewComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
			}) == nil {
				t.Fatal("truncation notice missing for huge highlights")
			}
		}
	}
}

func TestDetailUppercaseHTTPSLinkPassesCheckView(t *testing.T) {
	item := tagTestLink(1, "Upper", nil)
	item.Description = ""
	item.URL = "HTTPS://example.com/upper"
	v := detailView(uiRequest("en", 6), pageState{Mode: "detail", LinkID: 1, DraftID: "d1"}, item, nil)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("uppercase https link rejected by CheckView: %v", err)
	}
	lnk := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentLink })
	if lnk == nil || lnk.URL != "https://example.com/upper" {
		t.Fatalf("normalized link = %+v", lnk)
	}
	openItem := item
	openItem.Note = "Keep"
	open := detailView(uiRequest("en", 6), pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}, openItem,
		[]highlight{{ID: 1, Text: "Quote"}})
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	text, _ := markdownExportText(open)
	if !strings.Contains(text, "https://example.com/upper") || strings.Contains(text, "HTTPS://") {
		t.Fatalf("markdown export URL = %q", text)
	}
}

func TestDetailControlOnlyHighlightsResetMarkdownState(t *testing.T) {
	item := tagTestLink(1, "Hidden", nil)
	item.Note = "\u202e\u200b\x00"
	item.Description = ""
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: []link{item}}})
	f.setHighlights(1, []highlight{
		{ID: 1, LinkID: 1, Text: "\u202e\x00\u200b"},
		{ID: 2, LinkID: 1, Text: "", Note: "\u202e\x00\ufeff"},
	})
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", LinkID: 1, DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if st := decodeViewState(t, v); st.ShowMarkdown {
		t.Fatalf("invisible highlights kept ShowMarkdown set: %+v", st)
	}
	if findViewComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSection(v) != nil {
		t.Fatalf("invisible highlights exposed markdown export: %+v", v.Sections)
	}
}

func TestMissingConfigUsesEmptyOnlyOnUIVersion3Plus(t *testing.T) {
	a := newApp()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			v, err := a.render(t.Context(), uiRequest(locale, version))
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			first := v.Sections[0].Items[0]
			if version < minEmptyUIVersion {
				if first.Type != wire.ComponentText || first.Style != wire.TextStyleSecondary || first.Text != tx.missingConfig {
					t.Fatalf("%s v%d missing config = %+v", locale, version, first)
				}
			} else if first.Type != wire.ComponentEmpty || first.Title != tx.missingConfig {
				t.Fatalf("%s v%d missing config = %+v", locale, version, first)
			}
		}
	}
}
