package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func planeMDFixtureItem() workItem {
	item := planeDueTestItem("item-42", "Review reading queue", 42, "high", "2026-12-31")
	item.DescriptionStripped = "First line\nSecond line 上下文\nThird line"
	item.State = entityRef{ID: "state-backlog", Name: "Backlog", Group: "backlog"}
	return item
}

func planeMDSection(v *wire.View, tx *texts) *wire.Section {
	if v == nil {
		return nil
	}
	for i := range v.Sections {
		if v.Sections[i].Title == tx.markdownTitle {
			return &v.Sections[i]
		}
	}
	return nil
}

func TestPlaneMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	planeClearProxyEnv(t)
	item := planeMDFixtureItem()
	f := newPlaneDueTestServer(t, map[int][]workItem{1: {item}}, 1)
	a := f.app(planeFocusNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			detail, err := a.page(t.Context(), r, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: "item-42"})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(detail); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			toggle := planeFocusFind(detail.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if toggle == nil || toggle.Title != tx.showMarkdown {
				t.Fatalf("%s v%d toggle = %+v", locale, version, toggle)
			}
			if planeMDSection(detail, tx) != nil {
				t.Fatalf("%s v%d markdown visible before toggle", locale, version)
			}
			shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "markdown", State: detail.State}})
			if err != nil || shown.View == nil {
				t.Fatalf("%s v%d toggle on: %v %+v", locale, version, err, shown)
			}
			if err := wire.CheckView(shown.View); err != nil {
				t.Fatalf("%s v%d toggle on CheckView: %v", locale, version, err)
			}
			if st := planeFocusDecodeState(t, shown.View.State); !st.ShowMarkdown || st.Mode != "detail" || st.WorkItemID != "item-42" {
				t.Fatalf("%s v%d state after toggle on = %+v", locale, version, st)
			}
			toggleOff := planeFocusFind(shown.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if toggleOff == nil || toggleOff.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide toggle = %+v", locale, version, toggleOff)
			}
			sec := planeMDSection(shown.View, tx)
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
				fmt.Sprintf(tx.markdownSequence, 42) + "\n",
				fmt.Sprintf(tx.markdownState, "Backlog") + "\n",
				fmt.Sprintf(tx.markdownPriority, "high") + "\n",
				fmt.Sprintf(tx.markdownDue, "2026-12-31") + "\n",
				"\n" + tx.markdownDescription + "\n",
				"First line\nSecond line 上下文\nThird line",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s v%d missing %q in:\n%s", locale, version, want, text)
				}
			}
			if locale != "en" {
				for _, englishOnly := range []string{"# Work item #", "Sequence:", "State:", "Priority:", "Target date:", "## Description"} {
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
			if st := planeFocusDecodeState(t, hidden.View.State); st.ShowMarkdown {
				t.Fatalf("%s v%d state still shows markdown", locale, version)
			}
			if planeMDSection(hidden.View, tx) != nil {
				t.Fatalf("%s v%d markdown still visible after hide", locale, version)
			}
		}
	}
	item2 := planeMDFixtureItem()
	f2 := newPlaneDueTestServer(t, map[int][]workItem{1: {item2}}, 1)
	a2 := f2.app(planeFocusNow())
	detail, err := a2.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: "item-42"})
	if err != nil {
		t.Fatal(err)
	}
	alias, err := a2.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "md", State: detail.State}})
	if err != nil || alias.View == nil || !planeFocusDecodeState(t, alias.View.State).ShowMarkdown {
		t.Fatalf("md alias toggle failed: %v %+v", err, alias)
	}
}

func TestPlaneMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	planeClearProxyEnv(t)
	blank := planeDueTestItem("item-50", "", 50, "none", "")
	blank.DescriptionStripped = "   "
	titleOnly := planeDueTestItem("item-51", "Title only", 51, "none", "")
	descOnly := planeDueTestItem("item-52", "", 52, "none", "")
	descOnly.DescriptionStripped = "Description only"
	f := newPlaneDueTestServer(t, map[int][]workItem{1: {blank, titleOnly, descOnly}}, 1)
	a := f.app(planeFocusNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	noContent, err := a.page(t.Context(), r, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: "item-50", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(noContent); err != nil {
		t.Fatal(err)
	}
	if planeFocusFind(noContent.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil {
		t.Fatal("no-content item offered markdown toggle")
	}
	if planeFocusDecodeState(t, noContent.State).ShowMarkdown {
		t.Fatal("no-content item kept ShowMarkdown true")
	}
	if planeMDSection(noContent, textsFor("en")) != nil {
		t.Fatal("no-content item rendered markdown section")
	}
	for _, id := range []string{"item-51", "item-52"} {
		v, err := a.page(t.Context(), r, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: id})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		toggle := planeFocusFind(v.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
		if toggle == nil {
			t.Fatalf("item %s missing markdown toggle", id)
		}
		var item workItem
		for _, candidate := range []workItem{blank, titleOnly, descOnly} {
			if candidate.ID == id {
				item = candidate
			}
		}
		md := buildMarkdownBrief(item, textsFor("en"), "")
		if !md.HasContent || md.Text == "" {
			t.Fatalf("item %s brief missing: %+v", id, md)
		}
	}
}

func TestPlaneMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	planeClearProxyEnv(t)
	en := textsFor("en")
	t.Run("rune limit", func(t *testing.T) {
		var lines []string
		for i := range 30 {
			lines = append(lines, fmt.Sprintf("%02d %s", i, strings.Repeat("a", 97)))
		}
		item := planeMDFixtureItem()
		item.SequenceID = 60
		item.Name = "Rune limit"
		item.DescriptionStripped = strings.Join(lines, "\n")
		md := buildMarkdownBrief(item, en, "")
		if !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("rune truncation missing: %+v", md)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("rune export bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		expectedLines := []string{"# Work item #60: Rune limit", "Sequence: #60", "State: Backlog", "Priority: high", "Target date: 2026-12-31", "", "## Description", ""}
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
		item := planeMDFixtureItem()
		item.SequenceID = 61
		item.Name = "Byte limit"
		item.DescriptionStripped = strings.Join(lines, "\n")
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
		expected := []string{"# Work item #61: Byte limit", "Sequence: #61", "State: Backlog", "Priority: high", "Target date: 2026-12-31", "", "## Description", ""}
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
		item := planeMDFixtureItem()
		item.SequenceID = 62
		item.Name = "Stop early"
		item.DescriptionStripped = longLine + "\n" + tooLong + "\ntail"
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
		item := planeMDFixtureItem()
		item.SequenceID = 63
		item.Name = title
		item.DescriptionStripped = "body"
		md := buildMarkdownBrief(item, en, "")
		if !md.HasContent || md.Truncated || len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("long title brief invalid: %+v", md)
		}
		if !strings.Contains(md.Text, "# Work item #63: "+title) || !strings.Contains(md.Text, "body") {
			t.Fatalf("long title header wrong:\n%s", md.Text)
		}
	})

	t.Run("huge title clipping is disclosed", func(t *testing.T) {
		item := planeMDFixtureItem()
		item.SequenceID = 68
		item.Name = strings.Repeat("A", 5000)
		item.DescriptionStripped = "body"
		md := buildMarkdownBrief(item, en, "")
		if !md.HasContent || !md.Truncated || len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("huge title brief invalid: %+v", md)
		}
		if !strings.Contains(md.Text, "…") || strings.Contains(md.Text, strings.Repeat("A", 2000)) {
			t.Fatalf("huge title was not clipped with ellipsis:\n%s", md.Text)
		}
		f := newPlaneDueTestServer(t, map[int][]workItem{1: {item}}, 1)
		v, err := f.app(planeFocusNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: item.ID, ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		sec := planeMDSection(v, en)
		if sec == nil || len(sec.Items) != 2 || !strings.Contains(sec.Items[1].Text, fmt.Sprintf(en.markdownTruncated, md.Shown, md.Total)) {
			t.Fatalf("huge title notice missing: %+v", sec)
		}
	})

	t.Run("exact 2000 character and byte boundary", func(t *testing.T) {
		item := planeMDFixtureItem()
		item.SequenceID = 70
		item.Name = "Exact boundary"
		prefixLines := []string{
			"# Work item #70: Exact boundary",
			"Sequence: #70",
			"State: Backlog",
			"Priority: high",
			"Target date: 2026-12-31",
			"",
			"## Description",
			"",
		}
		prefix := strings.Join(prefixLines, "\n") + "\n"
		remaining := maxMarkdownBytes - len(prefix)
		if remaining <= 0 {
			t.Fatalf("prefix too long: %d", len(prefix))
		}
		exactLine := strings.Repeat("a", remaining)
		item.DescriptionStripped = exactLine
		md := buildMarkdownBrief(item, en, "")
		if md.Truncated || md.Shown != 9 || md.Total != 9 {
			t.Fatalf("exact boundary marked truncated: %+v", md)
		}
		if len(md.Text) != maxMarkdownBytes || utf8.RuneCountInString(md.Text) != maxMarkdownRunes || md.Text != prefix+exactLine {
			t.Fatalf("exact boundary text wrong: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		item.DescriptionStripped = exactLine + "\nnext"
		withNext := buildMarkdownBrief(item, en, "")
		if !withNext.Truncated || withNext.Shown != 9 || withNext.Total != 10 {
			t.Fatalf("next line after exact boundary not truncated: %+v", withNext)
		}
		if withNext.Text != prefix+exactLine || len(withNext.Text) != maxMarkdownBytes {
			t.Fatalf("next line after exact boundary changed text: len=%d", len(withNext.Text))
		}
		item.DescriptionStripped = exactLine + "a"
		over := buildMarkdownBrief(item, en, "")
		if !over.Truncated || over.Shown != 8 || over.Total != 9 {
			t.Fatalf("over-by-one line should stop before description: %+v", over)
		}
		if over.Text != strings.Join(prefixLines, "\n") {
			t.Fatalf("over-by-one text = %q, want %q", over.Text, strings.Join(prefixLines, "\n"))
		}
	})
}

func TestPlaneMarkdownBriefRedactsSplitSecretsAndPreservesNewlines(t *testing.T) {
	planeClearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	item := planeMDFixtureItem()
	item.SequenceID = 64
	item.Name = "Title " + splitZero
	item.State = entityRef{ID: "state-backlog", Name: "State " + splitBidi, Group: "backlog"}
	item.DescriptionStripped = "Line1 " + splitZero + "\nLine2 https://user:\u200bsecretpass@plane.example/x\nLine3 " + splitBidi + " http://proxyuser:proxy\u200bpass@proxy.example:8080\nLine4 " + splitControl
	md := buildMarkdownBrief(item, textsFor("en"), token)
	if !md.HasContent || !strings.Contains(md.Text, "[REDACTED]") {
		t.Fatalf("missing redaction: %+v", md)
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(md.Text, leaked) {
			t.Fatalf("brief leaked %q:\n%s", leaked, md.Text)
		}
	}
	for _, want := range []string{
		"State: State [REDACTED]\n",
		"Line1 [REDACTED]\nLine2 https://[REDACTED]@plane.example/x\nLine3 [REDACTED] http://[REDACTED]@proxy.example:8080\nLine4 [REDACTED]",
	} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("brief missing %q:\n%s", want, md.Text)
		}
	}
	if len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatal("brief bounds exceeded")
	}
	f := newPlaneDueTestServer(t, map[int][]workItem{1: {item}}, 1)
	a := f.app(planeFocusNow())
	detail, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: item.ID, ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	text := planeFocusAllText(detail)
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatal("rendered detail lost redaction")
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, "secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("rendered detail leaked %q:\n%s", leaked, text)
		}
	}
}

func TestPlaneMarkdownBriefLocalizedTruncationNotice(t *testing.T) {
	planeClearProxyEnv(t)
	var desc []string
	for i := range 30 {
		desc = append(desc, fmt.Sprintf("%02d %s", i, strings.Repeat("d", 97)))
	}
	item := planeMDFixtureItem()
	item.SequenceID = 65
	item.Name = "Notice item"
	item.DescriptionStripped = strings.Join(desc, "\n")
	f := newPlaneDueTestServer(t, map[int][]workItem{1: {item}}, 1)
	a := f.app(planeFocusNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(item, tx, "")
		if !md.Truncated {
			t.Fatalf("%s brief not truncated", locale)
		}
		wantNotice := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
		for _, version := range []int{2, 4, 6} {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: item.ID, ShowMarkdown: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			sec := planeMDSection(v, tx)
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

func TestPlaneMarkdownBriefLocalizedLabelsAndNone(t *testing.T) {
	planeClearProxyEnv(t)
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for name, due := range map[string]string{"empty": "", "invalid": "not-a-date", "zero": "0001-01-01"} {
		item := planeMDFixtureItem()
		item.SequenceID = 66
		item.Name = "Due test"
		item.TargetDate = due
		item.DescriptionStripped = "Body"
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			tx := textsFor(locale)
			md := buildMarkdownBrief(item, tx, "")
			if !md.HasContent {
				t.Fatalf("%s %s brief missing", name, locale)
			}
			for _, want := range []string{
				fmt.Sprintf(tx.markdownHeader, 66, "Due test"),
				fmt.Sprintf(tx.markdownSequence, 66),
				fmt.Sprintf(tx.markdownState, "Backlog"),
				fmt.Sprintf(tx.markdownPriority, "high"),
				fmt.Sprintf(tx.markdownDue, tx.markdownNone),
				tx.markdownDescription,
			} {
				if !strings.Contains(md.Text, want) {
					t.Fatalf("%s %s brief missing %q:\n%s", name, locale, want, md.Text)
				}
			}
			if due != "" && strings.Contains(md.Text, due) {
				t.Fatalf("%s %s brief leaked invalid due date:\n%s", name, locale, md.Text)
			}
			if locale == "ja" {
				for _, line := range strings.Split(md.Text, "\n") {
					if match := spacedJa.FindString(line); match != "" {
						t.Fatalf("ja brief has Japanese/English spacing %q in line %q", match, line)
					}
				}
			}
		}
	}
	untitled := planeMDFixtureItem()
	untitled.SequenceID = 67
	untitled.Name = ""
	untitled.DescriptionStripped = "Body only"
	untitled.State = entityRef{}
	untitled.Priority = ""
	md := buildMarkdownBrief(untitled, textsFor("en"), "")
	if !md.HasContent || !strings.HasPrefix(md.Text, "# Work item #67\nSequence: #67\nState: none\nPriority: none\nTarget date: 2026-12-31\n") {
		t.Fatalf("untitled brief wrong:\n%s", md.Text)
	}
}

func TestPlaneMarkdownBriefCountsLinesForLargeDescription(t *testing.T) {
	planeClearProxyEnv(t)
	lines := make([]string, 20000)
	for i := range lines {
		lines[i] = "line"
	}
	item := planeMDFixtureItem()
	item.SequenceID = 70
	item.Name = "Large"
	item.DescriptionStripped = strings.Join(lines, "\n")
	md := buildMarkdownBrief(item, textsFor("en"), "")
	if !md.HasContent || !md.Truncated || md.Total != 8+len(lines) || md.Shown >= md.Total {
		t.Fatalf("large description brief counts wrong: %+v", md)
	}
	if len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("large description brief bounds exceeded: runes=%d bytes=%d", len([]rune(md.Text)), len(md.Text))
	}
	if got := len(strings.Split(md.Text, "\n")); got != md.Shown {
		t.Fatalf("large description shown lines = %d, want %d", got, md.Shown)
	}
}

func TestPlaneDetailViewComponentCountWithinItemsMost(t *testing.T) {
	planeClearProxyEnv(t)
	item := planeMDFixtureItem()
	item.SequenceID = 71
	item.DescriptionStripped = strings.Repeat("line\n", 30000)
	v := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: item.ID, ShowMarkdown: true}, item, "", "")
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("detail CheckView: %v", err)
	}
	total := 0
	for _, sec := range v.Sections {
		total += len(sec.Items)
	}
	if total > wire.ItemsMost {
		t.Fatalf("detail components = %d, want <= %d", total, wire.ItemsMost)
	}
	if planeMDSection(v, textsFor("en")) == nil {
		t.Fatal("markdown section missing")
	}
}

func TestPlaneTextComponentsCapOnlyMarksWhenTextRemains(t *testing.T) {
	planeClearProxyEnv(t)
	exact := make([]string, 240)
	for i := range exact {
		exact[i] = "x"
	}
	items := textComponents(strings.Join(exact, "\n"))
	if len(items) != 240 {
		t.Fatalf("exact 240 components = %d", len(items))
	}
	if items[len(items)-1].Text != "x" || strings.Contains(items[len(items)-1].Text, " […]") {
		t.Fatalf("exact 240 components were trimmed: %q", items[len(items)-1].Text)
	}
	withEmptyTail := textComponents(strings.Join(exact, "\n") + "\n\n")
	if len(withEmptyTail) != 240 || strings.Contains(withEmptyTail[len(withEmptyTail)-1].Text, " […]") {
		t.Fatalf("empty tail triggered trimming: %q", withEmptyTail[len(withEmptyTail)-1].Text)
	}
	more := append(append([]string(nil), exact...), "y")
	moreItems := textComponents(strings.Join(more, "\n"))
	if len(moreItems) != 240 || !strings.HasSuffix(moreItems[len(moreItems)-1].Text, " […]") {
		t.Fatalf("241st line did not mark truncation: %q", moreItems[len(moreItems)-1].Text)
	}
	longLine := make([]string, 239)
	for i := range longLine {
		longLine[i] = "x"
	}
	longLine = append(longLine, strings.Repeat("z", 1801))
	chunkItems := textComponents(strings.Join(longLine, "\n"))
	if len(chunkItems) != 240 || !strings.HasSuffix(chunkItems[len(chunkItems)-1].Text, " […]") {
		t.Fatalf("remaining runes in same line did not mark truncation: %q", chunkItems[len(chunkItems)-1].Text)
	}
	exactLong := make([]string, 239)
	for i := range exactLong {
		exactLong[i] = "x"
	}
	exactLong = append(exactLong, strings.Repeat("z", 1800))
	exactChunk := textComponents(strings.Join(exactLong, "\n"))
	if len(exactChunk) != 240 || strings.Contains(exactChunk[len(exactChunk)-1].Text, " […]") || len([]rune(exactChunk[len(exactChunk)-1].Text)) != 1800 {
		t.Fatalf("exact 240th full chunk was trimmed: len=%d", len([]rune(exactChunk[len(exactChunk)-1].Text)))
	}
}

func TestPlaneMarkdownBriefFormDraftsStayRawWhileDisplayAndExportRedact(t *testing.T) {
	planeClearProxyEnv(t)
	token := testToken
	rawName := "Draft " + token
	rawDesc := "Body " + token
	var mu sync.Mutex
	var created map[string]any
	item := sampleItem()
	item.State = entityRef{ID: "state-progress", Name: "State " + token, Group: "started"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/workspaces/personal/projects/project-1/states/":
			_ = json.NewEncoder(w).Encode(page[workflowState]{Results: []workflowState{{ID: "state-progress", Name: "State " + token, Group: "started"}}})
		case r.URL.Path == "/workspaces/personal/projects/project-1/work-items/" && r.Method == http.MethodPost:
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			created = in
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(item)
		case r.URL.Path == "/workspaces/personal/projects/project-1/work-items/item-1/":
			_ = json.NewEncoder(w).Encode(item)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, token), workspace: "personal", receipts: newWriteStore("")}

	createState := pageState{Mode: "create", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", DraftID: "draft-raw", Name: rawName, Description: rawDesc, TargetDate: "2026-12-31", Priority: "high"}
	cv, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, createState)
	if err != nil {
		t.Fatalf("createView: %v", err)
	}
	if err := wire.CheckView(cv); err != nil {
		t.Fatal(err)
	}
	nameField, ok := findViewField(cv, "name")
	if !ok || nameField.Value != rawName {
		t.Fatalf("create name field was altered: ok=%v value=%q", ok, nameField.Value)
	}
	descField, ok := findViewField(cv, "description")
	if !ok || descField.Value != rawDesc {
		t.Fatalf("create description field was altered: ok=%v value=%q", ok, descField.Value)
	}
	if stateField, ok := findViewField(cv, "state_id"); ok {
		for _, choice := range stateField.Choices {
			if strings.Contains(choice.Title, token) {
				t.Fatalf("state choice leaked secret: %+v", choice)
			}
		}
	}
	if st := planeFocusDecodeState(t, cv.State); st.Name != rawName || st.Description != rawDesc {
		t.Fatalf("draft state altered: %+v", st)
	}

	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "review-create", State: cv.State, Values: map[string]string{"name": rawName, "description": rawDesc, "priority": "high", "target_date": "2026-12-31"}}})
	if err != nil || review.View == nil {
		t.Fatalf("review-create: %v %+v", err, review)
	}
	if err := wire.CheckView(review.View); err != nil {
		t.Fatal(err)
	}
	reviewText := planeFocusAllText(review.View)
	if strings.Contains(reviewText, token) || !strings.Contains(reviewText, "[REDACTED]") {
		t.Fatalf("review display not redacted:\n%s", reviewText)
	}
	if st := planeFocusDecodeState(t, review.View.State); st.Name != rawName || st.Description != rawDesc {
		t.Fatalf("review state altered raw draft: %+v", st)
	}
	confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-create", State: review.View.State}})
	if err != nil || !confirm.Pop {
		t.Fatalf("confirm-create: %v %+v", err, confirm)
	}
	mu.Lock()
	gotName, _ := created["name"].(string)
	gotHTML, _ := created["description_html"].(string)
	mu.Unlock()
	if gotName != rawName || !strings.Contains(gotHTML, rawDesc) {
		t.Fatalf("confirm-create sent altered draft: name=%q html=%q", gotName, gotHTML)
	}

	editViewResult, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "edit", ProjectID: "project-1", WorkItemID: "item-1", DraftID: "d-edit"})}})
	if err != nil {
		t.Fatalf("edit render: %v", err)
	}
	if err := wire.CheckView(editViewResult); err != nil {
		t.Fatal(err)
	}
	if editText := planeFocusAllText(editViewResult); strings.Contains(editText, token) || !strings.Contains(editText, "[REDACTED]") {
		t.Fatalf("edit display not redacted:\n%s", editText)
	}
	reviewEdit, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "review-edit", State: editViewResult.State, Values: map[string]string{"priority": "low", "state_id": "state-progress"}}})
	if err != nil || reviewEdit.View == nil {
		t.Fatalf("review-edit: %v %+v", err, reviewEdit)
	}
	if err := wire.CheckView(reviewEdit.View); err != nil {
		t.Fatal(err)
	}
	if reviewEditText := planeFocusAllText(reviewEdit.View); strings.Contains(reviewEditText, token) {
		t.Fatalf("review-edit display leaked secret:\n%s", reviewEditText)
	}
	if st := planeFocusDecodeState(t, reviewEdit.View.State); st.Priority != "low" || st.StateID != "state-progress" {
		t.Fatalf("review-edit state altered: %+v", st)
	}
}

func TestPlaneMarkdownBriefPropertyWholeLinesWithinBounds(t *testing.T) {
	planeClearProxyEnv(t)
	coverage := map[string]int{}
	note := func(key string) { coverage[key]++ }
	en := textsFor("en")
	for seed := range 16 {
		item := planeMDFixtureItem()
		item.SequenceID = int64(seed + 1)
		item.TargetDate = []string{"2026-12-31", "", "not-a-date", "2027-01-02"}[seed%4]
		item.State = entityRef{ID: "state-progress", Name: "In Progress", Group: "started"}
		item.Priority = []string{"high", "low", "none", "urgent"}[seed%4]
		title := fmt.Sprintf("Item %d", seed)
		if seed%7 == 0 {
			title = ""
			note("empty_title")
		}
		if seed%4 == 3 {
			title = strings.Repeat("字", 700)
			note("title_clipped")
		}
		if seed%3 == 0 {
			title += " 任务"
			note("cjk")
		}
		item.Name = title
		var descLines []string
		switch seed % 4 {
		case 0:
			for i := range 40 {
				descLines = append(descLines, fmt.Sprintf("%02d %s", i, strings.Repeat("a", 60)))
			}
			note("truncated_ascii")
		case 1:
			for i := range 20 {
				descLines = append(descLines, fmt.Sprintf("%02d %s", i, strings.Repeat("字", 50)))
			}
			note("truncated_byte")
		case 2:
			descLines = []string{"short line", "second line"}
			note("untruncated")
		case 3:
			descLines = []string{"line one", "line two", "line three"}
		}
		if seed%5 == 0 {
			descLines = nil
			note("empty_description")
		}
		if seed%8 == 0 {
			descLines = make([]string, 3000)
			for i := range descLines {
				descLines[i] = "line"
			}
			note("many_lines")
		}
		item.DescriptionStripped = strings.Join(descLines, "\n")
		md := buildMarkdownBrief(item, en, "")
		if !md.HasContent {
			t.Fatalf("seed %d brief has no content", seed)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("seed %d brief bounds exceeded: runes=%d bytes=%d", seed, utf8.RuneCountInString(md.Text), len(md.Text))
		}
		titleClean := strings.TrimSpace(item.Name)
		headerTitle := titleClean
		titleClipped := false
		if utf8.RuneCountInString(titleClean) > maxMarkdownTitleRunes || len(titleClean) > maxMarkdownTitleBytes {
			headerTitle = clipRunesBytes(titleClean, maxMarkdownTitleRunes-1, maxMarkdownTitleBytes-len("…")) + "…"
			titleClipped = true
		}
		var expected []string
		if headerTitle != "" {
			expected = append(expected, fmt.Sprintf(en.markdownHeader, item.SequenceID, headerTitle))
		} else {
			expected = append(expected, fmt.Sprintf(en.markdownHeaderUntitled, item.SequenceID))
		}
		expected = append(expected, fmt.Sprintf(en.markdownSequence, item.SequenceID))
		stateName := strings.TrimSpace(item.State.Name)
		if stateName == "" {
			stateName = en.markdownNone
		} else {
			stateName = clipRunesBytes(stateName, 200, 400)
		}
		expected = append(expected, fmt.Sprintf(en.markdownState, stateName))
		priority := strings.TrimSpace(item.Priority)
		if priority == "" {
			priority = en.markdownNone
		} else {
			priority = clipRunesBytes(priority, 100, 200)
		}
		expected = append(expected, fmt.Sprintf(en.markdownPriority, priority))
		due := en.markdownNone
		if dt := dueItemInfo(item); dt.hasDate {
			due = clipRunesBytes(strings.TrimSpace(item.TargetDate), maxMarkdownDueRunes, maxMarkdownDueBytes)
		}
		expected = append(expected, fmt.Sprintf(en.markdownDue, due))
		description := strings.TrimSpace(item.DescriptionStripped)
		if description != "" {
			expected = append(expected, "", en.markdownDescription, "")
			expected = append(expected, strings.Split(description, "\n")...)
		}
		gotLines := []string{}
		if md.Text != "" {
			gotLines = strings.Split(md.Text, "\n")
		}
		if len(gotLines) != md.Shown {
			t.Fatalf("seed %d shown=%d but text lines=%d", seed, md.Shown, len(gotLines))
		}
		if md.Total != len(expected) {
			t.Fatalf("seed %d total=%d, want %d", seed, md.Total, len(expected))
		}
		if md.Shown > len(expected) {
			t.Fatalf("seed %d shown=%d > expected=%d", seed, md.Shown, len(expected))
		}
		for i, line := range gotLines {
			if line != expected[i] {
				t.Fatalf("seed %d line %d = %q, want %q", seed, i, line, expected[i])
			}
		}
		if md.Truncated != (md.Shown < md.Total || titleClipped) {
			t.Fatalf("seed %d truncated=%v shown=%d total=%d titleClipped=%v", seed, md.Truncated, md.Shown, md.Total, titleClipped)
		}
		if md.Shown < len(expected) {
			usedRunes := utf8.RuneCountInString(md.Text)
			usedBytes := len(md.Text)
			sep := 0
			if md.Shown > 0 {
				sep = 1
			}
			next := expected[md.Shown]
			if usedRunes+sep+utf8.RuneCountInString(next) <= maxMarkdownRunes && usedBytes+sep+len(next) <= maxMarkdownBytes {
				t.Fatalf("seed %d next line %q would fit; truncation not maximal", seed, next)
			}
		}
		if !md.Truncated {
			note("fully_fitted")
		}
	}
	for _, key := range []string{"empty_title", "title_clipped", "cjk", "truncated_ascii", "truncated_byte", "untruncated", "empty_description", "many_lines", "fully_fitted"} {
		if coverage[key] == 0 {
			t.Fatalf("markdown property coverage missed %q: %v", key, coverage)
		}
	}
}
