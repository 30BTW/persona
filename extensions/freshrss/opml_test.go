package main

import (
	"encoding/xml"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type parsedOutline struct {
	Type     string          `xml:"type,attr"`
	Text     string          `xml:"text,attr"`
	Title    string          `xml:"title,attr"`
	XMLURL   string          `xml:"xmlUrl,attr"`
	HTMLURL  string          `xml:"htmlUrl,attr"`
	Outlines []parsedOutline `xml:"outline"`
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

func parseOPML(t *testing.T, raw string) parsedOPML {
	t.Helper()
	var doc parsedOPML
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("OPML is not well-formed XML: %v\n%s", err, raw)
	}
	return doc
}

func flattenOutlines(out []parsedOutline) []parsedOutline {
	var flat []parsedOutline
	for _, o := range out {
		if o.Type == "rss" {
			flat = append(flat, o)
		}
		flat = append(flat, flattenOutlines(o.Outlines)...)
	}
	return flat
}

func findSection(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func findComponentIn(v *wire.View, match func(wire.Component) bool) *wire.Component {
	for si := range v.Sections {
		for ci := range v.Sections[si].Items {
			if match(v.Sections[si].Items[ci]) {
				return &v.Sections[si].Items[ci]
			}
		}
	}
	return nil
}

func viewComponentCount(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func TestOPMLExportStandardShapeEscapingAndGrouping(t *testing.T) {
	subs := []subscription{
		{ID: "feed/1", Title: `A & B <tag> "q" 's'`, URL: "https://example.com/feed?a=1&b=2", HTMLURL: "https://example.com/site?x=1&y='2'", Categories: []subscriptionCategory{{Label: "News & <Updates>"}}},
		{ID: "feed/2", Title: "Ctl\x00\u202e\u200b Title\nline", URL: "https://two.example.com/rss", Categories: []subscriptionCategory{{Label: "News & <Updates>"}}},
		{ID: "feed/3", Title: "Plain Feed", URL: "HTTPS://three.example.com/atom", HTMLURL: "http://insecure.example.com/", Categories: []subscriptionCategory{{Label: "Reading"}}},
		{ID: "feed/4", Title: "", URL: "https://untitled.example.com/rss"},
		{ID: "feed/5", Title: "HTTP Only", URL: "http://plain.example.com/rss", HTMLURL: "https://plain.example.com/"},
		{ID: "feed/6", Title: "Credentials", URL: "https://user:pass@secret.example.com/rss"},
		{ID: "feed/7", Title: "Script", URL: "javascript:alert(1)"},
		{ID: "feed/8", Title: "Space", URL: "https://bad host.example.com/rss"},
		{ID: "feed/9", Title: "Bidi", URL: "https://bidi.example.com/\u202erss"},
		{ID: "feed/10", Title: "Empty URL", URL: ""},
		{ID: "feed/11", Title: "Overlong URL", URL: "https://long.example.com/" + strings.Repeat("a", maxOPMLURLLen)},
		{ID: "feed/12", Title: "Long Site", URL: "https://keep.example.com/rss", HTMLURL: "https://site.example.com/" + strings.Repeat("b", maxOPMLEscapedHTML+10)},
	}
	exp := buildOPML(subs)
	if exp.Skipped != 7 || exp.Total != 5 || exp.Shown != 5 || exp.Truncated {
		t.Fatalf("counts = %+v", exp)
	}
	if !strings.HasPrefix(exp.XML, `<?xml version="1.0" encoding="UTF-8"?>`) {
		t.Fatalf("XML header = %q", exp.XML[:min(len(exp.XML), 80)])
	}
	for _, raw := range []string{"&amp;", "&lt;tag&gt;", "&quot;q&quot;", "&apos;s&apos;", "&lt;Updates&gt;", "https://example.com/feed?a=1&amp;b=2", "https://example.com/site?x=1&amp;y=&apos;2&apos;"} {
		if !strings.Contains(exp.XML, raw) {
			t.Fatalf("escaped XML missing %q:\n%s", raw, exp.XML)
		}
	}
	for _, bad := range []string{"\x00", "\u202e", "\u200b", "user:pass", "http://", "javascript:", "secret.example.com"} {
		if strings.Contains(exp.XML, bad) {
			t.Fatalf("unsafe content %q in XML:\n%s", bad, exp.XML)
		}
	}
	doc := parseOPML(t, exp.XML)
	if doc.Version != "2.0" || doc.Head.Title == "" {
		t.Fatalf("doc = %+v", doc)
	}
	// Two categorized groups (News & <Updates>, Reading) sorted, then two
	// uncategorized feeds at root sorted by title.
	if len(doc.Body.Outlines) != 4 {
		t.Fatalf("root outlines = %+v", doc.Body.Outlines)
	}
	if doc.Body.Outlines[0].Type != "" || doc.Body.Outlines[0].Text != "News & <Updates>" || len(doc.Body.Outlines[0].Outlines) != 2 {
		t.Fatalf("first group = %+v", doc.Body.Outlines[0])
	}
	if doc.Body.Outlines[1].Text != "Reading" || len(doc.Body.Outlines[1].Outlines) != 1 {
		t.Fatalf("second group = %+v", doc.Body.Outlines[1])
	}
	if doc.Body.Outlines[2].Type != "rss" || doc.Body.Outlines[2].Text != "Long Site" || doc.Body.Outlines[2].HTMLURL != "" {
		t.Fatalf("first uncategorized outline = %+v", doc.Body.Outlines[2])
	}
	if doc.Body.Outlines[3].Type != "rss" || doc.Body.Outlines[3].XMLURL != "https://untitled.example.com/rss" || doc.Body.Outlines[3].Text != "untitled.example.com" {
		t.Fatalf("second uncategorized outline = %+v", doc.Body.Outlines[3])
	}
	flat := flattenOutlines(doc.Body.Outlines)
	if len(flat) != 5 {
		t.Fatalf("flat outlines = %+v", flat)
	}
	// Group entries are ordered by title; the special title survives round-trip.
	if flat[0].Text != `A & B <tag> "q" 's'` || flat[0].Title != flat[0].Text || flat[0].XMLURL != "https://example.com/feed?a=1&b=2" || flat[0].HTMLURL != "https://example.com/site?x=1&y='2'" {
		t.Fatalf("first outline = %+v", flat[0])
	}
	if flat[1].Text != "Ctl Title line" || flat[1].HTMLURL != "" {
		t.Fatalf("cleaned outline = %+v", flat[1])
	}
	if flat[2].Text != "Plain Feed" || flat[2].XMLURL != "https://three.example.com/atom" || flat[2].HTMLURL != "" {
		t.Fatalf("third outline = %+v", flat[2])
	}
	if flat[3].Text != "Long Site" || flat[3].HTMLURL != "" {
		t.Fatalf("long site outline = %+v", flat[3])
	}
	if flat[4].Text != "untitled.example.com" || flat[4].XMLURL != "https://untitled.example.com/rss" {
		t.Fatalf("untitled outline = %+v", flat[4])
	}
	if len(exp.XML) > maxOPMLBytes || utf8.RuneCountInString(exp.XML) > maxOPMLRunes {
		t.Fatalf("XML size = %d bytes %d runes", len(exp.XML), utf8.RuneCountInString(exp.XML))
	}

	// Legitimate joiners stay; BiDi and invisible format controls are removed.
	joined := buildOPML([]subscription{{
		ID:    "feed/1",
		Title: "\U0001F468\u200d\U0001F469\u200d\U0001F467 \u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645\u202e\u200b\U000E0020",
		URL:   "https://join.example.com/rss",
	}})
	if !strings.Contains(joined.XML, "\U0001F468\u200d\U0001F469\u200d\U0001F467") || !strings.Contains(joined.XML, "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645") {
		t.Fatalf("OPML lost legitimate joiner text:\n%s", joined.XML)
	}
	if strings.Contains(joined.XML, "\u202e") || strings.Contains(joined.XML, "\u200b") || strings.Contains(joined.XML, "\U000E0020") {
		t.Fatalf("OPML kept BiDi or invisible format:\n%s", joined.XML)
	}
}

func TestOPMLExportTruncatesAtWholeOutlineBoundary(t *testing.T) {
	var subs []subscription
	for i := range 60 {
		subs = append(subs, subscription{
			ID:      fmt.Sprintf("feed/%d", i+1),
			Title:   fmt.Sprintf("Feed %02d & notes", i+1),
			URL:     fmt.Sprintf("https://example.com/feed/%d?fmt=rss&v=1", i+1),
			HTMLURL: fmt.Sprintf("https://example.com/site/%d", i+1),
		})
	}
	exp := buildOPML(subs)
	if len(exp.XML) > maxOPMLBytes || utf8.RuneCountInString(exp.XML) > maxOPMLRunes {
		t.Fatalf("XML exceeds limit: %d bytes, %d runes", len(exp.XML), utf8.RuneCountInString(exp.XML))
	}
	if !exp.Truncated || exp.Shown == 0 || exp.Shown >= exp.Total || exp.Total != len(subs) {
		t.Fatalf("truncation = shown %d total %d truncated %v", exp.Shown, exp.Total, exp.Truncated)
	}
	doc := parseOPML(t, exp.XML)
	flat := flattenOutlines(doc.Body.Outlines)
	if len(flat) != exp.Shown {
		t.Fatalf("parsed %d outlines, shown %d", len(flat), exp.Shown)
	}
	// Every group that appears is properly closed and non-empty.
	for _, root := range doc.Body.Outlines {
		if root.Type != "rss" && len(root.Outlines) == 0 {
			t.Fatalf("empty or unclosed group: %+v", root)
		}
	}
	// The next whole outline does not fit: feeds sort by title in index order,
	// so the largest prefix that fits whole has exactly exp.Shown feeds and one
	// more feed truncates back to it without breaking an outline.
	n := exp.Shown
	fit := buildOPML(subs[:n])
	if fit.Truncated || fit.Shown != n {
		t.Fatalf("prefix of %d did not fit whole: %+v", n, fit)
	}
	if fit.XML != exp.XML {
		t.Fatalf("prefix XML differs from truncated export")
	}
	over := buildOPML(subs[:n+1])
	if !over.Truncated || over.Shown != n || over.XML != exp.XML {
		t.Fatalf("one more outline (%d) did not truncate back to %d: shown %d truncated %v", n+1, n, over.Shown, over.Truncated)
	}
	// The notice in the page view names exported and total counts and the limit.
	f := newFeedsServer(t, subs)
	v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{View: "unread", ShowOPML: true})
	if err != nil {
		t.Fatal(err)
	}
	notice := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, fmt.Sprintf("Showing %d of %d subscriptions", exp.Shown, exp.Total))
	})
	if notice == nil || !strings.Contains(notice.Text, "2000") {
		t.Fatalf("truncation notice missing: %+v", v.Sections)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}

	// CJK titles hit the byte cap before the rune cap; the document still fits
	// both limits and remains well-formed.
	var cjk []subscription
	for i := range 30 {
		cjk = append(cjk, subscription{
			ID:    fmt.Sprintf("feed/%d", i+1),
			Title: strings.Repeat("字", 80) + fmt.Sprint(i),
			URL:   fmt.Sprintf("https://cjk.example.com/%d", i+1),
		})
	}
	cjkExp := buildOPML(cjk)
	if len(cjkExp.XML) > maxOPMLBytes || utf8.RuneCountInString(cjkExp.XML) > maxOPMLRunes {
		t.Fatalf("CJK XML exceeds limit: %d bytes %d runes", len(cjkExp.XML), utf8.RuneCountInString(cjkExp.XML))
	}
	if !cjkExp.Truncated || cjkExp.Shown == 0 {
		t.Fatalf("CJK truncation = %+v", cjkExp)
	}
	parseOPML(t, cjkExp.XML)

	// One maximum-size valid feed still fits inside the 2000 limits.
	single := []subscription{{
		ID:      "feed/1",
		Title:   strings.Repeat("字", maxOPMLTitleRunes),
		URL:     "https://example.com/" + strings.Repeat("a", maxOPMLEscapedURL-len("https://example.com/")),
		HTMLURL: "https://s.example.com/" + strings.Repeat("b", 200),
	}}
	one := buildOPML(single)
	if one.Truncated || one.Shown != 1 || one.Total != 1 {
		t.Fatalf("single max feed = %+v", one)
	}
	if len(one.XML) > maxOPMLBytes || utf8.RuneCountInString(one.XML) > maxOPMLRunes {
		t.Fatalf("single max XML size = %d bytes %d runes", len(one.XML), utf8.RuneCountInString(one.XML))
	}
	parseOPML(t, one.XML)

	// The same maximum-size feed inside a maximum-length category group also
	// fits inside the 2000 limits.
	grouped := []subscription{{
		ID:         "feed/1",
		Title:      strings.Repeat("字", maxOPMLTitleRunes),
		URL:        "https://example.com/" + strings.Repeat("a", maxOPMLEscapedURL-len("https://example.com/")),
		HTMLURL:    "https://s.example.com/" + strings.Repeat("b", 200),
		Categories: []subscriptionCategory{{Label: strings.Repeat("群", maxOPMLGroupRunes)}},
	}}
	groupedExp := buildOPML(grouped)
	if groupedExp.Truncated || groupedExp.Shown != 1 || groupedExp.Total != 1 {
		t.Fatalf("grouped single max feed = %+v", groupedExp)
	}
	if len(groupedExp.XML) > maxOPMLBytes || utf8.RuneCountInString(groupedExp.XML) > maxOPMLRunes {
		t.Fatalf("grouped single max XML size = %d bytes %d runes", len(groupedExp.XML), utf8.RuneCountInString(groupedExp.XML))
	}
	parseOPML(t, groupedExp.XML)
}

func TestOPMLViewUIVersionsAndCheckView(t *testing.T) {
	subs := sampleSubscriptions()
	f := newFeedsServer(t, subs)
	f.articles = samplePageArticles()
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			v, err := a.page(t.Context(), r, pageState{View: "unread", ShowOPML: true})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if n := viewComponentCount(v); n > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, n)
			}
			opmlSec := findSection(v, tx.opmlTitle)
			if opmlSec == nil || len(opmlSec.Items) == 0 {
				t.Fatalf("%s v%d: OPML section missing: %+v", locale, version, v.Sections)
			}
			code := findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findComponentIn(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
			})
			if version >= 4 {
				if code == nil || code.Language != "xml" || !strings.HasPrefix(code.Text, "<?xml") {
					t.Fatalf("%s v%d: code component missing: %+v", locale, version, opmlSec.Items)
				}
				if styled != nil {
					t.Fatalf("%s v%d: code-styled text used on modern UI", locale, version)
				}
			} else {
				if code != nil {
					t.Fatalf("%s v%d: code component used on old UI", locale, version)
				}
				if styled == nil || !strings.HasPrefix(styled.Text, "<?xml") {
					t.Fatalf("%s v%d: code-styled text missing: %+v", locale, version, opmlSec.Items)
				}
			}
			if !strings.Contains(opmlSec.Items[0].Text, `version="2.0"`) {
				t.Fatalf("%s v%d: OPML text malformed", locale, version)
			}
			// The skipped notice names the one subscription without a valid https feed URL.
			skipped := findComponentIn(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Text == fmt.Sprintf(tx.opmlSkipped, 2)
			})
			if skipped == nil {
				t.Fatalf("%s v%d: skipped notice missing: %+v", locale, version, opmlSec.Items)
			}
			// The toggle button reads show/hide according to the state.
			hideBtn := findComponentIn(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "opml"
			})
			if hideBtn == nil || hideBtn.Title != tx.hideOPML {
				t.Fatalf("%s v%d: hide OPML button = %+v", locale, version, hideBtn)
			}
			closed, err := a.page(t.Context(), r, pageState{View: "unread"})
			if err != nil {
				t.Fatalf("%s v%d closed: %v", locale, version, err)
			}
			if findSection(closed, tx.opmlTitle) != nil {
				t.Fatalf("%s v%d: OPML section shown while closed", locale, version)
			}
			showBtn := findComponentIn(closed, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "opml"
			})
			if showBtn == nil || showBtn.Title != tx.showOPML {
				t.Fatalf("%s v%d: show OPML button = %+v", locale, version, showBtn)
			}
			// Feed filter controls follow the segmented version boundary.
			seg := findComponentIn(closed, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= 2 {
				if seg == nil || seg.Name != "feed" || len(seg.Choices) < 2 || len(seg.Choices) > 5 {
					t.Fatalf("%s v%d: feed segmented control = %+v", locale, version, seg)
				}
				for _, ch := range seg.Choices {
					if ch.Title == "" || utf8.RuneCountInString(ch.Title) > 12 {
						t.Fatalf("%s v%d: choice title %q exceeds 12 runes", locale, version, ch.Title)
					}
				}
			} else {
				if seg != nil {
					t.Fatalf("%s v%d: segmented control on UI version 1", locale, version)
				}
				feedBtn := findComponentIn(closed, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, "feed:")
				})
				if feedBtn == nil {
					t.Fatalf("%s v%d: feed button missing", locale, version)
				}
			}
		}
	}
}

func TestOPMLViewEmptyStateUsesVersionedEmptyComponent(t *testing.T) {
	// Every subscription lacks a valid https feed URL.
	subs := []subscription{
		{ID: "feed/1", Title: "HTTP", URL: "http://plain.example.com/rss"},
		{ID: "feed/2", Title: "Creds", URL: "https://user:pass@secret.example.com/rss"},
	}
	f := newFeedsServer(t, subs)
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			v, err := a.page(t.Context(), r, pageState{View: "unread", ShowOPML: true})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if version < 3 && findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
				t.Fatalf("%s v%d: ComponentEmpty used before UI version 3", locale, version)
			}
			opmlSec := findSection(v, tx.opmlTitle)
			if opmlSec == nil {
				t.Fatalf("%s v%d: OPML section missing", locale, version)
			}
			if findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode }) != nil {
				t.Fatalf("%s v%d: empty export drew code", locale, version)
			}
			empty := findComponentIn(v, func(c wire.Component) bool {
				return (c.Type == wire.ComponentEmpty && c.Title == tx.noOPMLSubscriptions) ||
					(c.Type == wire.ComponentText && c.Text == tx.noOPMLSubscriptions)
			})
			if empty == nil {
				t.Fatalf("%s v%d: empty state missing: %+v", locale, version, opmlSec.Items)
			}
			if version >= 3 {
				if empty.Type != wire.ComponentEmpty {
					t.Fatalf("%s v%d: expected ComponentEmpty, got %+v", locale, version, empty)
				}
			} else if empty.Type != wire.ComponentText || empty.Style != wire.TextStyleSecondary {
				t.Fatalf("%s v%d: expected secondary text, got %+v", locale, version, empty)
			}
			skipped := findComponentIn(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Text == fmt.Sprintf(tx.opmlSkipped, 2)
			})
			if skipped == nil {
				t.Fatalf("%s v%d: skipped notice missing", locale, version)
			}
		}
	}
}

func TestOPMLToggleActionThroughApp(t *testing.T) {
	f := newFeedsServer(t, sampleSubscriptions())
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	toggle := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "opml"
	})
	if toggle == nil {
		t.Fatal("OPML toggle missing")
	}
	pressAction := func(state string, action string, values map[string]string) (*wire.ActionResult, error) {
		return a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: action, State: state, Values: values,
		}})
	}
	res, err := pressAction(v.State, "opml", nil)
	if err != nil || res.View == nil {
		t.Fatalf("opml open: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if findSection(res.View, textsFor("en").opmlTitle) == nil {
		t.Fatalf("OPML section missing after open: %+v", res.View.Sections)
	}
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}}).DecodeState(&st); err != nil || !st.ShowOPML || st.Mode != "" {
		t.Fatalf("state after open = %+v, %v", st, err)
	}
	res, err = pressAction(res.View.State, "opml", nil)
	if err != nil || res.View == nil {
		t.Fatalf("opml close: %+v %v", res, err)
	}
	if findSection(res.View, textsFor("en").opmlTitle) != nil {
		t.Fatal("OPML section still shown after close")
	}
	var closedState pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}}).DecodeState(&closedState); err != nil || closedState.ShowOPML {
		t.Fatalf("state after close = %+v, %v", closedState, err)
	}
	for _, mode := range []string{"detail", "subscriptions"} {
		bad := ext.EncodeState(pageState{Mode: mode, ShowOPML: true})
		if _, err := pressAction(bad, "opml", nil); err == nil {
			t.Fatalf("opml action accepted in %s mode", mode)
		}
	}
	// A malformed state type is refused.
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: `{"x":"yes"}`}}); err == nil {
		t.Fatal("malformed show-opml state accepted")
	}
}

// TestOPMLExportProperty drives deterministic seeded subscription sets through
// the OPML builder, asserting determinism, well-formed XML, strict 2000
// character and byte limits, whole-outline truncation consistency and counts.
// Explicit counters keep the generator from being vacuous.
func TestOPMLExportProperty(t *testing.T) {
	const seeds = 16
	titles := []string{
		"Plain", "A & B", `Quote "x" 'y'`, "Brackets <z>", "Ctl\x00\u202e\u200b Title",
		"日本語のフィード", "Long " + strings.Repeat("x", 240), "",
	}
	cats := []string{"News", "news", "Tech & More", "Reading", "日記", ""}
	urls := []string{
		"https://one.example.com/rss",
		"https://two.example.com/feed?a=1&b=2",
		"http://insecure.example.com/rss",
		"https://user:pass@secret.example.com/rss",
		"HTTPS://Three.example.com/atom",
		"https://long.example.com/" + strings.Repeat("p", 900),
		"",
	}
	var (
		truncatedCases, skippedCases, groupedCases, ungroupedCases int
		emptyCases, escapedCases, fullFitCases, totalOutlines      int
	)
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(seed+411), uint64(seed*29+5)))
		n := rng.IntN(50)
		if seed == 0 {
			n = 0
		}
		var subs []subscription
		for i := range n {
			s := subscription{
				ID:      fmt.Sprintf("feed/%d", i+1),
				Title:   titles[rng.IntN(len(titles))],
				URL:     urls[rng.IntN(len(urls))],
				HTMLURL: urls[rng.IntN(len(urls))],
			}
			if c := cats[rng.IntN(len(cats))]; c != "" {
				s.Categories = []subscriptionCategory{{Label: c}}
			}
			subs = append(subs, s)
		}
		first := buildOPML(subs)
		second := buildOPML(subs)
		if first != second {
			t.Fatalf("seed %d: OPML output is not deterministic", seed)
		}
		if len(first.XML) > maxOPMLBytes || utf8.RuneCountInString(first.XML) > maxOPMLRunes {
			t.Fatalf("seed %d: XML exceeds limit: %d bytes %d runes", seed, len(first.XML), utf8.RuneCountInString(first.XML))
		}
		if first.Total+first.Skipped != len(subs) {
			t.Fatalf("seed %d: total %d + skipped %d != %d", seed, first.Total, first.Skipped, len(subs))
		}
		if first.Truncated != (first.Shown < first.Total) {
			t.Fatalf("seed %d: truncated %v shown %d total %d", seed, first.Truncated, first.Shown, first.Total)
		}
		if first.Total > 0 && first.Shown < 1 {
			t.Fatalf("seed %d: exportable feeds produced zero outlines", seed)
		}
		doc := parseOPML(t, first.XML)
		if doc.Version != "2.0" {
			t.Fatalf("seed %d: version %q", seed, doc.Version)
		}
		flat := flattenOutlines(doc.Body.Outlines)
		if len(flat) != first.Shown {
			t.Fatalf("seed %d: parsed %d outlines, shown %d", seed, len(flat), first.Shown)
		}
		totalOutlines += len(flat)
		for _, o := range flat {
			if o.Type != "rss" || o.Text == "" || o.XMLURL == "" || !strings.HasPrefix(o.XMLURL, "https://") {
				t.Fatalf("seed %d: malformed outline %+v", seed, o)
			}
		}
		for _, bad := range []string{"\x00", "\u202e", "\u200b", "user:pass", "http://"} {
			if strings.Contains(first.XML, bad) {
				t.Fatalf("seed %d: unsafe content %q in XML", seed, bad)
			}
		}
		if strings.Contains(first.XML, "&amp;") || strings.Contains(first.XML, "&lt;") || strings.Contains(first.XML, "&quot;") || strings.Contains(first.XML, "&apos;") {
			escapedCases++
		}
		if first.Truncated {
			truncatedCases++
		} else if first.Total > 0 {
			fullFitCases++
		}
		if first.Skipped > 0 {
			skippedCases++
		}
		if first.Total == 0 {
			emptyCases++
		}
		for _, root := range doc.Body.Outlines {
			if root.Type == "rss" {
				ungroupedCases++
			} else if len(root.Outlines) > 0 {
				groupedCases++
			}
		}
	}
	if truncatedCases == 0 || skippedCases == 0 || groupedCases == 0 || ungroupedCases == 0 ||
		emptyCases == 0 || escapedCases == 0 || fullFitCases == 0 || totalOutlines == 0 {
		t.Fatalf("vacuous OPML property run: trunc=%d skip=%d group=%d ungroup=%d empty=%d escaped=%d fit=%d outlines=%d",
			truncatedCases, skippedCases, groupedCases, ungroupedCases, emptyCases, escapedCases, fullFitCases, totalOutlines)
	}
}

func TestOPMLNoticeFormattingAcrossLocales(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		trunc := fmt.Sprintf(tx.opmlTruncated, 3, 9)
		if !strings.Contains(trunc, "3") || !strings.Contains(trunc, "9") || !strings.Contains(trunc, "2000") {
			t.Fatalf("%s truncation notice = %q", locale, trunc)
		}
		skip := fmt.Sprintf(tx.opmlSkipped, 2)
		if !strings.Contains(skip, "2") {
			t.Fatalf("%s skipped notice = %q", locale, skip)
		}
	}
}

func samplePageArticles() []article {
	var out []article
	for i := range 2 {
		item := sampleArticle()
		item.ID = fmt.Sprintf("tag:google.com,2005:reader/item/%016x", i+1)
		item.Title = fmt.Sprintf("Beta article %d", i+1)
		item.Origin.StreamID = "feed/1"
		item.Origin.Title = "Beta Feed"
		out = append(out, item)
	}
	item := sampleArticle()
	item.ID = "tag:google.com,2005:reader/item/000000000000000a"
	item.Title = "Alpha article"
	item.Origin.StreamID = "feed/2"
	item.Origin.Title = "alpha feed"
	out = append(out, item)
	return out
}

// assertStrictXML10 decodes raw with encoding/xml in strict mode and verifies
// every rune belongs to the XML 1.0 Char production, so the generated document
// is provably legal XML 1.0.
func assertStrictXML10(t *testing.T, raw string) parsedOPML {
	t.Helper()
	for i, r := range raw {
		ok := r == '\t' || r == '\n' || r == '\r' ||
			(r >= 0x20 && r <= 0xD7FF) ||
			(r >= 0xE000 && r <= 0xFFFD) ||
			(r >= 0x10000 && r <= 0x10FFFF)
		if !ok {
			t.Fatalf("XML contains illegal XML 1.0 rune U+%04X at byte %d:\n%s", r, i, raw)
		}
	}
	if strings.ContainsRune(raw, 0xFFFE) || strings.ContainsRune(raw, 0xFFFF) {
		t.Fatalf("XML contains XML 1.0 noncharacter:\n%s", raw)
	}
	dec := xml.NewDecoder(strings.NewReader(raw))
	dec.Strict = true
	var doc parsedOPML
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("strict encoding/xml decode failed: %v\n%s", err, raw)
	}
	if tok, err := dec.Token(); err != io.EOF {
		t.Fatalf("trailing XML token %v, %v", tok, err)
	}
	if doc.Version != "2.0" {
		t.Fatalf("OPML version = %q", doc.Version)
	}
	return doc
}

func TestOPMLRejectsXMLInvalidURLRunes(t *testing.T) {
	subs := []subscription{
		{ID: "feed/1", Title: "Invalid Path Feed", URL: "https://bad.example.com/rss\ufffe"},
		{ID: "feed/2", Title: "Invalid Query Feed", URL: "https://bad.example.com/rss?q=\uffff"},
		{ID: "feed/3", Title: "Invalid Site Path", URL: "https://good.example.com/rss", HTMLURL: "https://site.example.com/page\ufffe"},
		{ID: "feed/4", Title: "Invalid Site Query", URL: "https://good.example.com/rss?x=1&y=2", HTMLURL: "https://site.example.com/?a=\uffff"},
		{ID: "feed/5", Title: "Valid Unicode Feed", URL: "https://valid.example.com/rss\ufffd?q=%E2%9C%93&name=ok", HTMLURL: "https://valid.example.com/\ufffd"},
	}
	exp := buildOPML(subs)
	if exp.Skipped != 2 || exp.Total != 3 || exp.Shown != 3 || exp.Truncated {
		t.Fatalf("counts = %+v", exp)
	}
	doc := assertStrictXML10(t, exp.XML)
	flat := flattenOutlines(doc.Body.Outlines)
	if len(flat) != 3 {
		t.Fatalf("outlines = %+v", flat)
	}
	byURL := map[string]parsedOutline{}
	for _, o := range flat {
		byURL[o.XMLURL] = o
	}
	for _, bad := range []string{"https://bad.example.com/rss\ufffe", "https://bad.example.com/rss?q=\uffff"} {
		if _, ok := byURL[bad]; ok {
			t.Fatalf("invalid xmlUrl exported: %q", bad)
		}
		if strings.Contains(exp.XML, bad) {
			t.Fatalf("invalid URL text present in XML: %q", bad)
		}
	}
	// An invalid htmlUrl is omitted without altering the valid xmlUrl.
	if o, ok := byURL["https://good.example.com/rss"]; !ok || o.HTMLURL != "" || o.Text != "Invalid Site Path" {
		t.Fatalf("invalid htmlUrl path handling = %+v ok=%v", o, ok)
	}
	if o, ok := byURL["https://good.example.com/rss?x=1&y=2"]; !ok || o.HTMLURL != "" || o.Text != "Invalid Site Query" {
		t.Fatalf("invalid htmlUrl query handling = %+v ok=%v", o, ok)
	}
	// A valid URL containing legal U+FFFD is preserved exactly, not stripped.
	if o, ok := byURL["https://valid.example.com/rss\ufffd?q=%E2%9C%93&name=ok"]; !ok || o.HTMLURL != "https://valid.example.com/\ufffd" {
		t.Fatalf("valid unicode URL altered = %+v ok=%v", o, ok)
	}
	for _, r := range []rune{0xFFFE, 0xFFFF} {
		if strings.ContainsRune(exp.XML, r) {
			t.Fatalf("XML kept U+%04X", r)
		}
	}

	// The list page notice counts the two skipped feeds and its code text is
	// also strictly valid XML 1.0.
	f := newFeedsServer(t, subs)
	v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{View: "unread", ShowOPML: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	sec := findSection(v, textsFor("en").opmlTitle)
	if sec == nil || len(sec.Items) == 0 {
		t.Fatal("OPML section missing")
	}
	assertStrictXML10(t, sec.Items[0].Text)
	skipped := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == "Skipped 2 subscriptions without a usable https feed URL."
	})
	if skipped == nil {
		t.Fatalf("skipped notice missing: %+v", sec.Items)
	}
}
