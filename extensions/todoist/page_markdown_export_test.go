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
		title := v.Sections[i].Title
		for _, locale := range []string{"en", "ja", "zh-Hans"} {
			if title == textsFor(locale).markdownTitle {
				return &v.Sections[i]
			}
		}
	}
	return nil
}

func markdownExportText(v *wire.View) (string, *wire.Component) {
	sec := markdownSection(v)
	if sec == nil {
		return "", nil
	}
	for i := range sec.Items {
		c := &sec.Items[i]
		if c.Type == wire.ComponentCode || (c.Type == wire.ComponentText && c.Style == wire.TextStyleCode) {
			return c.Text, c
		}
	}
	return "", nil
}

func TestListMarkdownExportToggleAndContent(t *testing.T) {
	a, _ := newSamplePageApp(t)
	r := pageUIRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if text, _ := markdownExportText(v); text != "" {
		t.Fatal("markdown export shown before toggling")
	}
	btn := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Show Markdown checklist" {
		t.Fatalf("closed markdown button = %+v", btn)
	}
	if markdownSection(v) == nil || markdownSection(v).Title != "Markdown checklist" {
		t.Fatalf("markdown section missing: %+v", v.Sections)
	}

	// Toggle open through the page action.
	act := withPageAction(r, "markdown", pageState{View: "all"}, nil)
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("markdown action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodePageState(t, res.View); !st.ShowMarkdown || st.View != "all" {
		t.Fatalf("state after open = %+v", st)
	}
	btn = findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
	})
	if btn == nil || btn.Title != "Hide Markdown checklist" {
		t.Fatalf("open markdown button = %+v", btn)
	}
	code := findComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
	if code == nil || code.Language != "markdown" {
		t.Fatalf("markdown code component = %+v", code)
	}
	today, yesterday, tomorrow := labelDates()
	for _, want := range []string{
		"# Todoist tasks: All tasks",
		"- [ ] [P1] Task one (due: " + today + "; project: Work; section: Planning; labels: reading, later)",
		"- [ ] [P4] Task two (due: " + tomorrow + "; labels: reading)",
		"- [ ] [P2] Task three (due: " + yesterday + "; labels: later)",
		"- [ ] [P3] Task four (labels: news)",
		"- [ ] [P1] Task five (due: " + today + "; project: Work; labels: reading, news)",
		"- [ ] [P4] Task six",
	} {
		if !strings.Contains(code.Text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, code.Text)
		}
	}

	// Toggle closed again.
	res, err = a.action(t.Context(), withPageAction(r, "markdown", decodePageState(t, res.View), nil))
	if err != nil || res.View == nil {
		t.Fatalf("markdown close: %v", err)
	}
	if st := decodePageState(t, res.View); st.ShowMarkdown {
		t.Fatalf("state after close = %+v", st)
	}
	if text, _ := markdownExportText(res.View); text != "" {
		t.Fatal("markdown export still shown after collapse")
	}

	// Entering detail resets the toggle.
	entered := withPageAction(r, "detail", pageState{View: "all", ShowMarkdown: true}, map[string]string{"id": "t1"})
	res, err = a.action(t.Context(), entered)
	if err != nil || decodePageState(t, res.View).ShowMarkdown {
		t.Fatalf("detail did not reset markdown toggle: %+v %v", res, err)
	}
}

func TestListMarkdownExportHiddenWithoutVisibleTasks(t *testing.T) {
	a, _ := newSamplePageApp(t)
	r := pageUIRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{View: "all", Label: "missing", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if markdownSection(v) != nil {
		t.Fatal("markdown section rendered without visible tasks")
	}
	if st := decodePageState(t, v); st.ShowMarkdown {
		t.Fatalf("state kept ShowMarkdown without visible tasks: %+v", st)
	}
	if findComponent(v, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == "markdown"
	}) != nil {
		t.Fatal("markdown toggle rendered without visible tasks")
	}

	// With a label filter, only the visible tasks are exported.
	v, err = a.page(t.Context(), r, pageState{View: "all", Label: "later", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, _ := markdownExportText(v)
	if !strings.Contains(text, "# Todoist tasks: All tasks · label: later") ||
		!strings.Contains(text, "- [ ] [P1] Task one") || !strings.Contains(text, "- [ ] [P2] Task three") {
		t.Fatalf("filtered export missing expected tasks:\n%s", text)
	}
	if strings.Contains(text, "Task two") || strings.Contains(text, "Task four") || strings.Contains(text, "Task five") || strings.Contains(text, "Task six") {
		t.Fatalf("filtered export included hidden tasks:\n%s", text)
	}
}

func TestListMarkdownExportTruncatesAtWholeTaskBoundary(t *testing.T) {
	freezeNow(t)
	req := pageUIRequest("en", 6)
	tx := textsFor("en")
	now := fixedTestNow
	var visible []task
	for i := range 40 {
		visible = append(visible, task{
			ID:       fmt.Sprintf("t%02d", i),
			Content:  fmt.Sprintf("T%02d %s", i, strings.Repeat("a", 60)),
			Priority: 4,
		})
	}
	md := buildTaskMarkdownExport(tx, pageState{View: "all"}, visible, contextData{}, now.Location(), "")
	if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
		t.Fatalf("export exceeds limit: %d bytes, %d runes", len(md.Text), utf8.RuneCountInString(md.Text))
	}
	if !md.Truncated || md.Shown == 0 || md.Shown >= md.Total || md.Total != len(visible) {
		t.Fatalf("truncation summary = shown %d total %d truncated %v", md.Shown, md.Total, md.Truncated)
	}
	for i := range visible {
		marker := fmt.Sprintf("T%02d ", i)
		if i < md.Shown {
			if !strings.Contains(md.Text, "- [ ] [P1] "+marker) {
				t.Fatalf("included task %d missing:\n%s", i, md.Text)
			}
		} else if strings.Contains(md.Text, marker) {
			t.Fatalf("excluded task %d leaked into export:\n%s", i, md.Text)
		}
	}
	nextLine := fmt.Sprintf("- [ ] [P1] T%02d %s\n", md.Shown, strings.Repeat("a", 60))
	if len(md.Text)+1+len(nextLine) <= maxMarkdownBytes && utf8.RuneCountInString(md.Text)+1+utf8.RuneCountInString(nextLine) <= maxMarkdownRunes {
		t.Fatalf("next whole task (%d bytes) would still fit after %d bytes", len(nextLine), len(md.Text))
	}

	// The page shows the export and the honest exported-count notice.
	f := newScriptedTodoist(t, map[string][]task{"": visible}, nil)
	v, err := f.app().page(t.Context(), req, pageState{View: "all", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	notice := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
	})
	wantNotice := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
	if notice == nil || notice.Text != wantNotice {
		t.Fatalf("truncation notice = %+v, want %q", notice, wantNotice)
	}
	if !strings.Contains(notice.Text, fmt.Sprintf("Exported %d of %d tasks", md.Shown, md.Total)) {
		t.Fatalf("notice missing exported count: %q", notice.Text)
	}

	// One oversized task cannot fit whole, so the export keeps zero tasks.
	huge := buildTaskMarkdownExport(tx, pageState{View: "all"}, []task{{ID: "h", Content: strings.Repeat("x", 2500), Priority: 4}}, contextData{}, now.Location(), "")
	if huge.Shown != 0 || huge.Total != 1 || !huge.Truncated || len(huge.Text) > maxMarkdownBytes {
		t.Fatalf("oversized single task = %+v", huge)
	}
	if strings.Contains(huge.Text, "xxx") {
		t.Fatalf("partial oversized task exported:\n%s", huge.Text)
	}
	hf := newScriptedTodoist(t, map[string][]task{"": {{ID: "h", Content: strings.Repeat("x", 2500), Priority: 4}}}, nil)
	hv, err := hf.app().page(t.Context(), req, pageState{View: "all", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(hv); err != nil {
		t.Fatal(err)
	}
	zeroNotice := findComponent(hv, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Exported 0 of 1 tasks")
	})
	if zeroNotice == nil {
		t.Fatalf("zero-shown notice missing: %+v", hv.Sections)
	}

	// Multibyte tasks respect the byte cap as well as the rune cap.
	multibyte := buildTaskMarkdownExport(tx, pageState{View: "all"}, []task{
		{ID: "m1", Content: strings.Repeat("汉", 500), Priority: 4},
		{ID: "m2", Content: strings.Repeat("汉", 500), Priority: 4},
	}, contextData{}, now.Location(), "")
	if len(multibyte.Text) > maxMarkdownBytes || utf8.RuneCountInString(multibyte.Text) > maxMarkdownRunes ||
		multibyte.Shown != 1 || multibyte.Total != 2 || !multibyte.Truncated {
		t.Fatalf("multibyte export = %d bytes, %d runes, shown %d/%d", len(multibyte.Text), utf8.RuneCountInString(multibyte.Text), multibyte.Shown, multibyte.Total)
	}

	// When every task fits, no truncation notice appears.
	short := buildTaskMarkdownExport(tx, pageState{View: "all"}, []task{{ID: "s", Content: "Short", Priority: 4}}, contextData{}, now.Location(), "")
	if short.Truncated || short.Shown != 1 || short.Total != 1 {
		t.Fatalf("short export = %+v", short)
	}
}

func TestListMarkdownExportNormalizesAndRedacts(t *testing.T) {
	token := testToken
	split := token[:3] + "\u200b" + token[3:]
	items := []task{
		{
			ID:        "t1",
			Content:   "Line1\nLine2\u202e\u200b\x07 " + split,
			Priority:  4,
			ProjectID: "proj-1",
			SectionID: "sec-1",
			Labels:    []string{"lbl-" + token, "safe"},
		},
		{
			ID:       "t2",
			Content:  "Credential https://user:pass@example.com/private done",
			Priority: 1,
		},
	}
	f := newScriptedTodoist(t, map[string][]task{"": items}, nil)
	f.setContext(
		[]project{{ID: "proj-1", Name: "Proj " + token[:4] + "\u200b" + token[4:]}},
		[]section{{ID: "sec-1", Name: "Sec " + token[:4] + "\u202e" + token[4:]}},
		nil,
	)
	v, err := f.app().page(t.Context(), pageUIRequest("en", 6), pageState{View: "all", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, comp := markdownExportText(v)
	if comp == nil || text == "" {
		t.Fatalf("markdown export missing: %+v", v.Sections)
	}
	if len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes {
		t.Fatalf("markdown export length = %d bytes", len(text))
	}
	if strings.Contains(text, "Line1\nLine2") {
		t.Fatalf("markdown export kept a newline inside a checklist item:\n%s", text)
	}
	if !strings.Contains(text, "- [ ] [P1] Line1 Line2 [REDACTED] (project: Proj [REDACTED]; section: Sec [REDACTED]; labels: lbl-[REDACTED], safe)") {
		t.Fatalf("markdown export did not collapse title/project/section/labels to one line:\n%s", text)
	}
	if !strings.Contains(text, redactedMarker) {
		t.Fatalf("markdown export did not redact secrets:\n%s", text)
	}
	for _, leak := range []string{token, "\u202e", "\u200b", "\x07", "user:pass", "example.com", "https://"} {
		if strings.Contains(text, leak) {
			t.Fatalf("markdown export leaked %q:\n%s", leak, text)
		}
	}
	for _, want := range []string{"project: Proj " + redactedMarker, "section: Sec " + redactedMarker, "labels: lbl-" + redactedMarker + ", safe", "- [ ] [P4] Credential " + redactedMarker + " done"} {
		if !strings.Contains(text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, text)
		}
	}
}

func TestListMarkdownExportUsesCodeOnlyOnUIVersion4Plus(t *testing.T) {
	a, _ := newSamplePageApp(t)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			v, err := a.page(t.Context(), pageUIRequest(locale, version), pageState{View: "all", ShowMarkdown: true})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if n := viewComponentCount(v); n > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, n)
			}
			code := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findComponent(v, func(c wire.Component) bool {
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
				if styled == nil || !strings.Contains(styled.Text, "- [ ] ") {
					t.Fatalf("%s v%d: code-styled text missing: %+v", locale, version, v.Sections)
				}
			}
			tx := textsFor(locale)
			heading := fmt.Sprintf(tx.markdownHeading, tx.all)
			text, _ := markdownExportText(v)
			if !strings.Contains(text, heading) {
				t.Fatalf("%s v%d: localized heading %q missing:\n%s", locale, version, heading, text)
			}
		}
	}
}

func TestListMarkdownExportStaysWithinViewBudget(t *testing.T) {
	var items []task
	for i := range 50 {
		items = append(items, task{
			ID:          fmt.Sprintf("t%02d", i),
			Content:     fmt.Sprintf("Task %02d ", i) + strings.Repeat("长", 400),
			Priority:    1 + i%4,
			ProjectID:   "proj-1",
			SectionID:   "sec-1",
			Labels:      []string{"reading", strings.Repeat("标", 40)},
			Description: strings.Repeat("desc ", 500),
		})
	}
	f := newScriptedTodoist(t, map[string][]task{"": items}, nil)
	f.setContext([]project{{ID: "proj-1", Name: "Work"}}, []section{{ID: "sec-1", ProjectID: "proj-1", Name: "Planning"}}, nil)
	for _, version := range []int{1, 6} {
		v, err := f.app().page(t.Context(), pageUIRequest("en", version), pageState{View: "all", ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if n := viewComponentCount(v); n > 300 {
			t.Fatalf("v%d: %d components", version, n)
		}
		text, comp := markdownExportText(v)
		if comp == nil || text == "" || len(text) > maxMarkdownBytes || utf8.RuneCountInString(text) > maxMarkdownRunes {
			t.Fatalf("v%d markdown length = %d bytes", version, len(text))
		}
		if findComponent(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && strings.Contains(c.Text, "2000")
		}) == nil {
			t.Fatalf("v%d truncation notice missing for huge tasks", version)
		}
	}
}

func TestListMarkdownExportRuneLimitBindsIndependently(t *testing.T) {
	tx := textsFor("en")
	// The byte cap is far above the text, so only the rune cap can stop the
	// second task; removing the rune check would include both tasks.
	md := buildTaskMarkdownExportWithLimits(tx, pageState{View: "all"}, []task{
		{ID: "a", Content: "aaaaaaaaaa", Priority: 4},
		{ID: "b", Content: "bbbbbbbbbb", Priority: 4},
	}, contextData{}, fixedTestNow.Location(), "", 55, 10000)
	if md.Shown != 1 || md.Total != 2 || !md.Truncated {
		t.Fatalf("rune limit export = shown %d total %d truncated %v", md.Shown, md.Total, md.Truncated)
	}
	if utf8.RuneCountInString(md.Text) > 55 || len(md.Text) > 10000 {
		t.Fatalf("rune limit export = %d runes, %d bytes", utf8.RuneCountInString(md.Text), len(md.Text))
	}
	if !strings.Contains(md.Text, "aaaaaaaaaa") || strings.Contains(md.Text, "bbbbbbbbbb") {
		t.Fatalf("rune limit kept wrong tasks:\n%s", md.Text)
	}
}

func TestListMarkdownExportCollapsesNewlinesAndPreventsLineInjection(t *testing.T) {
	freezeNow(t)
	today, _, _ := labelDates()
	items := []task{{
		ID:        "t1",
		Content:   "Safe\n- [ ] [P1] Injected",
		Priority:  4,
		Due:       &dueDate{Date: today},
		ProjectID: "proj-1",
		SectionID: "sec-1",
		Labels:    []string{"lbl\nInjected"},
	}}
	f := newScriptedTodoist(t, map[string][]task{"": items}, nil)
	f.setContext(
		[]project{{ID: "proj-1", Name: "Proj\nInjected"}},
		[]section{{ID: "sec-1", ProjectID: "proj-1", Name: "Sec\nInjected"}},
		nil,
	)
	v, err := f.app().page(t.Context(), pageUIRequest("en", 6), pageState{View: "all", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text, _ := markdownExportText(v)
	if strings.Contains(text, "\n- [ ] [P1] Injected") {
		t.Fatalf("markdown export allowed injected checklist line:\n%s", text)
	}
	if !strings.Contains(text, "- [ ] [P1] Safe - [ ] [P1] Injected") {
		t.Fatalf("markdown export did not keep title on one line:\n%s", text)
	}
	if !strings.Contains(text, "project: Proj Injected") || !strings.Contains(text, "section: Sec Injected") || !strings.Contains(text, "labels: lbl Injected") {
		t.Fatalf("markdown export did not collapse project/section/labels newlines:\n%s", text)
	}
	lines := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "- [ ] ") {
			lines++
		}
	}
	if lines != 1 {
		t.Fatalf("markdown export has %d checklist lines, want 1:\n%s", lines, text)
	}
}

func TestListMarkdownExportLocalizesVisibleLabels(t *testing.T) {
	freezeNow(t)
	today, _, _ := labelDates()
	items := []task{
		{ID: "t1", Content: "Title", Priority: 4, Due: &dueDate{Date: today, IsRecurring: true}, ProjectID: "proj-1", SectionID: "sec-1", Labels: []string{"reading", "later"}},
		{ID: "", Content: "", Priority: 1},
	}
	data := contextData{
		Projects: map[string]project{"proj-1": {ID: "proj-1", Name: "Work"}},
		Sections: map[string]section{"sec-1": {ID: "sec-1", ProjectID: "proj-1", Name: "Planning"}},
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildTaskMarkdownExport(tx, pageState{View: "all"}, items, data, fixedTestNow.Location(), "")
		for _, want := range []string{
			"- [ ] [P1] Title",
			"- [ ] [P4] " + tx.markdownTask,
			fmt.Sprintf(tx.markdownDueRecurring, today),
			fmt.Sprintf(tx.markdownProject, "Work"),
			fmt.Sprintf(tx.markdownSection, "Planning"),
			fmt.Sprintf(tx.markdownLabels, "reading, later"),
		} {
			if !strings.Contains(md.Text, want) {
				t.Fatalf("%s markdown export missing %q:\n%s", locale, want, md.Text)
			}
		}
		if locale != "en" {
			for _, hardcoded := range []string{"due: ", "project: ", "section: ", "labels: ", "(recurring)"} {
				if strings.Contains(md.Text, hardcoded) {
					t.Fatalf("%s markdown export kept hardcoded %q:\n%s", locale, hardcoded, md.Text)
				}
			}
		}
	}
}
