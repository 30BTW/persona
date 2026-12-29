package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDetailMarkdownExportToggleAndContent(t *testing.T) {
	clearProxyEnv(t)
	a := &app{}
	req := uiReq("en", 6)
	item := raindrop{ID: 1, Title: "Reading context", Link: "https://example.com/context", Note: "Personal note line 1\nline 2"}
	hs := []highlight{
		{ID: "h1", Text: "Keep the source context.", Note: "Keep this for the next review."},
		{ID: "h2", Text: "Second line one\nSecond line two"},
	}

	item.Highlights = hs
	closed := a.detailView(req, pageState{Mode: "detail", Bookmark: 1, DraftID: "d1"}, item)
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := findComp(closed, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Show Markdown highlights" {
		t.Fatalf("closed markdown button = %+v", btn)
	}
	if markdownSection(closed) != nil {
		t.Fatal("markdown export shown before toggling")
	}

	open := a.detailView(req, pageState{Mode: "detail", Bookmark: 1, DraftID: "d1", ShowMarkdown: true}, item)
	if err := wire.CheckView(open); err != nil {
		t.Fatal(err)
	}
	btn = findComp(open, func(c wire.Component) bool {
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
		"https://example.com/context",
		"Note: Personal note line 1\nline 2",
		"> Keep the source context.",
		"Note: Keep this for the next review.",
		"> Second line one",
		"> Second line two",
	} {
		if !strings.Contains(code.Text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, code.Text)
		}
	}

	// No visible note or highlight means no toggle and no export even if the
	// state asks for one.
	none := a.detailView(req, pageState{Mode: "detail", Bookmark: 1, DraftID: "d1", ShowMarkdown: true},
		raindrop{ID: 1, Title: "Plain", Link: "https://example.com/plain"})
	if err := wire.CheckView(none); err != nil {
		t.Fatal(err)
	}
	if findComp(none, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil || markdownSection(none) != nil {
		t.Fatalf("plain detail exposed markdown export: %+v", none.Sections)
	}
	if decodeViewState(t, none).ShowMarkdown {
		t.Fatal("plain detail kept ShowMarkdown set")
	}

	// A personal note alone is enough to offer the export.
	noteOnly := a.detailView(req, pageState{Mode: "detail", Bookmark: 2, DraftID: "d1", ShowMarkdown: true},
		raindrop{ID: 2, Title: "Note only", Link: "https://example.com/note", Note: "Only note"})
	if err := wire.CheckView(noteOnly); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(noteOnly)
	if comp == nil || !strings.Contains(text, "# Note only") || !strings.Contains(text, "https://example.com/note") || !strings.Contains(text, "Note: Only note") {
		t.Fatalf("note-only export = %q", text)
	}
	if strings.Contains(text, "> ") {
		t.Fatalf("note-only export fabricated a blockquote:\n%s", text)
	}
	if findComp(noteOnly, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
	}) != nil {
		t.Fatal("note-only export showed a truncation notice")
	}

	// A highlight with only a note is visible in the detail page and exported
	// as a note block so the toggle is offered.
	noteHighlight := a.detailView(req, pageState{Mode: "detail", Bookmark: 3, DraftID: "d1", ShowMarkdown: true},
		raindrop{ID: 3, Title: "Note highlight", Link: "https://example.com/nh", Highlights: []highlight{{Text: "", Note: "my note"}}})
	if err := wire.CheckView(noteHighlight); err != nil {
		t.Fatal(err)
	}
	if findComp(noteHighlight, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) == nil {
		t.Fatal("note-only highlight hid the markdown toggle")
	}
	text, comp = markdownExportText(noteHighlight)
	if comp == nil || !strings.Contains(text, "Note: my note") {
		t.Fatalf("note-only highlight export = %q", text)
	}
}

func TestDetailMarkdownExportClearsSecretBearingLinks(t *testing.T) {
	clearProxyEnv(t)
	token := "rd_link_secret_token"
	items := []raindrop{
		{ID: 1, Title: "Query", Link: "https://example.com/a?access_token=" + token, Note: "n"},
		{ID: 2, Title: "Path", Link: "https://example.com/" + token, Note: "n"},
		{ID: 3, Title: "Creds", Link: "https://user:pass@example.com/private", Note: "n"},
	}
	for _, item := range items {
		md := buildMarkdownExport(item, token, textsFor("en"))
		if strings.Contains(md.Text, token) || strings.Contains(md.Text, "example.com/a?") ||
			strings.Contains(md.Text, "example.com/"+token) || strings.Contains(md.Text, "example.com/private") {
			t.Fatalf("export kept secret-bearing link for %d:\n%s", item.ID, md.Text)
		}
	}
	a := &app{api: newAPIClient("https://api.raindrop.io", token)}
	v := a.detailView(uiReq("en", 6), pageState{Mode: "detail", Bookmark: 1, DraftID: "d", ShowMarkdown: true}, items[0])
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), token) {
		t.Fatalf("detail view leaked link secret:\n%s", raw)
	}
	if findComp(v, func(c wire.Component) bool { return c.Type == wire.ComponentLink }) != nil {
		t.Fatal("detail view rendered a secret-bearing link")
	}
	mdText, _ := markdownExportText(v)
	if strings.Contains(mdText, token) || strings.Contains(mdText, "example.com/a") {
		t.Fatalf("detail markdown export kept secret-bearing link:\n%s", mdText)
	}
	safe := buildMarkdownExport(raindrop{ID: 4, Title: "Safe", Link: "https://example.com/safe", Note: "n"}, token, textsFor("en"))
	if !strings.Contains(safe.Text, "https://example.com/safe") {
		t.Fatalf("safe link missing:\n%s", safe.Text)
	}
	if got := bookmarkTitleRedacted(raindrop{ID: 5, Title: "", Link: "https://example.com/a?access_token=" + token, Domain: "example.com"}, token); got != "example.com" {
		t.Fatalf("title fallback = %q", got)
	}
}

func TestDetailMarkdownExportActionTogglesThroughApp(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setDetail(raindrop{ID: 501, Title: "Detail", Link: "https://example.com/detail", Note: "Note text",
		Highlights: []highlight{{ID: "h1", Text: "Quote", Note: "HNote"}}})
	f.setDetail(raindrop{ID: 502, Title: "Control only", Link: "https://example.com/c",
		Note: "\u202e\x00\u200b", Highlights: []highlight{{ID: "h1", Text: "\u202e\x00", Note: ""}, {ID: "h2", Text: ""}}})
	a := f.app(tagTestToken)
	req := uiReq("en", 6)

	v, err := a.page(t.Context(), req, pageState{Mode: "detail", Bookmark: 501, DraftID: "draft-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if markdownSection(v) != nil {
		t.Fatal("markdown export open before action")
	}
	if findComp(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown" && c.Title == "Show Markdown highlights"
	}) == nil {
		t.Fatalf("detail toggle missing: %+v", v.Sections)
	}
	st := decodeViewState(t, v)
	if st.ShowMarkdown {
		t.Fatalf("initial detail state = %+v", st)
	}

	act := withAction(req, "markdown", st, nil)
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
	st = decodeViewState(t, res.View)
	if !st.ShowMarkdown || st.Mode != "detail" || st.Bookmark != 501 {
		t.Fatalf("state after open = %+v", st)
	}

	res, err = a.action(t.Context(), withAction(req, "markdown", st, nil))
	if err != nil || res.View == nil {
		t.Fatalf("markdown close: %v", err)
	}
	if markdownSection(res.View) != nil || decodeViewState(t, res.View).ShowMarkdown {
		t.Fatal("markdown export still shown after collapse")
	}

	// Entering detail again resets the toggle; toggling outside detail is refused.
	entered := withAction(req, "detail", pageState{Mode: "list", ShowMarkdown: true}, map[string]string{"id": "501"})
	res, err = a.action(t.Context(), entered)
	if err != nil || decodeViewState(t, res.View).ShowMarkdown {
		t.Fatalf("detail did not reset markdown toggle: %+v %v", res, err)
	}
	if _, err := a.action(t.Context(), withAction(req, "markdown", pageState{Mode: "list"}, nil)); err == nil {
		t.Fatal("markdown action accepted in list mode")
	}
	if _, err := a.action(t.Context(), withAction(req, "markdown", pageState{Mode: "detail", Bookmark: 0}, nil)); err == nil {
		t.Fatal("markdown action accepted without a bookmark")
	}

	// Control-only highlights and note reset the toggle and expose no export.
	control, err := a.page(t.Context(), req, pageState{Mode: "detail", Bookmark: 502, DraftID: "draft-2", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(control); err != nil {
		t.Fatal(err)
	}
	if decodeViewState(t, control).ShowMarkdown {
		t.Fatalf("control-only content kept ShowMarkdown set: %+v", decodeViewState(t, control))
	}
	if markdownSection(control) != nil || findComp(control, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == "markdown"
	}) != nil {
		t.Fatalf("control-only content exposed markdown export: %+v", control.Sections)
	}
}

func TestDetailMarkdownExportRedactionPreservesNewlinesAndCleansControls(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.example:8080")
	token := "rd_md_secret/tok+1"
	a := &app{api: newAPIClient("https://api.raindrop.io", token)}
	item := raindrop{
		ID:    1,
		Title: "Title " + token + "\u202e\x00\ufeff",
		Link:  "https://user:pass@example.com/private",
		Note:  "Note line one " + token + "\nAuthorization: Bearer note-bearer-secret\nline three\u202e\u200b\x07 end",
		Highlights: []highlight{
			{ID: "h1", Text: "Quote " + token + "\nBasic YWxpY2U6cEBzcw==\nsecond quote line\u202e",
				Note: "hline1\nAuthorization: Basic cHJveHk6c2VjcmV0\nhline3"},
			{ID: "h2", Text: "Proxy user envuser p%20ss%40word", Note: "note " + url.QueryEscape(token)},
			{ID: "h3", Text: "\u202e\x00\u200b"},
			{ID: "h4", Text: "Tail line"},
		},
	}
	v := a.detailView(uiReq("en", 6), pageState{Mode: "detail", Bookmark: 1, DraftID: "d1", ShowMarkdown: true}, item)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(v)
	if comp == nil {
		t.Fatal("markdown export missing")
	}
	if len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes {
		t.Fatalf("markdown export too large: %d bytes, %d runes", len(text), utf8.RuneCountInString(text))
	}
	for _, leaked := range []string{
		token, url.QueryEscape(token), url.PathEscape(token), "user:pass", "example.com/private",
		"note-bearer-secret", "YWxpY2U6cEBzcw==", "cHJveHk6c2VjcmV0", "envuser", "p%20ss%40word",
		"p ss@word", "p+ss%40word", "p%20ss@word",
	} {
		if leaked != "" && strings.Contains(text, leaked) {
			t.Fatalf("markdown export leaked %q:\n%s", leaked, text)
		}
	}
	for _, bad := range []string{"\u202e", "\u200b", "\ufeff", "\x00", "\x07"} {
		if strings.Contains(text, bad) {
			t.Fatalf("markdown export kept control %q:\n%s", bad, text)
		}
	}
	for _, want := range []string{
		"# Title [REDACTED]",
		"Note: Note line one [REDACTED]\nAuthorization: Bearer [REDACTED]\nline three end",
		"> Quote [REDACTED]\n> Basic [REDACTED]\n> second quote line",
		"Note: hline1\nAuthorization: Basic [REDACTED]\nhline3",
		"> Proxy user [REDACTED] [REDACTED]",
		"Note: note [REDACTED]",
		"> Tail line",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "invisible quote") {
		t.Fatalf("invisible highlight was exported:\n%s", text)
	}
	if findComp(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
	}) != nil {
		t.Fatal("non-truncated export showed a truncation notice")
	}

	// A safe link is kept while a credential-bearing link is omitted.
	safe := buildMarkdownExport(raindrop{ID: 2, Title: "Safe", Link: "https://example.com/safe", Note: "x"}, token, textsFor("en"))
	if !strings.Contains(safe.Text, "https://example.com/safe") {
		t.Fatalf("safe link missing:\n%s", safe.Text)
	}
	unsafe := buildMarkdownExport(raindrop{ID: 3, Title: "Unsafe", Link: "https://user:pass@example.com/private", Note: "x"}, token, textsFor("en"))
	if strings.Contains(unsafe.Text, "example.com/private") || strings.Contains(unsafe.Text, "user:pass") {
		t.Fatalf("credential link exported:\n%s", unsafe.Text)
	}
}

func TestDetailMarkdownExportTruncatesAtWholeHighlightBoundaryAndLimits(t *testing.T) {
	clearProxyEnv(t)
	if maxMarkdownBytes != 2000 || maxMarkdownRunes != 2000 {
		t.Fatalf("markdown limits = %d bytes, %d runes, want 2000", maxMarkdownBytes, maxMarkdownRunes)
	}
	req := uiReq("en", 6)
	item := raindrop{ID: 1, Title: "多字节标题", Link: "https://example.com/multi"}
	var hs []highlight
	for i := range 40 {
		hs = append(hs, highlight{
			ID:   fmt.Sprintf("h%02d", i),
			Text: fmt.Sprintf("H%02d %s", i, strings.Repeat("字", 40)),
			Note: fmt.Sprintf("N%02d %s", i, strings.Repeat("注", 10)),
		})
	}
	item.Highlights = hs
	md := buildMarkdownExport(item, "", textsFor("en"))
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
	next := highlightBlock(strings.TrimSpace(cleanMultilineText(hs[md.Shown].Text)), strings.TrimSpace(cleanMultilineText(hs[md.Shown].Note)))
	if len(md.Text)+2+len(next) <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+2+utf8.RuneCountInString(next) <= maxMarkdownRunes {
		t.Fatalf("next whole block (%d bytes) would still fit after %d bytes", len(next), len(md.Text))
	}

	v := (&app{}).detailView(req, pageState{Mode: "detail", Bookmark: 1, DraftID: "d1", ShowMarkdown: true}, item)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice := findComp(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
	})
	if notice == nil || notice.Text != fmt.Sprintf(textsFor("en").markdownTruncated, md.Shown, md.Total) {
		t.Fatalf("truncation notice = %+v", notice)
	}

	// One oversized highlight cannot fit whole, so the export keeps zero and
	// says so honestly.
	huge := buildMarkdownExport(raindrop{ID: 1, Title: "Big", Link: "https://example.com/big",
		Highlights: []highlight{{Text: strings.Repeat("\U0001F600", 600)}}}, "", textsFor("en"))
	if huge.Shown != 0 || huge.Total != 1 || !huge.Truncated || len(huge.Text) > maxMarkdownBytes {
		t.Fatalf("oversized single highlight = %+v", huge)
	}
	if strings.Contains(huge.Text, "\U0001F600") {
		t.Fatalf("partial oversized highlight exported:\n%s", huge.Text)
	}
	v = (&app{}).detailView(req, pageState{Mode: "detail", Bookmark: 1, DraftID: "d1", ShowMarkdown: true},
		raindrop{ID: 1, Title: "Big", Link: "https://example.com/big", Highlights: []highlight{{Text: strings.Repeat("\U0001F600", 600)}}})
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if findComp(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Showing 0 of 1 highlights")
	}) == nil {
		t.Fatalf("zero-shown notice missing: %+v", v.Sections)
	}

	// Long titles and URLs stay within the byte cap while keeping a short highlight.
	long := buildMarkdownExport(raindrop{
		ID: 2, Title: strings.Repeat("字", 3000), Link: "https://example.com/" + strings.Repeat("a", 1200),
		Highlights: []highlight{{Text: "short"}},
	}, "", textsFor("en"))
	if len(long.Text) > maxMarkdownBytes || utf8.RuneCountInString(long.Text) > maxMarkdownRunes {
		t.Fatalf("long title export = %d bytes, %d runes", len(long.Text), utf8.RuneCountInString(long.Text))
	}
	if strings.Contains(long.Text, strings.Repeat("a", 1200)) {
		t.Fatal("overlong URL was included")
	}
	if !strings.Contains(long.Text, "> short") || long.Shown != 1 || long.Truncated {
		t.Fatalf("short highlight lost with long title: %+v", long)
	}

	// Four-byte emoji highlights are bounded by bytes while ASCII is bounded
	// by both bytes and characters.
	emojiItem := raindrop{ID: 3, Title: "Emoji", Link: "https://example.com/e", Note: strings.Repeat("\U0001F600", 100)}
	for i := range 30 {
		emojiItem.Highlights = append(emojiItem.Highlights, highlight{Text: fmt.Sprintf("E%02d %s", i, strings.Repeat("\U0001F600", 40))})
	}
	emojiMD := buildMarkdownExport(emojiItem, "", textsFor("en"))
	if len(emojiMD.Text) > maxMarkdownBytes || utf8.RuneCountInString(emojiMD.Text) > maxMarkdownRunes || !utf8.ValidString(emojiMD.Text) {
		t.Fatalf("emoji export = %d bytes, %d runes", len(emojiMD.Text), utf8.RuneCountInString(emojiMD.Text))
	}
	if !emojiMD.Truncated || emojiMD.Shown == 0 || emojiMD.Shown >= emojiMD.Total {
		t.Fatalf("emoji truncation = %+v", emojiMD)
	}
	if strings.Contains(emojiMD.Text, fmt.Sprintf("E%02d ", emojiMD.Shown)) {
		t.Fatalf("excluded emoji highlight leaked:\n%s", emojiMD.Text)
	}

	asciiItem := raindrop{ID: 4, Title: "Ascii", Link: "https://example.com/a"}
	for i := range 30 {
		asciiItem.Highlights = append(asciiItem.Highlights, highlight{Text: fmt.Sprintf("A%02d %s", i, strings.Repeat("x", 80))})
	}
	asciiMD := buildMarkdownExport(asciiItem, "", textsFor("en"))
	if len(asciiMD.Text) > maxMarkdownBytes || utf8.RuneCountInString(asciiMD.Text) > maxMarkdownRunes || !asciiMD.Truncated {
		t.Fatalf("ascii export = %d bytes, %d runes, truncated=%v", len(asciiMD.Text), utf8.RuneCountInString(asciiMD.Text), asciiMD.Truncated)
	}

	// An oversized personal note is clipped to the remaining budget instead of
	// pushing the export over the limit.
	noteMD := buildMarkdownExport(raindrop{ID: 5, Title: "Note", Link: "https://example.com/n",
		Note: strings.Repeat("字", 1000), Highlights: []highlight{{Text: "short"}}}, "", textsFor("en"))
	if len(noteMD.Text) > maxMarkdownBytes || utf8.RuneCountInString(noteMD.Text) > maxMarkdownRunes {
		t.Fatalf("huge note export = %d bytes, %d runes", len(noteMD.Text), utf8.RuneCountInString(noteMD.Text))
	}
	if !strings.Contains(noteMD.Text, "Note: ") || !strings.Contains(noteMD.Text, "…") {
		t.Fatalf("huge note was not clipped:\n%s", noteMD.Text)
	}
	if !noteMD.NoteTruncated {
		t.Fatal("huge note did not record NoteTruncated")
	}
	fitMD := buildMarkdownExport(raindrop{ID: 6, Title: "Fit", Link: "https://example.com/f",
		Note: strings.Repeat("字", 400), Highlights: []highlight{{Text: "short"}}}, "", textsFor("en"))
	if fitMD.Shown != 1 || fitMD.Truncated || fitMD.NoteTruncated || !strings.Contains(fitMD.Text, "> short") {
		t.Fatalf("note plus short highlight = %+v", fitMD)
	}
	noteView := (&app{}).detailView(req, pageState{Mode: "detail", Bookmark: 5, DraftID: "d", ShowMarkdown: true},
		raindrop{ID: 5, Title: "Note", Link: "https://example.com/n", Note: strings.Repeat("字", 1000), Highlights: []highlight{{Text: "short"}}})
	if err := wire.CheckView(noteView); err != nil {
		t.Fatal(err)
	}
	if findComp(noteView, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == textsFor("en").markdownNoteTruncated
	}) == nil {
		t.Fatalf("note truncation notice missing: %+v", noteView.Sections)
	}

	// Exact 2000-byte and 2000-rune boundaries: a block that brings the
	// export to 2000 bytes is kept, and one byte more is excluded whole.
	fitASCII := buildMarkdownExport(raindrop{ID: 7, Title: "A", Highlights: []highlight{{Text: strings.Repeat("x", 1991)}}}, "", textsFor("en"))
	if fitASCII.Shown != 1 || fitASCII.Truncated || len(fitASCII.Text) > 2000 || utf8.RuneCountInString(fitASCII.Text) > 2000 {
		t.Fatalf("2000-byte fitting export = %+v", fitASCII)
	}
	if !strings.Contains(fitASCII.Text, strings.Repeat("x", 1991)) {
		t.Fatalf("1991-byte highlight missing from boundary export")
	}
	overASCII := buildMarkdownExport(raindrop{ID: 7, Title: "A", Highlights: []highlight{{Text: strings.Repeat("x", 1992)}}}, "", textsFor("en"))
	if overASCII.Shown != 0 || !overASCII.Truncated || strings.Contains(overASCII.Text, "x") || len(overASCII.Text) > 2000 {
		t.Fatalf("2001-byte export = %+v", overASCII)
	}
	fitEmoji := buildMarkdownExport(raindrop{ID: 8, Title: "A", Highlights: []highlight{{Text: strings.Repeat("\U0001F600", 497)}}}, "", textsFor("en"))
	if fitEmoji.Shown != 1 || fitEmoji.Truncated || len(fitEmoji.Text) > 2000 || utf8.RuneCountInString(fitEmoji.Text) > 2000 {
		t.Fatalf("emoji fitting export = %+v", fitEmoji)
	}
	overEmoji := buildMarkdownExport(raindrop{ID: 8, Title: "A", Highlights: []highlight{{Text: strings.Repeat("\U0001F600", 498)}}}, "", textsFor("en"))
	if overEmoji.Shown != 0 || !overEmoji.Truncated || strings.Contains(overEmoji.Text, "\U0001F600") {
		t.Fatalf("emoji over-limit export = %+v", overEmoji)
	}
}

func TestDetailMarkdownExportUsesVersionedComponents(t *testing.T) {
	clearProxyEnv(t)
	item := raindrop{ID: 1, Title: "Versioned", Link: "https://example.com/v", Note: "Note",
		Highlights: []highlight{{Text: "Quote", Note: "HNote"}}}
	noteOnly := raindrop{ID: 2, Title: "Note only", Link: "https://example.com/n", Note: "Only note"}
	a := &app{}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiReq(locale, version)
			v := a.detailView(r, pageState{Mode: "detail", Bookmark: 1, DraftID: "d1", ShowMarkdown: true}, item)
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if n := viewComponentCount(v); n > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, n)
			}
			code := findComp(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findComp(v, func(c wire.Component) bool {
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
					t.Fatalf("%s v%d: code component used below UI version 4", locale, version)
				}
				if styled == nil || !strings.Contains(styled.Text, "> Quote") {
					t.Fatalf("%s v%d: code-styled text missing: %+v", locale, version, v.Sections)
				}
			}

			emptyView := a.detailView(r, pageState{Mode: "detail", Bookmark: 2, DraftID: "d2", ShowMarkdown: true}, noteOnly)
			if err := wire.CheckView(emptyView); err != nil {
				t.Fatalf("%s v%d note-only: %v", locale, version, err)
			}
			empty := findComp(emptyView, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
			textEmpty := findComp(emptyView, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && c.Text == tx.noHighlights
			})
			if version >= minEmptyUIVersion {
				if empty == nil || empty.Title != tx.noHighlights {
					t.Fatalf("%s v%d: empty component missing: %+v", locale, version, emptyView.Sections)
				}
			} else {
				if empty != nil {
					t.Fatalf("%s v%d: empty component used below UI version 3", locale, version)
				}
				if textEmpty == nil {
					t.Fatalf("%s v%d: secondary text empty fallback missing: %+v", locale, version, emptyView.Sections)
				}
			}

			missing, err := newApp().render(t.Context(), r)
			if err != nil {
				t.Fatalf("%s v%d missing token: %v", locale, version, err)
			}
			if err := wire.CheckView(missing); err != nil {
				t.Fatalf("%s v%d missing token CheckView: %v", locale, version, err)
			}
			missingEmpty := findComp(missing, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
			missingText := findComp(missing, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && c.Text == tx.missingToken
			})
			if version >= minEmptyUIVersion {
				if missingEmpty == nil || missingEmpty.Title != tx.missingToken {
					t.Fatalf("%s v%d: missing-token empty component = %+v", locale, version, missingEmpty)
				}
			} else if missingEmpty != nil || missingText == nil {
				t.Fatalf("%s v%d: missing-token fallback = %+v", locale, version, missing)
			}
		}
	}
}

func TestDetailMarkdownExportStaysWithinViewBudget(t *testing.T) {
	clearProxyEnv(t)
	req := uiReq("en", 6)
	item := raindrop{ID: 1, Title: "Budget", Link: "https://example.com/b", Note: strings.Repeat("note line\n", 500)}
	for i := range 100 {
		item.Highlights = append(item.Highlights, highlight{
			Text: strings.Repeat(fmt.Sprintf("highlight %d line\n", i), 10),
			Note: strings.Repeat("note ", 300),
		})
	}
	a := &app{}
	for _, show := range []bool{false, true} {
		v := a.detailView(req, pageState{Mode: "detail", Bookmark: 1, DraftID: "d1", ShowMarkdown: show}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("show=%v: %v", show, err)
		}
		if n := viewComponentCount(v); n > 300 {
			t.Fatalf("show=%v: %d components", show, n)
		}
		if show {
			text, _ := markdownExportText(v)
			if text == "" || len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes {
				t.Fatalf("markdown export length = %d bytes, %d runes", len(text), utf8.RuneCountInString(text))
			}
			if findComp(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
			}) == nil {
				t.Fatal("truncation notice missing for huge content")
			}
		}
	}
}

func TestTextComponentsLimitClipsOnlyWhenContentRemains(t *testing.T) {
	finalLine := strings.Repeat("b", 1900)
	exact := strings.Repeat("a\n", 79) + finalLine
	got := textComponentsLimit(exact, maxNoteItems)
	if len(got) != maxNoteItems {
		t.Fatalf("components = %d, want %d", len(got), maxNoteItems)
	}
	if got[len(got)-1].Text != finalLine {
		t.Fatalf("exact boundary component was clipped: %q", got[len(got)-1].Text)
	}

	trailingEmpty := strings.Repeat("a\n", 80)
	got = textComponentsLimit(trailingEmpty, maxNoteItems)
	if len(got) != maxNoteItems || got[len(got)-1].Text != "a" {
		t.Fatalf("trailing empty line caused false clipping: %+v", got[len(got)-1])
	}

	withMore := strings.Repeat("a\n", 80) + "tail"
	got = textComponentsLimit(withMore, maxNoteItems)
	if len(got) != maxNoteItems || !strings.HasSuffix(got[len(got)-1].Text, " […]") {
		t.Fatalf("remaining content was not disclosed: %+v", got[len(got)-1])
	}

	longFinal := strings.Repeat("a\n", 79) + strings.Repeat("b", 2500)
	got = textComponentsLimit(longFinal, maxNoteItems)
	if len(got) != maxNoteItems || !strings.HasSuffix(got[len(got)-1].Text, " […]") {
		t.Fatalf("long final line was not clipped: %+v", got[len(got)-1])
	}

	// The detail view note uses the same bounded splitter and must keep an
	// exact-boundary final line intact.
	noteView := (&app{}).detailView(uiReq("en", 6), pageState{Mode: "detail", Bookmark: 1, DraftID: "d1"},
		raindrop{ID: 1, Title: "Note boundary", Link: "https://example.com/nb", Note: exact})
	if err := wire.CheckView(noteView); err != nil {
		t.Fatal(err)
	}
	var noteSection *wire.Section
	for i := range noteView.Sections {
		if noteView.Sections[i].Title == textsFor("en").note {
			noteSection = &noteView.Sections[i]
		}
	}
	if noteSection == nil || len(noteSection.Items) != maxNoteItems {
		t.Fatalf("note section = %+v", noteSection)
	}
	if noteSection.Items[len(noteSection.Items)-1].Text != finalLine {
		t.Fatalf("detail note clipped an exact boundary: %q", noteSection.Items[len(noteSection.Items)-1].Text)
	}
}

func TestMarkdownExportLocalizesNotePrefixes(t *testing.T) {
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	expected := map[string]string{
		"en":      "Note: ",
		"zh-Hans": "笔记：",
		"ja":      "メモ：",
	}
	item := raindrop{
		ID:    1,
		Title: "Localized",
		Link:  "https://example.com/localized",
		Note:  "Personal note",
		Highlights: []highlight{
			{ID: "h1", Text: "Quote text", Note: "Highlight note"},
			{ID: "h2", Text: "", Note: "Only note"},
		},
	}
	a := &app{}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		prefix := tx.markdownNotePrefix
		if prefix != expected[locale] {
			t.Fatalf("%s prefix = %q, want %q", locale, prefix, expected[locale])
		}
		if locale == "ja" {
			if spacedJa.MatchString(prefix) || spacedJa.MatchString(prefix+"x") || spacedJa.MatchString("x"+prefix) {
				t.Fatalf("ja prefix violates the no-space rule: %q", prefix)
			}
		}
		md := buildMarkdownExport(item, "", tx)
		for _, want := range []string{
			prefix + "Personal note",
			"> Quote text",
			"\n" + prefix + "Highlight note\n",
			prefix + "Only note",
		} {
			if !strings.Contains(md.Text, want) {
				t.Fatalf("%s export missing %q:\n%s", locale, want, md.Text)
			}
		}
		if locale != "en" && strings.Contains(md.Text, "Note: ") {
			t.Fatalf("%s export kept the hardcoded English note prefix:\n%s", locale, md.Text)
		}
		if locale == "en" && !strings.Contains(md.Text, "Note: Personal note") {
			t.Fatalf("en export lost the English prefix:\n%s", md.Text)
		}

		// Detail view integration uses the same localized prefix.
		v := a.detailView(uiReq(locale, 6), pageState{Mode: "detail", Bookmark: 1, DraftID: "d1", ShowMarkdown: true}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s detail CheckView: %v", locale, err)
		}
		text, comp := markdownExportText(v)
		if comp == nil || !strings.Contains(text, prefix+"Personal note") || !strings.Contains(text, prefix+"Only note") {
			t.Fatalf("%s detail export = %q", locale, text)
		}
		if locale != "en" && strings.Contains(text, "Note: ") {
			t.Fatalf("%s detail export kept the English prefix:\n%s", locale, text)
		}
	}

	// A nil texts pointer falls back to English.
	fallback := buildMarkdownExport(item, "", nil)
	if !strings.Contains(fallback.Text, "Note: Personal note") || !strings.Contains(fallback.Text, "Note: Only note") {
		t.Fatalf("nil texts fallback = %q", fallback.Text)
	}
}

func TestMarkdownExportLocalizedPrefixUsesRealByteAndRuneBudget(t *testing.T) {
	cases := []struct {
		locale      string
		prefixBytes int
		prefixRunes int
	}{
		{"en", len("Note: "), utf8.RuneCountInString("Note: ")},
		{"zh-Hans", len("笔记："), utf8.RuneCountInString("笔记：")},
		{"ja", len("メモ："), utf8.RuneCountInString("メモ：")},
	}
	headerBytes := len("# A\n\n")
	headerRunes := utf8.RuneCountInString("# A\n\n")
	for _, tc := range cases {
		tx := textsFor(tc.locale)
		if len(tx.markdownNotePrefix) != tc.prefixBytes || utf8.RuneCountInString(tx.markdownNotePrefix) != tc.prefixRunes {
			t.Fatalf("%s prefix size = %d bytes, %d runes", tc.locale, len(tx.markdownNotePrefix), utf8.RuneCountInString(tx.markdownNotePrefix))
		}
		remBytes := 2000 - headerBytes - tc.prefixBytes - 2
		remRunes := 2000 - headerRunes - tc.prefixRunes - 2
		fitLen := min(remBytes, remRunes)
		fitNote := strings.Repeat("n", fitLen)
		fit := buildMarkdownExport(raindrop{ID: 1, Title: "A", Note: fitNote}, "", tx)
		if fit.NoteTruncated || len(fit.Text) > 2000 || utf8.RuneCountInString(fit.Text) > 2000 {
			t.Fatalf("%s fitting note = truncated=%v %d bytes %d runes", tc.locale, fit.NoteTruncated, len(fit.Text), utf8.RuneCountInString(fit.Text))
		}
		if !strings.Contains(fit.Text, tx.markdownNotePrefix+fitNote) {
			t.Fatalf("%s fitting note missing prefix or content", tc.locale)
		}
		overNote := strings.Repeat("n", fitLen+1)
		over := buildMarkdownExport(raindrop{ID: 1, Title: "A", Note: overNote}, "", tx)
		if !over.NoteTruncated || len(over.Text) > 2000 || utf8.RuneCountInString(over.Text) > 2000 {
			t.Fatalf("%s oversized note = truncated=%v %d bytes %d runes", tc.locale, over.NoteTruncated, len(over.Text), utf8.RuneCountInString(over.Text))
		}
		if strings.Contains(over.Text, overNote) {
			t.Fatalf("%s oversized note was not clipped", tc.locale)
		}

		// Note-only highlight blocks include the localized prefix in the block
		// budget as well.
		blockPrefix := tx.markdownNotePrefix
		blockFitLen := 2000 - headerBytes - len(blockPrefix) - 2
		blockFit := buildMarkdownExport(raindrop{ID: 2, Title: "A",
			Highlights: []highlight{{Text: "", Note: strings.Repeat("m", blockFitLen)}}}, "", tx)
		if blockFit.Shown != 1 || blockFit.Truncated || len(blockFit.Text) > 2000 || utf8.RuneCountInString(blockFit.Text) > 2000 {
			t.Fatalf("%s fitting note-only block = %+v", tc.locale, blockFit)
		}
		blockOver := buildMarkdownExport(raindrop{ID: 2, Title: "A",
			Highlights: []highlight{{Text: "", Note: strings.Repeat("m", blockFitLen+1)}}}, "", tx)
		if blockOver.Shown != 0 || !blockOver.Truncated || len(blockOver.Text) > 2000 || utf8.RuneCountInString(blockOver.Text) > 2000 {
			t.Fatalf("%s oversized note-only block = %+v", tc.locale, blockOver)
		}
	}
}
