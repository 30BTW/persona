package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownSection(v *wire.View) *wire.Section {
	if v == nil {
		return nil
	}
	for i := range v.Sections {
		for _, locale := range []string{"en", "ja", "zh-Hans"} {
			if v.Sections[i].Title == textsFor(locale).markdownTitle {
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
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: []notionPage{
		testPage("page-md", "Weekly notes", "2026-12-28T00:00:00Z", "https://www.notion.so/weekly"),
	}}})
	page := testPage("page-md", "Weekly notes", "2026-12-28T00:00:00Z", "https://www.notion.so/weekly")
	f.setPage("page-md", page)
	toDoOpen := textBlock("td1", "to_do", "Open task")
	toDoDone := textBlock("td2", "to_do", "Done task")
	toDoDone.Todo.Checked = true
	parentBullet := textBlock("bl1", "bulleted_list_item", "Parent bullet")
	parentBullet.HasChildren = true
	toggle := textBlock("t1", "toggle", "Toggle title")
	toggle.HasChildren = true
	code := textBlock("code1", "code", "package main\nfunc main() {}")
	code.Code.Language = "go"
	subpage := block{ID: "sp1", Type: "child_page", HasChildren: true, ChildPage: childBlock{Title: "Subpage"}}
	database := block{ID: "db1", Type: "child_database", ChildDB: childBlock{Title: "Tasks"}}
	f.setBlocks("page-md", notionList[block]{Results: []block{
		textBlock("h1", "heading_1", "Weekly notes"),
		textBlock("p1", "paragraph", "First line\nSecond line"),
		parentBullet,
		textBlock("n1", "numbered_list_item", "Numbered item"),
		toDoOpen,
		toDoDone,
		textBlock("q1", "quote", "Quoted line"),
		textBlock("c1", "callout", "Callout line"),
		toggle,
		code,
		subpage,
		database,
		{ID: "d1", Type: "divider"},
		{ID: "u1", Type: "widget"},
	}})
	f.setBlocks("bl1", notionList[block]{Results: []block{textBlock("bl2", "bulleted_list_item", "Child bullet")}})
	f.setBlocks("t1", notionList[block]{Results: []block{textBlock("t1p", "paragraph", "Hidden toggle child")}})
	a := f.app()

	closed, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-md"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(closed); err != nil {
		t.Fatal(err)
	}
	btn := findComponent(closed, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != textsFor("en").showMarkdown {
		t.Fatalf("closed markdown toggle = %+v", btn)
	}
	if markdownSection(closed) != nil {
		t.Fatal("markdown export shown before toggling")
	}

	res, err := a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", decodeActionState(t, closed)))
	if err != nil || res.View == nil {
		t.Fatalf("markdown toggle action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	btn = findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != textsFor("en").hideMarkdown {
		t.Fatalf("open markdown toggle = %+v", btn)
	}
	st := decodeActionState(t, res.View)
	if !st.ShowMarkdown || st.Mode != "detail" || st.PageID != "page-md" {
		t.Fatalf("state after open = %+v", st)
	}
	sec := markdownSection(res.View)
	if sec == nil || sec.Title != textsFor("en").markdownTitle {
		t.Fatalf("markdown section missing: %+v", res.View.Sections)
	}
	codeComp := sec.Items[0]
	if codeComp.Type != wire.ComponentCode || codeComp.Language != "markdown" {
		t.Fatalf("markdown component = %+v", codeComp)
	}
	for _, want := range []string{
		"# Weekly notes",
		"https://www.notion.so/weekly",
		"First line\nSecond line",
		"- Parent bullet",
		"  - Child bullet",
		"1. Numbered item",
		"- [ ] Open task",
		"- [x] Done task",
		"> Quoted line",
		"Callout line",
		"Toggle title",
		"  Hidden toggle child",
		"```go\npackage main\nfunc main() {}\n```",
		"[Subpage: Subpage] ID: sp1",
		"[Database: Tasks]",
		"---",
		"[Notion widget block]",
	} {
		if !strings.Contains(codeComp.Text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, codeComp.Text)
		}
	}
	for _, p := range f.paths {
		if p == "/blocks/sp1/children" {
			t.Fatal("markdown detail inlined a subpage's own blocks")
		}
	}

	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", st))
	if err != nil || res.View == nil {
		t.Fatalf("markdown collapse action: %v", err)
	}
	if markdownSection(res.View) != nil || decodeActionState(t, res.View).ShowMarkdown {
		t.Fatal("markdown export still shown after collapse")
	}
}

func TestDetailMarkdownToggleHiddenWithoutVisibleContent(t *testing.T) {
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: []notionPage{
		testPage("page-empty", "", "2026-12-28T00:00:00Z", "https://www.notion.so/empty"),
		testPage("page-invis", "\u200b\u202e", "2026-12-28T00:00:00Z", "https://www.notion.so/invis"),
		testPage("page-title", "Title only", "2026-12-28T00:00:00Z", "https://www.notion.so/title"),
		testPage("page-blocks", "\u200b", "2026-12-28T00:00:00Z", "https://www.notion.so/blocks"),
	}}})
	f.setPage("page-empty", testPage("page-empty", "", "2026-12-28T00:00:00Z", "https://www.notion.so/empty"))
	f.setPage("page-invis", testPage("page-invis", "\u200b\u202e", "2026-12-28T00:00:00Z", "https://www.notion.so/invis"))
	f.setPage("page-title", testPage("page-title", "Title only", "2026-12-28T00:00:00Z", "https://www.notion.so/title"))
	f.setPage("page-blocks", testPage("page-blocks", "\u200b", "2026-12-28T00:00:00Z", "https://www.notion.so/blocks"))
	f.setBlocks("page-blocks", notionList[block]{Results: []block{textBlock("b1", "paragraph", "Block content")}})
	a := f.app()

	for _, id := range []string{"page-empty", "page-invis"} {
		v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", PageID: id, ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if findComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil {
			t.Fatalf("%s exposed markdown toggle without visible content: %+v", id, v.Sections)
		}
		if markdownSection(v) != nil || decodeActionState(t, v).ShowMarkdown {
			t.Fatalf("%s showed markdown without visible content", id)
		}
	}

	titleOnly, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-title", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(titleOnly); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(titleOnly)
	if comp == nil || !strings.HasPrefix(text, "# Title only") {
		t.Fatalf("title-only export = %+v %q", comp, text)
	}

	blocksOnly, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-blocks", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(blocksOnly); err != nil {
		t.Fatal(err)
	}
	text, comp = markdownExportText(blocksOnly)
	if comp == nil || !strings.Contains(text, "# Notion pages") || !strings.Contains(text, "Block content") {
		t.Fatalf("blocks-only export = %+v %q", comp, text)
	}
	if strings.Contains(text, "\u200b") {
		t.Fatalf("invisible title survived export: %q", text)
	}
}

func TestDetailMarkdownTruncatesAtWholeLinesWithin2000(t *testing.T) {
	tx := textsFor("en")
	page := testPage("page-long", "Long note", "2026-12-28T00:00:00Z", "https://www.notion.so/long")

	// Rune limit: 700-character ASCII lines.
	nodes := []blockNode{
		{Block: textBlock("p1", "paragraph", strings.Repeat("a", 700))},
		{Block: textBlock("p2", "paragraph", strings.Repeat("b", 700))},
		{Block: textBlock("p3", "paragraph", strings.Repeat("c", 700))},
	}
	lines := linesFromNodes(nodes)
	raw, hasContent := markdownDocument(page, lines, nodes, tx, "")
	if !hasContent {
		t.Fatal("expected visible content")
	}
	md := buildMarkdownExportWithToken(page, lines, nodes, tx, "")
	if !md.Truncated || md.Shown >= md.Total {
		t.Fatalf("rune truncation expected: %+v", md)
	}
	if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("rune-capped export exceeds limits: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
	}
	fullLines := strings.Split(raw, "\n")
	if md.Total != len(fullLines) || md.Text != strings.Join(fullLines[:md.Shown], "\n") {
		t.Fatalf("export did not stop at whole-line boundary: shown=%d total=%d text=%q", md.Shown, md.Total, md.Text)
	}
	nextPrefix := strings.Join(fullLines[:md.Shown+1], "\n")
	if utf8.RuneCountInString(nextPrefix) <= maxMarkdownRunes && len(nextPrefix) <= maxMarkdownBytes {
		t.Fatalf("export stopped early: next whole line still fits")
	}

	view := detailViewWith(uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-long", ShowMarkdown: true}, page, lines, nodes, "")
	if err := wire.CheckView(view); err != nil {
		t.Fatal(err)
	}
	notice := findComponent(view, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
	})
	if notice == nil {
		t.Fatalf("honest exported-lines notice missing: %+v", view.Sections)
	}

	// Byte limit: 200-rune CJK lines (600 bytes each) hit 2000 bytes before 2000 runes.
	cjkNodes := []blockNode{
		{Block: textBlock("p1", "paragraph", strings.Repeat("笔", 200))},
		{Block: textBlock("p2", "paragraph", strings.Repeat("笔", 200))},
		{Block: textBlock("p3", "paragraph", strings.Repeat("笔", 200))},
		{Block: textBlock("p4", "paragraph", strings.Repeat("笔", 200))},
	}
	cjkLines := linesFromNodes(cjkNodes)
	cjkRaw, _ := markdownDocument(page, cjkLines, cjkNodes, tx, "")
	cjk := buildMarkdownExportWithToken(page, cjkLines, cjkNodes, tx, "")
	if !cjk.Truncated || len(cjk.Text) > maxMarkdownBytes || utf8.RuneCountInString(cjk.Text) > maxMarkdownRunes {
		t.Fatalf("byte-capped export invalid: shown=%d total=%d bytes=%d runes=%d", cjk.Shown, cjk.Total, len(cjk.Text), utf8.RuneCountInString(cjk.Text))
	}
	cjkFull := strings.Split(cjkRaw, "\n")
	if cjk.Text != strings.Join(cjkFull[:cjk.Shown], "\n") {
		t.Fatalf("byte cap did not stop at whole-line boundary")
	}
	if utf8.RuneCountInString(cjk.Text) > maxMarkdownRunes/2 {
		t.Fatalf("byte cap test did not hit bytes before runes: runes=%d bytes=%d", utf8.RuneCountInString(cjk.Text), len(cjk.Text))
	}

	// Exact 2000-rune boundary fits without truncation; one more rune truncates.
	exactPage := testPage("page-exact", "T", "", "")
	exactNodes := []blockNode{{Block: textBlock("p1", "paragraph", strings.Repeat("x", 1995))}}
	exactLines := linesFromNodes(exactNodes)
	exactRaw, _ := markdownDocument(exactPage, exactLines, exactNodes, tx, "")
	if utf8.RuneCountInString(exactRaw) != 2000 || len(exactRaw) != 2000 {
		t.Fatalf("test setup exact raw len = %d runes / %d bytes", utf8.RuneCountInString(exactRaw), len(exactRaw))
	}
	exact := buildMarkdownExportWithToken(exactPage, exactLines, exactNodes, tx, "")
	if exact.Truncated || exact.Text != exactRaw || exact.Shown != exact.Total {
		t.Fatalf("exact 2000 boundary was truncated: %+v", exact)
	}
	overNodes := []blockNode{{Block: textBlock("p1", "paragraph", strings.Repeat("x", 1996))}}
	overLines := linesFromNodes(overNodes)
	over := buildMarkdownExportWithToken(exactPage, overLines, overNodes, tx, "")
	if !over.Truncated || over.Shown != 2 || over.Total != 3 {
		t.Fatalf("2001 boundary truncation wrong: %+v", over)
	}

	// Exact 2000-byte boundary with multibyte text fits; one more rune truncates.
	cjkExactNodes := []blockNode{{Block: textBlock("p1", "paragraph", strings.Repeat("笔", 665))}}
	cjkExactLines := linesFromNodes(cjkExactNodes)
	cjkExactRaw, _ := markdownDocument(exactPage, cjkExactLines, cjkExactNodes, tx, "")
	if len(cjkExactRaw) != 2000 {
		t.Fatalf("test setup exact cjk bytes = %d", len(cjkExactRaw))
	}
	cjkExact := buildMarkdownExportWithToken(exactPage, cjkExactLines, cjkExactNodes, tx, "")
	if cjkExact.Truncated || cjkExact.Text != cjkExactRaw {
		t.Fatalf("exact 2000-byte boundary was truncated: %+v", cjkExact)
	}
	cjkOverNodes := []blockNode{{Block: textBlock("p1", "paragraph", strings.Repeat("笔", 666))}}
	cjkOver := buildMarkdownExportWithToken(exactPage, linesFromNodes(cjkOverNodes), cjkOverNodes, tx, "")
	if !cjkOver.Truncated || cjkOver.Shown != 2 {
		t.Fatalf("2003-byte boundary truncation wrong: %+v", cjkOver)
	}
}

func TestDetailMarkdownCodeComponentByUIVersion(t *testing.T) {
	page := testPage("page-md", "Note", "2026-12-28T00:00:00Z", "https://www.notion.so/note")
	nodes := []blockNode{{Block: textBlock("p1", "paragraph", "Body")}}
	lines := linesFromNodes(nodes)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			v := detailViewWith(uiRequest(locale, version), pageState{Mode: "detail", PageID: "page-md", ShowMarkdown: true}, page, lines, nodes, "")
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			text, comp := markdownExportText(v)
			if comp == nil || !strings.Contains(text, "# Note") || !strings.Contains(text, "Body") {
				t.Fatalf("%s v%d export = %+v %q", locale, version, comp, text)
			}
			if version >= minCodeUIVersion {
				if comp.Type != wire.ComponentCode || comp.Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, comp)
				}
			} else if comp.Type != wire.ComponentText || comp.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d markdown fallback = %+v", locale, version, comp)
			}
			if st := decodeActionState(t, v); !st.ShowMarkdown || st.TimeFilter != "" {
				t.Fatalf("%s v%d state = %+v", locale, version, st)
			}
		}
	}

	// Code blocks whose content contains a backtick fence switch to a tilde fence.
	codeNodes := []blockNode{{Block: textBlock("code1", "code", "a\n```\nb")}}
	v := detailViewWith(uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-md", ShowMarkdown: true}, page, linesFromNodes(codeNodes), codeNodes, "")
	text, _ := markdownExportText(v)
	if !strings.Contains(text, "````\na\n```\nb\n````") {
		t.Fatalf("backtick content did not switch code fence:\n%s", text)
	}
}

func TestDetailMarkdownComponentBoundaryNoFalseCut(t *testing.T) {
	page := testPage("page-boundary", "Boundary", "2026-12-28T00:00:00Z", "https://www.notion.so/boundary")
	req := uiRequest("en", 6)
	base := detailViewWith(req, pageState{Mode: "detail", PageID: "page-boundary"}, page, nil, []blockNode{}, "")
	itemsBeforeBody := 0
	for _, item := range base.Sections[0].Items {
		if item.Type != wire.ComponentText || item.Text != textsFor("en").noContent {
			itemsBeforeBody++
		}
	}
	limit := maxViewItems - itemsBeforeBody
	if limit <= 0 {
		t.Fatalf("test setup invalid body limit %d", limit)
	}

	makeLines := func(n int) []string {
		lines := make([]string, 0, n)
		for i := 0; i < n; i++ {
			lines = append(lines, fmt.Sprintf("line-%03d", i))
		}
		return lines
	}

	exact := detailViewWith(req, pageState{Mode: "detail", PageID: "page-boundary"}, page, makeLines(limit), []blockNode{}, "")
	if err := wire.CheckView(exact); err != nil {
		t.Fatal(err)
	}
	if n := viewComponentCount(exact); n != itemsBeforeBody+limit {
		t.Fatalf("exact boundary components = %d, want %d", n, itemsBeforeBody+limit)
	}
	body := exact.Sections[0].Items[itemsBeforeBody:]
	if len(body) != limit {
		t.Fatalf("exact boundary body = %d, want %d", len(body), limit)
	}
	for _, item := range body {
		if strings.HasSuffix(item.Text, " […]") || item.Text == " […]" {
			t.Fatalf("exact boundary falsely marked truncation: %+v", item)
		}
	}
	if body[len(body)-1].Text != fmt.Sprintf("line-%03d", limit-1) {
		t.Fatalf("exact boundary dropped last line: %q", body[len(body)-1].Text)
	}

	// Trailing empty lines do not count as further content and must not mark a cut.
	withEmpty := append(makeLines(limit), "", "", "")
	exactEmpty := detailViewWith(req, pageState{Mode: "detail", PageID: "page-boundary"}, page, withEmpty, []blockNode{}, "")
	if err := wire.CheckView(exactEmpty); err != nil {
		t.Fatal(err)
	}
	for _, item := range exactEmpty.Sections[0].Items[itemsBeforeBody:] {
		if strings.HasSuffix(item.Text, " […]") {
			t.Fatalf("trailing empty lines falsely marked truncation: %+v", item)
		}
	}

	// One more real line does exceed the limit and must be marked.
	over := detailViewWith(req, pageState{Mode: "detail", PageID: "page-boundary"}, page, makeLines(limit+1), []blockNode{}, "")
	if err := wire.CheckView(over); err != nil {
		t.Fatal(err)
	}
	overBody := over.Sections[0].Items[itemsBeforeBody:]
	if len(overBody) != limit || !strings.HasSuffix(overBody[len(overBody)-1].Text, " […]") {
		t.Fatalf("real overflow not marked: len=%d last=%q", len(overBody), overBody[len(overBody)-1].Text)
	}
	if findComponent(over, func(c wire.Component) bool { return c.Text == fmt.Sprintf("line-%03d", limit) }) != nil {
		t.Fatal("overflow kept the line beyond the limit")
	}

	// capComponents keeps an exact fit unchanged and only marks a real cut.
	components := make([]wire.Component, limit)
	for i := range components {
		components[i] = wire.Component{Type: wire.ComponentText, Text: fmt.Sprintf("c-%d", i)}
	}
	fitted := capComponents(append([]wire.Component(nil), components...), limit)
	if len(fitted) != limit || strings.HasSuffix(fitted[limit-1].Text, " […]") {
		t.Fatalf("capComponents marked exact fit: %+v", fitted[limit-1])
	}
	cut := capComponents(append(append([]wire.Component(nil), components...), wire.Component{Type: wire.ComponentText, Text: "extra"}), limit)
	if len(cut) != limit || !strings.HasSuffix(cut[limit-1].Text, " […]") {
		t.Fatalf("capComponents did not mark real cut: %+v", cut[limit-1])
	}

	// With the Markdown section shown, the exact body still fits the view limit.
	withMarkdown := detailViewWith(req, pageState{Mode: "detail", PageID: "page-boundary", ShowMarkdown: true}, page, makeLines(limit), []blockNode{}, "")
	if err := wire.CheckView(withMarkdown); err != nil {
		t.Fatal(err)
	}
	if viewComponentCount(withMarkdown) > wire.ItemsMost {
		t.Fatalf("view components = %d, want <= %d", viewComponentCount(withMarkdown), wire.ItemsMost)
	}
	for _, item := range withMarkdown.Sections[0].Items[itemsBeforeBody:] {
		if strings.HasSuffix(item.Text, " […]") {
			t.Fatalf("markdown toggle caused false body truncation: %+v", item)
		}
	}
}

func TestDetailMarkdownStatePersistsTimeFilterAndValidatesAction(t *testing.T) {
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: sampleTimedPages()}})
	page := testPage("page-recent", "Recent note", "2026-12-28T00:00:00Z", "https://www.notion.so/recent")
	f.setPage("page-recent", page)
	f.setBlocks("page-recent", notionList[block]{Results: []block{textBlock("b1", "paragraph", "Hello")}})
	a := f.app()
	a.now = fixedTestNow()

	detail, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-recent", TimeFilter: "30d"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	st := decodeActionState(t, detail)
	if st.TimeFilter != "30d" || st.ShowMarkdown {
		t.Fatalf("detail state = %+v", st)
	}

	res, err := a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", st))
	if err != nil || res.View == nil {
		t.Fatalf("markdown action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st = decodeActionState(t, res.View)
	if !st.ShowMarkdown || st.TimeFilter != "30d" {
		t.Fatalf("state after markdown open = %+v", st)
	}
	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", st))
	if err != nil || res.View == nil {
		t.Fatal(err)
	}
	st = decodeActionState(t, res.View)
	if st.ShowMarkdown || st.TimeFilter != "30d" {
		t.Fatalf("state after markdown close = %+v", st)
	}
	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "back", st))
	if err != nil || res.View == nil {
		t.Fatalf("back after markdown toggle: %v", err)
	}
	if got := decodeActionState(t, res.View); got.Mode != "list" || got.TimeFilter != "30d" {
		t.Fatalf("back state after markdown = %+v", got)
	}

	for _, badState := range []pageState{
		{Mode: "", TimeFilter: "7d"},
		{Mode: "list"},
		{Mode: "create", DraftID: "d1"},
		{Mode: "append", PageID: "page-recent", DraftID: "d1"},
		{Mode: "detail"},
		{Mode: "detail", PageID: ".."},
	} {
		if _, err := a.action(t.Context(), withAction(uiRequest("en", 6), "markdown", badState)); err == nil {
			t.Fatalf("markdown action accepted in state %+v", badState)
		}
	}
}

func TestDetailMarkdownRedactsSubpageBlockID(t *testing.T) {
	page := testPage("page-sub", "Note", "", "")
	nodes := []blockNode{{Block: block{ID: "ntn_secret_block_1234", Type: "child_page", ChildPage: childBlock{Title: "Sub"}}}}
	v := detailViewWith(uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-sub", ShowMarkdown: true}, page, linesFromNodes(nodes), nodes, "")
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(v)
	if comp == nil || strings.Contains(text, "ntn_") || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("markdown export leaked subpage block ID: %q", text)
	}
	for _, item := range v.Sections[0].Items {
		if strings.Contains(item.Text, "ntn_") {
			t.Fatalf("detail body leaked subpage block ID: %+v", item)
		}
	}
}

func TestDetailMarkdownPreservesLongTitlesAndURLs(t *testing.T) {
	tx := textsFor("en")
	title300 := strings.Repeat("T", 300)
	page := testPage("page-long-title", title300, "", "")
	md := buildMarkdownExportWithToken(page, nil, []blockNode{}, tx, "")
	if md.Truncated || !strings.Contains(md.Text, "# "+title300) {
		t.Fatalf("300-rune title was clipped or marked truncated: %+v", md)
	}

	titleLong := strings.Repeat("T", 2500)
	pageLong := testPage("page-longer-title", titleLong, "", "")
	mdLong := buildMarkdownExportWithToken(pageLong, nil, []blockNode{}, tx, "")
	lines := strings.Split(mdLong.Text, "\n")
	if len(lines) != 1 || !strings.HasSuffix(lines[0], "…") || utf8.RuneCountInString(lines[0]) > maxMarkdownRunes || len(lines[0]) > maxMarkdownBytes {
		t.Fatalf("overlong title line not clipped honestly within one line: %+v", mdLong)
	}

	url := "https://www.notion.so/" + strings.Repeat("a", 1150)
	pageURL := testPage("page-url", "T", "", url)
	mdURL := buildMarkdownExportWithToken(pageURL, nil, []blockNode{}, tx, "")
	if mdURL.Truncated || !strings.Contains(mdURL.Text, url) {
		t.Fatalf("long safe URL was dropped or truncated: truncated=%v len=%d", mdURL.Truncated, len(mdURL.Text))
	}
}

func TestDetailMarkdownCodeFenceExceedsAnyBacktickRun(t *testing.T) {
	content := "```\n~~~~\n`````\n~~~~~\nend"
	node := blockNode{Block: textBlock("code1", "code", "")}
	node.Block.Code = richBlock{RichText: []richText{{PlainText: content}}, Language: "md"}
	nodes := []blockNode{node}
	page := testPage("page-fence", "Fence", "", "")
	v := detailViewWith(uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-fence", ShowMarkdown: true}, page, linesFromNodes(nodes), nodes, "")
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, _ := markdownExportText(v)
	fence := strings.Repeat("`", 6)
	if !strings.Contains(text, fence+"md\n"+content+"\n"+fence) {
		t.Fatalf("code fence did not exceed the longest backtick run:\n%s", text)
	}
}
