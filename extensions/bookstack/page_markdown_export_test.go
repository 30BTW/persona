package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownSectionView(v *wire.View, locale string) *wire.Section {
	t := textsFor(locale)
	for i := range v.Sections {
		if v.Sections[i].Title == t.markdownTitle {
			return &v.Sections[i]
		}
	}
	return nil
}

func TestDetailMarkdownExportToggleAndContent(t *testing.T) {
	item := page{
		ID: 42, BookID: 7, Name: "Reading context", Markdown: "# Reading context\n\nLine one\nLine two",
		URL: "https://docs.example.com/link/42",
	}
	r := testUIRequest("en", 6)
	closed := detailViewWithTokens(r, pageState{Mode: "detail", BookID: 7, BookName: "Reading", PageID: 42, PageFilter: "published"}, item, item.Markdown, testTokenID, testTokenSecret)
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := findViewComponent(closed, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
	if btn == nil || btn.Type != wire.ComponentButton || btn.Title != "Show copyable Markdown source" {
		t.Fatalf("closed markdown button = %+v", btn)
	}
	if markdownSectionView(closed, "en") != nil {
		t.Fatal("markdown export shown before toggling")
	}
	if st := decodeViewState(t, closed); st.ShowMarkdown || st.PageFilter != "published" || st.Mode != "detail" {
		t.Fatalf("closed detail state = %+v", st)
	}

	openState := pageState{Mode: "detail", BookID: 7, BookName: "Reading", PageID: 42, PageFilter: "published", ShowMarkdown: true}
	open := detailViewWithTokens(r, openState, item, item.Markdown, testTokenID, testTokenSecret)
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	btn = findViewComponent(open, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
	if btn == nil || btn.Title != "Hide copyable Markdown source" {
		t.Fatalf("open markdown button = %+v", btn)
	}
	sec := markdownSectionView(open, "en")
	if sec == nil || len(sec.Items) == 0 {
		t.Fatalf("markdown section missing: %+v", open.Sections)
	}
	code := sec.Items[0]
	if code.Type != wire.ComponentCode || code.Language != "markdown" {
		t.Fatalf("markdown component = %+v", code)
	}
	for _, want := range []string{"# Reading context", "https://docs.example.com/link/42", "Line one", "Line two"} {
		if !strings.Contains(code.Text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, code.Text)
		}
	}
	if len(code.Text) > maxMarkdownBytes || utf8.RuneCountInString(code.Text) > maxMarkdownRunes {
		t.Fatalf("export exceeds bounds: %d bytes, %d runes", len(code.Text), utf8.RuneCountInString(code.Text))
	}
	if strings.Contains(code.Text, "2000") || len(sec.Items) != 1 {
		t.Fatalf("untruncated export showed a truncation notice: %+v", sec.Items)
	}

	// Plaintext-only pages still offer the copyable Markdown export.
	plain := page{ID: 43, BookID: 7, Name: "Plaintext page", URL: "https://docs.example.com/link/43"}
	plainView := detailViewWithTokens(r, pageState{Mode: "detail", PageID: 43, ShowMarkdown: true}, plain, "Plain body one\nPlain body two", testTokenID, testTokenSecret)
	if err := wire.CheckView(plainView); err != nil {
		t.Fatal(err)
	}
	plainSec := markdownSectionView(plainView, "en")
	if plainSec == nil || !strings.Contains(plainSec.Items[0].Text, "# Plaintext page") || !strings.Contains(plainSec.Items[0].Text, "Plain body two") {
		t.Fatalf("plaintext export missing: %+v", plainView.Sections)
	}
	if findViewComponent(plainView, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) == nil {
		t.Fatal("plaintext page lacks the markdown toggle")
	}

	// Invisible-only bodies do not offer the export and reset a stale toggle state.
	invisible := page{ID: 44, BookID: 7, Name: "Invisible", Markdown: ""}
	for _, version := range []int{1, 3, 6} {
		v := detailViewWithTokens(testUIRequest("en", version), pageState{Mode: "detail", PageID: 44, ShowMarkdown: true}, invisible, "\u202e\x00 \n \u200b", testTokenID, testTokenSecret)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d invisible detail: %v", version, err)
		}
		if st := decodeViewState(t, v); st.ShowMarkdown {
			t.Fatalf("v%d invisible body kept ShowMarkdown: %+v", version, st)
		}
		if findViewComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSectionView(v, "en") != nil {
			t.Fatalf("v%d invisible body exposed markdown export: %+v", version, v.Sections)
		}
		content := v.Sections[len(v.Sections)-1]
		if version >= minEmptyUIVersion {
			if content.Items[0].Type != wire.ComponentEmpty || content.Items[0].Title != "No readable content." {
				t.Fatalf("v%d empty content = %+v", version, content.Items[0])
			}
		} else if content.Items[0].Type != wire.ComponentText || content.Items[0].Style != wire.TextStyleSecondary || content.Items[0].Text != "No readable content." {
			t.Fatalf("v%d degraded content = %+v", version, content.Items[0])
		}
	}
}

func TestDetailMarkdownExportCredentialRedactionAndSafeLinks(t *testing.T) {
	obfuscatedSecret := testTokenSecret[:6] + "\u200b" + testTokenSecret[6:]
	obfuscatedID := testTokenID[:5] + "\u202e" + testTokenID[5:]
	item := page{
		ID: 42, BookID: 7, Name: "Title " + obfuscatedID,
		URL: "https://user:pass@docs.example.com/link/42",
		Markdown: strings.Join([]string{
			"line one",
			"Authorization: Token id:secret",
			"Token: header-secret",
			"Bearer bearer-secret",
			"Basic basic-secret",
			"Token scheme-id:scheme-secret",
			"Authorization: \u202e Bearer hidden-secret",
			"https://user:pass@example.com/private",
			"https:\u200b//user:pass@example.com/private",
			"line eight " + testTokenSecret,
			"line nine " + obfuscatedSecret,
		}, "\n"),
	}
	v := detailViewWithTokens(testUIRequest("en", 6), pageState{Mode: "detail", PageID: 42, ShowMarkdown: true}, item, item.Markdown, testTokenID, testTokenSecret)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentLink }) != nil {
		t.Fatal("credential link was rendered as a link component")
	}
	sec := markdownSectionView(v, "en")
	if sec == nil {
		t.Fatal("markdown export missing")
	}
	text := sec.Items[0].Text
	for _, leak := range []string{
		testTokenID, testTokenSecret, "id:secret", "header-secret", "bearer-secret",
		"basic-secret", "scheme-secret", "hidden-secret", "user:pass", "https://user:pass@example.com",
	} {
		if strings.Contains(text, leak) || strings.Contains(v.Title, leak) {
			t.Fatalf("export leaked %q:\n%s", leak, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("redaction marker missing:\n%s", text)
	}
	if !strings.Contains(text, "line one\n") || !strings.Contains(text, "line eight") {
		t.Fatalf("line breaks or content lost:\n%s", text)
	}
	if strings.Count(text, "\n") < 8 {
		t.Fatalf("redaction flattened newlines:\n%s", text)
	}
	if strings.Contains(text, "https://docs.example.com") {
		t.Fatalf("credential page link leaked into export:\n%s", text)
	}

	// A safe HTTPS link is included; a token-bearing query link is omitted.
	safeItem := page{ID: 45, BookID: 7, Name: "Safe", URL: "https://docs.example.com/link/45", Markdown: "Body"}
	safe := buildMarkdownExport(safeItem, safeItem.Markdown, textsFor("en"), testTokenID, testTokenSecret)
	if !strings.Contains(safe.Text, "https://docs.example.com/link/45") {
		t.Fatalf("safe link missing:\n%s", safe.Text)
	}
	tokenItem := page{ID: 46, BookID: 7, Name: "Token link", URL: "https://docs.example.com/link/46?key=" + testTokenID, Markdown: "Body"}
	redacted := buildMarkdownExport(tokenItem, tokenItem.Markdown, textsFor("en"), testTokenID, testTokenSecret)
	if strings.Contains(redacted.Text, "https://docs.example.com") || strings.Contains(redacted.Text, testTokenID) {
		t.Fatalf("token-bearing link was emitted:\n%s", redacted.Text)
	}
	for _, unsafeURL := range []string{
		"http://docs.example.com/link/47", "HTTPS://docs.example.com/link/47",
		"https://docs.example.com/\u202elink", "https://docs.example.com/\u200blink",
		"https://docs.example.com/a b", "https://docs.example.com/a\\b",
		"https://docs.example.com:99999/link", "javascript:alert(1)", "",
	} {
		md := buildMarkdownExport(page{ID: 47, BookID: 7, Name: "Unsafe", URL: unsafeURL, Markdown: "Body"}, "Body", textsFor("en"), testTokenID, testTokenSecret)
		if strings.Contains(md.Text, "https://") {
			t.Fatalf("unsafe URL %q emitted:\n%s", unsafeURL, md.Text)
		}
	}
}

func TestDetailMarkdownExportTruncatesOnWholeLineBoundary(t *testing.T) {
	item := page{ID: 42, BookID: 7, Name: "Reading context", URL: "https://example.com/context"}
	var lines []string
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("L%02d %s", i, strings.Repeat("a", 80)))
	}
	md := buildMarkdownExport(item, strings.Join(lines, "\n"), textsFor("en"), testTokenID, testTokenSecret)
	if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
		t.Fatalf("export exceeds limits: %d bytes, %d runes", len(md.Text), utf8.RuneCountInString(md.Text))
	}
	if !md.Truncated || md.Shown == 0 || md.Shown >= md.Total || md.Total != len(lines) {
		t.Fatalf("truncation summary = shown %d total %d truncated %v", md.Shown, md.Total, md.Truncated)
	}
	for i, line := range lines {
		if i < md.Shown {
			if !strings.Contains(md.Text, line) {
				t.Fatalf("included line %d missing:\n%s", i, md.Text)
			}
		} else if strings.Contains(md.Text, fmt.Sprintf("L%02d ", i)) {
			t.Fatalf("excluded line %d leaked into export:\n%s", i, md.Text)
		}
	}
	if len(md.Text)+len(lines[md.Shown])+1 <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+utf8.RuneCountInString(lines[md.Shown])+1 <= maxMarkdownRunes {
		t.Fatalf("next whole line %d would still fit after %d bytes", md.Shown, len(md.Text))
	}
	v := detailViewWithTokens(testUIRequest("en", 6), pageState{Mode: "detail", PageID: 42, ShowMarkdown: true}, item, strings.Join(lines, "\n"), testTokenID, testTokenSecret)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice := findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
	})
	if notice == nil || notice.Text != fmt.Sprintf(textsFor("en").markdownTruncated, md.Shown, md.Total) {
		t.Fatalf("truncation notice = %+v, want shown %d total %d", notice, md.Shown, md.Total)
	}

	// Multi-byte lines hit the byte cap before the rune cap and still stop at a whole line.
	var cjkLines []string
	for i := range 40 {
		cjkLines = append(cjkLines, fmt.Sprintf("多%02d %s", i, strings.Repeat("字", 300)))
	}
	cjk := buildMarkdownExport(item, strings.Join(cjkLines, "\n"), textsFor("zh-Hans"), testTokenID, testTokenSecret)
	if len(cjk.Text) > maxMarkdownBytes || utf8.RuneCountInString(cjk.Text) > maxMarkdownRunes {
		t.Fatalf("cjk export exceeds limits: %d bytes, %d runes", len(cjk.Text), utf8.RuneCountInString(cjk.Text))
	}
	if !cjk.Truncated || cjk.Shown == 0 || cjk.Shown >= cjk.Total || cjk.Total != len(cjkLines) {
		t.Fatalf("cjk truncation = shown %d total %d truncated %v", cjk.Shown, cjk.Total, cjk.Truncated)
	}
	for i, line := range cjkLines {
		if i < cjk.Shown {
			if !strings.Contains(cjk.Text, line) {
				t.Fatalf("cjk line %d missing:\n%s", i, cjk.Text)
			}
		} else if strings.Contains(cjk.Text, fmt.Sprintf("多%02d ", i)) {
			t.Fatalf("cjk excluded line %d leaked:\n%s", i, cjk.Text)
		}
	}
	if len(cjk.Text)+len(cjkLines[cjk.Shown])+1 <= maxMarkdownBytes {
		t.Fatalf("next cjk whole line would still fit after %d bytes", len(cjk.Text))
	}

	// A single oversized line cannot be included partially.
	huge := buildMarkdownExport(item, strings.Repeat("x", 2500), textsFor("en"), testTokenID, testTokenSecret)
	if huge.Shown != 0 || huge.Total != 1 || !huge.Truncated || !huge.HasContent {
		t.Fatalf("huge line export = %+v", huge)
	}
	if strings.Contains(huge.Text, "xxx") || len(huge.Text) > maxMarkdownBytes || utf8.RuneCountInString(huge.Text) > maxMarkdownRunes {
		t.Fatalf("huge line was partially exported or exceeded limits:\n%s", huge.Text)
	}
	hugeView := detailViewWithTokens(testUIRequest("en", 6), pageState{Mode: "detail", PageID: 42, ShowMarkdown: true}, item, strings.Repeat("x", 2500), testTokenID, testTokenSecret)
	if err := wire.CheckView(hugeView); err != nil {
		t.Fatal(err)
	}
	notice = findViewComponent(hugeView, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "0 of 1")
	})
	if notice == nil {
		t.Fatalf("zero-line notice missing: %+v", hugeView.Sections)
	}

	// Long titles and URLs are clipped or omitted while a short body still fits.
	longItem := page{
		ID: 48, BookID: 7, Name: strings.Repeat("字", 3000),
		URL: "https://example.com/" + strings.Repeat("a", 1200),
	}
	long := buildMarkdownExport(longItem, "short line", textsFor("en"), testTokenID, testTokenSecret)
	if len(long.Text) > maxMarkdownBytes || utf8.RuneCountInString(long.Text) > maxMarkdownRunes {
		t.Fatalf("long title export exceeds limits: %d bytes, %d runes", len(long.Text), utf8.RuneCountInString(long.Text))
	}
	if strings.Contains(long.Text, strings.Repeat("a", 1200)) || !strings.Contains(long.Text, "short line") || long.Shown != 1 {
		t.Fatalf("long title export = %+v", long)
	}
}

func TestMissingConfigUsesSecondaryTextBelowEmptyComponentVersion(t *testing.T) {
	a := newApp()
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		v, err := a.render(t.Context(), testUIRequest("en", version))
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		item := v.Sections[0].Items[0]
		if version >= minEmptyUIVersion {
			if item.Type != wire.ComponentEmpty || !strings.Contains(item.Title, "instance URL") {
				t.Fatalf("v%d empty config = %+v", version, item)
			}
		} else if item.Type != wire.ComponentText || item.Style != wire.TextStyleSecondary || !strings.Contains(item.Text, "instance URL") {
			t.Fatalf("v%d degraded config = %+v", version, item)
		}
	}
}

func TestDetailMarkdownExportUIVersionCompatibilityAndBudget(t *testing.T) {
	item := page{
		ID: 42, BookID: 7, Name: "Reading context",
		URL: "https://example.com/context",
	}
	var lines []string
	for i := range 200 {
		lines = append(lines, fmt.Sprintf("Line %03d %s", i, strings.Repeat("字", 20)))
	}
	body := strings.Join(lines, "\n")
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			v := detailViewWithTokens(testUIRequest(locale, version), pageState{Mode: "detail", BookID: 7, PageID: 42, ShowMarkdown: true}, item, body, testTokenID, testTokenSecret)
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if n := viewItemCount(v); n > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, n)
			}
			sec := markdownSectionView(v, locale)
			if sec == nil {
				t.Fatalf("%s v%d: markdown section missing", locale, version)
			}
			code := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findViewComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
			})
			if version >= minCodeUIVersion {
				if code == nil || code.Language != "markdown" || styled != nil {
					t.Fatalf("%s v%d: code component = %+v styled = %+v", locale, version, code, styled)
				}
			} else {
				if code != nil || styled == nil {
					t.Fatalf("%s v%d: code below version %d = %+v styled = %+v", locale, version, minCodeUIVersion, code, styled)
				}
			}
			exportText := sec.Items[0].Text
			if len(exportText) > maxMarkdownBytes || utf8.RuneCountInString(exportText) > maxMarkdownRunes {
				t.Fatalf("%s v%d: export exceeds bounds: %d bytes, %d runes", locale, version, len(exportText), utf8.RuneCountInString(exportText))
			}
			if version < minEmptyUIVersion && findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				t.Fatalf("%s v%d: empty component below version %d", locale, version, minEmptyUIVersion)
			}
		}
	}

	// Huge state fields are safely degraded in detail view state and stay within the wire limit.
	huge := strings.Repeat("x", 20000)
	bigState := pageState{Mode: "detail", BookID: 7, BookName: huge, PageID: 42, PageFilter: "draft", ShowMarkdown: true, DraftID: huge, Name: huge, Markdown: huge}
	v := detailViewWithTokens(testUIRequest("en", 6), bigState, item, body, testTokenID, testTokenSecret)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("detail view state = %d bytes", len(v.State))
	}
	st := decodeViewState(t, v)
	if st.Mode != "detail" || st.PageID != 42 || st.PageFilter != "draft" || !st.ShowMarkdown {
		t.Fatalf("degraded detail view state = %+v", st)
	}
}

func TestDetailMarkdownExportActionThroughApp(t *testing.T) {
	pages := []page{{
		ID: 42, BookID: 7, Name: "Reading context", Markdown: "# Reading context\n\nKeep the source context.",
		UpdatedAt: "2026-11-10T10:00:00Z",
	}}
	f := newPageViewFixture(t, pages)
	a := f.app()
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail",
		State:  ext.EncodeState(pageState{Mode: "pages", BookID: 7, BookName: "Reading", PageFilter: "published"}),
		Values: map[string]string{"id": "42"},
	}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail action: %v", err)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatal(err)
	}
	if markdownSectionView(detail.View, "en") != nil {
		t.Fatal("markdown export open before toggle")
	}
	if st := decodeViewState(t, detail.View); st.ShowMarkdown || st.PageFilter != "published" {
		t.Fatalf("initial detail state = %+v", st)
	}
	opened, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: detail.View.State,
	}})
	if err != nil || opened.View == nil {
		t.Fatalf("markdown open: %v", err)
	}
	if err := wire.CheckView(opened.View); err != nil {
		t.Fatal(err)
	}
	if markdownSectionView(opened.View, "en") == nil {
		t.Fatal("markdown export missing after toggle")
	}
	if st := decodeViewState(t, opened.View); !st.ShowMarkdown || st.PageFilter != "published" || st.PageID != 42 {
		t.Fatalf("opened detail state = %+v", st)
	}
	closed, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: opened.View.State,
	}})
	if err != nil || closed.View == nil {
		t.Fatalf("markdown close: %v", err)
	}
	if markdownSectionView(closed.View, "en") != nil || decodeViewState(t, closed.View).ShowMarkdown {
		t.Fatal("markdown export remained open after second toggle")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: ext.EncodeState(pageState{Mode: "pages", BookID: 7}),
	}}); err == nil {
		t.Fatal("markdown action accepted outside detail mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: ext.EncodeState(pageState{Mode: "detail"}),
	}}); err == nil {
		t.Fatal("markdown action accepted without a page")
	}
}
