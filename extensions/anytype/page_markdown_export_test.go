package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownComponentIn(v *wire.View) *wire.Component {
	return findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentCode || (c.Type == wire.ComponentText && c.Style == wire.TextStyleCode)
	})
}

func TestDetailMarkdownExportToggleAndContent(t *testing.T) {
	f := newFakeAnytype(t)
	a := f.app()
	r := uiReq("en", 6)
	st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: "object-1"}
	v, err := a.page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if markdownComponentIn(v) != nil {
		t.Fatal("markdown export shown before toggling")
	}
	btn := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != textsFor("en").showMarkdown {
		t.Fatalf("show markdown button = %+v", btn)
	}

	rt := uiReq("en", 6)
	rt.Action = "markdown"
	rt.State = v.State
	shown, err := a.action(t.Context(), rt)
	if err != nil || shown.View == nil {
		t.Fatalf("markdown action: %v %+v", err, shown)
	}
	if err := wire.CheckView(shown.View); err != nil {
		t.Fatal(err)
	}
	if ds := decodeViewState(t, shown.View); !ds.ShowMarkdown {
		t.Fatalf("state did not record ShowMarkdown: %+v", ds)
	}
	sec := findSectionByTitle(shown.View, textsFor("en").markdownTitle)
	if sec == nil {
		t.Fatalf("markdown section missing: %+v", shown.View.Sections)
	}
	comp := markdownComponentIn(shown.View)
	if comp == nil || comp.Type != wire.ComponentCode || comp.Language != "markdown" {
		t.Fatalf("markdown component = %+v", comp)
	}
	for _, want := range []string{
		"# Reading context",
		"- Space: Personal",
		"- Type: Page (page)",
		"- Object ID: object-1",
		"Keep source context beside the next step.",
	} {
		if !strings.Contains(comp.Text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, comp.Text)
		}
	}
	hide := findComponentIn(shown.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if hide == nil || hide.Title != textsFor("en").hideMarkdown {
		t.Fatalf("hide markdown button = %+v", hide)
	}

	rh := uiReq("en", 6)
	rh.Action = "markdown"
	rh.State = shown.View.State
	hidden, err := a.action(t.Context(), rh)
	if err != nil || hidden.View == nil {
		t.Fatalf("hide markdown: %v %+v", err, hidden)
	}
	if markdownComponentIn(hidden.View) != nil {
		t.Fatal("markdown export still shown after toggle off")
	}
	if ds := decodeViewState(t, hidden.View); ds.ShowMarkdown {
		t.Fatalf("state still has ShowMarkdown: %+v", ds)
	}
}

func TestDetailMarkdownExportUsesTrilingualLabels(t *testing.T) {
	f := newFakeAnytype(t)
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: "object-1", ShowMarkdown: true}
		v, err := a.page(t.Context(), uiReq(locale, 6), st)
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		if findSectionByTitle(v, tx.markdownTitle) == nil {
			t.Fatalf("%s markdown section title missing", locale)
		}
		comp := markdownComponentIn(v)
		if comp == nil {
			t.Fatalf("%s markdown component missing", locale)
		}
		for _, want := range []string{
			"- " + tx.mdSpace + ": Personal",
			"- " + tx.mdType + ": Page (page)",
			"- " + tx.mdObjectID + ": object-1",
		} {
			if !strings.Contains(comp.Text, want) {
				t.Fatalf("%s export missing localized label %q:\n%s", locale, want, comp.Text)
			}
		}
		if locale != "en" {
			for _, english := range []string{"- Space:", "- Type:", "- Object ID:"} {
				if strings.Contains(comp.Text, english) {
					t.Fatalf("%s export contains hardcoded English label %q:\n%s", locale, english, comp.Text)
				}
			}
		}
		btn := findComponentIn(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
		})
		if btn == nil || btn.Title != tx.hideMarkdown {
			t.Fatalf("%s hide button = %+v", locale, btn)
		}
		hiddenState := st
		hiddenState.ShowMarkdown = false
		hv, err := a.page(t.Context(), uiReq(locale, 6), hiddenState)
		if err != nil {
			t.Fatalf("%s hidden: %v", locale, err)
		}
		showBtn := findComponentIn(hv, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
		})
		if showBtn == nil || showBtn.Title != tx.showMarkdown {
			t.Fatalf("%s show button = %+v", locale, showBtn)
		}
	}
}

func TestDetailMarkdownExportNormalizesAndRedactsPreservingLineBreaks(t *testing.T) {
	split := testToken[:8] + "\u200b" + testToken[8:]
	lines := []string{
		"first line",
		"second \u202eBiDi \u200bzero",
		"Authorization: Bearer abc123",
		"url https://user:pass@host/x",
		"token " + split,
		"Basic setup instructions",
	}
	item := sampleObject()
	item.Name = "Title " + testToken
	item.Type.Name = "Page " + testToken
	item.Snippet = "snip " + testToken
	item.Markdown = strings.Join(lines, "\n")
	f := newFilteredAnytype(t, []knowledgeObject{item})
	a := f.app()
	st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal " + testToken, ObjectID: item.ID, ShowMarkdown: true}
	v, err := a.page(t.Context(), uiReq("en", 6), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	comp := markdownComponentIn(v)
	if comp == nil {
		t.Fatal("markdown component missing")
	}
	text := comp.Text
	for _, leak := range []string{testToken, "abc123", "user:pass", "\u202e", "\u200b", "synthetic-anytype"} {
		if strings.Contains(text, leak) {
			t.Fatalf("markdown export leaked %q:\n%s", leak, text)
		}
	}
	if !strings.Contains(text, "Basic setup instructions") {
		t.Fatalf("prose was altered:\n%s", text)
	}
	if !strings.Contains(text, "first line\nsecond BiDi zero\n") {
		t.Fatalf("line breaks or normalization changed:\n%s", text)
	}
	if !strings.Contains(text, "token [REDACTED]") {
		t.Fatalf("split token was not normalized and redacted:\n%s", text)
	}
	if !strings.Contains(text, "url https://[REDACTED]@host/x") {
		t.Fatalf("URL credentials not redacted:\n%s", text)
	}

	crlf := sampleObject()
	crlf.Markdown = "alpha\r\nbeta\rgamma\u2028delta"
	cf := newFilteredAnytype(t, []knowledgeObject{crlf})
	cv, err := cf.app().page(t.Context(), uiReq("en", 6), pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: crlf.ID, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	ctext := markdownComponentIn(cv).Text
	if strings.ContainsAny(ctext, "\r\u2028") || !strings.Contains(ctext, "alpha\nbeta\ngamma\ndelta") {
		t.Fatalf("CRLF/separator normalization failed:\n%q", ctext)
	}
}

func TestDetailMarkdownExportTruncatesAtWholeLineBoundary(t *testing.T) {
	tx := textsFor("en")
	header := func(item knowledgeObject, st pageState) string {
		return "# " + item.Name + "\n\n- " + tx.mdSpace + ": Personal\n- " + tx.mdType + ": Page (page)\n- " + tx.mdObjectID + ": " + item.ID + "\n\n"
	}

	asciiLines := make([]string, 200)
	for i := range asciiLines {
		asciiLines[i] = fmt.Sprintf("line-%03d-xxxxxxxxxxxx", i)
	}
	item := sampleObject()
	item.Markdown = strings.Join(asciiLines, "\n")
	st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: item.ID, ShowMarkdown: true}
	md := buildObjectMarkdownExport(item, st, tx, testToken)
	if !md.Truncated || md.Total != 200 || md.Shown <= 0 || md.Shown >= md.Total {
		t.Fatalf("ascii truncation summary = %+v", md)
	}
	if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
		t.Fatalf("ascii export bounds: bytes=%d runes=%d", len(md.Text), utf8.RuneCountInString(md.Text))
	}
	wantText := header(item, st) + strings.Join(asciiLines[:md.Shown], "\n")
	if md.Text != wantText {
		t.Fatalf("ascii export did not stop at a whole line boundary (shown=%d):\n%q", md.Shown, md.Text)
	}
	if strings.Contains(md.Text, asciiLines[md.Shown]) {
		t.Fatalf("export includes the next unshown line: %q", asciiLines[md.Shown])
	}

	f := newFilteredAnytype(t, []knowledgeObject{item})
	a := f.app()
	v, err := a.page(t.Context(), uiReq("en", 6), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, "2000")
	})
	wantNotice := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
	if notice == nil || notice.Text != wantNotice {
		t.Fatalf("truncation notice = %+v, want %q", notice, wantNotice)
	}

	// Multibyte lines hit the byte limit before the rune limit, still whole.
	hanLines := make([]string, 200)
	for i := range hanLines {
		hanLines[i] = fmt.Sprintf("%s%03d", strings.Repeat("字", 30), i)
	}
	hanItem := sampleObject()
	hanItem.Markdown = strings.Join(hanLines, "\n")
	hmd := buildObjectMarkdownExport(hanItem, st, tx, testToken)
	if !hmd.Truncated || len(hmd.Text) > maxMarkdownBytes || utf8.RuneCountInString(hmd.Text) > maxMarkdownRunes || !utf8.ValidString(hmd.Text) {
		t.Fatalf("multibyte export = %+v bytes=%d", hmd, len(hmd.Text))
	}
	if len(hmd.Text) < 1800 {
		t.Fatalf("multibyte export stopped far below the byte limit: %d", len(hmd.Text))
	}
	wantHan := header(hanItem, st) + strings.Join(hanLines[:hmd.Shown], "\n")
	if hmd.Text != wantHan || hmd.Shown <= 0 || hmd.Shown >= hmd.Total {
		t.Fatalf("multibyte export did not stop at a whole line boundary: shown=%d/%d", hmd.Shown, hmd.Total)
	}

	// A single line longer than the limit exports zero body lines honestly.
	over := sampleObject()
	over.Markdown = strings.Repeat("x", 3000)
	omd := buildObjectMarkdownExport(over, st, tx, testToken)
	if omd.Shown != 0 || omd.Total != 1 || !omd.Truncated {
		t.Fatalf("overlong line summary = %+v", omd)
	}
	if omd.Text != strings.TrimRight(header(over, st), "\n") {
		t.Fatalf("overlong line exported partial content: %q", omd.Text)
	}
	of := newFilteredAnytype(t, []knowledgeObject{over})
	ov, err := of.app().page(t.Context(), uiReq("en", 6), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(ov); err != nil {
		t.Fatal(err)
	}
	onotice := findComponentIn(ov, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, "2000")
	})
	if onotice == nil || onotice.Text != fmt.Sprintf(tx.markdownTruncated, 0, 1) {
		t.Fatalf("overlong notice = %+v", onotice)
	}

	// Content that fits entirely has no truncation notice.
	short := sampleObject()
	short.Markdown = "one\ntwo\nthree"
	smd := buildObjectMarkdownExport(short, st, tx, testToken)
	if smd.Truncated || smd.Shown != 3 || smd.Total != 3 {
		t.Fatalf("short export summary = %+v", smd)
	}
	sf := newFilteredAnytype(t, []knowledgeObject{short})
	sv, err := sf.app().page(t.Context(), uiReq("en", 6), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(sv); err != nil {
		t.Fatal(err)
	}
	if findComponentIn(sv, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, "2000")
	}) != nil {
		t.Fatal("untruncated export showed a truncation notice")
	}
}

func TestDetailMarkdownExportUsesCodeComponentOnlyFromUIVersion4(t *testing.T) {
	f := newFakeAnytype(t)
	a := f.app()
	for version := 1; version <= 6; version++ {
		st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: "object-1", ShowMarkdown: true}
		v, err := a.page(t.Context(), uiReq("en", version), st)
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		comp := markdownComponentIn(v)
		if comp == nil {
			t.Fatalf("v%d markdown component missing", version)
		}
		if version >= 4 {
			if comp.Type != wire.ComponentCode || comp.Language != "markdown" {
				t.Fatalf("v%d component = %+v", version, comp)
			}
		} else {
			if comp.Type != wire.ComponentText || comp.Style != wire.TextStyleCode {
				t.Fatalf("v%d component = %+v", version, comp)
			}
		}
	}
}

func TestDetailBodyComponentCapMarksOnlyWhenContentRemains(t *testing.T) {
	exact := strings.Repeat("a\n", 240)
	exact = strings.TrimSuffix(exact, "\n")
	items := textComponents(exact)
	if len(items) != 240 || items[len(items)-1].Text != "a" {
		t.Fatalf("exact cap should not mark: len=%d last=%q", len(items), items[len(items)-1].Text)
	}
	more := exact + "\nb"
	items = textComponents(more)
	if len(items) != 240 || items[len(items)-1].Text != "a […]" {
		t.Fatalf("remaining content should mark: len=%d last=%q", len(items), items[len(items)-1].Text)
	}
	longLine := strings.Repeat("a", 240*1800)
	items = textComponents(longLine)
	if len(items) != 240 || strings.HasSuffix(items[len(items)-1].Text, " […]") {
		t.Fatalf("exact long line should not mark: len=%d tail=%q", len(items), items[len(items)-1].Text[len(items[len(items)-1].Text)-10:])
	}
	items = textComponents(longLine + "b")
	if len(items) != 240 || !strings.HasSuffix(items[len(items)-1].Text, " […]") {
		t.Fatalf("remaining rune should mark: len=%d", len(items))
	}
	items = textComponents(exact + "\n\n\n")
	if len(items) != 240 || items[len(items)-1].Text != "a" {
		t.Fatalf("empty trailing lines are not unoutput content: %q", items[len(items)-1].Text)
	}

	item := sampleObject()
	item.Markdown = strings.Repeat("body line\n", 500)
	f := newFilteredAnytype(t, []knowledgeObject{item})
	v, err := f.app().page(t.Context(), uiReq("en", 6), pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: item.ID, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if viewComponentCount(v) > wire.ItemsMost {
		t.Fatalf("detail view has %d components", viewComponentCount(v))
	}
	if markdownComponentIn(v) == nil {
		t.Fatal("markdown export missing beside capped body")
	}
}

func TestDetailMarkdownActionGuardsAndEmptyBody(t *testing.T) {
	f := newFakeAnytype(t)
	a := f.app()
	r := uiReq("en", 6)
	r.Action = "markdown"
	r.State = ext.EncodeState(pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("markdown action accepted outside detail mode")
	}
	r.State = ext.EncodeState(pageState{Mode: "detail", SpaceID: "space-1", ObjectID: "bad/id"})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("markdown action accepted invalid object ID")
	}
	r.State = ext.EncodeState(pageState{Mode: "detail", SpaceID: "space-1"})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("markdown action accepted empty object ID")
	}
	r.State = ext.EncodeState(pageState{Mode: "detail", ObjectID: "object-1"})
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("markdown action accepted empty space ID")
	}

	empty := sampleObject()
	empty.Markdown, empty.Body, empty.Blocks = "", "", nil
	ef := newFilteredAnytype(t, []knowledgeObject{empty})
	st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: empty.ID, ShowMarkdown: true}
	v, err := ef.app().page(t.Context(), uiReq("en", 6), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	comp := markdownComponentIn(v)
	if comp == nil || !strings.HasPrefix(comp.Text, "# ") || !strings.Contains(comp.Text, "- Object ID: object-1") {
		t.Fatalf("empty body export = %+v", comp)
	}
	md := buildObjectMarkdownExport(empty, st, textsFor("en"), testToken)
	if md.Truncated || md.Shown != 0 || md.Total != 0 {
		t.Fatalf("empty body summary = %+v", md)
	}
}

func TestDetailMarkdownViewsAcrossLocalesVersionsAndCheckView(t *testing.T) {
	item := sampleObject()
	item.Markdown = strings.Repeat("line\n", 300)
	f := newFilteredAnytype(t, []knowledgeObject{item})
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for version := 1; version <= 6; version++ {
			for _, show := range []bool{false, true} {
				st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: item.ID, ShowMarkdown: show}
				v, err := a.page(t.Context(), uiReq(locale, version), st)
				if err != nil {
					t.Fatalf("%s v%d show=%v: %v", locale, version, show, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d show=%v CheckView: %v", locale, version, show, err)
				}
				if viewComponentCount(v) > wire.ItemsMost {
					t.Fatalf("%s v%d show=%v components=%d", locale, version, show, viewComponentCount(v))
				}
				for _, s := range v.Sections {
					if strings.Contains(s.Title, "%d") || strings.Contains(s.Title, "%s") || strings.Contains(s.Footer, "%d") {
						t.Fatalf("%s v%d raw placeholder in %+v", locale, version, s)
					}
					for _, c := range s.Items {
						if strings.Contains(c.Title, "%!") || strings.Contains(c.Text, "%!") || strings.Contains(c.Text, "%d") || strings.Contains(c.Text, "%s") {
							t.Fatalf("%s v%d raw placeholder in %+v", locale, version, c)
						}
					}
				}
			}
		}
	}
}

func TestDetailMarkdownExportKeepsExportedEmptyLinesHonest(t *testing.T) {
	tx := textsFor("en")
	item := sampleObject()
	item.Markdown = "line1\n\n" + strings.Repeat("x", 2000)
	st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: item.ID, ShowMarkdown: true}
	md := buildObjectMarkdownExport(item, st, tx, testToken)
	if !md.Truncated || md.Shown != 2 || md.Total != 3 {
		t.Fatalf("trailing empty line summary = %+v", md)
	}
	if !strings.HasSuffix(md.Text, "line1\n") {
		t.Fatalf("exported empty line is not represented in text: %q", md.Text)
	}
	lines := strings.Split(md.Text, "\n")
	if len(lines) < 2 || lines[len(lines)-1] != "" {
		t.Fatalf("exported text does not end with an empty line: %q", md.Text)
	}
	if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
		t.Fatalf("export bounds: bytes=%d runes=%d", len(md.Text), utf8.RuneCountInString(md.Text))
	}
	f := newFilteredAnytype(t, []knowledgeObject{item})
	v, err := f.app().page(t.Context(), uiReq("en", 6), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, "2000")
	})
	if notice == nil || notice.Text != fmt.Sprintf(tx.markdownTruncated, 2, 3) {
		t.Fatalf("notice = %+v, want 2/3", notice)
	}
}

func TestDetailMarkdownExportExactLimitKeepsFinalLine(t *testing.T) {
	tx := textsFor("en")
	item := sampleObject()
	item.Name = "Exact"
	item.Markdown = ""
	st := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: item.ID, ShowMarkdown: true}
	header := "# " + item.Name + "\n\n- " + tx.mdSpace + ": Personal\n- " + tx.mdType + ": Page (page)\n- " + tx.mdObjectID + ": " + item.ID + "\n\n"
	empty := buildObjectMarkdownExport(item, st, tx, testToken)
	if empty.Text != strings.TrimRight(header, "\n") {
		t.Fatalf("empty body export = %q, want %q", empty.Text, strings.TrimRight(header, "\n"))
	}

	line := strings.Repeat("x", maxMarkdownBytes-len(header))
	if len(line) < 1 {
		t.Fatal("header leaves no room for the exact-limit line")
	}
	item.Markdown = line + "\nsecond"
	md := buildObjectMarkdownExport(item, st, tx, testToken)
	if !md.Truncated || md.Shown != 1 || md.Total != 2 {
		t.Fatalf("exact-limit export summary = %+v", md)
	}
	if md.Text != header+line || len(md.Text) != maxMarkdownBytes || utf8.RuneCountInString(md.Text) != maxMarkdownRunes {
		t.Fatalf("exact-limit export mismatch: bytes=%d runes=%d", len(md.Text), utf8.RuneCountInString(md.Text))
	}
	f := newFilteredAnytype(t, []knowledgeObject{item})
	v, err := f.app().page(t.Context(), uiReq("en", 6), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, "2000")
	})
	if notice == nil || notice.Text != fmt.Sprintf(tx.markdownTruncated, 1, 2) {
		t.Fatalf("exact-limit notice = %+v", notice)
	}

	// One byte and rune more must not fit.
	over := sampleObject()
	over.Name = "Exact"
	over.Markdown = line + "y\nsecond"
	omd := buildObjectMarkdownExport(over, st, tx, testToken)
	if !omd.Truncated || omd.Shown != 0 || omd.Total != 2 {
		t.Fatalf("over-limit export summary = %+v", omd)
	}
	if omd.Text != strings.TrimRight(header, "\n") {
		t.Fatalf("over-limit export = %q", omd.Text)
	}

	// Exact byte boundary with multibyte runes keeps the whole line.
	hanItem := sampleObject()
	hanItem.Name = "Exact"
	remaining := maxMarkdownBytes - len(header)
	nHan := remaining / 3
	hanLine := strings.Repeat("a", remaining-3*nHan) + strings.Repeat("字", nHan)
	if len(hanLine) != remaining {
		t.Fatalf("han line bytes = %d, want %d", len(hanLine), remaining)
	}
	hanItem.Markdown = hanLine + "\nnext"
	hmd := buildObjectMarkdownExport(hanItem, st, tx, testToken)
	if !hmd.Truncated || hmd.Shown != 1 || hmd.Total != 2 || hmd.Text != header+hanLine || len(hmd.Text) != maxMarkdownBytes || utf8.RuneCountInString(hmd.Text) > maxMarkdownRunes {
		t.Fatalf("multibyte exact-limit export summary = %+v bytes=%d runes=%d", hmd, len(hmd.Text), utf8.RuneCountInString(hmd.Text))
	}
}
