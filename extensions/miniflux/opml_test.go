package main

import (
	"encoding/xml"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestOPMLLocalizedTruncationAllSkippedAndBoundaries(t *testing.T) {
	t.Run("localized truncation notice", func(t *testing.T) {
		f := newFeedTestServer(t)
		for i := 1; i <= 60; i++ {
			f.feeds = append(f.feeds, syntheticFeed(int64(i), fmt.Sprintf("長いタイトルのフィード%02d", i), "分類", "https://site.example.com", fmt.Sprintf("https://feed.example.com/rss/%02d", i), 0, 0, 0, false))
		}
		a := f.app()
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			txt := textsFor(locale)
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{View: "unread", OPML: true})
			if err != nil {
				t.Fatalf("%s: %v", locale, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s: %v", locale, err)
			}
			sec := v.Sections[len(v.Sections)-1]
			if sec.Title != txt.opmlTitle || len(sec.Items) != 2 {
				t.Fatalf("%s: section = %+v", locale, sec)
			}
			exp := buildOPMLWith(f.feeds, txt.opmlDocTitle, txt.opmlUncategorized)
			if !exp.Truncated || exp.Exported == 0 || exp.Exported >= exp.Total {
				t.Fatalf("%s: expected truncation: %+v", locale, exp)
			}
			if !strings.Contains(sec.Items[0].Text, fmt.Sprintf(txt.opmlTruncated, exp.Exported, exp.Total)) {
				t.Fatalf("%s: truncation notice missing: %q", locale, sec.Items[0].Text)
			}
			var doc parsedOPML
			if err := xml.Unmarshal([]byte(sec.Items[1].Text), &doc); err != nil || doc.Head.Title != txt.opmlDocTitle {
				t.Fatalf("%s: localized XML invalid: %v title=%q", locale, err, doc.Head.Title)
			}
			if countOPMLFeeds(doc.Body.Outlines) != exp.Exported {
				t.Fatalf("%s: parsed outlines mismatch", locale)
			}
		}
	})

	t.Run("all feeds skipped", func(t *testing.T) {
		f := newFeedTestServer(t)
		f.feeds = []feed{
			syntheticFeed(1, "Bad one", "Tech", "https://bad.example.com", "https://user:pass@bad.example.com/rss", 0, 0, 0, false),
			syntheticFeed(2, "Bad two", "Tech", "https://bad.example.com", "http://bad.example.com/rss", 0, 0, 0, false),
		}
		a := f.app()
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			txt := textsFor(locale)
			for ui := 1; ui <= 6; ui++ {
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui}}, pageState{View: "unread", OPML: true})
				if err != nil {
					t.Fatalf("%s ui=%d: %v", locale, ui, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s ui=%d: %v", locale, ui, err)
				}
				sec := v.Sections[len(v.Sections)-1]
				if sec.Title != txt.opmlTitle || len(sec.Items) != 1 {
					t.Fatalf("%s ui=%d: section = %+v", locale, ui, sec)
				}
				item := sec.Items[0]
				if ui >= 3 {
					if item.Type != wire.ComponentEmpty || item.Title != txt.opmlEmpty || !strings.Contains(item.Detail, fmt.Sprintf(txt.opmlSkipped, 2)) {
						t.Fatalf("%s ui=%d: empty item = %+v", locale, ui, item)
					}
				} else {
					if item.Type != wire.ComponentText || !strings.Contains(item.Text, txt.opmlEmpty) || !strings.Contains(item.Text, fmt.Sprintf(txt.opmlSkipped, 2)) {
						t.Fatalf("%s ui=%d: text fallback = %+v", locale, ui, item)
					}
				}
			}
		}
	})

	t.Run("exact boundary duplicates and CRLF", func(t *testing.T) {
		build := func(titleLen int) opmlExport {
			return buildOPML([]feed{syntheticFeed(1, strings.Repeat("T", titleLen), "Dup", "https://site.example.com", "https://feed.example.com/rss", 0, 0, 0, false)})
		}
		maxFit := -1
		for n := 500; n <= 1200; n++ {
			exp := build(n)
			if len(exp.XML) > maxOPMLBytes || utf8.RuneCountInString(exp.XML) > maxOPMLChars {
				t.Fatalf("title length %d produced oversized XML", n)
			}
			parseOPMLDocument(t, exp.XML)
			if !exp.Truncated && exp.Exported == 1 {
				maxFit = n
			}
		}
		if maxFit < 500 {
			t.Fatalf("no fitting title length found (maxFit=%d)", maxFit)
		}
		fit := build(maxFit)
		if !opmlFits(fit.XML) || fit.Exported != 1 || fit.Truncated {
			t.Fatalf("boundary fit = %+v", fit)
		}
		over := build(maxFit + 1)
		if over.Exported != 0 || !over.Truncated {
			t.Fatalf("boundary over = %+v", over)
		}
		parseOPMLDocument(t, over.XML)

		dup := buildOPML([]feed{
			syntheticFeed(1, "One\r\nLine", "Same", "https://one.example.com", "https://one.example.com/rss", 0, 0, 0, false),
			syntheticFeed(2, "Two", "Same", "https://two.example.com", "https://two.example.com/rss", 0, 0, 0, false),
		})
		doc := parseOPMLDocument(t, dup.XML)
		if len(doc.Body.Outlines) != 1 || len(doc.Body.Outlines[0].Children) != 2 {
			t.Fatalf("duplicate categories not merged: %+v", doc.Body.Outlines)
		}
		if strings.Contains(dup.XML, "\r") || strings.Contains(dup.XML, "One\r") {
			t.Fatalf("CRLF leaked into XML: %q", dup.XML)
		}
		if doc.Body.Outlines[0].Children[0].Title != "One  Line" {
			t.Fatalf("CRLF title = %q", doc.Body.Outlines[0].Children[0].Title)
		}
	})
}

type parsedOutline struct {
	Type     string          `xml:"type,attr"`
	Text     string          `xml:"text,attr"`
	Title    string          `xml:"title,attr"`
	XMLURL   string          `xml:"xmlUrl,attr"`
	HTMLURL  string          `xml:"htmlUrl,attr"`
	Children []parsedOutline `xml:"outline"`
}

type parsedOPML struct {
	XMLName xml.Name `xml:"opml"`
	Version string   `xml:"version,attr"`
	Head    struct {
		Title string `xml:"title"`
	} `xml:"head"`
	Body struct {
		Outlines []parsedOutline `xml:"outline"`
	} `xml:"body"`
}

func parseOPMLDocument(t *testing.T, doc string) parsedOPML {
	t.Helper()
	var out parsedOPML
	if err := xml.Unmarshal([]byte(doc), &out); err != nil {
		t.Fatalf("OPML is not valid XML: %v\n%s", err, doc)
	}
	if out.Version != "2.0" || out.Head.Title != "Miniflux subscriptions" {
		t.Fatalf("unexpected OPML root: %+v", out)
	}
	return out
}

func countOPMLFeeds(outlines []parsedOutline) int {
	n := 0
	for _, o := range outlines {
		if o.Type == "rss" {
			n++
		}
		n += countOPMLFeeds(o.Children)
	}
	return n
}

func TestSafeHTTPSLinkRejectsUnsafeURLs(t *testing.T) {
	for _, raw := range []string{"https://example.com", "https://example.com/feed?a=1&b=2", "https://sub.example.com:8443/path"} {
		if got := safeHTTPSLink(raw); got != raw {
			t.Fatalf("safe link %q rejected: %q", raw, got)
		}
	}
	for _, raw := range []string{
		"", "http://example.com", "HTTPS://example.com", "https://user:pass@example.com/rss",
		"https://example.com/a b", "https://example.com/\x00", "https://example.com/‮",
		"https://example.com/\\x", "https:///path", "javascript:alert(1)",
		" https://example.com", "https://example.com ",
		"https://ex\xffample.com/rss", "https://example.com/￿", "https://example.com/￾",
		"https://example.com/﷐",
	} {
		if got := safeHTTPSLink(raw); got != "" {
			t.Fatalf("unsafe link %q accepted as %q", raw, got)
		}
		if got := safeArticleLink(raw); got != "" {
			t.Fatalf("unsafe article link %q accepted as %q", raw, got)
		}
	}
}

func TestOPMLExportEscapesGroupsAndSkipsInvalidURLs(t *testing.T) {
	feeds := []feed{
		syntheticFeed(1, `A & B <tag> "q" 's'`, `Tech & "News"`, "https://site.example.com/?a=1&b=2", "https://feed.example.com/rss?a=1&b=2", 0, 0, 0, false),
		syntheticFeed(2, "Control\x00\u202eTitle\nLine", `Tech & "News"`, "http://insecure.example.com", "https://feed2.example.com/rss", 0, 0, 0, false),
		syntheticFeed(3, "Credential feed", "Personal", "https://personal.example.com", "https://user:pass@personal.example.com/rss", 0, 0, 0, false),
		syntheticFeed(4, "HTTP feed", "Personal", "https://http.example.com", "http://example.com/rss", 0, 0, 0, false),
		syntheticFeed(5, "Valid Personal", "Personal", "https://p.example.com", "https://p.example.com/rss", 0, 0, 0, false),
	}
	exp := buildOPML(feeds)
	if exp.Total != 3 || exp.Exported != 3 || exp.Skipped != 2 || exp.Truncated {
		t.Fatalf("unexpected counts: %+v", exp)
	}
	if exp.XML != buildOPML(feeds).XML {
		t.Fatal("OPML export is not deterministic")
	}
	for _, forbidden := range []string{"user:pass", "http://", "\x00", "\u202e", "<tag>"} {
		if strings.Contains(exp.XML, forbidden) {
			t.Fatalf("OPML contains forbidden %q:\n%s", forbidden, exp.XML)
		}
	}
	for _, want := range []string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<opml version="2.0">`,
		`text="A &amp; B &lt;tag&gt; &quot;q&quot; &apos;s&apos;"`,
		`title="A &amp; B &lt;tag&gt; &quot;q&quot; &apos;s&apos;"`,
		`text="Tech &amp; &quot;News&quot;"`,
		`xmlUrl="https://feed.example.com/rss?a=1&amp;b=2"`,
		`htmlUrl="https://site.example.com/?a=1&amp;b=2"`,
		`text="ControlTitle Line"`,
	} {
		if !strings.Contains(exp.XML, want) {
			t.Fatalf("missing %q in:\n%s", want, exp.XML)
		}
	}
	doc := parseOPMLDocument(t, exp.XML)
	if len(doc.Body.Outlines) != 2 {
		t.Fatalf("expected 2 category groups, got %+v", doc.Body.Outlines)
	}
	if doc.Body.Outlines[0].Text != "Personal" || doc.Body.Outlines[1].Text != `Tech & "News"` {
		t.Fatalf("groups not sorted or unescaped: %+v", doc.Body.Outlines)
	}
	if len(doc.Body.Outlines[0].Children) != 1 || doc.Body.Outlines[0].Children[0].Title != "Valid Personal" {
		t.Fatalf("personal group wrong: %+v", doc.Body.Outlines[0])
	}
	tech := doc.Body.Outlines[1].Children
	if len(tech) != 2 {
		t.Fatalf("tech group wrong: %+v", tech)
	}
	if tech[0].Title != `A & B <tag> "q" 's'` || tech[0].HTMLURL != "https://site.example.com/?a=1&b=2" || tech[0].XMLURL != "https://feed.example.com/rss?a=1&b=2" {
		t.Fatalf("escaped attributes did not decode back: %+v", tech[0])
	}
	if tech[1].Title != "ControlTitle Line" || tech[1].HTMLURL != "" {
		t.Fatalf("invalid site URL was not omitted: %+v", tech[1])
	}

	empty := buildOPML(nil)
	if empty.Total != 0 || empty.Exported != 0 || empty.Skipped != 0 || empty.Truncated {
		t.Fatalf("empty export counts: %+v", empty)
	}
	emptyDoc := parseOPMLDocument(t, empty.XML)
	if len(emptyDoc.Body.Outlines) != 0 {
		t.Fatalf("empty export has outlines: %+v", emptyDoc)
	}
}

func TestOPMLExportTruncatesWholeOutlinesAtLimits(t *testing.T) {
	t.Run("ascii limit", func(t *testing.T) {
		feeds := make([]feed, 0, 60)
		for i := 1; i <= 60; i++ {
			feeds = append(feeds, syntheticFeed(int64(i), fmt.Sprintf("Feed number %02d with a moderately long title", i), "Category", "https://site.example.com", fmt.Sprintf("https://feed.example.com/rss/%02d", i), 0, 0, 0, false))
		}
		exp := buildOPML(feeds)
		if !exp.Truncated || exp.Exported <= 0 || exp.Exported >= exp.Total || exp.Total != 60 {
			t.Fatalf("unexpected truncation state: %+v", exp)
		}
		if utf8.RuneCountInString(exp.XML) > maxOPMLChars || len(exp.XML) > maxOPMLBytes {
			t.Fatalf("OPML exceeds limit: runes=%d bytes=%d", utf8.RuneCountInString(exp.XML), len(exp.XML))
		}
		doc := parseOPMLDocument(t, exp.XML)
		if got := countOPMLFeeds(doc.Body.Outlines); got != exp.Exported {
			t.Fatalf("parsed outlines=%d exported=%d", got, exp.Exported)
		}
		if !strings.HasSuffix(exp.XML, opmlFooter) {
			t.Fatalf("truncated OPML does not end with complete footer:\n%s", exp.XML)
		}
		if strings.Count(exp.XML, "<outline type=\"rss\"") != exp.Exported {
			t.Fatalf("truncated OPML has partial outline:\n%s", exp.XML)
		}
	})

	t.Run("multibyte byte limit", func(t *testing.T) {
		feeds := make([]feed, 0, 40)
		for i := 1; i <= 40; i++ {
			title := strings.Repeat("読", 30) + fmt.Sprintf("-%02d", i)
			feeds = append(feeds, syntheticFeed(int64(i), title, "分類", "https://site.example.com", fmt.Sprintf("https://feed.example.com/rss/%02d", i), 0, 0, 0, false))
		}
		exp := buildOPML(feeds)
		if !exp.Truncated || exp.Exported <= 0 || exp.Exported >= exp.Total {
			t.Fatalf("unexpected multibyte truncation state: %+v", exp)
		}
		if len(exp.XML) > maxOPMLBytes {
			t.Fatalf("OPML bytes=%d exceeds %d", len(exp.XML), maxOPMLBytes)
		}
		if utf8.RuneCountInString(exp.XML) >= maxOPMLChars {
			t.Fatalf("expected byte limit to truncate before rune limit: runes=%d bytes=%d", utf8.RuneCountInString(exp.XML), len(exp.XML))
		}
		doc := parseOPMLDocument(t, exp.XML)
		if got := countOPMLFeeds(doc.Body.Outlines); got != exp.Exported {
			t.Fatalf("parsed outlines=%d exported=%d", got, exp.Exported)
		}
	})

	t.Run("fits without truncation", func(t *testing.T) {
		feeds := []feed{syntheticFeed(1, "Small feed", "Personal", "https://small.example.com", "https://small.example.com/rss", 0, 0, 0, false)}
		exp := buildOPML(feeds)
		if exp.Truncated || exp.Exported != 1 || exp.Total != 1 {
			t.Fatalf("small export marked truncated: %+v", exp)
		}
		if !opmlFits(exp.XML) {
			t.Fatalf("small export exceeds limits: %d %d", utf8.RuneCountInString(exp.XML), len(exp.XML))
		}
		parseOPMLDocument(t, exp.XML)
	})

	t.Run("oversized single outline stays valid", func(t *testing.T) {
		feeds := []feed{
			syntheticFeed(1, strings.Repeat("X", 4000), "Category", "https://site.example.com", "https://feed.example.com/rss", 0, 0, 0, false),
		}
		exp := buildOPML(feeds)
		if exp.Exported != 0 || exp.Total != 1 || !exp.Truncated {
			t.Fatalf("oversized outline state: %+v", exp)
		}
		if !opmlFits(exp.XML) {
			t.Fatalf("oversized outline XML exceeds limits")
		}
		doc := parseOPMLDocument(t, exp.XML)
		if len(doc.Body.Outlines) != 0 {
			t.Fatalf("oversized outline was partially written: %+v", doc.Body.Outlines)
		}
	})
}

func TestOPMLSectionRendersByUIVersionAndLocale(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{
		syntheticFeed(1, "Alpha feed", "Tech", "https://alpha.example.com", "https://alpha.example.com/rss", 1, 0, 0, false),
		syntheticFeed(2, "Bad feed", "Tech", "https://bad.example.com", "https://user:secret@bad.example.com/rss", 0, 0, 0, false),
		syntheticFeed(3, "No category", "", "https://nocat.example.com", "https://nocat.example.com/rss", 0, 0, 0, false),
	}
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		txt := textsFor(locale)
		for ui := 1; ui <= 6; ui++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui}}
			v, err := a.page(t.Context(), r, pageState{View: "unread", OPML: true})
			if err != nil {
				t.Fatalf("%s ui=%d: %v", locale, ui, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s ui=%d: %v", locale, ui, err)
			}
			var sec *wire.Section
			for i := range v.Sections {
				if v.Sections[i].Title == txt.opmlTitle {
					sec = &v.Sections[i]
					break
				}
			}
			if sec == nil {
				t.Fatalf("%s ui=%d: missing OPML section in %+v", locale, ui, v.Sections)
			}
			if len(sec.Items) != 2 {
				t.Fatalf("%s ui=%d: OPML section items = %d, want 2", locale, ui, len(sec.Items))
			}
			if sec.Items[0].Type != wire.ComponentText ||
				!strings.Contains(sec.Items[0].Text, fmt.Sprintf(txt.opmlSummary, 2, 2)) ||
				!strings.Contains(sec.Items[0].Text, fmt.Sprintf(txt.opmlSkipped, 1)) {
				t.Fatalf("%s ui=%d: status text = %+v", locale, ui, sec.Items[0])
			}
			xmlItem := sec.Items[1]
			if ui >= 4 {
				if xmlItem.Type != wire.ComponentCode || xmlItem.Language != "xml" {
					t.Fatalf("%s ui=%d: want code component, got %+v", locale, ui, xmlItem)
				}
			} else {
				if xmlItem.Type != wire.ComponentText || xmlItem.Style != wire.TextStyleCode {
					t.Fatalf("%s ui=%d: want text code fallback, got %+v", locale, ui, xmlItem)
				}
			}
			if len(xmlItem.Text) > maxOPMLBytes || utf8.RuneCountInString(xmlItem.Text) > maxOPMLChars {
				t.Fatalf("%s ui=%d: XML over limit", locale, ui)
			}
			var doc parsedOPML
			if err := xml.Unmarshal([]byte(xmlItem.Text), &doc); err != nil {
				t.Fatalf("%s ui=%d: invalid XML: %v", locale, ui, err)
			}
			if doc.Head.Title != txt.opmlDocTitle {
				t.Fatalf("%s ui=%d: doc title = %q want %q", locale, ui, doc.Head.Title, txt.opmlDocTitle)
			}
			if !strings.Contains(xmlItem.Text, `text="`+xmlEscapeAttr(txt.opmlUncategorized)+`"`) {
				t.Fatalf("%s ui=%d: localized uncategorized category missing:\n%s", locale, ui, xmlItem.Text)
			}
		}
	}

	f.mu.Lock()
	f.feeds = nil
	f.mu.Unlock()
	for ui := 1; ui <= 6; ui++ {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: ui}}
		v, err := a.page(t.Context(), r, pageState{View: "unread", OPML: true})
		if err != nil {
			t.Fatalf("empty ui=%d: %v", ui, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("empty ui=%d: %v", ui, err)
		}
		sec := v.Sections[len(v.Sections)-1]
		if sec.Title != textsFor("en").opmlTitle || len(sec.Items) != 1 {
			t.Fatalf("empty ui=%d section = %+v", ui, sec)
		}
		if ui >= 3 {
			if sec.Items[0].Type != wire.ComponentEmpty || sec.Items[0].Title != textsFor("en").opmlEmpty {
				t.Fatalf("empty ui=%d item = %+v", ui, sec.Items[0])
			}
		} else {
			if sec.Items[0].Type != wire.ComponentText || sec.Items[0].Text != textsFor("en").opmlEmpty {
				t.Fatalf("empty ui=%d item = %+v", ui, sec.Items[0])
			}
		}
	}
}

func TestOPMLActionTogglesAndRejectsDetailMode(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{syntheticFeed(1, "Alpha", "Tech", "https://alpha.example.com", "https://alpha.example.com/rss", 0, 0, 0, false)}
	f.entries = []entry{sampleEntry()}
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "opml"}}
	r.State = ext.EncodeState(pageState{View: "unread"})
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("open OPML failed: %v", err)
	}
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}}).DecodeState(&st); err != nil || !st.OPML || st.View != "unread" {
		t.Fatalf("OPML open state = %+v err=%v", st, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	r2 := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "opml", State: res.View.State}}
	res2, err := a.action(t.Context(), r2)
	if err != nil || res2.View == nil {
		t.Fatalf("close OPML failed: %v", err)
	}
	st = pageState{}
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: res2.View.State}}).DecodeState(&st); err != nil || st.OPML {
		t.Fatalf("OPML close state = %+v err=%v", st, err)
	}
	r3 := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "opml"}}
	r3.State = ext.EncodeState(pageState{Mode: "detail", EntryID: 42, DraftID: "draft-1"})
	if _, err := a.action(t.Context(), r3); err == nil {
		t.Fatal("OPML action accepted in detail mode")
	}
}
