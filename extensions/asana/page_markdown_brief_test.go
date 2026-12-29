package main

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func markdownFixtureTask() task {
	return task{
		GID:      "task-42",
		Name:     "Review reading queue",
		Notes:    "First line\nSecond line 上下文\nThird line",
		DueOn:    "2026-12-31",
		Projects: []resource{{GID: "project-1", Name: "Reading"}},
	}
}

func markdownSection(v *wire.View) *wire.Section {
	for i := range v.Sections {
		title := v.Sections[i].Title
		if title == textsFor("en").markdownTitle || title == textsFor("zh-Hans").markdownTitle || title == textsFor("ja").markdownTitle {
			return &v.Sections[i]
		}
	}
	return nil
}

func markdownFixtureServer(t *testing.T, items ...task) *pageServer {
	t.Helper()
	return newPageServer(t, map[string][]task{"": items}, nil, []resource{{GID: "project-1", Name: "Reading"}})
}

func TestMarkdownBriefToggleAndExportAcrossUIVersionsAndLocales(t *testing.T) {
	f := markdownFixtureServer(t, markdownFixtureTask())
	a := f.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			detail, err := a.page(t.Context(), r, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-42"})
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
			if st := decodePageState(t, shown.View.State); !st.ShowMarkdown || st.Mode != "detail" || st.TaskGID != "task-42" {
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
			if !strings.HasPrefix(text, fmt.Sprintf(tx.markdownHeader, "task-42", "Review reading queue")+"\n") {
				t.Fatalf("%s v%d header missing:\n%s", locale, version, text)
			}
			for _, want := range []string{
				fmt.Sprintf(tx.markdownDue, "2026-12-31") + "\n",
				fmt.Sprintf(tx.markdownProject, "Reading") + "\n",
				fmt.Sprintf(tx.markdownStatus, tx.markdownOpen) + "\n",
				"\n" + tx.markdownNotes + "\n",
				"First line\nSecond line 上下文\nThird line",
			} {
				if !strings.Contains(text, want) {
					t.Fatalf("%s v%d missing %q in:\n%s", locale, version, want, text)
				}
			}
			if locale != "en" {
				for _, englishOnly := range []string{"# Task ", "Due date:", "Project:", "Status:", "## Notes"} {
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
			back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "back", State: shown.View.State}})
			if err != nil || back.View == nil || wire.CheckView(back.View) != nil {
				t.Fatalf("%s v%d back from markdown: %v %+v", locale, version, err, back)
			}
			if bst := decodePageState(t, back.View.State); bst.Mode != "tasks" || bst.ShowMarkdown {
				t.Fatalf("%s v%d back state = %+v", locale, version, bst)
			}
		}
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestMarkdownBriefHiddenWhenNoContent(t *testing.T) {
	tasks := []task{
		{GID: "task-50", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
		{GID: "task-51", Name: "Title only", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
		{GID: "task-52", Notes: "Notes only", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
		{GID: "task-53", Name: "  \u200b", Notes: "\u200b\ufe0f", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
	}
	f := markdownFixtureServer(t, tasks...)
	a := f.app(pageTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	noContent, err := a.page(t.Context(), r, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-50", ShowMarkdown: true})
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
	invisibleOnly, err := a.page(t.Context(), r, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-53"})
	if err != nil || wire.CheckView(invisibleOnly) != nil {
		t.Fatalf("invisible-only detail: %v", err)
	}
	if findComponent(invisibleOnly.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" }) != nil {
		t.Fatal("invisible-only task offered markdown toggle")
	}
	for _, id := range []string{"task-51", "task-52"} {
		v, err := a.page(t.Context(), r, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: id})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		toggle := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "markdown" })
		if toggle == nil {
			t.Fatalf("task %s missing markdown toggle", id)
		}
		var item task
		for _, candidate := range tasks {
			if candidate.GID == id {
				item = candidate
			}
		}
		md := buildMarkdownBrief(item, textsFor("en"), "")
		if !md.HasContent || md.Text == "" {
			t.Fatalf("task %s brief missing: %+v", id, md)
		}
	}
}

func TestMarkdownBriefTruncatesAtWholeLineBoundariesForRunesAndBytes(t *testing.T) {
	en := textsFor("en")
	t.Run("rune limit", func(t *testing.T) {
		var lines []string
		for i := range 30 {
			lines = append(lines, fmt.Sprintf("%02d %s", i, strings.Repeat("a", 97)))
		}
		item := task{GID: "task-60", Name: "Rune limit", Notes: strings.Join(lines, "\n"), DueOn: "2026-12-31", Projects: []resource{{GID: "project-1", Name: "Reading"}}}
		md := buildMarkdownBrief(item, en, "")
		if !md.Truncated || md.Shown >= md.Total {
			t.Fatalf("rune truncation missing: %+v", md)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("rune export bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		expectedLines := []string{"# Task task-60: Rune limit", "Due date: 2026-12-31", "Project: Reading", "Status: open", "", "## Notes", ""}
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
		item := task{GID: "task-61", Name: "Byte limit", Notes: strings.Join(lines, "\n"), DueOn: "2026-12-31", Projects: []resource{{GID: "project-1", Name: "Reading"}}}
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
		expected := []string{"# Task task-61: Byte limit", "Due date: 2026-12-31", "Project: Reading", "Status: open", "", "## Notes", ""}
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

	t.Run("exact rune and byte boundary", func(t *testing.T) {
		base := task{GID: "task-62", Name: "T", Notes: "x", DueOn: "2026-12-31", Projects: []resource{{GID: "project-1", Name: "Reading"}}}
		probe := buildMarkdownBrief(base, en, "")
		prefix := strings.TrimSuffix(probe.Text, "x")
		prefixRunes := utf8.RuneCountInString(prefix)
		prefixBytes := len(prefix)

		exactRunes := maxMarkdownRunes - prefixRunes
		if exactRunes <= 0 || prefixBytes+exactRunes > maxMarkdownBytes {
			t.Fatalf("unexpected prefix sizes: runes=%d bytes=%d", prefixRunes, prefixBytes)
		}
		exact := base
		exact.Notes = strings.Repeat("a", exactRunes)
		md := buildMarkdownBrief(exact, en, "")
		if md.Truncated || md.Shown != md.Total {
			t.Fatalf("exact rune boundary truncated: %+v", md)
		}
		if utf8.RuneCountInString(md.Text) != maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("exact rune boundary = runes=%d bytes=%d", utf8.RuneCountInString(md.Text), len(md.Text))
		}
		over := base
		over.Notes = strings.Repeat("a", exactRunes+1)
		mdOver := buildMarkdownBrief(over, en, "")
		if !mdOver.Truncated || strings.Contains(mdOver.Text, strings.Repeat("a", exactRunes+1)) {
			t.Fatalf("one rune over boundary was not truncated: %+v", mdOver)
		}

		exactByteRunes := (maxMarkdownBytes - prefixBytes) / len("字")
		exactByte := base
		exactByte.Notes = strings.Repeat("字", exactByteRunes)
		mdBytes := buildMarkdownBrief(exactByte, en, "")
		if mdBytes.Truncated || mdBytes.Shown != mdBytes.Total {
			t.Fatalf("exact byte boundary truncated: %+v", mdBytes)
		}
		if len(mdBytes.Text) > maxMarkdownBytes || utf8.RuneCountInString(mdBytes.Text) > maxMarkdownRunes {
			t.Fatalf("exact byte boundary exceeded: runes=%d bytes=%d", utf8.RuneCountInString(mdBytes.Text), len(mdBytes.Text))
		}
		if maxMarkdownBytes-len(mdBytes.Text) >= len("字") {
			t.Fatalf("exact byte fixture left room for another rune: %d", len(mdBytes.Text))
		}
	})

	t.Run("stops at first non-fitting line", func(t *testing.T) {
		longLine := strings.Repeat("b", 1800)
		tooLong := strings.Repeat("c", 500)
		item := task{GID: "task-63", Name: "Stop early", Notes: longLine + "\n" + tooLong + "\ntail", DueOn: "2026-12-31", Projects: []resource{{GID: "project-1", Name: "Reading"}}}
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
		item := task{GID: "task-64", Name: title, Notes: "body", Projects: []resource{{GID: "project-1", Name: "Reading"}}}
		md := buildMarkdownBrief(item, en, "")
		if !md.HasContent || md.Truncated || len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("long title brief invalid: %+v", md)
		}
		if !strings.Contains(md.Text, "# Task task-64: "+title) || !strings.Contains(md.Text, "body") {
			t.Fatalf("long title header wrong:\n%s", md.Text)
		}
	})

	t.Run("huge title clipping is disclosed", func(t *testing.T) {
		item := task{GID: "task-65", Name: strings.Repeat("A", 5000), Notes: "body", Projects: []resource{{GID: "project-1", Name: "Reading"}}}
		md := buildMarkdownBrief(item, en, "")
		if !md.HasContent || !md.Truncated || len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("huge title brief invalid: %+v", md)
		}
		if !strings.Contains(md.Text, "…") || strings.Contains(md.Text, strings.Repeat("A", 2000)) {
			t.Fatalf("huge title was not clipped with ellipsis:\n%s", md.Text)
		}
		f := markdownFixtureServer(t, item)
		v, err := f.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-65", ShowMarkdown: true})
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
		GID:      "task-66",
		Name:     "Title " + splitZero,
		Notes:    "Line1 " + splitZero + "\nLine2 https://user:secretpass@asana.example/x\nLine3 " + splitBidi + " http://proxyuser:proxy\u200bpass@proxy.example:8080",
		DueOn:    "2026-12-31",
		Projects: []resource{{GID: "project-1", Name: "Project " + splitControl}},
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
	for _, want := range []string{"Line1 [REDACTED]\nLine2 https://[REDACTED]@asana.example/x\nLine3 [REDACTED]", "Project [REDACTED]"} {
		if !strings.Contains(md.Text, want) {
			t.Fatalf("brief missing %q:\n%s", want, md.Text)
		}
	}
	if len([]rune(md.Text)) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
		t.Fatal("brief bounds exceeded")
	}
	f := markdownFixtureServer(t, item)
	a := f.app(pageTestNow())
	detail, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-66", ShowMarkdown: true})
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
	item := task{GID: "task-67", Name: "Notice task", Notes: strings.Join(desc, "\n"), DueOn: "2026-12-31", Projects: []resource{{GID: "project-1", Name: "Reading"}}}
	f := markdownFixtureServer(t, item)
	a := f.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(item, tx, "")
		if !md.Truncated {
			t.Fatalf("%s brief not truncated", locale)
		}
		wantNotice := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
		for _, version := range []int{2, 4, 6} {
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-67", ShowMarkdown: true})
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

func TestMarkdownBriefDueOnAndDueAtAndProjects(t *testing.T) {
	en := textsFor("en")
	item := task{
		GID:       "task-68",
		Name:      "Due precedence",
		Notes:     "Body",
		DueAt:     "2026-12-31T12:00:00Z",
		DueOn:     "2027-05-01",
		Projects:  []resource{{GID: "project-1", Name: "Reading"}, {GID: "project-2", Name: "Work"}, {GID: "project-1", Name: "Reading"}},
		Completed: true,
	}
	md := buildMarkdownBrief(item, en, "")
	if !strings.Contains(md.Text, "Due date: 2026-12-31T12:00:00Z\n") || strings.Contains(md.Text, "2027-05-01") {
		t.Fatalf("due_at did not take precedence:\n%s", md.Text)
	}
	if !strings.Contains(md.Text, "Project: Reading, Work\n") {
		t.Fatalf("projects not joined and deduplicated:\n%s", md.Text)
	}
	if !strings.Contains(md.Text, "Status: completed\n") {
		t.Fatalf("completed status missing:\n%s", md.Text)
	}
	for name, item := range map[string]task{
		"due_on only":  {GID: "task-69", Name: "Due on", Notes: "Body", DueOn: "2026-12-31"},
		"invalid at":   {GID: "task-70", Name: "Invalid at", Notes: "Body", DueAt: "not-a-date", DueOn: "2026-12-31"},
		"invalid only": {GID: "task-71", Name: "Invalid only", Notes: "Body", DueAt: "not-a-date"},
		"no due":       {GID: "task-72", Name: "No due", Notes: "Body"},
	} {
		md := buildMarkdownBrief(item, en, "")
		if name == "no due" || name == "invalid only" {
			if !strings.Contains(md.Text, "Due date: none\n") || strings.Contains(md.Text, "not-a-date") {
				t.Fatalf("%s due wrong:\n%s", name, md.Text)
			}
		} else if !strings.Contains(md.Text, "Due date: 2026-12-31\n") {
			t.Fatalf("%s due wrong:\n%s", name, md.Text)
		}
	}
}

func TestMarkdownBriefLocalizedLabelsAndNone(t *testing.T) {
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+#?[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	item := task{GID: "task-73", Name: "Localized", Notes: "Body"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		md := buildMarkdownBrief(item, tx, "")
		for _, want := range []string{
			fmt.Sprintf(tx.markdownHeader, "task-73", "Localized"),
			fmt.Sprintf(tx.markdownDue, tx.markdownNone),
			fmt.Sprintf(tx.markdownProject, tx.markdownNone),
			fmt.Sprintf(tx.markdownStatus, tx.markdownOpen),
			tx.markdownNotes,
		} {
			if !strings.Contains(md.Text, want) {
				t.Fatalf("%s brief missing %q:\n%s", locale, want, md.Text)
			}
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

func TestDetailComponentCountFitsItemsMost(t *testing.T) {
	var notes strings.Builder
	for i := 1; i <= 400; i++ {
		fmt.Fprintf(&notes, "- step %d\n", i)
	}
	items := []task{
		{GID: "task-80", Name: "Long notes", Notes: notes.String(), DueOn: "2026-12-31", Projects: []resource{{GID: "project-1", Name: "Reading"}}, PermalinkURL: "https://app.asana.com/0/project-1/task-80"},
		{GID: "task-81", Name: "Huge single line", Notes: strings.Repeat("字", 65000), DueOn: "2026-12-31", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
	}
	f := markdownFixtureServer(t, items...)
	a := f.app(pageTestNow())
	for _, id := range []string{"task-80", "task-81"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: id, ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", id, err)
		}
		if n := viewComponentCount(v); n > wire.ItemsMost {
			t.Fatalf("%s has %d components, limit %d", id, n, wire.ItemsMost)
		}
		desc := sectionByTitle(v, textsFor("en").description)
		if desc == nil || len(desc.Items) == 0 {
			t.Fatalf("%s description missing", id)
		}
		if id == "task-80" {
			if desc.Items[0].Text != "- step 1" || !strings.HasSuffix(desc.Items[len(desc.Items)-1].Text, " […]") {
				t.Fatalf("task-80 notes cut wrong: first=%q last=%q", desc.Items[0].Text, desc.Items[len(desc.Items)-1].Text)
			}
		}
	}
}

func TestPageAndMarkdownRenderConcurrentDeterministic(t *testing.T) {
	f := markdownFixtureServer(t, markdownFixtureTask())
	a := f.app(pageTestNow())
	const workers = 16
	const iterations = 4
	results := make([][]string, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
			for range iterations {
				list, err := a.page(t.Context(), r, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DueFilter: "upcoming"})
				if err != nil {
					errs <- err
					return
				}
				detail, err := a.page(t.Context(), r, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-42", ShowMarkdown: true})
				if err != nil {
					errs <- err
					return
				}
				if err := wire.CheckView(list); err != nil {
					errs <- err
					return
				}
				if err := wire.CheckView(detail); err != nil {
					errs <- err
					return
				}
				results[w] = append(results[w], allViewText(list)+"\n---\n"+allViewText(detail))
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for w := range workers {
		if len(results[w]) != iterations {
			t.Fatalf("worker %d returned %d results", w, len(results[w]))
		}
		for i := range results[w] {
			if results[w][i] != results[0][i] {
				t.Fatalf("concurrent render differs for worker %d iteration %d", w, i)
			}
			if !strings.Contains(results[w][i], "# Task task-42: Review reading queue") || !strings.Contains(results[w][i], "Due filter:") {
				t.Fatalf("concurrent render missing content: %s", results[w][i])
			}
		}
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("concurrent query violations: %v", v)
	}
}

func TestMarkdownBriefHandlesOversizedTaskGID(t *testing.T) {
	hugeGID := strings.Repeat("x", 2500)
	item := task{GID: hugeGID, Name: "Title", Notes: "Body", DueOn: "2026-12-31", Projects: []resource{{GID: "project-1", Name: "Reading"}}}
	f := markdownFixtureServer(t, item)
	f.details = map[string]task{"task-1": item}
	for _, version := range []int{3, 6} {
		v, err := f.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-1", ShowMarkdown: true})
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		sec := markdownSection(v)
		if sec == nil || len(sec.Items) == 0 {
			t.Fatalf("v%d markdown section missing: %+v", version, sec)
		}
		code := sec.Items[0]
		if code.Text == "" || utf8.RuneCountInString(code.Text) > maxMarkdownRunes || len(code.Text) > maxMarkdownBytes {
			t.Fatalf("v%d markdown brief invalid: %q", version, code.Text)
		}
		if !strings.Contains(code.Text, "Body") {
			t.Fatalf("v%d markdown brief lost notes: %q", version, code.Text)
		}
	}
}
