package main

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func textFieldMap(tx *texts) map[string]string {
	v := reflect.ValueOf(*tx)
	out := make(map[string]string, v.NumField())
	for i := range v.NumField() {
		out[v.Type().Field(i).Name] = v.Field(i).String()
	}
	return out
}

func TestLocalesCompleteAndJapaneseSpacing(t *testing.T) {
	formatCounts := map[string]map[string]int{
		"activeDueFilter":        {"%s": 1, "%d": 1},
		"filteredTruncated":      {"%d": 1},
		"markdownTruncated":      {"%d": 2},
		"markdownHeader":         {"%s": 2},
		"markdownHeaderUntitled": {"%s": 1},
		"markdownDue":            {"%s": 1},
		"markdownProject":        {"%s": 1},
		"markdownStatus":         {"%s": 1},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+#?[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のタスク", "Asana のタスク", "API トークン", "2000 文字", "タスク #task"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, sample := range []string{"最初の%d件", "%d/%d行", "Asanaのタスク", "2000文字", "Markdownタスク概要", "# タスク#task"} {
		if spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex flags a clean string %q", sample)
		}
	}
	base := textFieldMap(locales["en"])
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := locales[locale]
		if tx == nil {
			t.Fatalf("missing locale %s", locale)
		}
		fields := textFieldMap(tx)
		if len(fields) != len(base) {
			t.Fatalf("%s has %d fields, want %d", locale, len(fields), len(base))
		}
		for name, value := range fields {
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s.%s is empty", locale, name)
			}
			if _, ok := base[name]; !ok {
				t.Fatalf("%s.%s has no English counterpart", locale, name)
			}
			if want, ok := formatCounts[name]; ok {
				for verb, count := range want {
					if got := strings.Count(value, verb); got != count {
						t.Fatalf("%s.%s has %d %s, want %d: %q", locale, name, got, verb, count, value)
					}
				}
				for _, verb := range []string{"%s", "%d"} {
					if _, expected := want[verb]; !expected && strings.Contains(value, verb) {
						t.Fatalf("%s.%s has unexpected %s: %q", locale, name, verb, value)
					}
				}
			} else if strings.Contains(value, "%") {
				t.Fatalf("%s.%s has an unexpected placeholder: %q", locale, name, value)
			}
			if locale == "en" {
				for _, r := range value {
					if unicode.Is(unicode.Han, r) {
						t.Fatalf("en.%s contains Han rune %q: %q", name, r, value)
					}
				}
			}
			if locale == "ja" {
				if match := spacedJa.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space between Japanese and English/numbers (%q): %q", name, match, value)
				}
			}
		}
		for _, name := range []string{"allDue", "overdueDue", "upcomingDue"} {
			if got := utf8.RuneCountInString(fields[name]); got > maxSegmentedTitleRunes {
				t.Fatalf("%s.%s is %d characters, segmented limit is %d", locale, name, got, maxSegmentedTitleRunes)
			}
		}
	}
	loadedWording := map[string]string{"en": "loaded tasks", "zh-Hans": "当前已加载任务", "ja": "読み込み済みタスク"}
	for locale, want := range loadedWording {
		fields := textFieldMap(locales[locale])
		for _, name := range []string{"activeDueFilter", "noDueMatches", "noDueMatchesMorePages", "filteredTruncated"} {
			if !strings.Contains(fields[name], want) {
				t.Fatalf("%s.%s must mention loaded tasks (%q): %q", locale, name, want, fields[name])
			}
		}
	}
}

func checkNoRawPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	var longNotes strings.Builder
	for i := range 30 {
		fmt.Fprintf(&longNotes, "%02d %s\n", i, strings.Repeat("n", 97))
	}
	tasks := []task{
		{GID: "task-1", Name: "Overdue", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2026-12-28"},
		{GID: "task-2", Name: "Today", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueAt: "2026-12-29T18:00:00Z"},
		{GID: "task-3", Name: "Upcoming", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2026-12-31"},
		{GID: "task-4", Name: "Long notes", Projects: []resource{{GID: "project-1", Name: "Reading"}}, Notes: longNotes.String()},
		{GID: "task-5", Name: "Done task", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2026-12-31", Completed: true},
	}
	f := markdownFixtureServer(t, tasks...)
	a := f.app(pageTestNow())
	noConfig := newApp()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			missing, err := noConfig.render(t.Context(), r)
			if err != nil {
				t.Fatalf("%s v%d missing config: %v", locale, version, err)
			}
			if err := wire.CheckView(missing); err != nil {
				t.Fatalf("%s v%d missing config CheckView: %v", locale, version, err)
			}
			first := missing.Sections[0].Items[0]
			if first.Title != tx.missingConfig {
				t.Fatalf("%s v%d missing config = %q, want %q", locale, version, first.Title, tx.missingConfig)
			}
			for _, st := range []pageState{
				{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"},
				{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DueFilter: "overdue"},
				{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DueFilter: "upcoming"},
				{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-1", DraftID: "draft-1"},
				{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-4", DraftID: "draft-2", ShowMarkdown: true},
				{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-5", DraftID: "draft-5"},
				{Mode: "create", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DraftID: "draft-3"},
				{Mode: "review-create", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DraftID: "draft-4", Name: "Task draft", Notes: "Notes draft", DueOn: "2026-12-31"},
			} {
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if n := viewComponentCount(v); n > wire.ItemsMost {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				for _, section := range v.Sections {
					checkNoRawPlaceholder(t, locale, version, section.Title)
					checkNoRawPlaceholder(t, locale, version, section.Footer)
					for _, item := range section.Items {
						checkNoRawPlaceholder(t, locale, version, item.Title)
						checkNoRawPlaceholder(t, locale, version, item.Text)
						checkNoRawPlaceholder(t, locale, version, item.Detail)
						checkNoRawPlaceholder(t, locale, version, item.Subtitle)
						for _, choice := range item.Choices {
							checkNoRawPlaceholder(t, locale, version, choice.Title)
						}
					}
				}
				if st.Mode == "tasks" {
					if sectionByTitle(v, tx.dueFilter) == nil {
						t.Fatalf("%s v%d missing filter section", locale, version)
					}
					if sectionByTitle(v, tx.tasks) == nil {
						t.Fatalf("%s v%d missing task section", locale, version)
					}
					status := findComponent(sectionByTitle(v, tx.dueFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
					if status == nil || !strings.Contains(status.Text, map[string]string{"en": "loaded tasks", "zh-Hans": "当前已加载任务", "ja": "読み込み済みタスク"}[locale]) {
						t.Fatalf("%s v%d status = %+v", locale, version, status)
					}
				}
				if st.Mode == "detail" && st.TaskGID == "task-5" {
					text := allViewText(v)
					if !strings.Contains(text, tx.markdownCompleted) {
						t.Fatalf("%s v%d detail summary missing localized completed label %q: %s", locale, version, tx.markdownCompleted, text)
					}
					if locale != "en" && strings.Contains(text, "completed") {
						t.Fatalf("%s v%d detail summary kept English completed: %s", locale, version, text)
					}
				}
				if st.Mode == "detail" && st.ShowMarkdown {
					sec := markdownSection(v)
					if sec == nil || sec.Title != tx.markdownTitle || len(sec.Items) != 2 {
						t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
					}
					if !strings.Contains(sec.Items[1].Text, fmt.Sprint(2000)) {
						t.Fatalf("%s v%d truncation notice missing limit: %q", locale, version, sec.Items[1].Text)
					}
				}
			}
		}
	}
	emptyTasks := []task{{GID: "task-9", Name: "Undated", Projects: []resource{{GID: "project-1", Name: "Reading"}}}}
	emptyServer := markdownFixtureServer(t, emptyTasks...)
	emptyApp := emptyServer.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := emptyApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DueFilter: "overdue"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		empty := findComponent(sectionByTitle(v, tx.tasks).Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noDueMatches {
			t.Fatalf("%s empty filter state = %+v, want %q", locale, empty, tx.noDueMatches)
		}
	}
}

func TestTextsForLocaleFallback(t *testing.T) {
	cases := map[string]string{
		"en":         "en",
		"en-US":      "en",
		"zh-Hans":    "zh-Hans",
		"zh-Hans-CN": "zh-Hans",
		"zh_CN":      "zh-Hans",
		"ja":         "ja",
		"ja-JP":      "ja",
		"fr-FR":      "en",
	}
	for locale, want := range cases {
		if got := textsFor(locale); got != locales[want] {
			t.Fatalf("textsFor(%q) did not fall back to %s", locale, want)
		}
	}
}
