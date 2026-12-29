package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func briefFixtureTask() task {
	item := task{
		ID:          "task-42",
		Name:        "Review reading queue",
		Description: "First line\nSecond line 上下文\nThird line",
		DueDate:     ms(time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)),
		URL:         "https://app.clickup.com/t/task-42",
	}
	item.Status.Status, item.Status.Type = "in progress", "custom"
	item.List.ID, item.List.Name = "list-1", "Reading"
	return item
}

func TestMarkdownBriefToggleExportAcrossLocalesAndVersions(t *testing.T) {
	clickupClearProxyEnv(t)
	f := newFocusClickUpTasks(t, briefFixtureTask())
	a := f.app(dueTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC"}}
			detail, err := a.page(t.Context(), r, pageState{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-42"})
			if err != nil {
				t.Fatalf("%s v%d detail: %v", locale, version, err)
			}
			if err := wire.CheckView(detail); err != nil {
				t.Fatalf("%s v%d detail CheckView: %v", locale, version, err)
			}
			toggle := focusFind(detail.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if toggle == nil || toggle.Title != tx.showMarkdown {
				t.Fatalf("%s v%d toggle = %+v", locale, version, toggle)
			}
			if focusSection(detail, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown visible before toggle", locale, version)
			}
			shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: "markdown", State: detail.State}})
			if err != nil || shown.View == nil {
				t.Fatalf("%s v%d toggle on: %v %+v", locale, version, err, shown)
			}
			if err := wire.CheckView(shown.View); err != nil {
				t.Fatalf("%s v%d toggle on CheckView: %v", locale, version, err)
			}
			if st := focusDecodeState(t, shown.View.State); !st.ShowMarkdown || st.Mode != "detail" || st.TaskID != "task-42" {
				t.Fatalf("%s v%d state after toggle on = %+v", locale, version, st)
			}
			toggleOff := focusFind(shown.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
			if toggleOff == nil || toggleOff.Title != tx.hideMarkdown {
				t.Fatalf("%s v%d hide toggle = %+v", locale, version, toggleOff)
			}
			sec := focusSection(shown.View, tx.markdownTitle)
			if sec == nil || sec.Title != tx.markdownTitle || len(sec.Items) != 1 {
				t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
			}
			code := sec.Items[0]
			if version >= minCodeUIVersion {
				if code.Type != wire.ComponentCode || code.Language != "markdown" {
					t.Fatalf("%s v%d markdown component = %+v", locale, version, code)
				}
			} else if code.Type != wire.ComponentText || code.Style != wire.TextStyleCode {
				t.Fatalf("%s v%d markdown fallback component = %+v", locale, version, code)
			}
			text := code.Text
			if !strings.HasPrefix(text, fmt.Sprintf(tx.markdownHeader, "task-42", "Review reading queue")+"\n") {
				t.Fatalf("%s v%d header missing:\n%s", locale, version, text)
			}
			for _, want := range []string{
				fmt.Sprintf(tx.markdownStatus, "in progress") + "\n",
				fmt.Sprintf(tx.markdownDue, "2026-12-31") + "\n",
				fmt.Sprintf(tx.markdownList, "Reading") + "\n",
				"\n" + tx.markdownDescription + "\n",
				"First line\nSecond line 上下文\nThird line",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s v%d missing %q in:\n%s", locale, version, want, text)
				}
			}
			if locale != "en" {
				for _, englishOnly := range []string{"# Task ", "Status:", "Due date:", "List:", "## Description"} {
					if strings.Contains(text, englishOnly) {
						t.Fatalf("%s v%d kept hardcoded English label %q:\n%s", locale, version, englishOnly, text)
					}
				}
			}
			if utf8.RuneCountInString(text) > maxMarkdownRunes || len(text) > maxMarkdownBytes {
				t.Fatalf("%s v%d export bounds exceeded", locale, version)
			}
			hidden, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: "markdown", State: shown.View.State}})
			if err != nil || hidden.View == nil {
				t.Fatalf("%s v%d toggle off: %v %+v", locale, version, err, hidden)
			}
			if st := focusDecodeState(t, hidden.View.State); st.ShowMarkdown {
				t.Fatalf("%s v%d state still shows markdown", locale, version)
			}
			if focusSection(hidden.View, tx.markdownTitle) != nil {
				t.Fatalf("%s v%d markdown still visible after hide", locale, version)
			}
		}
	}
}

func TestMarkdownBriefRedactsAndKeepsLineBreaks(t *testing.T) {
	clickupClearProxyEnv(t)
	item := briefFixtureTask()
	item.Name = "Title " + testToken
	item.Description = "First " + testToken + "\nSecond Authorization: Bearer abc123456789\nThird https://user:pass@clickup.example/x\u200b tail"
	f := newFocusClickUpTasks(t, item)
	a := f.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}
	detail, err := a.page(t.Context(), r, pageState{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-42"})
	if err != nil {
		t.Fatal(err)
	}
	shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "markdown", State: detail.State}})
	if err != nil || shown.View == nil {
		t.Fatalf("toggle: %v %+v", err, shown)
	}
	if err := wire.CheckView(shown.View); err != nil {
		t.Fatal(err)
	}
	sec := focusSection(shown.View, textsFor("en").markdownTitle)
	if sec == nil || len(sec.Items) != 1 {
		t.Fatalf("markdown section = %+v", sec)
	}
	text := sec.Items[0].Text
	for _, leaked := range []string{testToken, "abc123456789", "user:pass", "\u200b"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("brief leaked %q:\n%s", leaked, text)
		}
	}
	if !strings.Contains(text, "[redacted]") {
		t.Fatalf("brief missing marker:\n%s", text)
	}
	for _, want := range []string{"First [redacted]", "Second Authorization: [redacted]", "Third https://[redacted]@clickup.example/x tail"} {
		if !strings.Contains(text, want) {
			t.Fatalf("brief missing %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "\n") < 3 {
		t.Fatalf("description line breaks lost:\n%s", text)
	}
	// The detail head and title are redacted too, while the view stays valid.
	if strings.Contains(focusAllText(shown.View), testToken) {
		t.Fatalf("detail view leaked token:\n%s", focusAllText(shown.View))
	}
}

func TestBriefLineWriterBoundariesAndTruncationNotice(t *testing.T) {
	var w briefLineWriter
	w.add("a")
	w.add("b")
	if w.shown != 2 || w.total != 2 || w.b.String() != "a\nb" {
		t.Fatalf("basic writer = shown %d total %d text %q", w.shown, w.total, w.b.String())
	}
	var emptyFirst briefLineWriter
	emptyFirst.add("")
	emptyFirst.add("x")
	if emptyFirst.shown != 2 || emptyFirst.b.String() != "\nx" {
		t.Fatalf("empty first line writer = shown %d text %q", emptyFirst.shown, emptyFirst.b.String())
	}
	var exact briefLineWriter
	exact.add(strings.Repeat("a", 2000))
	if exact.shown != 1 || exact.full || len(exact.b.String()) != 2000 {
		t.Fatalf("2000-byte line: shown=%d full=%v len=%d", exact.shown, exact.full, len(exact.b.String()))
	}
	exact.add("x")
	if exact.shown != 1 || exact.total != 2 || !exact.full || exact.b.String() != strings.Repeat("a", 2000) {
		t.Fatalf("overflow line: shown=%d total=%d full=%v len=%d", exact.shown, exact.total, exact.full, len(exact.b.String()))
	}
	var multibyte briefLineWriter
	multibyte.add(strings.Repeat("字", 1999)) // 1999 runes but 5997 bytes
	if multibyte.shown != 0 || !multibyte.full || multibyte.b.Len() != 0 {
		t.Fatalf("byte-limit line: shown=%d full=%v bytes=%d", multibyte.shown, multibyte.full, multibyte.b.Len())
	}
	var twoLines briefLineWriter
	twoLines.add(strings.Repeat("字", 600)) // 1800 bytes
	twoLines.add(strings.Repeat("字", 600))
	if twoLines.shown != 1 || twoLines.total != 2 || !twoLines.full || twoLines.b.Len() != 1800 {
		t.Fatalf("two multibyte lines: shown=%d total=%d bytes=%d full=%v", twoLines.shown, twoLines.total, twoLines.b.Len(), twoLines.full)
	}

	clickupClearProxyEnv(t)
	now := dueTestNow()
	var lines strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&lines, "line-%03d", i)
		if i < 299 {
			lines.WriteByte('\n')
		}
	}
	item := briefFixtureTask()
	item.Description = lines.String()
	md := buildMarkdownBrief(item, textsFor("en"), "", "UTC")
	if !md.Truncated || md.Shown <= 0 || md.Shown >= md.Total {
		t.Fatalf("truncation = %+v", md)
	}
	if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatalf("brief bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
	}
	if got := strings.Count(md.Text, "\n") + 1; got != md.Shown {
		t.Fatalf("shown %d does not match text lines %d", md.Shown, got)
	}
	if !strings.Contains(md.Text, "line-000") || strings.Contains(md.Text, "line-299") {
		t.Fatalf("brief lines wrong:\n%s", md.Text)
	}

	// The detail page shows the honest N/M notice when the brief is truncated.
	f := newFocusClickUpTasks(t, item)
	a := f.app(now)
	detail, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-42"})
	if err != nil {
		t.Fatal(err)
	}
	shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "markdown", State: detail.State}})
	if err != nil || shown.View == nil {
		t.Fatalf("toggle: %v %+v", err, shown)
	}
	if err := wire.CheckView(shown.View); err != nil {
		t.Fatal(err)
	}
	sec := focusSection(shown.View, textsFor("en").markdownTitle)
	if sec == nil || len(sec.Items) != 2 {
		t.Fatalf("truncated markdown section = %+v", sec)
	}
	notice := sec.Items[1].Text
	wantNotice := fmt.Sprintf(textsFor("en").markdownTruncated, md.Shown, md.Total)
	if notice != wantNotice {
		t.Fatalf("truncation notice = %q, want %q", notice, wantNotice)
	}
}

func TestDetailComponentsStayWithinItemsMost(t *testing.T) {
	clickupClearProxyEnv(t)
	item := briefFixtureTask()
	var b strings.Builder
	for i := 0; i < 2500; i++ {
		b.WriteString("Long line with content 上下文 ")
		b.WriteString(strings.Repeat("x", 30))
		b.WriteByte('\n')
	}
	item.Description = b.String()
	f := newFocusClickUpTasks(t, item)
	a := f.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}
	detail, err := a.page(t.Context(), r, pageState{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-42"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	if n := focusComponentCount(detail); n > wire.ItemsMost {
		t.Fatalf("detail components = %d", n)
	}
	shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "markdown", State: detail.State}})
	if err != nil || shown.View == nil {
		t.Fatalf("toggle: %v %+v", err, shown)
	}
	if err := wire.CheckView(shown.View); err != nil {
		t.Fatal(err)
	}
	if n := focusComponentCount(shown.View); n > wire.ItemsMost {
		t.Fatalf("shown detail components = %d", n)
	}
	if focusSection(shown.View, textsFor("en").markdownTitle) == nil {
		t.Fatal("markdown section missing")
	}
	if focusSection(shown.View, textsFor("en").description) == nil {
		t.Fatal("description section missing")
	}
}

func TestDetailMarkdownRequiresContentAndResetsState(t *testing.T) {
	clickupClearProxyEnv(t)
	empty := briefFixtureTask()
	empty.ID = "task-empty"
	empty.Name = " \u200b "
	empty.Description = "\n\t"
	visible := briefFixtureTask()
	visible.ID = "task-visible"
	visible.Description = ""
	f := newFocusClickUpTasks(t, empty, visible)
	a := f.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}
	emptyView, err := a.page(t.Context(), r, pageState{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-empty"})
	if err != nil {
		t.Fatal(err)
	}
	if focusFind(emptyView.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil {
		t.Fatal("markdown toggle shown for task with no visible content")
	}
	toggled, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "markdown", State: emptyView.State}})
	if err != nil || toggled.View == nil {
		t.Fatalf("toggle empty: %v %+v", err, toggled)
	}
	if st := focusDecodeState(t, toggled.View.State); st.ShowMarkdown {
		t.Fatalf("empty task kept ShowMarkdown: %+v", st)
	}
	if focusSection(toggled.View, textsFor("en").markdownTitle) != nil {
		t.Fatal("empty task showed markdown section")
	}

	visibleView, err := a.page(t.Context(), r, pageState{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-visible"})
	if err != nil {
		t.Fatal(err)
	}
	shown, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "markdown", State: visibleView.State}})
	if err != nil || shown.View == nil {
		t.Fatalf("toggle visible: %v %+v", err, shown)
	}
	sec := focusSection(shown.View, textsFor("en").markdownTitle)
	if sec == nil || len(sec.Items) != 1 {
		t.Fatalf("visible markdown section = %+v", sec)
	}
	if strings.Contains(sec.Items[0].Text, textsFor("en").markdownDescription) {
		t.Fatalf("empty description heading still shown:\n%s", sec.Items[0].Text)
	}
	if got := strings.Count(sec.Items[0].Text, "\n") + 1; got != 4 {
		t.Fatalf("visible brief lines = %d:\n%s", got, sec.Items[0].Text)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "back", State: shown.View.State}})
	if err != nil || back.View == nil {
		t.Fatalf("back: %v %+v", err, back)
	}
	if st := focusDecodeState(t, back.View.State); st.ShowMarkdown || st.Mode != "tasks" {
		t.Fatalf("back state = %+v", st)
	}
	editBtn := focusFind(shown.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "edit" })
	if editBtn == nil || editBtn.Action.Push == nil {
		t.Fatalf("edit push missing")
	}
	if push := focusDecodeState(t, editBtn.Action.Push.State); push.ShowMarkdown {
		t.Fatalf("edit push kept ShowMarkdown: %+v", push)
	}

	// A state that cannot keep ShowMarkdown while fitting degrades and does
	// not render the brief.
	hugeState := pageState{Mode: "detail", TeamID: "team-1", ListID: strings.Repeat("L", wire.StateMost), TaskID: "task-visible", ShowMarkdown: true}
	degraded := detailViewWithToken(r, hugeState, visible, "")
	if err := wire.CheckView(degraded); err != nil {
		t.Fatal(err)
	}
	if focusSection(degraded, textsFor("en").markdownTitle) != nil {
		t.Fatal("degraded state still rendered markdown")
	}
	if st := focusDecodeState(t, degraded.State); st.ShowMarkdown {
		t.Fatalf("degraded state kept ShowMarkdown: %+v", st)
	}
}

func TestMarkdownBriefLabelsWhenFieldsEmpty(t *testing.T) {
	clickupClearProxyEnv(t)
	item := task{ID: "task-min", Name: "", Description: "Body only"}
	md := buildMarkdownBrief(item, textsFor("ja"), "", "UTC")
	if md.Text == "" || md.Shown != 8 || md.Total != 8 || md.Truncated {
		t.Fatalf("minimal ja brief = %+v", md)
	}
	tx := textsFor("ja")
	for _, want := range []string{
		fmt.Sprintf(tx.markdownHeaderUntitled, "task-min"),
		fmt.Sprintf(tx.markdownStatus, tx.markdownNone),
		fmt.Sprintf(tx.markdownDue, tx.markdownNone),
		fmt.Sprintf(tx.markdownList, tx.markdownNone),
		tx.markdownDescription,
		"Body only",
	} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("minimal brief missing %q:\n%s", want, md.Text)
		}
	}
	if !utf8.ValidString(md.Text) {
		t.Fatal("brief is not valid UTF-8")
	}
	if got, _ := json.Marshal(md.Text); len(got) == 0 {
		t.Fatal("brief cannot be encoded")
	}
}
