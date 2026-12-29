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

func markdownToggle(v *wire.View) *wire.Component {
	return findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
}

func sampleMarkdownDocument() document {
	return document{
		ID:              "doc-1",
		Title:           "Reading context",
		Author:          "Example Author",
		SourceURL:       "https://example.com/article",
		ReadingProgress: 0.4,
		Notes:           "note line 1\nnote line 2",
		HTMLContent:     "<article><p>Article body.</p></article>",
	}
}

func sampleMarkdownHighlights() []document {
	return []document{
		{ID: "h1", ParentID: "doc-1", Content: "highlight line 1\nhighlight line 2", Notes: "highlight note"},
		{ID: "h2", ParentID: "doc-1", Content: "second highlight", Notes: ""},
	}
}

func TestDetailMarkdownExportToggleAndContent(t *testing.T) {
	req := uiRequestFor("en", 6)
	item := sampleMarkdownDocument()
	hs := sampleMarkdownHighlights()

	closed, err := detailViewWithToken(req, pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1"}, item, hs, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := markdownToggle(closed)
	if btn == nil || btn.Title != "Show Markdown export" {
		t.Fatalf("closed markdown button = %+v", btn)
	}
	if markdownSectionOf(closed) != nil {
		t.Fatal("markdown export shown before toggling")
	}

	open, err := detailViewWithToken(req, pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1", ShowMarkdown: true}, item, hs, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	btn = markdownToggle(open)
	if btn == nil || btn.Title != "Hide Markdown export" {
		t.Fatalf("open markdown button = %+v", btn)
	}
	sec := markdownSectionOf(open)
	if sec == nil || sec.Title != "Markdown notes and highlights" {
		t.Fatalf("markdown section missing: %+v", open.Sections)
	}
	code := sec.Items[0]
	if code.Type != wire.ComponentCode || code.Language != "markdown" {
		t.Fatalf("markdown component = %+v", code)
	}
	for _, want := range []string{
		"# Reading context",
		"Author: Example Author",
		"Source: https://example.com/article",
		"Progress: 40%",
		"## Note",
		"> note line 1",
		"> note line 2",
		"## Highlights",
		"> highlight line 1",
		"> highlight line 2",
		"> Note: highlight note",
		"> second highlight",
	} {
		if !strings.Contains(code.Text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, code.Text)
		}
	}
	if strings.Contains(code.Text, "Article body.") {
		t.Fatalf("markdown export included article body:\n%s", code.Text)
	}
	if strings.HasSuffix(code.Text, "\n") {
		t.Fatalf("markdown export wastes a trailing newline: %q", code.Text)
	}
	if viewComponentCount(open) > wire.ItemsMost {
		t.Fatalf("detail components = %d", viewComponentCount(open))
	}

	// No note and no highlight content means no toggle and no export.
	empty := item
	empty.Notes = " \n\t "
	none, err := detailViewWithToken(req, pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1", ShowMarkdown: true}, empty, []document{{ID: "h1", Content: "\n", Notes: ""}}, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if markdownToggle(none) != nil || markdownSectionOf(none) != nil {
		t.Fatalf("empty detail exposed markdown export: %+v", none.Sections)
	}
	if st := decodeViewState(t, none); st.ShowMarkdown {
		t.Fatalf("empty detail kept ShowMarkdown in state: %+v", st)
	}

	// A highlight note alone is content.
	noteOnly, err := detailViewWithToken(req, pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1"}, empty, []document{{ID: "h1", Notes: "only note"}}, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if markdownToggle(noteOnly) == nil {
		t.Fatal("highlight note did not enable markdown export")
	}
}

func TestDetailMarkdownExportLocalizedLabelsAndCodeComponent(t *testing.T) {
	item := sampleMarkdownDocument()
	hs := sampleMarkdownHighlights()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			v, err := detailViewWithToken(uiRequestFor(locale, version), pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1", ShowMarkdown: true}, item, hs, testToken)
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			sec := markdownSectionOf(v)
			if sec == nil || len(sec.Items) == 0 {
				t.Fatalf("%s v%d: markdown section missing", locale, version)
			}
			comp := sec.Items[0]
			if version >= minCodeUIVersion {
				if comp.Type != wire.ComponentCode || comp.Language != "markdown" {
					t.Fatalf("%s v%d: component = %+v, want markdown code", locale, version, comp)
				}
			} else if comp.Type != wire.ComponentText || comp.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d: component = %+v, want code-styled text", locale, version, comp)
			}
			for _, want := range []string{tx.mdAuthor + "Example Author", tx.mdSource + "https://example.com/article", tx.mdProgress + "40%", "## " + tx.note, "## " + tx.highlights, "> " + tx.mdNotePrefix + "highlight note"} {
				if !strings.Contains(comp.Text, want) {
					t.Fatalf("%s v%d: missing %q in:\n%s", locale, version, want, comp.Text)
				}
			}
			if viewComponentCount(v) > wire.ItemsMost {
				t.Fatalf("%s v%d: components = %d", locale, version, viewComponentCount(v))
			}
		}
	}
}

func TestDetailMarkdownExportActionTogglesAndResets(t *testing.T) {
	docs := map[string]document{"doc-1": sampleMarkdownDocument()}
	highlights := map[string][]document{"doc-1": sampleMarkdownHighlights()}
	f := newReaderFixture(t, map[string]listPage{"": {Count: 1, Results: []document{{ID: "doc-1", Title: "Reading context", ReadingProgress: 0.4}}}}, docs, highlights)
	a := f.app()
	r := uiRequestFor("en", 6)
	list, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: list.State, Values: map[string]string{"id": "doc-1"},
	}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail: %v %+v", err, detail)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatal(err)
	}
	if markdownSectionOf(detail.View) != nil || markdownToggle(detail.View) == nil {
		t.Fatalf("detail markdown initial state wrong: %+v", detail.View.Sections)
	}
	open, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: detail.View.State,
	}})
	if err != nil || open.View == nil {
		t.Fatalf("markdown open: %v %+v", err, open)
	}
	if err := wire.CheckView(open.View); err != nil {
		t.Fatal(err)
	}
	if markdownSectionOf(open.View) == nil {
		t.Fatal("markdown export missing after toggle")
	}
	if st := decodeViewState(t, open.View); !st.ShowMarkdown || st.Mode != "detail" || st.DocumentID != "doc-1" {
		t.Fatalf("open state = %+v", st)
	}
	closed, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: open.View.State,
	}})
	if err != nil || closed.View == nil {
		t.Fatalf("markdown close: %v %+v", err, closed)
	}
	if markdownSectionOf(closed.View) != nil || decodeViewState(t, closed.View).ShowMarkdown {
		t.Fatal("markdown export still open after collapse")
	}
	// Re-entering detail resets the toggle; markdown action in list mode is refused.
	reentered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: open.View.State, Values: map[string]string{"id": "doc-1"},
	}})
	if err != nil || decodeViewState(t, reentered.View).ShowMarkdown {
		t.Fatalf("detail did not reset markdown toggle: %v %+v", err, reentered)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: list.State,
	}}); err == nil {
		t.Fatal("markdown action accepted in list mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: ext.EncodeState(pageState{Mode: "detail"}),
	}}); err == nil {
		t.Fatal("markdown action accepted without document ID")
	}
}

func TestAssembleMarkdownLinesWholeLineBoundaries(t *testing.T) {
	// A single line at exactly 2000 bytes/runes fits with no trailing newline.
	exact := strings.Repeat("x", 2000)
	text, shown, total := assembleMarkdownLines([]string{exact}, 2000, 2000)
	if shown != 1 || total != 1 || len(text) != 2000 || text != exact {
		t.Fatalf("single exact line: shown=%d total=%d len=%d", shown, total, len(text))
	}
	// Two lines: the joining newline counts, so 3 + 1 + 1996 = 2000 fits.
	line2 := strings.Repeat("y", 1996)
	text, shown, total = assembleMarkdownLines([]string{"abc", line2}, 2000, 2000)
	if shown != 2 || total != 2 || len(text) != 2000 || !strings.HasSuffix(text, line2) {
		t.Fatalf("two exact lines: shown=%d total=%d len=%d", shown, total, len(text))
	}
	// One byte more excludes the whole second line and does not waste a newline.
	text, shown, total = assembleMarkdownLines([]string{"abc", strings.Repeat("y", 1997)}, 2000, 2000)
	if shown != 1 || total != 2 || text != "abc" {
		t.Fatalf("over byte boundary: shown=%d total=%d text=%q", shown, total, text)
	}
	// Multibyte byte limit: 666 Han runes = 1998 bytes fits; "ab" would be 2001 bytes.
	han := strings.Repeat("阅", 666)
	text, shown, total = assembleMarkdownLines([]string{han}, 2000, 2000)
	if shown != 1 || len(text) != 1998 || utf8.RuneCountInString(text) != 666 {
		t.Fatalf("multibyte single line: shown=%d total=%d len=%d", shown, total, len(text))
	}
	text, shown, total = assembleMarkdownLines([]string{han, "ab"}, 2000, 2000)
	if shown != 1 || total != 2 || text != han {
		t.Fatalf("multibyte byte overflow: shown=%d total=%d", shown, total)
	}
	text, shown, total = assembleMarkdownLines([]string{han, "a"}, 2000, 2000)
	if shown != 2 || total != 2 || len(text) != 2000 {
		t.Fatalf("multibyte exact byte boundary: shown=%d total=%d len=%d", shown, total, len(text))
	}
	// Rune limit with small bytes.
	text, shown, total = assembleMarkdownLines([]string{"12345", "67890"}, 10, 100)
	if shown != 1 || total != 2 || text != "12345" {
		t.Fatalf("rune boundary: shown=%d total=%d text=%q", shown, total, text)
	}
	text, shown, total = assembleMarkdownLines([]string{"1234", "56789"}, 10, 100)
	if shown != 2 || total != 2 || text != "1234\n56789" {
		t.Fatalf("rune exact boundary: shown=%d total=%d text=%q", shown, total, text)
	}
	// The last line does not waste a newline byte.
	text, shown, total = assembleMarkdownLines([]string{strings.Repeat("z", 1999), "q"}, 2000, 2000)
	if shown != 1 || total != 2 || len(text) != 1999 {
		t.Fatalf("last-line newline budget: shown=%d total=%d len=%d", shown, total, len(text))
	}
}

func TestDetailMarkdownExportExact2000BoundariesAndHint(t *testing.T) {
	req := uiRequestFor("en", 6)
	base := document{ID: "doc-1", Title: "T", ReadingProgress: 0, HTMLContent: "<p>Body</p>"}
	// Prefix lines join to 28 bytes: "# T"(3) + \n + "Progress: 0%"(12) + \n + "" + \n + "## Note"(7) + \n + "> "(2).
	note := strings.Repeat("a", 1972)
	exact := base
	exact.Notes = note
	md := buildMarkdownExport(exact, nil, textsFor("en"), testToken)
	if !md.HasContent || md.Truncated || md.Shown != md.Total || len(md.Text) != 2000 || utf8.RuneCountInString(md.Text) != 2000 {
		t.Fatalf("exact 2000 export: truncated=%v shown=%d total=%d bytes=%d runes=%d", md.Truncated, md.Shown, md.Total, len(md.Text), utf8.RuneCountInString(md.Text))
	}
	if strings.HasSuffix(md.Text, "\n") {
		t.Fatalf("exact export has trailing newline: %q", md.Text[len(md.Text)-10:])
	}
	over := base
	over.Notes = strings.Repeat("a", 1973)
	md = buildMarkdownExport(over, nil, textsFor("en"), testToken)
	if !md.Truncated || md.Shown != md.Total-1 || len(md.Text) != 25 {
		t.Fatalf("over 2000 export: truncated=%v shown=%d total=%d bytes=%d", md.Truncated, md.Shown, md.Total, len(md.Text))
	}
	// Byte boundary with multibyte text: 657 Han runes (1971 bytes) plus "a" makes exactly 2000 bytes.
	han := base
	han.Notes = strings.Repeat("阅", 657) + "a"
	md = buildMarkdownExport(han, nil, textsFor("en"), testToken)
	if md.Truncated || len(md.Text) != 2000 || utf8.RuneCountInString(md.Text) > 2000 {
		t.Fatalf("multibyte exact export: truncated=%v bytes=%d runes=%d", md.Truncated, len(md.Text), utf8.RuneCountInString(md.Text))
	}
	hanOver := base
	hanOver.Notes = strings.Repeat("阅", 657) + "ab"
	md = buildMarkdownExport(hanOver, nil, textsFor("en"), testToken)
	if !md.Truncated || len(md.Text) > 2000 {
		t.Fatalf("multibyte over export: truncated=%v bytes=%d", md.Truncated, len(md.Text))
	}

	// Integration: a truncated export shows the honest N/M line hint in the view.
	long := base
	long.Notes = strings.Join(func() []string {
		lines := make([]string, 0, 200)
		for i := 1; i <= 200; i++ {
			lines = append(lines, fmt.Sprintf("note line %03d %s", i, strings.Repeat("x", 20)))
		}
		return lines
	}(), "\n")
	v, err := detailViewWithToken(req, pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1", ShowMarkdown: true}, long, nil, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	sec := markdownSectionOf(v)
	if sec == nil || len(sec.Items) != 2 {
		t.Fatalf("truncated markdown section = %+v", sec)
	}
	code := sec.Items[0]
	if len(code.Text) > 2000 || utf8.RuneCountInString(code.Text) > 2000 {
		t.Fatalf("export exceeded 2000: %d bytes %d runes", len(code.Text), utf8.RuneCountInString(code.Text))
	}
	if strings.HasSuffix(code.Text, "\n") {
		t.Fatal("truncated export wastes a trailing newline")
	}
	hint := sec.Items[1]
	if hint.Type != wire.ComponentText || hint.Style != wire.TextStyleSecondary || !strings.Contains(hint.Text, " of ") || !strings.Contains(hint.Text, "lines") {
		t.Fatalf("truncation hint = %+v", hint)
	}
	var shown, total int
	if _, err := fmt.Sscanf(hint.Text, "Showing %d of %d lines.", &shown, &total); err != nil {
		t.Fatalf("parse hint %q: %v", hint.Text, err)
	}
	if shown <= 0 || shown >= total || total != 204 {
		t.Fatalf("hint counts shown=%d total=%d, want shown<total and total=204", shown, total)
	}
	if strings.Count(code.Text, "\n")+1 != shown {
		t.Fatalf("hint says %d lines but text has %d", shown, strings.Count(code.Text, "\n")+1)
	}
}

func TestDetailMarkdownExportRedactsAndCleansContent(t *testing.T) {
	item := sampleMarkdownDocument()
	item.Title = "Title " + testToken + " \u202e"
	item.Author = "Author " + testToken + " \u200b"
	item.Notes = "first\n\u200bsecond Authorization: Bearer abc123\nthird \uFE0f"
	item.SourceURL = "https://user:pass@example.com/private?token=" + testToken
	hs := []document{{ID: "h1", Content: "quote " + testToken + " \u200b", Notes: "note Bearer abc123"}}
	md := buildMarkdownExport(item, hs, textsFor("en"), testToken)
	for _, leak := range []string{testToken, "abc123", "user:pass", "example.com/private", "\u202e", "\u200b", "\uFE0f"} {
		if strings.Contains(md.Text, leak) {
			t.Fatalf("export leaked %q:\n%s", leak, md.Text)
		}
	}
	if !strings.Contains(md.Text, "[REDACTED]") || !strings.Contains(md.Text, "> first") || !strings.Contains(md.Text, "> second") || !strings.Contains(md.Text, "> third") {
		t.Fatalf("export did not preserve redacted lines:\n%s", md.Text)
	}
	if strings.Contains(md.Text, "Source:") {
		t.Fatalf("credential-bearing source URL rendered:\n%s", md.Text)
	}

	v, err := detailViewWithToken(uiRequestFor("en", 6), pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1"}, item, hs, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	for _, s := range v.Sections {
		for _, c := range s.Items {
			for _, leak := range []string{testToken, "abc123", "user:pass"} {
				if strings.Contains(c.Text, leak) || strings.Contains(c.Title, leak) || strings.Contains(c.Subtitle, leak) {
					t.Fatalf("detail view leaked %q in %+v", leak, c)
				}
			}
		}
	}
}

func TestDetailMarkdownExportFitsComponentBudget(t *testing.T) {
	item := document{
		ID:              "doc-1",
		Title:           "Long read",
		Author:          "Author",
		SourceURL:       "https://example.com/article",
		ReadingProgress: 0.5,
		Notes:           strings.Repeat("note\n", 500),
		HTMLContent:     manyParagraphs(140),
	}
	v, err := detailViewWithToken(uiRequestFor("en", 6), pageState{Mode: "detail", DocumentID: "doc-1", DraftID: "d1", ShowMarkdown: true}, item, highlightsOf(150), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if n := viewComponentCount(v); n > wire.ItemsMost {
		t.Fatalf("detail view components = %d, want <= %d", n, wire.ItemsMost)
	}
	if markdownSectionOf(v) == nil {
		t.Fatal("markdown export missing in large detail view")
	}
	var highlights []wire.Component
	for _, s := range v.Sections {
		if s.Title == textsFor("en").highlights {
			highlights = s.Items
		}
	}
	if len(highlights) == 0 || !strings.HasSuffix(highlights[len(highlights)-1].Text, "[…]") {
		t.Fatalf("highlights were not capped with a visible cut: %d", len(highlights))
	}
}

func TestReviewSaveDisplayRedactsWhileDraftStateStaysRaw(t *testing.T) {
	rawURL := "https://example.com/article?q=" + testToken
	st := pageState{Mode: "review-save", DraftID: "draft-1", SaveURL: rawURL}
	v, err := reviewSaveViewWithToken(uiRequestFor("en", 6), st, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Sections[0].Items {
		if strings.Contains(c.Text, testToken) || (c.Action != nil && strings.Contains(c.Action.Confirm, testToken)) {
			t.Fatalf("review-save display leaked token: %+v", c)
		}
	}
	var decoded pageState
	if err := json.Unmarshal([]byte(v.State), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.SaveURL != rawURL || decoded.Mode != "review-save" || decoded.DraftID != "draft-1" {
		t.Fatalf("review-save draft state changed: %+v", decoded)
	}
}
