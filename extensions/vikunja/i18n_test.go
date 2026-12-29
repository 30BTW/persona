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
		"tasksTruncated":         {"%d": 1},
		"projectsTruncated":      {"%d": 1},
		"commentsTruncated":      {"%d": 1},
		"activeDueFilter":        {"%s": 1, "%d": 1},
		"markdownTruncated":      {"%d": 2},
		"markdownHeader":         {"%d": 1, "%s": 1},
		"markdownHeaderUntitled": {"%d": 1},
		"markdownProject":        {"%d": 1},
		"markdownDue":            {"%s": 1},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のタスク", "Vikunja のタスク", "API トークン", "2000 文字"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, sample := range []string{"最初の%d件", "%d/%d行", "Vikunjaのタスク", "2000文字", "Markdownタスク概要"} {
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
		for _, name := range []string{"activeDueFilter", "noDueMatches"} {
			if !strings.Contains(fields[name], want) {
				t.Fatalf("%s.%s must mention loaded tasks (%q): %q", locale, name, want, fields[name])
			}
		}
	}
}

func viewComponentCount(v *wire.View) int {
	n := 0
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func checkNoRawPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	longDesc := strings.Repeat("long description line\n", 150)
	tasks := []task{
		{ID: 1, Identifier: "READ-1", Title: "Overdue", ProjectID: 7, DueDate: "2026-12-28T09:00:00Z"},
		{ID: 2, Identifier: "READ-2", Title: "Today", ProjectID: 7, DueDate: "2026-12-29T18:00:00Z"},
		{ID: 3, Identifier: "READ-3", Title: "Upcoming", ProjectID: 7, DueDate: "2026-12-31T12:00:00Z"},
		{ID: 4, Identifier: "READ-4", Title: "Undated", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z", Description: longDesc, Comments: []comment{{ID: 1, Comment: "Comment text", Author: user{Username: "reader"}}}},
	}
	f := newDuePageServer(t, tasks, 1, nil)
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
			text := first.Title
			if first.Type == wire.ComponentText {
				text = first.Text
			}
			if text != tx.missingConfig {
				t.Fatalf("%s v%d missing config = %q, want %q", locale, version, text, tx.missingConfig)
			}

			for _, st := range []pageState{
				{},
				{DueFilter: "overdue"},
				{DueFilter: "upcoming"},
				{Mode: "detail", TaskID: 1, DraftID: "draft-1"},
				{Mode: "detail", TaskID: 4, DraftID: "draft-2", ShowMarkdown: true},
				{Mode: "projects"},
			} {
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if n := viewComponentCount(v); n > 300 {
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
				if st.Mode == "" {
					if sectionByTitle(v, tx.dueFilter) == nil {
						t.Fatalf("%s v%d missing filter section", locale, version)
					}
					if st.DueFilter == "" && sectionByTitle(v, tx.tasks) == nil {
						t.Fatalf("%s v%d missing task section", locale, version)
					}
					if st.DueFilter != "" {
						status := findComponent(sectionByTitle(v, tx.dueFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
						if status == nil || !strings.Contains(status.Text, map[string]string{"en": "loaded tasks", "zh-Hans": "当前已加载任务", "ja": "読み込み済みタスク"}[locale]) {
							t.Fatalf("%s v%d status = %+v", locale, version, status)
						}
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
	emptyTasks := []task{{ID: 9, Title: "Undated", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z"}}
	emptyServer := newDuePageServer(t, emptyTasks, 1, nil)
	emptyApp := emptyServer.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := emptyApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{DueFilter: "overdue"})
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
