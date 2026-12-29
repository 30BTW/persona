package main

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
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
		"markdownStatus":         {"%s": 1},
		"markdownDue":            {"%s": 1},
		"markdownList":           {"%s": 1},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t\x{3000}]+#?[A-Za-z0-9%]|[A-Za-z0-9%][ \t\x{3000}]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	spacedJaPunct := regexp.MustCompile(`[：、。][ \t\x{3000}]+[A-Za-z0-9%]`)
	for _, sample := range []string{"最初の %d件", "%d 件のタスク", "ClickUp のタスク", "API トークン", "2000 文字", "タスク #task", "設定　Nextcloud"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	if !spacedJaPunct.MatchString("期限： %s") {
		t.Fatal("Japanese punctuation spacing regex does not catch a spaced placeholder")
	}
	for _, sample := range []string{"最初の%d件", "%d/%d行", "ClickUpのタスク", "2000文字", "Markdownタスク概要", "# タスク#task", "期限：%s"} {
		if spacedJa.MatchString(sample) || spacedJaPunct.MatchString(sample) {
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
				if match := spacedJaPunct.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space after Japanese punctuation (%q): %q", name, match, value)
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
	clickupClearProxyEnv(t)
	var longDesc strings.Builder
	for i := range 300 {
		fmt.Fprintf(&longDesc, "%03d %s\n", i, strings.Repeat("n", 40))
	}
	tasks := []task{
		dueTestItem("task-1", "Overdue", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "open"),
		dueTestItem("task-2", "Today", "list-1", "Reading", dueTestDueMS(0, 9, 0), "open"),
		dueTestItem("task-3", "Upcoming", "list-1", "Reading", dueTestDueMS(3, 9, 0), "open"),
		dueTestItem("task-4", "Long description", "list-1", "Reading", "", "open"),
		dueTestItem("task-5", "Done task", "list-1", "Reading", dueTestDueMS(3, 9, 0), "done"),
	}
	tasks[3].Description = longDesc.String()
	f := newFocusClickUpTasks(t, tasks...)
	a := f.app(dueTestNow())
	noConfig := newApp()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC"}}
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
				{Mode: "tasks", TeamID: "team-1", TeamName: "Personal"},
				{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", DueFilter: "overdue"},
				{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", DueFilter: "upcoming"},
				{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-1"},
				{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-4", ShowMarkdown: true},
				{Mode: "create", TeamID: "team-1", TeamName: "Personal", SpaceID: "space-1", ListID: "list-1", DraftID: "draft-3"},
				{Mode: "review-create", TeamID: "team-1", ListID: "list-1", DraftID: "draft-4", Name: "Task draft", Description: "Notes draft"},
				{Mode: "edit", TeamID: "team-1", TaskID: "task-1", DraftID: "draft-5", Status: "in progress"},
				{Mode: "review-edit", TeamID: "team-1", TaskID: "task-1", DraftID: "draft-6", Status: "done"},
			} {
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if n := focusComponentCount(v); n > wire.ItemsMost {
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
					if focusSection(v, tx.dueFilter) == nil {
						t.Fatalf("%s v%d missing filter section", locale, version)
					}
					if focusSection(v, tx.tasks) == nil {
						t.Fatalf("%s v%d missing task section", locale, version)
					}
					status := focusFind(focusSection(v, tx.dueFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
					if status == nil || !strings.Contains(status.Text, map[string]string{"en": "loaded tasks", "zh-Hans": "当前已加载任务", "ja": "読み込み済みタスク"}[locale]) {
						t.Fatalf("%s v%d status = %+v", locale, version, status)
					}
				}
				if st.Mode == "detail" && st.ShowMarkdown {
					sec := focusSection(v, tx.markdownTitle)
					if sec == nil || sec.Title != tx.markdownTitle || len(sec.Items) != 2 {
						t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
					}
					if !strings.Contains(sec.Items[1].Text, fmt.Sprint(2000)) {
						t.Fatalf("%s v%d truncation notice missing limit: %q", locale, version, sec.Items[1].Text)
					}
					if version >= minCodeUIVersion {
						if sec.Items[0].Type != wire.ComponentCode || sec.Items[0].Language != "markdown" {
							t.Fatalf("%s v%d markdown component = %+v", locale, version, sec.Items[0])
						}
					} else if sec.Items[0].Type != wire.ComponentText || sec.Items[0].Style != wire.TextStyleCode {
						t.Fatalf("%s v%d markdown fallback = %+v", locale, version, sec.Items[0])
					}
				}
			}
		}
	}
	emptyTasks := []task{dueTestItem("task-9", "Undated", "list-1", "Reading", "", "open")}
	emptyApp := newFocusClickUpTasks(t, emptyTasks...).app(dueTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := emptyApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, TZ: "UTC"}}, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", DueFilter: "overdue"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		empty := focusFind(focusSection(v, tx.tasks).Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noDueMatches {
			t.Fatalf("%s empty filter state = %+v, want %q", locale, empty, tx.noDueMatches)
		}
	}
	// Keep the shared due helpers referenced in this test file.
	_ = time.UTC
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
