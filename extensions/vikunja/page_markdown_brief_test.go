package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownFixtureTask() task {
	return task{
		ID:          42,
		Identifier:  "READ-42",
		Title:       "Review reading queue",
		Description: "First line\nSecond line 上下文\nThird line",
		DueDate:     "2026-12-31T12:00:00Z",
		ProjectID:   7,
		Comments: []comment{
			{ID: 1, Comment: "Check the source\nbefore completion.", Author: user{Name: "Reader"}},
			{ID: 2, Comment: "Second comment", Author: user{Username: "writer"}},
		},
	}
}

func markdownSection(v *wire.View) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == textsFor("en").markdownTitle || v.Sections[i].Title == textsFor("zh-Hans").markdownTitle || v.Sections[i].Title == textsFor("ja").markdownTitle {
			return &v.Sections[i]
		}
	}
	return nil
}

func TestMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	tasks := []task{markdownFixtureTask()}
	f := newDuePageServer(t, tasks, 1, nil)
	a := f.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			detail, err := a.page(t.Context(), r, pageState{Mode: "detail", TaskID: 42})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(detail); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			toggle := findComponent(detail.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if toggle == nil || toggle.Title != tx.showMarkdown {
				t.Fatalf("%s v%d toggle = %+v", locale, version, toggle)
			}
			if markdownSection(detail) != nil {
				t.Fatalf("%s v%d markdown visible before toggle", locale, version)
			}
			shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "markdown", State: detail.State}})
			if err != nil || shown.View == nil {
				t.Fatalf("%s v%d toggle on: %v %+v", locale, version, err, shown)
			}
			if err := wire.CheckView(shown.View); err != nil {
				t.Fatalf("%s v%d toggle on CheckView: %v", locale, version, err)
			}
			if st := decodePageState(t, shown.View.State); !st.ShowMarkdown || st.Mode != "detail" || st.TaskID != 42 {
				t.Fatalf("%s v%d state after toggle on = %+v", locale, version, st)
			}
			toggleOff := findComponent(shown.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if toggleOff == nil || toggleOff.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide toggle = %+v", locale, version, toggleOff)
			}
			sec := markdownSection(shown.View)
			if sec == nil || sec.Title != tx.markdownTitle || len(sec.Items) != 1 {
				t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
			}
			code := sec.Items[0]
			if version >= 4 {
				if code.Type != wire.ComponentCode || code.Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, code)
				}
			} else if code.Type != wire.ComponentText || code.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d markdown fallback component = %+v", locale, version, code)
			}
			text := code.Text
			if !strings.HasPrefix(text, fmt.Sprintf(tx.markdownHeader, 42, "Review reading queue")+"\n") {
				t.Fatalf("%s v%d header missing:\n%s", locale, version, text)
			}
			for _, want := range []string{
				fmt.Sprintf(tx.markdownProject, 7) + "\n",
				fmt.Sprintf(tx.markdownDue, "2026-12-31T12:00:00Z") + "\n",
				"\n" + tx.markdownDescription + "\n",
				"\n" + tx.markdownComments + "\n",
				"First line\nSecond line 上下文\nThird line",
				"- Reader: Check the source\n  before completion.",
				"- writer: Second comment",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s v%d missing %q in:\n%s", locale, version, want, text)
				}
			}
			if locale != "en" {
				for _, englishOnly := range []string{"# Task #", "Project:", "Due:", "## Description", "## Comments"} {
					if strings.Contains(text, englishOnly) {
						t.Fatalf("%s v%d kept hardcoded English label %q:\n%s", locale, version, englishOnly, text)
					}
				}
			}
			if utf8.RuneCountInString(text) > maxMarkdownRunes || len(text) > maxMarkdownBytes {
				t.Fatalf("%s v%d export bounds exceeded", locale, version)
			}
			hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "markdown", State: shown.View.State}})
			if err != nil || hidden.View == nil {
				t.Fatalf("%s v%d toggle off: %v %+v", locale, version, err, hidden)
			}
			if st := decodePageState(t, hidden.View.State); st.ShowMarkdown {
				t.Fatalf("%s v%d state still shows markdown", locale, version)
			}
			if markdownSection(hidden.View) != nil {
				t.Fatalf("%s v%d markdown still visible after hide", locale, version)
			}
		}
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	tasks := []task{
		{ID: 50, ProjectID: 7, DueDate: "0001-01-01T00:00:00Z", Comments: []comment{{ID: 1, Comment: "   ", Author: user{Username: "reader"}}}},
		{ID: 51, Title: "Title only", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z"},
		{ID: 52, Description: "Description only", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z"},
		{ID: 53, ProjectID: 7, DueDate: "0001-01-01T00:00:00Z", Comments: []comment{{ID: 1, Comment: "Comment only", Author: user{Username: "reader"}}}},
	}
	f := newDuePageServer(t, tasks, 1, nil)
	a := f.app(pageTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	noContent, err := a.page(t.Context(), r, pageState{Mode: "detail", TaskID: 50, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(noContent); err != nil {
		t.Fatal(err)
	}
	if findComponent(noContent.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil {
		t.Fatal("no-content task offered markdown toggle")
	}
	if decodePageState(t, noContent.State).ShowMarkdown {
		t.Fatal("no-content task kept ShowMarkdown true")
	}
	if markdownSection(noContent) != nil {
		t.Fatal("no-content task rendered markdown section")
	}
	for _, id := range []int64{51, 52, 53} {
		v, err := a.page(t.Context(), r, pageState{Mode: "detail", TaskID: id})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		toggle := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
		if toggle == nil {
			t.Fatalf("task %d missing markdown toggle", id)
		}
		md := buildMarkdownBrief(mustTask(tasks, id), textsFor("en"), "")
		if !md.HasContent || md.Text == "" {
			t.Fatalf("task %d brief missing: %+v", id, md)
		}
	}
}

func mustTask(tasks []task, id int64) task {
	for _, item := range tasks {
		if item.ID == id {
			return item
		}
	}
	return task{}
}

func TestMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	en := textsFor("en")
	t.Run("rune limit", func(t *testing.T) {
		var lines []string
		for i := range 30 {
			lines = append(lines, fmt.Sprintf("%02d %s", i, strings.Repeat("a", 97)))
		}
		item := task{ID: 60, Title: "Rune limit", ProjectID: 7, DueDate: "2026-12-31T12:00:00Z", Description: strings.Join(lines, "\n")}
		md := buildMarkdownBrief(item, en, "")
		if !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("rune truncation missing: %+v", md)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("rune export bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		expectedLines := []string{"# Task #60: Rune limit", "Project: 7", "Due: 2026-12-31T12:00:00Z", "", "## Description", ""}
		expectedLines = append(expectedLines, lines...)
		gotLines := strings.Split(md.Text, "\n")
		if len(gotLines) != md.Shown || md.Total != len(expectedLines) {
			t.Fatalf("line counts wrong: got=%d shown=%d total=%d wantTotal=%d", len(gotLines), md.Shown, md.Total, len(expectedLines))
		}
		for i := range gotLines {
			if gotLines[i] != expectedLines[i] {
				t.Fatalf("line %d = %q, want whole line %q", i, gotLines[i], expectedLines[i])
			}
		}
		if strings.Contains(md.Text, lines[len(lines)-1]) {
			t.Fatal("truncated rune export still contains the last line")
		}
	})

	t.Run("byte limit", func(t *testing.T) {
		line := strings.Repeat("字", 50)
		var lines []string
		for range 30 {
			lines = append(lines, line)
		}
		item := task{ID: 61, Title: "Byte limit", ProjectID: 7, DueDate: "2026-12-31T12:00:00Z", Description: strings.Join(lines, "\n")}
		md := buildMarkdownBrief(item, en, "")
		if !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("byte truncation missing: %+v", md)
		}
		if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
			t.Fatalf("byte export bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		gotLines := strings.Split(md.Text, "\n")
		if len(gotLines) != md.Shown {
			t.Fatalf("byte export lines = %d, shown = %d", len(gotLines), md.Shown)
		}
		expected := []string{"# Task #61: Byte limit", "Project: 7", "Due: 2026-12-31T12:00:00Z", "", "## Description", ""}
		expected = append(expected, lines...)
		if md.Total != len(expected) {
			t.Fatalf("byte total = %d, want %d", md.Total, len(expected))
		}
		for i, got := range gotLines {
			if got != expected[i] {
				t.Fatalf("byte line %d = %q, want %q", i, got, expected[i])
			}
		}
	})

	t.Run("stops at first non-fitting line", func(t *testing.T) {
		longLine := strings.Repeat("b", 1800)
		tooLong := strings.Repeat("c", 500)
		item := task{ID: 62, Title: "Stop early", ProjectID: 7, DueDate: "2026-12-31T12:00:00Z", Description: longLine + "\n" + tooLong + "\ntail"}
		md := buildMarkdownBrief(item, en, "")
		if !md.Truncated || !strings.Contains(md.Text, longLine) || strings.Contains(md.Text, "tail") || strings.Contains(md.Text, tooLong) {
			t.Fatalf("whole-line stop wrong: truncated=%v text=%q", md.Truncated, md.Text)
		}
		if len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatal("stop-early bounds exceeded")
		}
	})

	t.Run("long title header still fits", func(t *testing.T) {
		title := strings.Repeat("字", 600)
		item := task{ID: 63, Title: title, Description: "body", ProjectID: 7}
		md := buildMarkdownBrief(item, en, "")
		if !md.HasContent || md.Truncated || len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("long title brief invalid: %+v", md)
		}
		if !strings.Contains(md.Text, "# Task #63: "+title) || !strings.Contains(md.Text, "body") {
			t.Fatalf("long title header wrong:\n%s", md.Text)
		}
	})

	t.Run("huge title clipping is disclosed", func(t *testing.T) {
		item := task{ID: 68, Title: strings.Repeat("A", 5000), Description: "body", ProjectID: 7}
		md := buildMarkdownBrief(item, en, "")
		if !md.HasContent || !md.Truncated || len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("huge title brief invalid: %+v", md)
		}
		if !strings.Contains(md.Text, "…") || strings.Contains(md.Text, strings.Repeat("A", 2000)) {
			t.Fatalf("huge title was not clipped with ellipsis:\n%s", md.Text)
		}
		f := newDuePageServer(t, []task{item}, 1, nil)
		v, err := f.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", TaskID: 68, ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		sec := markdownSection(v)
		if sec == nil || len(sec.Items) != 2 || !strings.Contains(sec.Items[1].Text, fmt.Sprintf(textsFor("en").markdownTruncated, md.Shown, md.Total)) {
			t.Fatalf("huge title notice missing: %+v", sec)
		}
	})
}

func TestMarkdownBriefRedactsSplitSecretsAndPreservesNewlines(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	item := task{
		ID:          64,
		Title:       "Title " + splitZero,
		Description: "Line1 " + splitZero + "\nLine2 https://user:\u200bsecretpass@vikunja.example/x\nLine3 " + splitBidi,
		ProjectID:   7,
		DueDate:     "2026-12-31T12:00:00Z",
		Comments: []comment{{
			ID:      1,
			Comment: "Comment " + splitControl + "\nSecond comment line " + splitZero + " http://proxyuser:proxy\u200bpass@proxy.example:8080",
			Author:  user{Name: "Author " + splitBidi},
		}},
	}
	md := buildMarkdownBrief(item, textsFor("en"), token)
	if !md.HasContent || !strings.Contains(md.Text, "[REDACTED]") {
		t.Fatalf("missing redaction: %+v", md)
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("brief leaked %q:\n%s", leaked, md.Text)
		}
	}
	for _, want := range []string{"- Author [REDACTED]: Comment [REDACTED]", "Line1 [REDACTED]\nLine2 https://[REDACTED]@vikunja.example/x\nLine3 [REDACTED]", "Second comment line [REDACTED]"} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("brief missing %q:\n%s", want, md.Text)
		}
	}
	if len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatal("brief bounds exceeded")
	}

	f := newDuePageServer(t, []task{item}, 1, nil)
	a := f.app(pageTestNow())
	detail, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", TaskID: 64, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	text := allViewText(detail)
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatal("rendered detail lost redaction")
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, "secretpass", "proxyuser", "proxypass", "\u200b", "\u202e"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("rendered detail leaked %q:\n%s", leaked, text)
		}
	}
}

func TestMarkdownBriefLocalizedTruncationNotice(t *testing.T) {
	var desc []string
	for i := range 30 {
		desc = append(desc, fmt.Sprintf("%02d %s", i, strings.Repeat("d", 97)))
	}
	item := task{ID: 65, Title: "Notice task", ProjectID: 7, DueDate: "2026-12-31T12:00:00Z", Description: strings.Join(desc, "\n")}
	f := newDuePageServer(t, []task{item}, 1, nil)
	a := f.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(item, tx, "")
		if !md.Truncated {
			t.Fatalf("%s brief not truncated", locale)
		}
		wantNotice := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
		for _, version := range []int{2, 4, 6} {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "detail", TaskID: 65, ShowMarkdown: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			sec := markdownSection(v)
			if sec == nil || len(sec.Items) != 2 {
				t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
			}
			notice := sec.Items[1]
			if notice.Type != wire.ComponentText || notice.Style != wire.TextStyleSecondary || notice.Text != wantNotice {
				t.Fatalf("%s v%d notice = %+v, want %q", locale, version, notice, wantNotice)
			}
			for _, bad := range []string{"%d", "%s", "%!"} {
				if strings.Contains(notice.Text, bad) {
					t.Fatalf("%s v%d raw placeholder in notice: %q", locale, version, notice.Text)
				}
			}
			if !strings.Contains(notice.Text, fmt.Sprint(md.Shown)) || !strings.Contains(notice.Text, fmt.Sprint(md.Total)) {
				t.Fatalf("%s v%d notice missing counts %d/%d: %q", locale, version, md.Shown, md.Total, notice.Text)
			}
		}
	}
}

func TestMarkdownBriefZeroAndInvalidDueDates(t *testing.T) {
	en := textsFor("en")
	for name, due := range map[string]string{
		"zero":    "0001-01-01T00:00:00Z",
		"empty":   "",
		"invalid": "not-a-date",
	} {
		item := task{ID: 66, Title: "Due test", ProjectID: 7, DueDate: due, Description: "Body"}
		md := buildMarkdownBrief(item, en, "")
		if !md.HasContent || !strings.Contains(md.Text, "Due: none\n") || strings.Contains(md.Text, "0001-01-01") || strings.Contains(md.Text, "not-a-date") {
			t.Fatalf("%s due date brief wrong:\n%s", name, md.Text)
		}
	}
}

func TestMarkdownBriefClipsHugeAuthorAndStillIncludesComments(t *testing.T) {
	item := task{
		ID:        67,
		Title:     "Author clip",
		ProjectID: 7,
		DueDate:   "2026-12-31T12:00:00Z",
		Comments:  []comment{{ID: 1, Comment: "Visible comment", Author: user{Name: strings.Repeat("A", 5000)}}},
	}
	md := buildMarkdownBrief(item, textsFor("en"), "")
	if !md.HasContent || len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("author clip brief invalid: %+v", md)
	}
	if !strings.Contains(md.Text, "Visible comment") || strings.Contains(md.Text, strings.Repeat("A", 500)) {
		t.Fatalf("huge author was not clipped or comment lost:\n%s", md.Text)
	}
}

func TestMarkdownBriefAuthorFallsBackToUsernameAfterCleaning(t *testing.T) {
	item := task{
		ID:        69,
		Title:     "Author fallback",
		ProjectID: 7,
		Comments:  []comment{{ID: 1, Comment: "Visible", Author: user{Name: "   \u200b", Username: "alice"}}},
	}
	md := buildMarkdownBrief(item, textsFor("en"), "")
	if !md.HasContent || !strings.Contains(md.Text, "- alice: Visible") || strings.Contains(md.Text, "- Vikunja user: Visible") {
		t.Fatalf("author fallback wrong:\n%s", md.Text)
	}
	f := newDuePageServer(t, []task{item}, 1, nil)
	v, err := f.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", TaskID: 69})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if text := allViewText(v); !strings.Contains(text, "alice: Visible") {
		t.Fatalf("detail view author fallback wrong:\n%s", text)
	}
}

func TestMarkdownBriefCountsLinesForLargeDescription(t *testing.T) {
	lines := make([]string, 20000)
	for i := range lines {
		lines[i] = "line"
	}
	item := task{ID: 70, Title: "Large", ProjectID: 7, Description: strings.Join(lines, "\n")}
	md := buildMarkdownBrief(item, textsFor("en"), "")
	if !md.HasContent || !md.Truncated || md.Total != 6+len(lines) || md.Shown >= md.Total {
		t.Fatalf("large description brief counts wrong: %+v", md)
	}
	if len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("large description brief bounds exceeded: runes=%d bytes=%d", len([]rune(md.Text)), len(md.Text))
	}
	if got := len(strings.Split(md.Text, "\n")); got != md.Shown {
		t.Fatalf("large description shown lines = %d, want %d", got, md.Shown)
	}
}

func TestMarkdownBriefLocalizedLabelsAndNone(t *testing.T) {
	item := task{ID: 71, Title: "Localized", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z", Description: "Body", Comments: []comment{{ID: 1, Comment: "Note", Author: user{Username: "reader"}}}}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(item, tx, "")
		for _, want := range []string{
			fmt.Sprintf(tx.markdownHeader, 71, "Localized"),
			fmt.Sprintf(tx.markdownProject, 7),
			fmt.Sprintf(tx.markdownDue, tx.markdownNone),
			tx.markdownDescription,
			tx.markdownComments,
		} {
			if !strings.Contains(md.Text, want) {
				t.Fatalf("%s brief missing %q:\n%s", locale, want, md.Text)
			}
		}
		if strings.Contains(md.Text, "0001-01-01") {
			t.Fatalf("%s brief kept zero due date:\n%s", locale, md.Text)
		}
		if locale == "ja" {
			spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
			for _, line := range strings.Split(md.Text, "\n") {
				if match := spacedJa.FindString(line); match != "" {
					t.Fatalf("ja brief has Japanese/English spacing %q in line %q", match, line)
				}
			}
		}
	}
}

func TestTextComponentsCapOnlyMarksWhenTextRemains(t *testing.T) {
	exact := make([]string, 220)
	for i := range exact {
		exact[i] = "x"
	}
	items := textComponents(strings.Join(exact, "\n"))
	if len(items) != 220 {
		t.Fatalf("exact 220 components = %d", len(items))
	}
	if items[len(items)-1].Text != "x" || strings.Contains(items[len(items)-1].Text, " […]") {
		t.Fatalf("exact 220 components were trimmed: %q", items[len(items)-1].Text)
	}
	withEmptyTail := textComponents(strings.Join(exact, "\n") + "\n\n")
	if len(withEmptyTail) != 220 || strings.Contains(withEmptyTail[len(withEmptyTail)-1].Text, " […]") {
		t.Fatalf("empty tail triggered trimming: %q", withEmptyTail[len(withEmptyTail)-1].Text)
	}
	more := append(append([]string(nil), exact...), "y")
	moreItems := textComponents(strings.Join(more, "\n"))
	if len(moreItems) != 220 || !strings.HasSuffix(moreItems[len(moreItems)-1].Text, " […]") {
		t.Fatalf("221st line did not mark truncation: %q", moreItems[len(moreItems)-1].Text)
	}
	longLine := make([]string, 219)
	for i := range longLine {
		longLine[i] = "x"
	}
	longLine = append(longLine, strings.Repeat("z", 1801))
	chunkItems := textComponents(strings.Join(longLine, "\n"))
	if len(chunkItems) != 220 || !strings.HasSuffix(chunkItems[len(chunkItems)-1].Text, " […]") {
		t.Fatalf("remaining runes in same line did not mark truncation: %q", chunkItems[len(chunkItems)-1].Text)
	}
	exactLong := make([]string, 219)
	for i := range exactLong {
		exactLong[i] = "x"
	}
	exactLong = append(exactLong, strings.Repeat("z", 1800))
	exactChunk := textComponents(strings.Join(exactLong, "\n"))
	if len(exactChunk) != 220 || strings.Contains(exactChunk[len(exactChunk)-1].Text, " […]") || len([]rune(exactChunk[len(exactChunk)-1].Text)) != 1800 {
		t.Fatalf("exact 220th full chunk was trimmed: len=%d", len([]rune(exactChunk[len(exactChunk)-1].Text)))
	}
}
